package recorder

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecord(t *testing.T) {
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.Command("/x.Y/Send", "sess1", false, []byte{1, 2, 3})
	r.Event("pose", map[string]any{"ok": true})
	r.Video([]byte{0, 0, 0, 1, 0x65})
	r.Close()
	b, _ := os.ReadFile(filepath.Join(r.Dir(), "events.jsonl"))
	if n := strings.Count(string(b), "\n"); n != 2 || !strings.Contains(string(b), `"cmd"`) {
		t.Fatalf("events: %q", b)
	}
	if st, _ := os.Stat(filepath.Join(r.Dir(), "video.h264")); st.Size() != 5 {
		t.Fatal("video")
	}
}

// Olaylar Close çağrılmadan da (çökme/güç kaybı senaryosu) diske ulaşmalı.
func TestEventsFlushedWithoutClose(t *testing.T) {
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.Command("/svc.S/Send", "sess", true, []byte("abc"))
	time.Sleep(600 * time.Millisecond)
	b, _ := os.ReadFile(filepath.Join(r.Dir(), "events.jsonl"))
	if !strings.Contains(string(b), `"compressed":true`) || !strings.Contains(string(b), `"t_wall_ns"`) {
		t.Fatalf("kayıt diske ulaşmadı: %q", b)
	}
}

// Video() disk ne kadar yavaş olursa olsun bloklanmamalı; kuyruk taşarsa AU atılıp sayılmalı.
func TestVideoNeverBlocks(t *testing.T) {
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Kuyruk kapasitesinin çok üstünde AU'yu arka arkaya ver.
	start := time.Now()
	au := make([]byte, 64<<10)
	for i := 0; i < videoQueueLen*8; i++ {
		r.Video(au)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Video() bloklandı: %v", d)
	}
	r.Close()
}

// Kuyruk dolu ve yazıcı yokken: AU atılır, sayaç artar, Video() anında döner.
func TestVideoDropsWhenQueueFull(t *testing.T) {
	r := &Recorder{vq: make(chan []byte, 2)} // yazıcı goroutine'i yok
	for i := 0; i < 5; i++ {
		r.Video([]byte{byte(i)})
	}
	if got := r.VideoDropped(); got != 3 {
		t.Fatalf("dropped=%d, 3 olmalı", got)
	}
}

// Sıra korunmalı, Close kuyruğu boşaltmalı (hiç düşmeden).
func TestVideoOrderAndDrainOnClose(t *testing.T) {
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var want []byte
	for i := 0; i < 200; i++ {
		au := []byte{0, 0, 0, 1, byte(i), byte(i >> 1)}
		want = append(want, au...)
		r.Video(au)
	}
	r.Close()
	got, _ := os.ReadFile(filepath.Join(r.Dir(), "video.h264"))
	if string(got) != string(want) {
		t.Fatalf("video kaydı bozuk: %d bayt yazıldı, %d beklenirdi (dropped=%d)", len(got), len(want), r.VideoDropped())
	}
}

// Close'dan sonra ve Close ile yarışan Video()/Event() çağrıları panik yapmamalı.
func TestCloseRacesWithWriters(t *testing.T) {
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	for g := 0; g < 4; g++ {
		go func() {
			for {
				select {
				case <-done:
					return
				default:
					r.Video([]byte{1, 2, 3})
					r.Event("x", 1)
				}
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	r.Close()
	r.Video([]byte{9})
	r.Event("late", 1)
	close(done)
	r.Close() // tekrar çağrı zararsız
}

func TestVideoARCreatedLazilyAndDrained(t *testing.T) {
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.Dir(), "video_ar.h264")); err == nil {
		t.Fatal("P1'de video_ar.h264 oluşmamalı")
	}
	for i := 0; i < 50; i++ {
		r.VideoAR([]byte{byte(i)})
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(r.Dir(), "video_ar.h264"))
	if err != nil || len(b) != 50 || b[49] != 49 {
		t.Fatalf("video_ar.h264: %d bayt, %v", len(b), err)
	}
	r.VideoAR([]byte{1}) // kapandıktan sonra panik yok
}
