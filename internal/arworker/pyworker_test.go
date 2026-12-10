package arworker

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// splitAUs Annex-B akışını AUD (NAL 9) başlangıçlarında access unit'lere böler (ffmpeg aud=1 ile üretilmiş olmalı).
func splitAUs(b []byte) [][]byte {
	var idx []int
	for i := 0; i+4 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 0 && b[i+3] == 1 && b[i+4]&0x1f == 9 {
			idx = append(idx, i)
		}
	}
	var out [][]byte
	for k, s := range idx {
		e := len(b)
		if k+1 < len(idx) {
			e = idx[k+1]
		}
		out = append(out, b[s:e])
	}
	return out
}

// Go istemcisi <-> gerçek Python worker (PyAV decode/encode): bayt düzeyinde protokol uyumu, gerçek H.264.
// python3 + av + cv2 + ffmpeg yoksa atlanır.
func TestClientAgainstPythonWorker(t *testing.T) {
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
		t.Skipf("ffmpeg test videosu üretemedi: %v", err)
	}
	aus := splitAUs(raw)
	if len(aus) < 30 {
		t.Fatalf("beklenenden az AU: %d", len(aus))
	}

	sock := filepath.Join(t.TempDir(), "w.sock")
	cmd := exec.Command(py, filepath.Join(root, "tools/arworker/worker.py"), "--listen", sock)
	var logb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logb, &logb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	var conn net.Conn
	for i := 0; i < 100; i++ { // worker (import süresi) hazır olana kadar bekle
		if conn, err = net.Dial("unix", sock); err == nil {
			conn.Close()
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("worker açılmadı: %v\n%s", err, logb.String())
	}

	scene, _ := os.ReadFile(filepath.Join(root, "scene.example.json"))
	var mu sync.Mutex
	var outs []AUOut
	c, err := Dial("unix", sock, Hello{FPS: 25, BitrateKbps: 1500, GOP: 20, Scene: json.RawMessage(scene)}, Handlers{
		Out: func(o AUOut) { mu.Lock(); outs = append(outs, o); mu.Unlock() },
	}, 5*time.Second)
	if err != nil {
		t.Fatalf("Dial: %v\n%s", err, logb.String())
	}
	defer c.Close()
	if c.Ready.Decoder == "" || c.Ready.Encoder != "libx264" {
		t.Fatalf("Ready: %+v", c.Ready)
	}
	n := len(aus)
	for i, au := range aus {
		for !c.Submit(uint32(i), uint32(90000+i*3600), AUHasIDR(au), false, au) {
			time.Sleep(5 * time.Millisecond) // kuyruk doluysa bekle (bu test hız ölçmez)
		}
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		mu.Lock()
		got := len(outs)
		mu.Unlock()
		if got >= n {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("yalnızca %d/%d çıktı\n%s", got, n, logb.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if !outs[0].Key() || !AUHasIDR(outs[0].AU) {
		t.Fatalf("ilk çıktı IDR değil: flags=%d", outs[0].Flags)
	}
	if !hasNAL(outs[0].AU, 7) || !hasNAL(outs[0].AU, 8) {
		t.Fatal("ilk IDR çıktısında SPS/PPS yok (repeat-headers)")
	}
	for i, o := range outs {
		if o.ID != uint32(i) || o.RTPTS != uint32(90000+i*3600) {
			t.Fatalf("çıktı %d: id=%d rtp_ts=%d", i, o.ID, o.RTPTS)
		}
		if o.Dropped() || len(o.AU) == 0 {
			t.Fatalf("çıktı %d düşürüldü", i)
		}
		if o.Pose.TotalMs <= 0 {
			t.Fatalf("çıktı %d: süre meta yok: %+v", i, o.Pose)
		}
	}
	keys := 0
	for _, o := range outs {
		if o.Key() {
			keys++
		}
	}
	if keys < 2 {
		t.Fatalf("GOP boyunca birden çok IDR beklenirdi: %d", keys)
	}
	// RALPH PLI: sıradaki çıktı IDR olmalı
	before := len(outs)
	mu.Unlock()
	c.ForceKeyframe()
	time.Sleep(50 * time.Millisecond)
	c.Submit(uint32(n), uint32(90000+n*3600), false, false, aus[n-1])
	deadline = time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		if len(outs) > before {
			break
		}
		mu.Unlock()
		if time.Now().After(deadline) {
			mu.Lock()
			t.Fatal("PLI sonrası çıktı gelmedi")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !outs[before].Key() {
		t.Fatalf("ForceKeyframe sonrası çıktı IDR değil: flags=%d", outs[before].Flags)
	}
}

func hasNAL(au []byte, typ byte) bool {
	for i := 0; i+3 < len(au); i++ {
		if au[i] == 0 && au[i+1] == 0 && au[i+2] == 1 && au[i+3]&0x1f == typ {
			return true
		}
	}
	return false
}
