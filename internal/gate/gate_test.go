package gate

import (
	"testing"
	"time"
)

func arr(base time.Time, ts int64, offMs float64) Arrival {
	return Arrival{TsMonoNs: ts, At: base.Add(time.Duration(float64(ts)/1e6*float64(time.Millisecond)) + time.Duration(offMs*float64(time.Millisecond)))}
}

func TestPairAddedLatency(t *testing.T) {
	base := time.Now()
	var d, p []Arrival
	for i := int64(1); i <= 100; i++ {
		ts := i * 40_000_000
		d = append(d, arr(base, ts, 0))
		if i%10 == 0 { // proxy'de 10 kare düşmüş
			continue
		}
		p = append(p, arr(base, ts, 25)) // proxy 25 ms ekliyor
	}
	v := Pair(d, p, 80, 2)
	if v.Result != "PASS" || v.Matched != 90 || v.OnlyDirect != 10 || v.OnlyProxied != 0 {
		t.Fatalf("%+v", v)
	}
	if v.AddedMs.P50 < 24.9 || v.AddedMs.P50 > 25.1 {
		t.Fatalf("P50 %.2f", v.AddedMs.P50)
	}
}

func TestPairVerdicts(t *testing.T) {
	base := time.Now()
	mk := func(add float64) Verdict {
		var d, p []Arrival
		for i := int64(1); i <= 50; i++ {
			d = append(d, arr(base, i*40_000_000, 0))
			p = append(p, arr(base, i*40_000_000, add))
		}
		return Pair(d, p, 80, 5)
	}
	if v := mk(60); v.Result != "PASS" {
		t.Fatalf("60 ms: %+v", v)
	}
	if v := mk(100); v.Result != "FAIL" {
		t.Fatalf("100 ms: %+v", v)
	}
	if v := mk(78); v.Result != "BORDERLINE" {
		t.Fatalf("78 ms ±5: %+v", v)
	}
	if v := Pair(nil, nil, 80, 0); v.Result != "NO_DATA" {
		t.Fatalf("%+v", v)
	}
}

func TestCompareSeparate(t *testing.T) {
	d := Run{ClockUncertMs: 3}
	p := Run{ClockUncertMs: 3}
	d.CapToArrivalMs.N, d.CapToArrivalMs.P50, d.CapToArrivalMs.P95 = 100, 120, 150
	p.CapToArrivalMs.N, p.CapToArrivalMs.P50, p.CapToArrivalMs.P95 = 100, 150, 195
	v := Compare(d, p, 80)
	if v.Result != "PASS" || v.AddedMs.P95 != 45 || v.AddedMs.P50 != 30 {
		t.Fatalf("%+v", v)
	}
	if v := Compare(Run{}, p, 80); v.Result != "NO_DATA" {
		t.Fatalf("%+v", v)
	}
}

func TestIntervalsGaps(t *testing.T) {
	b := time.Now()
	at := []time.Time{b, b.Add(40 * time.Millisecond), b.Add(80 * time.Millisecond), b.Add(300 * time.Millisecond)}
	s, g := Intervals(at)
	if g != 1 || s.Max < 219 || s.Max > 221 {
		t.Fatalf("%+v %d", s, g)
	}
}
