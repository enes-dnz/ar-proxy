//go:build pion

package rtcrelay

// P2: worker hattı. Relay.DialWorker ayarlıysa drone videosu access unit olarak AR worker'a (decode -> tag
// poz -> render -> encode) gider, çıkan AU'ya girişteki MVC SEI damgası (seq, ts_mono_ns) BİREBİR geri
// yazılır ve RALPH'a paketlenip gönderilir. Worker yokken/düşünce/IDR beklerken P1 saf aktarımına dönülür.
// DialWorker nil ise bu dosyadaki hiçbir şey çalışmaz: davranış P1 ile aynıdır.

import (
	"context"
	"encoding/json"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"

	"sky/tools/ar-proxy/internal/arworker"
	"sky/tools/ar-proxy/internal/dronepose"
	"sky/tools/ar-proxy/internal/latency"
	"sky/tools/ar-proxy/internal/sei"
)

const (
	modePass   = iota // RTP drone'dan RALPH'a aynen (seq yeniden numaralanır)
	modeActive        // drone RTP'si worker'a, RALPH'a worker çıkışı
)

const (
	outMTU        = 1200
	stampKeep     = 256 // bekleyen (worker'dan dönmemiş) damga sayısı üst sınırı
	redialBackoff = time.Second
)

// ProcStats worker hattı ölçümleri (tüm oturumlar için ortak olabilir; nil güvenli değil: Relay.ProcStats nil ise tutulmaz).
type ProcStats struct {
	Active    atomic.Int64 // aktif moddaki oturum sayısı
	Submitted atomic.Uint64
	Outputs   atomic.Uint64
	QueueDrop atomic.Uint64 // worker kuyruğu doldu: AU atıldı, IDR beklendi
	Fallbacks atomic.Uint64 // worker koptu: saf aktarıma dönüldü
	NeedKey   atomic.Uint64
	PoseOK    atomic.Uint64
	PoseHeld  atomic.Uint64
	NoPose    atomic.Uint64
	TelOK     atomic.Uint64   // kareye eşlenmiş drone durumu worker'a iletildi
	TelMiss   atomic.Uint64   // alınamadı (zaman aşımı/hata): AU yine de telemetrisiz gönderildi
	TotalMs   *latency.Series // worker içi toplam süre (decode+poz+render+encode)
	RoundMs   *latency.Series // Submit -> çıkış (soket + kuyruk dahil)
}

func NewProcStats() *ProcStats {
	return &ProcStats{TotalMs: latency.NewSeries(512), RoundMs: latency.NewSeries(512)}
}

func (s *ProcStats) Snapshot() map[string]any {
	if s == nil {
		return nil
	}
	return map[string]any{
		"active_sessions": s.Active.Load(), "submitted": s.Submitted.Load(), "outputs": s.Outputs.Load(),
		"queue_drop": s.QueueDrop.Load(), "fallbacks": s.Fallbacks.Load(), "need_key": s.NeedKey.Load(),
		"pose_ok": s.PoseOK.Load(), "pose_held": s.PoseHeld.Load(), "no_pose": s.NoPose.Load(),
		"telemetry_ok": s.TelOK.Load(), "telemetry_miss": s.TelMiss.Load(),
		"worker_total_ms": s.TotalMs.Summary(), "submit_to_out_ms": s.RoundMs.Summary(),
	}
}

// TelemetrySource GetSyncData(ts) benzeri: tsMono (SEI ts_mono_ns) anına eşlenmiş drone durumu.
type TelemetrySource interface {
	Get(ctx context.Context, tsMonoNs int64) (dronepose.Sample, time.Duration, error)
}

type stampRec struct {
	st     sei.Stamp
	hasSEI bool
	at     time.Time
}

