package clocksync

import (
	"context"
	"encoding/binary"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Sentetik: gerçek ofset + sürüklenme (50 ppm), asimetrik gecikmeli gürültülü RTT. Tahmin RTT/2 içinde kalmalı.
func TestEstimatorOffsetAndDrift(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	const base = int64(5_000_000_000_000) // drone ekseni yerel eksenden 5000 sn ileride
	drift := 50e-6
	trueOff := func(local int64) int64 { return base + int64(drift*float64(local)) }
	var e Estimator
	var lastLocal int64
	for local := int64(0); local < int64(120*time.Second); local += int64(500 * time.Millisecond) {
		fwd := int64(2e6 + rng.ExpFloat64()*4e6) // sunucuya
		bwd := int64(2e6 + rng.ExpFloat64()*4e6) // geri
		t0 := local
		srv := t0 + fwd + trueOff(t0+fwd)
		e.Add(t0, t0+fwd+bwd, srv)
		lastLocal = t0 + fwd + bwd
	}
	off, u, ok := e.Offset(lastLocal)
	if !ok {
		t.Fatal("ofset yok")
	}
	err := math.Abs(float64(off - trueOff(lastLocal)))
	if err > float64(u)+2e6 { // belirsizlik + asimetri payı
		t.Fatalf("ofset hatası %.2f ms, belirsizlik ±%.2f ms", err/1e6, float64(u)/1e6)
	}
	if d := e.Snapshot()["drift_ppm"].(float64); d < 20 || d > 80 {
		t.Fatalf("drift_ppm=%.1f (gerçek 50)", d)
	}
}

func TestEstimatorEmpty(t *testing.T) {
	var e Estimator
	if _, _, ok := e.Offset(0); ok || e.Snapshot()["synced"].(bool) {
		t.Fatal("örneksiz ofset olmamalı")
	}
	e.Add(10, 5, 0) // t1<=t0 reddedilir
	if _, _, ok := e.Offset(0); ok {
		t.Fatal("geçersiz örnek kabul edildi")
	}
}

func TestParseSyncResponse(t *testing.T) {
	// alan 2 (varint), alan 7 (len-delimited), alan 10 (varint)
	msg := []byte{0x10, 0x05, 0x3a, 0x02, 0xaa, 0xbb, 0x50}
	msg = binary.AppendUvarint(msg, 123456789012)
	fr := append([]byte{0, 0, 0, 0, byte(len(msg))}, msg...)
	v, err := parseSyncResponse(fr)
	if err != nil || v != 123456789012 {
		t.Fatalf("%d %v", v, err)
	}
	if _, err := parseSyncResponse(fr[:6]); err == nil {
		t.Fatal("kısa gövde kabul edildi")
	}
	if _, err := parseSyncResponse([]byte{0, 0, 0, 0, 2, 0x10, 0x05}); err == nil {
		t.Fatal("alan 10 yokken hata beklenirdi")
	}
}

// Sahte drone gRPC (h2c): istek gövdesini doğrular, kendi "monoton şimdi"sini alan 10'da döner.
func TestProberAgainstFakeDrone(t *testing.T) {
	const skew = int64(7_000_000_000_000)
	hs := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := make([]byte, 7)
		n, _ := r.Body.Read(b)
		if r.URL.Path != syncPath || r.Header.Get("Content-Type") != "application/grpc" || n != 7 || b[5] != 0x18 || b[6] != 1 {
			t.Errorf("beklenmeyen istek: %s %v %v", r.URL.Path, r.Header, b[:n])
		}
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status")
		time.Sleep(3 * time.Millisecond)
		msg := binary.AppendUvarint([]byte{0x50}, uint64(LocalNow()+skew))
		w.Write(append([]byte{0, 0, 0, 0, byte(len(msg))}, msg...))
		w.Header().Set("Grpc-Status", "0")
	}))
	hs.Config.Protocols = new(http.Protocols)
	hs.Config.Protocols.SetUnencryptedHTTP2(true)
	hs.Config.Protocols.SetHTTP1(true)
	hs.Start()
	defer hs.Close()

	var est Estimator
	p := &Prober{Drone: hs.Listener.Addr().String(), Est: &est}
	for i := 0; i < 5; i++ {
		if err := p.Once(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	off, u, ok := est.Offset(LocalNow())
	if !ok || math.Abs(float64(off-skew)) > float64(u)+3e6 {
		t.Fatalf("ofset %d, beklenen %d (±%d) ok=%v", off, skew, u, ok)
	}
}

func TestProberReportsGRPCError(t *testing.T) {
	hs := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Grpc-Status", "14")
		w.Header().Set("Grpc-Message", "yok")
	}))
	hs.Config.Protocols = new(http.Protocols)
	hs.Config.Protocols.SetUnencryptedHTTP2(true)
	hs.Config.Protocols.SetHTTP1(true)
	hs.Start()
	defer hs.Close()
	p := &Prober{Drone: hs.Listener.Addr().String(), Est: &Estimator{}}
	if err := p.Once(context.Background()); err == nil {
		t.Fatal("grpc-status 14 hata vermeli")
	}
}
