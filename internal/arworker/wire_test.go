package arworker

import (
	"bufio"
	"bytes"
	"net"
	"sync"
	"testing"
	"time"

	"sky/tools/ar-proxy/internal/sei"
)

func TestFrameRoundTrip(t *testing.T) {
	var b bytes.Buffer
	if err := WriteFrame(&b, TypeAUIn, []byte("ab"), []byte("cd")); err != nil {
		t.Fatal(err)
	}
	typ, body, err := ReadFrame(bufio.NewReader(&b))
	if err != nil || typ != TypeAUIn || string(body) != "abcd" {
		t.Fatalf("%d %q %v", typ, body, err)
	}
}

func TestReadFrameRejectsBadLength(t *testing.T) {
	for _, h := range [][]byte{{0, 0, 0, 0}, {0xff, 0xff, 0xff, 0xff}} {
		if _, _, err := ReadFrame(bufio.NewReader(bytes.NewReader(h))); err == nil {
			t.Fatalf("%v kabul edildi", h)
		}
	}
}

func TestAUCodec(t *testing.T) {
	in := AUIn{ID: 7, RTPTS: 90000, Flags: FlagKey | FlagDiscont, AU: []byte{0, 0, 0, 1, 0x65, 1}}
	got, err := DecodeAUIn(EncodeAUIn(in))
	if err != nil || got.ID != 7 || got.RTPTS != 90000 || got.Flags != in.Flags || !bytes.Equal(got.AU, in.AU) {
		t.Fatalf("%+v %v", got, err)
	}
	out := AUOut{ID: 9, RTPTS: 5, Flags: FlagKey, Pose: Pose{OK: true, Tags: 3, ReprojPx: 1.25, Pos: [3]float64{1, 2, 3}}, AU: []byte{1, 2, 3}}
	b, _ := EncodeAUOut(out)
	o2, err := DecodeAUOut(b)
	if err != nil || o2.ID != 9 || !o2.Pose.OK || o2.Pose.Tags != 3 || o2.Pose.Pos[2] != 3 || !bytes.Equal(o2.AU, out.AU) {
		t.Fatalf("%+v %v", o2, err)
	}
	if _, err := DecodeAUOut(b[:10]); err == nil {
		t.Fatal("kısa gövde kabul edildi")
	}
}

func TestKeyframeDetection(t *testing.T) {
	idr := []byte{0, 0, 0, 1, 0x67, 1, 0, 0, 0, 1, 0x65, 2}
	p := []byte{0, 0, 1, 0x41, 9}
	if !AUHasIDR(idr) || AUHasIDR(p) {
		t.Fatal("AUHasIDR")
	}
	if !RTPStartsKeyframe([]byte{0x67, 1}) || !RTPStartsKeyframe([]byte{0x7c, 0x85, 1}) || RTPStartsKeyframe([]byte{0x7c, 0x05, 1}) || RTPStartsKeyframe([]byte{0x41, 1}) {
		t.Fatal("RTPStartsKeyframe tek/FU-A")
	}
	stap := []byte{24, 0, 2, 0x67, 1, 0, 2, 0x68, 2}
	if !RTPStartsKeyframe(stap) {
		t.Fatal("STAP-A")
	}
}