type procState struct {
	r *Relay

	mu       sync.Mutex
	cl       *arworker.Client
	dialing  bool
	closed   bool
	lastDial time.Time
	mode     int
	holdRaw  bool // pass modunda: yeni anahtar karenin başına kadar raw RTP iletme (decoder bozuk akış görmesin)
	needKey  bool // active modunda giriş referansı bozuk: IDR gelene kadar AU gönderme
	broken   bool // o an biriken AU'dan paket kaybı yüzünden güvenilmez
	nextID   uint32
	stamps   map[uint32]stampRec

	telMu     sync.Mutex
	telQ      chan telJob
	telClosed bool

	outMu   sync.Mutex // seq + WriteRTP: drone goroutine'i (pass) ile worker okuyucusu (active) çakışmasın
	seq     uint16
	seqInit bool
	pay     codecs.H264Payloader
}

func newProc(r *Relay) *procState { return &procState{r: r, stamps: map[uint32]stampRec{}} }

func (p *procState) stats() *ProcStats { return p.r.ProcStats }

func (p *procState) active() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mode == modeActive && p.cl != nil && p.cl.Active()
}

// writeRTP tüm çıkış paketlerini tek seq sayacıyla numaralar (pass <-> active geçişinde seq sürekli kalır).
func (p *procState) writeRTP(local *webrtc.TrackLocalStaticRTP, pkt *rtp.Packet) {
	p.outMu.Lock()
	if !p.seqInit {
		p.seq, p.seqInit = pkt.SequenceNumber, true
	}
	pkt.SequenceNumber = p.seq
	p.seq++
	_ = local.WriteRTP(pkt)
	p.outMu.Unlock()
}

// forwardRaw drone paketini pass modunda RALPH'a iletir (active modunda iletmez).
func (p *procState) forwardRaw(local *webrtc.TrackLocalStaticRTP, pkt *rtp.Packet) {
	p.mu.Lock()
	mode, hold := p.mode, p.holdRaw
	if mode == modePass && hold && arworker.RTPStartsKeyframe(pkt.Payload) {
		p.holdRaw, hold = false, false
	}
	p.mu.Unlock()
	if mode == modeActive || hold {
		return
	}
	p.writeRTP(local, pkt)
}

func (p *procState) onNewTrack() {
	p.mu.Lock()
	was := p.mode == modeActive
	p.mode, p.needKey, p.broken = modePass, false, false
	p.mu.Unlock()
	if was {
		if s := p.stats(); s != nil {
			s.Active.Add(-1)
		}
	}
	p.ensureWorker()
}

// onGap drone ayağında RTP kaybı: birikmiş AU güvenilmez, decoder referansı bozulabilir.
func (p *procState) onGap() {
	p.mu.Lock()
	p.broken = true
	p.mu.Unlock()
}

// onAU drone'dan tam bir access unit geldi.
func (p *procState) onAU(local *webrtc.TrackLocalStaticRTP, au []byte, ts uint32) {
	key := arworker.AUHasIDR(au)
	p.mu.Lock()
	cl, broken := p.cl, p.broken
	p.broken = false
	if cl == nil || !cl.Active() {
		p.mu.Unlock()
		p.ensureWorker()
		return
	}
	discont := false
	switch p.mode {
	case modePass:
		if !key || broken { // worker decoder'ı ancak sağlam bir IDR ile başlar
			p.mu.Unlock()
			return
		}
		p.mode, p.needKey, discont = modeActive, false, true
		if s := p.stats(); s != nil {
			s.Active.Add(1)
		}
		cl.ForceKeyframe() // RALPH worker encoder'ının IDR'sini görsün (SPS/PPS dahil)
	case modeActive:
		if broken {
			p.needKey = true
		}
		if p.needKey {
			if !key {
				p.mu.Unlock()
				return
			}
			p.needKey, discont = false, true
		}
	}
	id := p.nextID
	p.nextID++
	st, has := sei.Parse(au)
	p.stamps[id] = stampRec{st: st, hasSEI: has, at: time.Now()}
	if len(p.stamps) > stampKeep {
		for k := range p.stamps {
			if k+stampKeep < id {
				delete(p.stamps, k)
			}
		}
	}
	p.mu.Unlock()
	p.dispatch(telJob{cl: cl, id: id, ts: ts, key: key, discont: discont, au: au, tsMono: st.TsMonoNs, hasSEI: has})
}

