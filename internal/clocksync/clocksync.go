// Package clocksync: drone CM4'ünün CLOCK_MONOTONIC ekseni (SEI ts_mono_ns, DepthFrame.ts_mono_ns, telemetri)
// ile bu sürecin monoton saati arasındaki ofseti kestirir. Böylece "kare yakalandı -> proxy'den çıktı"
// gibi MUTLAK gecikmeler ölçülebilir (latency.Stats yalnızca göreli OWD verir).
//
// Prob: camera.proto GetSyncData(ts_mono_ns=0, without_depth=true) yanıtında sunucunun KENDİ "şimdi"sini
// (ts_mono_ns, alan 10) döner. NTP gibi: t0 gönderim, t1 varış, s sunucu okuması; ofset = s - (t0+t1)/2.
// Hata sınırı ±RTT/2 (okuma anı işleyici içinde bir yerde; asimetri bilinmez). En küçük RTT'li örnek seçilir;
// iki saatin yürüme farkı (drift) 10 sn'lik kovaların en iyi örneklerine doğru uydurularak izlenir.
package clocksync

import (
	"sync"
	"time"
)

var start = time.Now()

// Local bu sürecin monoton saatinde ns (t, time.Now()'dan gelmeli: monoton okumayı taşır).
func Local(t time.Time) int64 { return int64(t.Sub(start)) }
func LocalNow() int64         { return int64(time.Since(start)) }

const (
	window     = 64
	bucketNs   = int64(10 * time.Second)
	maxBuckets = 30
	maxDrift   = 200e-6 // 200 ppm: kristal sapmasının çok üstü; saçma uydurmayı budar
)

type sample struct {
	mid    int64 // yerel orta nokta
	rtt    int64
	offset int64 // sunucu - yerel
}

// Estimator eş zamanlı kullanıma güvenlidir.
type Estimator struct {
	mu      sync.Mutex
	win     []sample
	buckets []sample // kova başına en küçük RTT'li örnek (eskiden yeniye)
	n       uint64
	lastAt  int64
}

func (e *Estimator) Add(t0, t1, server int64) {
	if t1 <= t0 {
		return
	}
	s := sample{mid: t0 + (t1-t0)/2, rtt: t1 - t0, offset: server - (t0 + (t1-t0)/2)}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.n++
	e.lastAt = t1
	e.win = append(e.win, s)
	if len(e.win) > window {
		e.win = e.win[1:]
	}
	k := s.mid / bucketNs
	if l := len(e.buckets); l > 0 && e.buckets[l-1].mid/bucketNs == k {
		if s.rtt < e.buckets[l-1].rtt {
			e.buckets[l-1] = s
		}
	} else {
		e.buckets = append(e.buckets, s)
		if len(e.buckets) > maxBuckets {
			e.buckets = e.buckets[1:]
		}
	}
}

func (e *Estimator) best() (sample, bool) {
	if len(e.win) == 0 {
		return sample{}, false
	}
	b := e.win[0]
	for _, s := range e.win[1:] {
		if s.rtt < b.rtt {
			b = s
		}
	}
	return b, true
}

// slope kova örneklerine (en az 3 kova, 30 sn'den uzun) doğru ns/ns eğimi.
func (e *Estimator) slope() float64 {
	n := len(e.buckets)
	if n < 3 || e.buckets[n-1].mid-e.buckets[0].mid < 3*bucketNs {
		return 0
	}
	t0, o0 := e.buckets[0].mid, e.buckets[0].offset
	var sx, sy, sxx, sxy float64
	for _, b := range e.buckets {
		x, y := float64(b.mid-t0), float64(b.offset-o0)
		sx, sy, sxx, sxy = sx+x, sy+y, sxx+x*x, sxy+x*y
	}
	fn := float64(n)
	den := fn*sxx - sx*sx
	if den == 0 {
		return 0
	}
	b := (fn*sxy - sx*sy) / den
	if b > maxDrift {
		return maxDrift
	}
	if b < -maxDrift {
		return -maxDrift
	}
	return b
}

// Offset yerel monoton an `at` için (sunucu - yerel) ns ofsetini ve belirsizliğini (±ns) verir.
func (e *Estimator) Offset(at int64) (off, uncertainty int64, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	b, ok := e.best()
	if !ok {
		return 0, 0, false
	}
	return b.offset + int64(e.slope()*float64(at-b.mid)), b.rtt / 2, true
}

// CaptureLocal sunucu (drone) monoton damgasını bu sürecin monoton eksenine çevirir.
func (e *Estimator) CaptureLocal(tsServer, at int64) (local, uncertainty int64, ok bool) {
	off, u, ok := e.Offset(at)
	if !ok {
		return 0, 0, false
	}
	return tsServer - off, u, true
}

// Snapshot /status ve kayıt için.
func (e *Estimator) Snapshot() map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	b, ok := e.best()
	if !ok {
		return map[string]any{"samples": e.n, "synced": false}
	}
	return map[string]any{
		"synced": true, "samples": e.n,
		"offset_ns": b.offset + int64(e.slope()*float64(LocalNow()-b.mid)), "best_rtt_ms": float64(b.rtt) / 1e6,
		"uncertainty_ms": float64(b.rtt) / 2e6, "drift_ppm": e.slope() * 1e6,
		"age_s": float64(LocalNow()-e.lastAt) / 1e9,
	}
}
