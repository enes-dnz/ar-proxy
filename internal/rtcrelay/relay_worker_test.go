//go:build pion

package rtcrelay_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sky/tools/ar-proxy/internal/arworker"
	"sky/tools/ar-proxy/internal/camws"
	"sky/tools/ar-proxy/internal/dronepose"
	"sky/tools/ar-proxy/internal/gate"
	"sky/tools/ar-proxy/internal/rtcrelay"
	"sky/tools/ar-proxy/internal/sei"
	"sky/tools/ar-proxy/internal/viewer"
)

// trackListener kabul edilen bağlantıları izler: worker çökmesini (hepsini kapat) taklit etmek için.
type trackListener struct {
	net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func (l *trackListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.mu.Lock()
		l.conns = append(l.conns, c)
		l.mu.Unlock()
	}
	return c, err
}

func (l *trackListener) kill() {
	l.Listener.Close()
	l.mu.Lock()
	for _, c := range l.conns {
		c.Close()
	}
	l.mu.Unlock()
}

func startFakeWorker(t *testing.T) (*trackListener, func(arworker.Handlers) (*arworker.Client, error)) {
	return startFakeWorkerOpt(t, arworker.FakeOptions{})
}

func startFakeWorkerOpt(t *testing.T, opt arworker.FakeOptions) (*trackListener, func(arworker.Handlers) (*arworker.Client, error)) {
	l, err := net.Listen("unix", t.TempDir()+"/w.sock")
	if err != nil {
		t.Fatal(err)
	}
	tl := &trackListener{Listener: l}
	t.Cleanup(tl.kill)
	go arworker.ServeFake(tl, opt)
	return tl, func(h arworker.Handlers) (*arworker.Client, error) {
		return arworker.Dial("unix", l.Addr().String(), arworker.Hello{}, h, time.Second)
	}
}

// testTelemetry (opsiyonel): Relay.Telemetry kaynağı; yalnızca telemetri testleri ayarlar.
var testTelemetry rtcrelay.TelemetrySource

