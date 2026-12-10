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
	"sync/atomic"
	"time"
)

var start = time.Now()

// Disk G/Ç hiçbir zaman çağıranın yolunda DEĞİLDİR: Video() video yolundaki goroutine'den çağrılır ve
// asla bloklanmaz (kuyruk doluysa AU atılır ve sayılır); Event() yalnızca bellek tamponuna ekler.
// Diske yazma arka plan goroutine'lerindedir.
const (
	videoQueueLen = 512      // ~20 s @ 25 fps; AU'lar kuyrukta bekler, disk yavaşlarsa kuyruk tampon olur
	eventMaxBuf   = 32 << 20 // disk uzun süre takılırsa bellek şişmesin: aşan olaylar atılır
)

type Recorder struct {
	mu     sync.Mutex // yalnızca olay tamponu + closed için; asla G/Ç sırasında tutulmaz
	dir    string
	pend   []byte // henüz diske yazılmamış events.jsonl satırları
	evF    *os.File
	closed bool
	stop   chan struct{}
	fdone  chan struct{}

	vmu     sync.RWMutex // vq'nun kapanışını Video() gönderimlerinden ayırır
	vclosed bool
	vq      chan []byte
	vid     *os.File
	vdone   chan struct{}

	videoDropped atomic.Uint64
	eventDropped atomic.Uint64

	// Kompozit (araçlı, yeniden encode edilmiş) video: video_ar.h264. İlk VideoAR çağrısında açılır;
	// P1'de (worker yok) dosya hiç oluşmaz. Ham drone videosundan (video.h264) bağımsız kuyruk/yazıcıdır.
	armu      sync.Mutex
	arq       chan []byte
	arf       *os.File
	ardone    chan struct{}
	arclosed  bool
	arDropped atomic.Uint64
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
	r := &Recorder{dir: dir, evF: ef, vid: vf, stop: make(chan struct{}), fdone: make(chan struct{}),
		vq: make(chan []byte, videoQueueLen), vdone: make(chan struct{})}
	go r.flushLoop()
	go r.videoLoop()
	return r, nil
}

// flushLoop olayları diske düzenli yazar: süreç çökse ya da güç gitse truth kaydı en çok ~250 ms kaybeder.
// Tamponu kilit altında yalnızca değiştirir; disk yazımı kilit dışındadır (Event() çağıranları diski beklemez).
func (r *Recorder) flushLoop() {
	defer close(r.fdone)
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-t.C:
			r.flushEvents()
		}
	}
}

func (r *Recorder) flushEvents() {
	r.mu.Lock()
	b := r.pend
	r.pend = nil
	r.mu.Unlock()
	if len(b) > 0 {
		r.evF.Write(b)
	}
}

// videoLoop kuyruktaki AU'ları tamponlu yazar; 250 ms'de bir flush + fsync (fsync yalnızca bu goroutine'i bekletir).
func (r *Recorder) videoLoop() {
	defer close(r.vdone)
	bw := bufio.NewWriterSize(r.vid, 256<<10)
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case au, ok := <-r.vq:
			if !ok {
				bw.Flush()
				r.vid.Sync()
				return
			}
			bw.Write(au)
		case <-t.C:
			if bw.Buffered() > 0 {
				bw.Flush()
				r.vid.Sync()
			}
		}
	}
}

func (r *Recorder) Dir() string { return r.dir }

// VideoAR işlenmiş (SEI'li, araç çizilmiş) AU'yu video_ar.h264'e yazar. Asla bloklanmaz.
func (r *Recorder) VideoAR(au []byte) {
	if r == nil {
		return
	}
	r.armu.Lock()
	defer r.armu.Unlock()
	if r.arclosed {
		return
	}
	if r.arq == nil {
		f, err := os.Create(filepath.Join(r.dir, "video_ar.h264"))
		if err != nil {
			r.arclosed = true
			return
		}
		r.arf, r.arq, r.ardone = f, make(chan []byte, videoQueueLen), make(chan struct{})
		go func(q chan []byte, f *os.File, done chan struct{}) {
			defer close(done)
			bw := bufio.NewWriterSize(f, 256<<10)
			t := time.NewTicker(250 * time.Millisecond)
			defer t.Stop()
			for {
				select {
				case au, ok := <-q:
					if !ok {
						bw.Flush()
						f.Sync()
						return
					}
					bw.Write(au)
				case <-t.C:
					if bw.Buffered() > 0 {
						bw.Flush()
						f.Sync()
					}
				}
			}
		}(r.arq, r.arf, r.ardone)
	}
	select {
	case r.arq <- au:
	default:
		r.arDropped.Add(1)
	}
}

// VideoARDropped video_ar.h264 kuyruğu dolduğu için atılan AU sayısı.
func (r *Recorder) VideoARDropped() uint64 {
	if r == nil {
		return 0
	}
	return r.arDropped.Load()
}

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
	if len(r.pend)+len(b)+1 > eventMaxBuf {
		r.eventDropped.Add(1)
		return
	}
	r.pend = append(r.pend, b...)
	r.pend = append(r.pend, '\n')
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

// Video kompozit (araçlı) access unit'i ekler. ASLA bloklanmaz: kuyruk doluysa (disk takıldı) AU atılır ve
// VideoDropped artar. Çağıran, verdiği slice'ı sonradan DEĞİŞTİRMEMELİDİR (kopyalanmaz).
func (r *Recorder) Video(au []byte) {
	if r == nil {
		return
	}
	r.vmu.RLock()
	defer r.vmu.RUnlock()
	if r.vclosed {
		return
	}
	select {
	case r.vq <- au:
	default:
		r.videoDropped.Add(1)
	}
}

// VideoDropped kuyruk dolduğu için kayda yazılamayan AU sayısı (0 olmalı; artıyorsa disk yetişmiyor).
func (r *Recorder) VideoDropped() uint64 {
	if r == nil {
		return 0
	}
	return r.videoDropped.Load()
}

// EventDropped tampon sınırı aşıldığı için atılan olay sayısı.
func (r *Recorder) EventDropped() uint64 {
	if r == nil {
		return 0
	}
	return r.eventDropped.Load()
}

func (r *Recorder) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	r.mu.Unlock()

	r.vmu.Lock()
	r.vclosed = true
	close(r.vq)
	r.vmu.Unlock()

	r.armu.Lock()
	r.arclosed = true
	arq, ardone, arf := r.arq, r.ardone, r.arf
	if arq != nil {
		close(arq)
	}
	r.armu.Unlock()

	close(r.stop)
	<-r.fdone
	<-r.vdone
	if arq != nil {
		<-ardone
		arf.Close()
	}
	r.flushEvents()
	r.evF.Close()
	return r.vid.Close()
}
