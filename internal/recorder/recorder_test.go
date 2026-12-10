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