// telJob worker'a gidecek AU (+ eşlenecek drone durumu isteği).
type telJob struct {
	cl      *arworker.Client
	id, ts  uint32
	key     bool
	discont bool
	au      []byte
	tsMono  int64
	hasSEI  bool
}

// dispatch AU'yu worker'a verir. Telemetri kaynağı varsa (dünyaya çapalama) önce kareye eşlenmiş drone durumu alınır; bu, drone RTP
// goroutine'ini bloklamamak için ayrı bir sıralı goroutine'de yapılır (sıra korunur). Telemetri alınamazsa AU yine de gider.
func (p *procState) dispatch(j telJob) {
	if p.r.Telemetry == nil || !j.hasSEI {
		p.submit(j, nil)
		return
	}
	p.telMu.Lock()
	if p.telClosed {
		p.telMu.Unlock()
		return
	}
	if p.telQ == nil {
		p.telQ = make(chan telJob, 6)
		go p.telLoop(p.telQ)
	}
	select {
	case p.telQ <- j:
		p.telMu.Unlock()
	default:
		p.telMu.Unlock()
		p.submitFailed(j.id) // telemetri hattı yetişemedi: AU kaybı say
	}
}

const telTimeout = 15 * time.Millisecond

func (p *procState) telLoop(q chan telJob) {
	for j := range q {
		ctx, cancel := context.WithTimeout(context.Background(), telTimeout)
		s, _, err := p.r.Telemetry.Get(ctx, j.tsMono)
		cancel()
		var tel []byte
		if err == nil {
			tel, err = json.Marshal(s)
		}
		if st := p.stats(); st != nil {
			if err == nil {
				st.TelOK.Add(1)
			} else {
				st.TelMiss.Add(1)
			}
		}
		if err != nil {
			tel = nil
		}
		p.submit(j, tel)
	}
}

func (p *procState) submit(j telJob, tel []byte) {
	if j.cl.SubmitTel(j.id, j.ts, j.key, j.discont, j.au, tel) {
		if s := p.stats(); s != nil {
			s.Submitted.Add(1)
		}
		return
	}
	p.submitFailed(j.id)
}

func (p *procState) submitFailed(id uint32) {
	if s := p.stats(); s != nil {
		s.QueueDrop.Add(1)
	}
	p.mu.Lock() // worker yetişemedi: bu AU kayıp, decoder referansı bozuldu
	delete(p.stamps, id)
	if p.mode == modeActive {
		p.needKey = true
	}
	p.mu.Unlock()
	p.r.requestKeyframe()
}

// ensureWorker arka planda (en çok saniyede bir) worker'a bağlanmayı dener.
func (p *procState) ensureWorker() {
	p.mu.Lock()
	if p.dialing || p.closed || (p.cl != nil && p.cl.Active()) || time.Since(p.lastDial) < redialBackoff {
		p.mu.Unlock()
		return
	}
	p.dialing, p.lastDial = true, time.Now()
	p.mu.Unlock()
	go func() {
		cl, err := p.r.DialWorker(arworker.Handlers{Out: p.handleOut, NeedKey: p.handleNeedKey, Down: p.handleDown})
		p.mu.Lock()
		p.dialing = false
		if err != nil {
			p.mu.Unlock()
			return // saf aktarım sürer; bir sonraki AU'da tekrar denenir
		}
		if p.closed {
			p.mu.Unlock()
			cl.Close()
			return
		}
		p.cl, p.mode, p.needKey = cl, modePass, false
		p.mu.Unlock()
		log.Printf("[ar] worker bağlandı (decoder=%s encoder=%s renderer=%s)", cl.Ready.Decoder, cl.Ready.Encoder, cl.Ready.Render)
		p.r.requestKeyframe() // sağlam bir IDR gelince active moda geçilir
	}()
}

