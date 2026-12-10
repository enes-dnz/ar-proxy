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
	stop   chan struct{}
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
	r := &Recorder{dir: dir, ev: bufio.NewWriter(ef), evF: ef, vid: vf, stop: make(chan struct{})}
	go r.flushLoop()
	return r, nil
}

// flushLoop olayları diske düzenli yazar: süreç çökse ya da güç gitse truth kaydı en çok ~250 ms kaybeder.
func (r *Recorder) flushLoop() {
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-t.C:
			r.mu.Lock()
			if !r.closed {
				r.ev.Flush()
				r.vid.Sync()
			}
			r.mu.Unlock()
		}
	}
}

func (r *Recorder) Dir() string { return r.dir }

type line struct {
	TWallNs  int64  `json:"t_wall_ns"` // UnixNano: drone saatiyle (Clock) hizalamak için
	TProxyNs int64  `json:"t_proxy_ns"`
	Kind     string `json:"kind"`
	Data     any    `json:"data"`
}

// Event serbest tipli kayıt: kind = pose | scene | anchor | cmd | ...
func (r *Recorder) Event(kind string, data any) {
	if r == nil {
		return
	}
	b, err := json.Marshal(line{TWallNs: time.Now().UnixNano(), TProxyNs: int64(time.Since(start)), Kind: kind, Data: data})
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

// Command istemciden drone'a iletilen her gRPC mesajı (ham protobuf, base64). compressed=true ise
// payload gRPC sıkıştırmalı gelmiştir ve çözülmeden kaydedilir. Çok büyük mesaj kesilir; truncated ile işaretlenir.
func (r *Recorder) Command(path, session string, compressed bool, payload []byte) {
	r.rpcEvent("cmd", path, session, compressed, payload)
}

// Response drone'dan istemciye dönen gRPC mesajı (örn. GetStreamQuality / GetStatus çıktısını görmek için).
// Ham protobuf base64: `jq -r 'select(.kind=="resp")|.data.pb' events.jsonl | base64 -d | protoc --decode_raw`
func (r *Recorder) Response(path, session string, compressed bool, payload []byte) {
	r.rpcEvent("resp", path, session, compressed, payload)
}

func (r *Recorder) rpcEvent(kind, path, session string, compressed bool, payload []byte) {
	const max = 1 << 20
	n, trunc := len(payload), false
	if n > max {
		payload, trunc = payload[:max], true
	}
	r.Event(kind, map[string]any{"path": path, "session": session, "compressed": compressed,
		"len": n, "truncated": trunc, "pb": base64.StdEncoding.EncodeToString(payload)})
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
	close(r.stop)
	r.ev.Flush()
	r.evF.Close()
	return r.vid.Close()
}
