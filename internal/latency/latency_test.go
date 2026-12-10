package latency

import (
	"sync"
	"testing"
	"time"
)

func TestSeriesPercentiles(t *testing.T) {
	s := NewSeries(1000)
	for i := 1; i <= 100; i++ {
		s.Add(float64(i))
	}
	got := s.Summary()
	if got.N != 100 || got.Max != 100 || got.P50 < 50 || got.P50 > 51 || got.P95 < 95 || got.P95 > 96 || got.P99 < 99 {
		t.Fatalf("summary: %+v", got)
	}
}

func TestSeriesRingKeepsRecent(t *testing.T) {
	s := NewSeries(10)
	for i := 0; i < 1000; i++ {
		s.Add(1000) // eski büyük değerler
	}
	for i := 0; i < 10; i++ {
		s.Add(1)
	}
	got := s.Summary()
	if got.N != 1010 || got.Max != 1 {
		t.Fatalf("pencere yalnızca son 10 örneği içermeli: %+v", got)
	}
}

func TestNilSafe(t *testing.T) {
	var s *Stats
	s.Packet(time.Now(), time.Now())
	s.Gap(3)
	s.AU(time.Now())
	s.OnAU(time.Second)
	s.SEI(time.Now(), 1)
	if s.Snapshot().Pkts != 0 {
		t.Fatal("nil Stats sıfır dönmeli")
	}
}

func TestGapIgnoresHugeJumps(t *testing.T) {
	s := New()
	s.Gap(3)
	s.Gap(40000) // yeniden sıralama / seq sıfırlama: kayıp sayılmaz
	if got := s.LostPkts.Load(); got != 3 {
		t.Fatalf("lost=%d", got)
	}
}

func TestAUInterval(t *testing.T) {
	s := New()
	t0 := time.Unix(100, 0)
	s.AU(t0)
	s.AU(t0.Add(40 * time.Millisecond))
	s.AU(t0.Add(80 * time.Millisecond))
	got := s.AUIntervalMs.Summary()
	if got.N != 2 || got.P50 != 40 {
		t.Fatalf("interval: %+v", got)
	}
}

// Sabit gecikmede göreli OWD 0; bir kare 30 ms gecikirse 30 ms görünmeli (saat ofseti ne olursa olsun).
func TestRelativeOWDIgnoresClockOffset(t *testing.T) {
	s := New()
	base := time.Unix(1_000_000, 0)
	const offset = int64(987_654_321_000) // drone saati PC'den çok farklı
	for i := 0; i < 50; i++ {
		ts := int64(i) * 40_000_000
		arr := base.Add(time.Duration(ts)).Add(5 * time.Millisecond)
		if i == 49 {
			arr = arr.Add(30 * time.Millisecond)
		}
		s.SEI(arr, ts-offset+base.UnixNano())
	}
	got := s.OWDRelMs.Summary()
	if got.Max < 29.9 || got.Max > 30.1 || got.P50 > 0.001 {
		t.Fatalf("owd: %+v", got)
	}
}

func TestConcurrent(t *testing.T) {
	s := New()
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 2000; i++ {
				s.Packet(time.Now(), time.Now())
				s.AU(time.Now())
				s.SEI(time.Now(), int64(i))
				if i%200 == 0 {
					_ = s.Snapshot()
				}
			}
		}()
	}
	wg.Wait()
}