func (p *procState) handleDown(err error) {
	p.mu.Lock()
	was := p.mode == modeActive
	p.cl, p.mode, p.needKey = nil, modePass, false
	p.holdRaw = true // drone akışına dönerken bozuk P-karelerini RALPH'a yollama; IDR'yi bekle
	p.stamps = map[uint32]stampRec{}
	p.mu.Unlock()
	if s := p.stats(); s != nil {
		s.Fallbacks.Add(1)
		if was {
			s.Active.Add(-1)
		}
	}
	log.Printf("[ar] worker koptu (%v): saf aktarıma dönüldü", err)
	p.r.event("worker_down", map[string]any{"err": errString(err)})
	p.r.requestKeyframe()
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (p *procState) handleNeedKey() {
	p.mu.Lock()
	if p.mode == modeActive {
		p.needKey = true
	}
	p.mu.Unlock()
	if s := p.stats(); s != nil {
		s.NeedKey.Add(1)
	}
	p.r.requestKeyframe()
}

// handleOut worker çıkışı: damgayı geri yaz, paketle, RALPH'a gönder.
func (p *procState) handleOut(o arworker.AUOut) {
	p.mu.Lock()
	rec, ok := p.stamps[o.ID]
	delete(p.stamps, o.ID)
	mode := p.mode
	p.mu.Unlock()
	s := p.stats()
	if s != nil {
		if !rec.at.IsZero() {
			s.RoundMs.Add(float64(time.Since(rec.at).Microseconds()) / 1000)
		}
		s.TotalMs.Add(o.Pose.TotalMs)
		switch {
		case o.Pose.Held:
			s.PoseHeld.Add(1)
		case o.Pose.OK:
			s.PoseOK.Add(1)
		default:
			s.NoPose.Add(1)
		}
	}
	if o.Dropped() || len(o.AU) == 0 || mode != modeActive || !ok {
		return
	}
	au := o.AU
	if rec.hasSEI {
		au = sei.Inject(au, rec.st) // SEI'yi birebir geri yaz (RALPH GetSyncData(ts_mono_ns) eşleşmesi)
	}
	if p.r.OnProcessed != nil {
		p.r.OnProcessed(o, au, rec.st)
	}
	p.writeAU(au, o.RTPTS)
	if s != nil {
		s.Outputs.Add(1)
	}
}

func (p *procState) writeAU(au []byte, ts uint32) {
	p.r.mu.Lock()
	local := p.r.local
	p.r.mu.Unlock()
	if local == nil {
		return
	}
	pls := p.pay.Payload(outMTU, au)
	p.outMu.Lock()
	defer p.outMu.Unlock()
	for i, pl := range pls {
		if !p.seqInit {
			p.seqInit = true
		}
		pk := &rtp.Packet{Header: rtp.Header{Version: 2, Marker: i == len(pls)-1, SequenceNumber: p.seq, Timestamp: ts}, Payload: pl}
		p.seq++
		_ = local.WriteRTP(pk)
	}
}

// keyframeRequested RALPH PLI/FIR: aktifken worker encoder'ından IDR istenir (drone'a gitmez), değilse drone'dan.
func (p *procState) keyframeRequested() bool {
	p.mu.Lock()
	cl, act := p.cl, p.mode == modeActive
	p.mu.Unlock()
	if act && cl != nil {
		cl.ForceKeyframe()
		return true
	}
	return false
}

func (p *procState) close() {
	p.telMu.Lock()
	if !p.telClosed {
		p.telClosed = true
		if p.telQ != nil {
			close(p.telQ)
		}
	}
	p.telMu.Unlock()
	p.mu.Lock()
	p.closed = true
	cl := p.cl
	was := p.mode == modeActive
	p.cl, p.mode = nil, modePass
	p.mu.Unlock()
	if cl != nil {
		cl.Close()
		if s := p.stats(); s != nil && was {
			s.Active.Add(-1)
		}
	}
}
