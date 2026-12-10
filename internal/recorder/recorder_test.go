package recorder

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecord(t *testing.T) {
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.Command("/x.Y/Send", "sess1", []byte{1, 2, 3})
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
