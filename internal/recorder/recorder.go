// Package recorder: "truth" kaydı — proxy'nin kaydı, aracın gerçekte nerede olduğunun tek kaynağıdır
// (drone'un kendi kaydı gerçek kameradan gelir, araç yoktur).
//
// Bir oturum dizini: events.jsonl (poz, sahne, anchor, her iletilen komut) + video.h264 (araçlı
// kompozit video, SEI dahil Annex-B).
package recorder

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

var start = time.Now()

type Recorder struct {
	mu     sync.Mutex
	dir    string
	ev     *bufio.Writer
	evF    *os.File
	vid    *os.File
	closed bool
}

func Open(root string) (*Recorder, error) {
	dir := filepath.Join(root, time.Now().UTC().Format("20060102T150405Z"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	ef, err := os.Create(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		return nil, err
	}
	vf, err := os.Create(filepath.Join(dir, "video.h264"))
	if err != nil {
		ef.Close()
		return nil, err
	}
	return &Recorder{dir: dir, ev: bufio.NewWriter(ef), evF: ef, vid: vf}, nil
}

func (r *Recorder) Dir() string { return r.dir }

type line struct {
	TProxyNs int64  `json:"t_proxy_ns"`
	Kind     string `json:"kind"`
	Data     any    `json:"data"`
}

// Event serbest tipli kayıt: kind = pose | scene | anchor | cmd | ...
func (r *Recorder) Event(kind string, data any) {
	if r == nil {
		return
	}
	b, err := json.Marshal(line{TProxyNs: int64(time.Since(start)), Kind: kind, Data: data})
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.ev.Write(b)
	r.ev.WriteByte('\n')
}

// Command istemciden drone'a iletilen her gRPC mesajı (ham protobuf, base64).
func (r *Recorder) Command(path, session string, payload []byte) {
	const max = 64 << 10
	if len(payload) > max {
		payload = payload[:max]
	}
	r.Event("cmd", map[string]any{"path": path, "session": session, "pb": base64.StdEncoding.EncodeToString(payload)})
}

// Video kompozit (araçlı) access unit'i ekler.
func (r *Recorder) Video(au []byte) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed {
		r.vid.Write(au)
	}
}

func (r *Recorder) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	r.ev.Flush()
	r.evF.Close()
	return r.vid.Close()
}