func newProxyWorker(t *testing.T, dial func(arworker.Handlers) (*arworker.Client, error), ps *rtcrelay.ProcStats, onProc func(arworker.AUOut, []byte, sei.Stamp)) *httptest.Server {
	drone := fakeDrone(t, false, new(atomic.Int32))
	rl := &camws.Relay{
		Drone: strings.TrimPrefix(drone.URL, "http://"),
		NewHandler: func(s *camws.Session) camws.Handler {
			h, err := rtcrelay.New(s, "127.0.0.1")
			if err != nil {
				t.Fatal(err)
			}
			h.DialWorker, h.ProcStats, h.OnProcessed = dial, ps, onProc
			h.Telemetry = testTelemetry
			return h
		},
	}
	px := httptest.NewServer(rl)
	t.Cleanup(px.Close)
	return px
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("zaman aşımı: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// P2 iskeleti: video worker'dan geçer (worker SEI'yi söker), proxy damgayı geri yazar: RALPH'ta SEI özdeş.
func TestWorkerPathSEIIdentical(t *testing.T) {
	_, dial := startFakeWorker(t)
	ps := rtcrelay.NewProcStats()
	var onProc atomic.Int32
	px := newProxyWorker(t, dial, ps, func(o arworker.AUOut, au []byte, in sei.Stamp) {
		if st, ok := sei.Parse(au); !ok || st != in {
			t.Errorf("OnProcessed AU'sunda damga yok/farklı: %+v vs %+v", st, in)
		}
		onProc.Add(1)
	})
	r := newRalph(t, px.URL)
	r.expectFrames(8)
	waitFor(t, "worker çıkışı", func() bool { return ps.Outputs.Load() >= 5 })
	if ps.Active.Load() != 1 || onProc.Load() == 0 || ps.PoseOK.Load() == 0 {
		t.Fatalf("worker hattı aktif değil: %+v onProc=%d", ps.Snapshot(), onProc.Load())
	}
}

// Worker çökerse video kesilmez: saf aktarıma dönülür, RALPH yine kare alır, SEI özdeş kalır.
func TestWorkerCrashFallsBackToPassthrough(t *testing.T) {
	tl, dial := startFakeWorker(t)
	ps := rtcrelay.NewProcStats()
	px := newProxyWorker(t, dial, ps, nil)
	r := newRalph(t, px.URL)
	r.expectFrames(5)
	waitFor(t, "active mod", func() bool { return ps.Active.Load() == 1 })
	outsBefore := ps.Outputs.Load()
	tl.kill()
	waitFor(t, "fallback", func() bool { return ps.Fallbacks.Load() >= 1 })
	r.expectFrames(8) // artık drone RTP'si aynen geliyor
	if ps.Outputs.Load() > outsBefore+30 {
		t.Fatalf("worker ölü ama çıkış artıyor: %d -> %d", outsBefore, ps.Outputs.Load())
	}
}

// Worker hiç yoksa (bağlanamıyor) P1 davranışı: video aynen akar.
func TestWorkerUnavailablePassthrough(t *testing.T) {
	ps := rtcrelay.NewProcStats()
	px := newProxyWorker(t, func(arworker.Handlers) (*arworker.Client, error) { return nil, errors.New("yok") }, ps, nil)
	r := newRalph(t, px.URL)
	r.expectFrames(8)
	if ps.Submitted.Load() != 0 || ps.Active.Load() != 0 {
		t.Fatalf("worker yokken hat aktif: %+v", ps.Snapshot())
	}
}

// Worker sonradan gelirse (proxy önce pass-through başlar) IDR'de active moda geçilir.
func TestWorkerLateStartSwitchesAtKeyframe(t *testing.T) {
	var ready atomic.Bool
	_, realDial := startFakeWorker(t)
	dial := func(h arworker.Handlers) (*arworker.Client, error) {
		if !ready.Load() {
			return nil, errors.New("henüz yok")
		}
		return realDial(h)
	}
	ps := rtcrelay.NewProcStats()
	px := newProxyWorker(t, dial, ps, nil)
	r := newRalph(t, px.URL)
	r.expectFrames(5)
	if ps.Active.Load() != 0 {
		t.Fatal("worker yokken aktif")
	}
	ready.Store(true)
	waitFor(t, "active mod", func() bool { return ps.Active.Load() == 1 && ps.Outputs.Load() > 0 })
	r.expectFrames(5)
}

// Gerçek codec uçtan uca: sahte drone GERÇEK H.264 akıtır -> proxy -> Python worker (PyAV decode/encode) ->
// RTP paketleme -> sahte RALPH. RALPH'ın aldığı akış ffmpeg ile decode edilir (MediaCodec'in göreceği akışın
// geçerliliği: FU-A/STAP-A, marker, SPS/PPS) ve her AU'daki MVC SEI damgası kontrol edilir.
func TestRealH264ThroughPythonWorker(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 yok")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg yok")
	}
	if exec.Command(py, "-c", "import av, cv2, numpy").Run() != nil {
		t.Skip("python av/cv2/numpy yok")
	}
	root, _ := filepath.Abs("../..")
	raw, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=640x360:rate=25", "-frames:v", "40",
		"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-x264-params", "keyint=20:min-keyint=20:bframes=0:aud=1:repeat-headers=1",
		"-f", "h264", "pipe:1").Output()
	if err != nil {
		t.Skipf("ffmpeg: %v", err)
	}
	var aus [][]byte
	var idx []int
	for i := 0; i+4 < len(raw); i++ {
		if raw[i] == 0 && raw[i+1] == 0 && raw[i+2] == 0 && raw[i+3] == 1 && raw[i+4]&0x1f == 9 {
			idx = append(idx, i)
		}
	}
	for k, s := range idx {
		e := len(raw)
		if k+1 < len(idx) {
			e = idx[k+1]
		}
		aus = append(aus, raw[s:e])
	}
	if len(aus) < 30 {
		t.Fatalf("AU sayısı: %d", len(aus))
	}

	sock := filepath.Join(t.TempDir(), "w.sock")
	cmd := exec.Command(py, filepath.Join(root, "tools/arworker/worker.py"), "--listen", sock)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	scene, _ := os.ReadFile(filepath.Join(root, "scene.example.json"))
	dial := func(h arworker.Handlers) (*arworker.Client, error) {
		return arworker.Dial("unix", sock, arworker.Hello{FPS: 30, BitrateKbps: 1500, GOP: 20, Scene: scene}, h, 5*time.Second)
	}

	var mu sync.Mutex
	var got [][]byte
	droneAU = func(seq uint32) []byte { return aus[(seq-1)%uint32(len(aus))] }
	ralphOnAU = func(au []byte) { mu.Lock(); got = append(got, au); mu.Unlock() }
	t.Cleanup(func() { droneAU, ralphOnAU = nil, nil })

	ps := rtcrelay.NewProcStats()
	px := newProxyWorker(t, dial, ps, nil)
	r := newRalph(t, px.URL)
	r.expectFrames(5)
	waitFor(t, "worker çıkışı", func() bool { return ps.Outputs.Load() >= 60 })
	mu.Lock()
	n := len(got)
	stream := bytes.Join(got, nil)
	aulist := append([][]byte(nil), got...)
	mu.Unlock()

	// 1) Her AU'da SEI damgası var ve doğru
	for i, au := range aulist {
		st, ok := sei.Parse(au)
		if !ok || st.TsMonoNs != tsFor(st.Seq) {
			t.Fatalf("AU %d: SEI yok/yanlış: %+v ok=%v", i, st, ok)
		}
	}
	// 2) Akış geçerli H.264: ffmpeg hatasız decode eder, kare sayısı AU sayısına yakın
	f := filepath.Join(t.TempDir(), "ralph.h264")
	if err := os.WriteFile(f, stream, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("ffmpeg", "-v", "error", "-xerror", "-i", f, "-f", "null", "-").CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg RALPH akışını decode edemedi: %v\n%s", err, out)
	}
	probe, err := exec.Command("ffprobe", "-v", "error", "-count_frames", "-select_streams", "v:0",
		"-show_entries", "stream=nb_read_frames", "-of", "csv=p=0", f).Output()
	if err == nil {
		frames, _ := strconv.Atoi(strings.TrimSpace(string(probe)))
		if frames < n*9/10 {
			t.Fatalf("decode edilen kare %d, AU %d", frames, n)
		}
	}
	// 3) Worker hattı gerçekten kullanıldı: çıkış sayacı + poz meta
	if ps.Active.Load() != 1 || ps.Outputs.Load() < 60 {
		t.Fatalf("worker hattı aktif değil: %+v", ps.Snapshot())
	}
}

