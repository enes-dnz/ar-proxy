// Package latency: röle (P1) için hafif ölçüm. Video yolunu yavaşlatmamak için her örnek tek bir
// kısa mutex altında halka tampona yazılır; yüzdelikler yalnızca /status istendiğinde hesaplanır.
//
// Neyi ölçer (ve neyi ÖLÇMEZ):
//   - PktResidenceUs: bir RTP paketinin proxy içinde geçirdiği süre (ReadRTP döndü -> WriteRTP döndü).
//     Bu, proxy'nin kendi eklediği gecikmedir (SRTP şifreleme + soket yazma dahil). Kablosuz/ağ
//     kuyruğunu İÇERMEZ.
//   - OnAUUs: video yolundaki goroutine'in OnAU geri çağrısında (kayıt/SEI) harcadığı süre.
//     Bu süre boyunca sonraki paketler okunamaz; yüksekse kayıt video akışını tıkıyor demektir.
//   - AUIntervalMs: ardışık access unit'lerin proxy'ye varış aralığı (fps ve jitter görünümü).
//   - OWDRelMs: SEI ts_mono_ns'ten türetilen GÖRELİ tek yön gecikme (son ~256 AU'nun en küçüğüne
//     göre). Mutlak değil: drone/PC saat ofseti bilinmiyor (Clock kutusu yok). Jitter'ı gösterir.
//   - LostPkts: RTP seq boşlukları (drone -> proxy ayağındaki kayıp).
//
// Uçtan uca "eklenen gecikme" (≤ 80 ms kapısı) için proxy'li ve proxysiz akışın RALPH ekranında
// karşılaştırılması gerekir; bu paket proxy'nin payını ayırır.
package latency

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Series son N örneği tutan halka tampon.
type Series struct {
	mu    sync.Mutex
	buf   []float64
	next  int
	full  bool
	total uint64
}

func NewSeries(n int) *Series { return &Series{buf: make([]float64, n)} }

func (s *Series) Add(v float64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.buf[s.next] = v
	s.next++
	if s.next == len(s.buf) {
		s.next, s.full = 0, true
	}
	s.total++
	s.mu.Unlock()
}

// Summary pencere (son N örnek) istatistiği; N toplam örnek sayısıdır.
type Summary struct {
	N   uint64  `json:"n"`
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
	Max float64 `json:"max"`
}

func (s *Series) Summary() Summary {
	if s == nil {
		return Summary{}
	}
	s.mu.Lock()
	n := s.next
	if s.full {
		n = len(s.buf)
	}
	cp := make([]float64, n)
	copy(cp, s.buf[:n])
	total := s.total
	s.mu.Unlock()
	if n == 0 {
		return Summary{N: total}
	}
	sort.Float64s(cp)
	q := func(p float64) float64 { return cp[int(p*float64(n-1)+0.5)] }
	return Summary{N: total, P50: round(q(0.50)), P95: round(q(0.95)), P99: round(q(0.99)), Max: round(cp[n-1])}
}

func round(v float64) float64 { return float64(int64(v*1000+0.5)) / 1000 }

const owdWindow = 256

type Stats struct {
	PktResidenceUs *Series
	OnAUUs         *Series
	AUIntervalMs   *Series
	OWDRelMs       *Series
	// Mutlak (clocksync ofsetiyle): drone'da yakalanma -> proxy'ye tam AU girişi / proxy'den (işlenmiş) AU çıkışı, ms.
	CapToInMs  *Series
	CapToOutMs *Series
	CapBad     atomic.Uint64 // ofset belirsiz/saçma (negatif ya da >10 sn) olduğu için atılan örnek

	Pkts     atomic.Uint64
	LostPkts atomic.Uint64
	AUs      atomic.Uint64

	mu     sync.Mutex
	lastAU time.Time
	owd    [owdWindow]float64
	owdN   int
}

func New() *Stats {
	return &Stats{
		PktResidenceUs: NewSeries(4096),
		OnAUUs:         NewSeries(1024),
		AUIntervalMs:   NewSeries(1024),
		OWDRelMs:       NewSeries(1024),
		CapToInMs:      NewSeries(1024),
		CapToOutMs:     NewSeries(1024),
	}
}

