// Package gate: P1/P2 gecikme kapısı ("eklenen gecikme ≤ 80 ms", docs/PLAN.md) değerlendirmesi. Saf hesap: pion yok.
// İki ölçüm yolu:
//   - Eşli (önerilen): AYNI makinede iki izleyici, biri drone'a doğrudan, biri proxy'ye bağlı. Aynı kare iki yolda da
//     aynı SEI ts_mono_ns'i taşır; varış farkı = proxy'nin (+worker'ın) eklediği gecikme. Saat ofseti GEREKMEZ.
//   - Ayrık: iki ayrı koşu (doğrudan / proxy'li), her biri clocksync ofsetiyle "yakalanma -> varış" ölçer; yüzdelik farkı alınır.
package gate

import (
	"fmt"
	"sort"
	"time"

	"sky/tools/ar-proxy/internal/latency"
)

// Arrival bir izleyicide bir karenin (SEI ts_mono_ns ile tanınan) tam geldiği an.
type Arrival struct {
	TsMonoNs int64
	At       time.Time
}

// Run tek bir izleyici koşusunun özeti (ar-probe run çıktısı).
type Run struct {
	URL            string          `json:"url"`
	DurationS      float64         `json:"duration_s"`
	AUs            int             `json:"aus"`
	SEIAUs         int             `json:"sei_aus"`
	KeyAUs         int             `json:"key_aus"`
	AUIntervalMs   latency.Summary `json:"au_interval_ms"`
	GapsOver100ms  int             `json:"gaps_over_100ms"`
	CapToArrivalMs latency.Summary `json:"capture_to_arrival_ms"` // clocksync ofsetiyle; yoksa N=0
	ClockUncertMs  float64         `json:"clock_uncertainty_ms"`
}

func Summarize(v []float64) latency.Summary {
	if len(v) == 0 {
		return latency.Summary{}
	}
	s := latency.NewSeries(len(v))
	for _, x := range v {
		s.Add(x)
	}
	return s.Summary()
}

// Intervals ardışık varışlar arası süre (ms) ve 100 ms'yi aşan boşluk sayısı (donma göstergesi).
func Intervals(at []time.Time) (latency.Summary, int) {
	var d []float64
	gaps := 0
	for i := 1; i < len(at); i++ {
		ms := float64(at[i].Sub(at[i-1]).Microseconds()) / 1000
		d = append(d, ms)
		if ms > 100 {
			gaps++
		}
	}
	return Summarize(d), gaps
}

type Verdict struct {
	Mode        string          `json:"mode"` // "paired" | "separate"
	BudgetMs    float64         `json:"budget_ms"`
	AddedMs     latency.Summary `json:"added_ms"` // eşli: kare başına fark; ayrık: yalnızca P50/P95/P99 farkı doludur
	Matched     int             `json:"matched_frames,omitempty"`
	OnlyDirect  int             `json:"only_direct,omitempty"`  // proxy yolunda hiç gelmeyen kare (düşürülen)
	OnlyProxied int             `json:"only_proxied,omitempty"` // doğrudan yolda olmayan
	UncertMs    float64         `json:"uncertainty_ms"`
	Result      string          `json:"result"` // PASS | FAIL | BORDERLINE | NO_DATA
	Why         string          `json:"why"`
}

func decide(v *Verdict, p95 float64) {
	switch {
	case v.AddedMs.N == 0:
		v.Result, v.Why = "NO_DATA", "karşılaştırılacak ölçüm yok"
	case p95+v.UncertMs <= v.BudgetMs:
		v.Result, v.Why = "PASS", fmt.Sprintf("eklenen P95 %.1f ms (+belirsizlik %.1f) ≤ %.0f ms", p95, v.UncertMs, v.BudgetMs)
	case p95-v.UncertMs > v.BudgetMs:
		v.Result, v.Why = "FAIL", fmt.Sprintf("eklenen P95 %.1f ms (-belirsizlik %.1f) > %.0f ms", p95, v.UncertMs, v.BudgetMs)
	default:
		v.Result, v.Why = "BORDERLINE", fmt.Sprintf("eklenen P95 %.1f ms, belirsizlik ±%.1f ms bütçeyi (%.0f ms) kesiyor", p95, v.UncertMs, v.BudgetMs)
	}
}

// Pair doğrudan ve proxy'li varışları SEI damgasıyla eşler. Aynı makinenin saati: ofset yok, belirsizlik ≈ 0
// (iki izleyicinin ağ yığını farkı için uncertMs verilebilir). Fark = proxy'li varış - doğrudan varış.
func Pair(direct, proxied []Arrival, budgetMs, uncertMs float64) Verdict {
	idx := make(map[int64]time.Time, len(direct))
	for _, a := range direct {
		if _, ok := idx[a.TsMonoNs]; !ok {
			idx[a.TsMonoNs] = a.At
		}
	}
	var diffs []float64
	seen := map[int64]bool{}
	only := 0
	for _, a := range proxied {
		d, ok := idx[a.TsMonoNs]
		if !ok {
			only++
			continue
		}
		if seen[a.TsMonoNs] {
			continue
		}
		seen[a.TsMonoNs] = true
		diffs = append(diffs, float64(a.At.Sub(d).Microseconds())/1000)
	}
	v := Verdict{Mode: "paired", BudgetMs: budgetMs, UncertMs: uncertMs, Matched: len(diffs), OnlyProxied: only,
		OnlyDirect: len(idx) - len(diffs), AddedMs: Summarize(diffs)}
	decide(&v, v.AddedMs.P95)
	return v
}

// Compare iki ayrı koşuyu (her ikisi clocksync ofsetli "yakalanma -> varış") yüzdelik yüzdelik karşılaştırır.
// Ofset hatası iki koşuda da aynı drone/aynı makineden geldiği için büyük oranda sadeleşir; yine de belirsizlikler toplanır.
func Compare(direct, proxied Run, budgetMs float64) Verdict {
	v := Verdict{Mode: "separate", BudgetMs: budgetMs, UncertMs: direct.ClockUncertMs + proxied.ClockUncertMs}
	if direct.CapToArrivalMs.N == 0 || proxied.CapToArrivalMs.N == 0 {
		v.Result, v.Why = "NO_DATA", "koşulardan birinde saat ofseti yok (clocksync senkron değil)"
		return v
	}
	v.AddedMs = latency.Summary{N: proxied.CapToArrivalMs.N,
		P50: proxied.CapToArrivalMs.P50 - direct.CapToArrivalMs.P50,
		P95: proxied.CapToArrivalMs.P95 - direct.CapToArrivalMs.P95,
		P99: proxied.CapToArrivalMs.P99 - direct.CapToArrivalMs.P99,
		Max: proxied.CapToArrivalMs.Max - direct.CapToArrivalMs.Max}
	decide(&v, v.AddedMs.P95)
	return v
}

// Percentile yardımcı (testler için).
func Percentile(v []float64, p float64) float64 {
	if len(v) == 0 {
		return 0
	}
	c := append([]float64(nil), v...)
	sort.Float64s(c)
	return c[int(p*float64(len(c)-1)+0.5)]
}