// Gecikme kapısı düzeneği: AYNI sahte drone'a doğrudan ve proxy üzerinden iki izleyici; SEI ts ile eşleşen kare başına
// varış farkı proxy'nin (loopback'te ihmal edilebilir) eklediği gecikmedir. Worker açıkken de eşleşme korunur (SEI geri yazılır).
func pairedGate(t *testing.T, dial func(arworker.Handlers) (*arworker.Client, error), ps *rtcrelay.ProcStats) gate.Verdict {
	drone := fakeDrone(t, false, new(atomic.Int32))
	rl := &camws.Relay{
		Drone: strings.TrimPrefix(drone.URL, "http://"),
		NewHandler: func(s *camws.Session) camws.Handler {
			h, err := rtcrelay.New(s, "127.0.0.1")
			if err != nil {
				t.Fatal(err)
			}
			h.DialWorker, h.ProcStats = dial, ps
			return h
		},
	}
	px := httptest.NewServer(rl)
	t.Cleanup(px.Close)

	var mu sync.Mutex
	var d, p []gate.Arrival
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := func(url string, dst *[]gate.Arrival) {
		go viewer.Run(ctx, viewer.Config{URL: url, Loopback: true, OnAU: func(a viewer.AU) {
			if a.HasSEI {
				mu.Lock()
				*dst = append(*dst, gate.Arrival{TsMonoNs: a.Stamp.TsMonoNs, At: a.Arrival})
				mu.Unlock()
			}
		}})
	}
	run("ws"+strings.TrimPrefix(drone.URL, "http"), &d)
	run("ws"+strings.TrimPrefix(px.URL, "http"), &p)
	waitFor(t, "iki izleyici de kare aldı", func() bool { mu.Lock(); defer mu.Unlock(); return len(d) >= 60 && len(p) >= 60 })
	cancel()
	mu.Lock()
	defer mu.Unlock()
	return gate.Pair(d, p, 80, 2)
}