// Packet: bir RTP paketi proxy'ye in anında okundu, out anında yazıldı.
func (s *Stats) Packet(in, out time.Time) {
	if s == nil {
		return
	}
	s.Pkts.Add(1)
	s.PktResidenceUs.Add(float64(out.Sub(in).Nanoseconds()) / 1e3)
}

// Gap: RTP seq boşluğu (kaybolan paket sayısı). Yeniden sıralama/sıfırlama gibi büyük sıçramalar sayılmaz.
func (s *Stats) Gap(missing uint16) {
	if s == nil || missing == 0 || missing > 1000 {
		return
	}
	s.LostPkts.Add(uint64(missing))
}

// AU: bir access unit'in son paketi (marker) alındı.
func (s *Stats) AU(at time.Time) {
	if s == nil {
		return
	}
	s.AUs.Add(1)
	s.mu.Lock()
	prev := s.lastAU
	s.lastAU = at
	s.mu.Unlock()
	if !prev.IsZero() {
		s.AUIntervalMs.Add(float64(at.Sub(prev).Nanoseconds()) / 1e6)
	}
}

// OnAU: OnAU geri çağrısının süresi.
func (s *Stats) OnAU(d time.Duration) {
	if s == nil {
		return
	}
	s.OnAUUs.Add(float64(d.Nanoseconds()) / 1e3)
}

// SEI: AU'nun SEI damgası (drone monotonik saati, ns) ve proxy'ye varış anı. Saat ofseti bilinmediği için
// varış - damga sabit bir sayıdır; pencere minimumuna göre farkı göreli gecikmeyi (jitter) verir.
func (s *Stats) SEI(arrival time.Time, tsMonoNs int64) {
	if s == nil {
		return
	}
	d := float64(arrival.UnixNano()-tsMonoNs) / 1e6
	s.mu.Lock()
	s.owd[s.owdN%owdWindow] = d
	s.owdN++
	n := s.owdN
	if n > owdWindow {
		n = owdWindow
	}
	min := s.owd[0]
	for _, v := range s.owd[:n] {
		if v < min {
			min = v
		}
	}
	s.mu.Unlock()
	s.OWDRelMs.Add(d - min)
}

func (s *Stats) cap(ser *Series, ms float64) {
	if s == nil {
		return
	}
	if ms < -50 || ms > 10_000 {
		s.CapBad.Add(1)
		return
	}
	ser.Add(ms)
}

// CaptureIn: yakalanma -> proxy'ye giriş (ms, clocksync ofsetiyle hesaplanmış).
func (s *Stats) CaptureIn(ms float64) {
	if s != nil {
		s.cap(s.CapToInMs, ms)
	}
}

// CaptureOut: yakalanma -> proxy'den çıkış (ms). P1'de girişe çok yakın, worker açıkken worker süresini de içerir.
func (s *Stats) CaptureOut(ms float64) {
	if s != nil {
		s.cap(s.CapToOutMs, ms)
	}
}

// Snapshot /status için.
type Snapshot struct {
	Pkts           uint64  `json:"pkts"`
	LostPkts       uint64  `json:"lost_pkts"`
	AUs            uint64  `json:"aus"`
	PktResidenceUs Summary `json:"pkt_residence_us"`
	OnAUUs         Summary `json:"on_au_us"`
	AUIntervalMs   Summary `json:"au_interval_ms"`
	OWDRelMs       Summary `json:"owd_rel_ms"`
	CapToInMs      Summary `json:"capture_to_proxy_in_ms"`
	CapToOutMs     Summary `json:"capture_to_proxy_out_ms"`
	CapBad         uint64  `json:"capture_samples_dropped"`
}

func (s *Stats) Snapshot() Snapshot {
	if s == nil {
		return Snapshot{}
	}
	return Snapshot{
		Pkts: s.Pkts.Load(), LostPkts: s.LostPkts.Load(), AUs: s.AUs.Load(),
		PktResidenceUs: s.PktResidenceUs.Summary(), OnAUUs: s.OnAUUs.Summary(),
		AUIntervalMs: s.AUIntervalMs.Summary(), OWDRelMs: s.OWDRelMs.Summary(),
		CapToInMs: s.CapToInMs.Summary(), CapToOutMs: s.CapToOutMs.Summary(), CapBad: s.CapBad.Load(),
	}
}