func fakeServer(t *testing.T, opt FakeOptions) string {
	l, err := net.Listen("unix", t.TempDir()+"/w.sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go ServeFake(l, opt)
	return l.Addr().String()
}

func TestClientFakeWorker(t *testing.T) {
	addr := fakeServer(t, FakeOptions{})
	var mu sync.Mutex
	var outs []AUOut
	needKey := make(chan struct{}, 4)
	c, err := Dial("unix", addr, Hello{Width: 640, Height: 360}, Handlers{
		Out: func(o AUOut) { mu.Lock(); outs = append(outs, o); mu.Unlock() },
		NeedKey: func() {
			select {
			case needKey <- struct{}{}:
			default:
			}
		},
	}, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	st := sei.Stamp{Seq: 5, TsMonoNs: 77}
	au := append(sei.Build(st), 0, 0, 0, 1, 0x65, 1)
	// IDR gelmeden önceki AU: fake worker düşürür ve IDR ister.
	c.Submit(1, 100, false, false, au)
	select {
	case <-needKey:
	case <-time.After(2 * time.Second):
		t.Fatal("NeedKey gelmedi")
	}
	c.Submit(2, 200, true, false, au)
	c.ForceKeyframe()
	c.Submit(3, 300, false, false, au)
	deadline := time.After(2 * time.Second)
	for {
		mu.Lock()
		n := len(outs)
		mu.Unlock()
		if n >= 3 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("yalnızca %d çıktı", n)
		case <-time.After(5 * time.Millisecond):
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !outs[0].Dropped() || outs[1].Dropped() || !outs[1].Key() || !outs[2].Key() || outs[1].RTPTS != 200 {
		t.Fatalf("beklenmeyen çıktılar: %+v", outs)
	}
	if _, ok := sei.Parse(outs[1].AU); ok {
		t.Fatal("worker çıktısı SEI içermemeli")
	}
	if c.RTT().N == 0 {
		t.Fatal("RTT ölçülmedi")
	}
}

func TestClientDownCallback(t *testing.T) {
	l, _ := net.Listen("unix", t.TempDir()+"/w.sock")
	defer l.Close()
	go ServeFake(l, FakeOptions{})
	down := make(chan error, 1)
	c, err := Dial("unix", l.Addr().String(), Hello{}, Handlers{Down: func(e error) { down <- e }}, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	c.conn.Close() // bağlantı kopması
	select {
	case <-down:
	case <-time.After(2 * time.Second):
		t.Fatal("Down çağrılmadı")
	}
	if c.Active() || c.Submit(1, 1, true, false, []byte{1}) {
		t.Fatal("kopan oturum aktif görünüyor")
	}
}

func TestSubmitNeverBlocks(t *testing.T) {
	addr := fakeServer(t, FakeOptions{Delay: 200 * time.Millisecond})
	c, err := Dial("unix", addr, Hello{}, Handlers{}, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	t0 := time.Now()
	acc := 0
	for i := 0; i < 200; i++ {
		if c.Submit(uint32(i), 0, i == 0, false, make([]byte, 1000)) {
			acc++
		}
	}
	if time.Since(t0) > 500*time.Millisecond {
		t.Fatalf("Submit bloklandı: %v", time.Since(t0))
	}
	if acc == 200 || c.Dropped.Load() == 0 {
		t.Fatalf("kuyruk sınırı çalışmıyor: kabul=%d dropped=%d", acc, c.Dropped.Load())
	}
}

func TestAUInTelemetryRoundTrip(t *testing.T) {
	tel := []byte(`{"pose":{"valid":true},"pose_skew_ns":5}`)
	in := AUIn{ID: 3, RTPTS: 77, Flags: FlagKey, AU: []byte{0, 0, 0, 1, 0x65, 9}, Telemetry: tel}
	got, err := DecodeAUIn(EncodeAUIn(in))
	if err != nil || got.ID != 3 || got.Flags&FlagTelemetry == 0 || got.Flags&FlagKey == 0 || !bytes.Equal(got.Telemetry, tel) || !bytes.Equal(got.AU, in.AU) {
		t.Fatalf("%+v %v", got, err)
	}
	// telemetri yoksa eski biçim: bayrak yok, 9 baytlık başlık
	plain := EncodeAUIn(AUIn{ID: 1, AU: []byte{1}})
	g2, err := DecodeAUIn(plain)
	if err != nil || g2.Flags&FlagTelemetry != 0 || g2.Telemetry != nil || len(plain) != 10 {
		t.Fatalf("%+v %v len=%d", g2, err, len(plain))
	}
	// bozuk: bayrak var ama gövde kısa
	bad := EncodeAUIn(in)
	if _, err := DecodeAUIn(bad[:11+3]); err == nil {
		t.Fatal("kısa telemetri kabul edildi")
	}
}