func TestLatencyGatePairedPassthrough(t *testing.T) {
	v := pairedGate(t, nil, nil)
	if v.Result == "NO_DATA" || v.Matched < 10 {
		t.Fatalf("eşleşme yok: %+v", v)
	}
	if v.AddedMs.P95 > 80 || v.Result == "FAIL" {
		t.Fatalf("loopback'te P1 eklenen gecikme beklenmedik: %+v", v)
	}
	t.Logf("P1 eşli: eşleşen=%d P50=%.1f P95=%.1f ms sonuç=%s", v.Matched, v.AddedMs.P50, v.AddedMs.P95, v.Result)
}

func TestLatencyGatePairedWithWorker(t *testing.T) {
	_, dial := startFakeWorker(t)
	ps := rtcrelay.NewProcStats()
	v := pairedGate(t, dial, ps)
	if ps.Outputs.Load() == 0 {
		t.Fatalf("worker hattı kullanılmadı: %+v", ps.Snapshot())
	}
	if v.Matched < 10 || v.Result == "FAIL" {
		t.Fatalf("worker açıkken eşleşme/gecikme: %+v", v)
	}
	t.Logf("P2(sahte worker) eşli: eşleşen=%d P50=%.1f P95=%.1f ms sonuç=%s", v.Matched, v.AddedMs.P50, v.AddedMs.P95, v.Result)
}

// Gerçek Python worker ile eşli ölçüm: gerçek H.264, gerçek decode/poz/encode. Sandbox (1 vCPU) sayısı; gerçek makinede ölç.
func TestLatencyGatePairedRealWorker(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 yok")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg yok")
	}
	if exec.Command(py, "-c", "import av, cv2, numpy").Run() != nil {
		t.Skip("python av/cv2/numpy yok")
	}
	root, _ := filepath.Abs("../..")
	raw, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=640x360:rate=25", "-frames:v", "40",
		"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-x264-params", "keyint=20:min-keyint=20:bframes=0:aud=1:repeat-headers=1",
		"-f", "h264", "pipe:1").Output()
	if err != nil {
		t.Skipf("ffmpeg: %v", err)
	}
	var aus [][]byte
	var idx []int
	for i := 0; i+4 < len(raw); i++ {
		if raw[i] == 0 && raw[i+1] == 0 && raw[i+2] == 0 && raw[i+3] == 1 && raw[i+4]&0x1f == 9 {
			idx = append(idx, i)
		}
	}
	for k, s := range idx {
		e := len(raw)
		if k+1 < len(idx) {
			e = idx[k+1]
		}
		aus = append(aus, raw[s:e])
	}
	sock := filepath.Join(t.TempDir(), "w.sock")
	cmd := exec.Command(py, filepath.Join(root, "tools/arworker/worker.py"), "--listen", sock)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	scene, _ := os.ReadFile(filepath.Join(root, "scene.example.json"))
	dial := func(h arworker.Handlers) (*arworker.Client, error) {
		return arworker.Dial("unix", sock, arworker.Hello{FPS: 30, BitrateKbps: 1500, GOP: 20, Scene: scene}, h, 5*time.Second)
	}
	droneAU = func(seq uint32) []byte { return aus[(seq-1)%uint32(len(aus))] }
	t.Cleanup(func() { droneAU = nil })
	ps := rtcrelay.NewProcStats()
	v := pairedGate(t, dial, ps)
	if ps.Outputs.Load() < 30 || v.Matched < 10 {
		t.Fatalf("worker hattı/eşleşme yetersiz: %+v %+v", ps.Snapshot(), v)
	}
	t.Logf("P2(GERÇEK worker, sandbox 1 vCPU) eşli: eşleşen=%d P50=%.1f P95=%.1f ms sonuç=%s | worker_total_ms=%+v",
		v.Matched, v.AddedMs.P50, v.AddedMs.P95, v.Result, ps.TotalMs.Summary())
	if v.Result == "FAIL" {
		t.Fatalf("%+v", v)
	}
}

type stubTel struct {
	fail  atomic.Bool
	calls atomic.Int32
}

func (s *stubTel) Get(ctx context.Context, ts int64) (dronepose.Sample, time.Duration, error) {
	s.calls.Add(1)
	if s.fail.Load() {
		return dronepose.Sample{}, 0, errors.New("drone yanıt vermiyor")
	}
	return dronepose.Sample{Pose: dronepose.Pose{Valid: true, HasQuat: true, QW: 1, NedX: 1.5}, TsMonoNs: ts, PoseTsMonoNs: ts - 5_000_000, PoseSkewNs: 5_000_000}, time.Millisecond, nil
}

// Dünyaya çapalama hattı: her AU için kareye eşlenmiş drone durumu (SEI ts ile istenir) worker'a AU_IN içinde gider.
func TestTelemetryReachesWorkerPerFrame(t *testing.T) {
	var mu sync.Mutex
	var tels []dronepose.Sample
	_, dial := startFakeWorkerOpt(t, arworker.FakeOptions{OnTel: func(b []byte) {
		var s dronepose.Sample
		if err := json.Unmarshal(b, &s); err != nil {
			t.Errorf("telemetri JSON: %v", err)
			return
		}
		mu.Lock()
		tels = append(tels, s)
		mu.Unlock()
	}})
	src := &stubTel{}
	testTelemetry = src
	t.Cleanup(func() { testTelemetry = nil })
	ps := rtcrelay.NewProcStats()
	px := newProxyWorker(t, dial, ps, nil)
	r := newRalph(t, px.URL)
	r.expectFrames(8)
	waitFor(t, "telemetrili AU'lar worker'a ulaştı", func() bool { mu.Lock(); defer mu.Unlock(); return len(tels) >= 8 })
	mu.Lock()
	defer mu.Unlock()
	for _, s := range tels {
		if !s.Pose.Valid || s.Pose.NedX != 1.5 || s.PoseSkewNs != 5_000_000 || s.TsMonoNs%1_000_000 != 12345 { // fakeDrone SEI: tsFor(seq) = seq*1e6 + 12345
			t.Fatalf("telemetri kareye eşlenmemiş: %+v", s)
		}
	}
	if ps.TelOK.Load() < 8 || src.calls.Load() < 8 {
		t.Fatalf("sayaçlar: %+v calls=%d", ps.Snapshot(), src.calls.Load())
	}
}

// Drone telemetri vermezse video durmaz: AU'lar telemetrisiz gider, sayaç artar.
func TestTelemetryFailureDoesNotBlockVideo(t *testing.T) {
	var withTel atomic.Int32
	_, dial := startFakeWorkerOpt(t, arworker.FakeOptions{OnTel: func([]byte) { withTel.Add(1) }})
	src := &stubTel{}
	src.fail.Store(true)
	testTelemetry = src
	t.Cleanup(func() { testTelemetry = nil })
	ps := rtcrelay.NewProcStats()
	px := newProxyWorker(t, dial, ps, nil)
	r := newRalph(t, px.URL)
	r.expectFrames(8)
	waitFor(t, "worker çıkışı", func() bool { return ps.Outputs.Load() >= 5 })
	if ps.TelMiss.Load() == 0 || withTel.Load() != 0 || ps.TelOK.Load() != 0 {
		t.Fatalf("sayaçlar: %+v withTel=%d", ps.Snapshot(), withTel.Load())
	}
}
