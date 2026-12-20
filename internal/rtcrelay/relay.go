//go:build pion

// Package rtcrelay: P1 WebRTC rölesi. Drone ile PROXY konuşur (offerer, recvonly), RALPH ile PROXY konuşur
// (answerer, sendonly). Video RTP paketleri aynen aktarılır; H.264 SEI akışın içinde olduğundan
// seq/ts_mono_ns uçtan uca özdeş kalır. RALPH'tan gelen PLI drone'a iletilir.
//
// Derle/test: go build -tags pion ./... ; go test -tags pion ./...  (loopback uçtan uca testler var;
// gerçek drone ile P1 kapısı hâlâ açık: docs/STATUS.md).
package rtcrelay

import (
	"encoding/json"
	"log"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"

	"sky/tools/ar-proxy/internal/arworker"
	"sky/tools/ar-proxy/internal/camws"
	"sky/tools/ar-proxy/internal/latency"
	"sky/tools/ar-proxy/internal/sei"
)

type Signaler interface {
	SendToDrone(env any) error
	SendToRalph(env any) error
}

type env struct {
	Extension string         `json:"extension"`
	Type      string         `json:"type"`
	Data      map[string]any `json:"data"`
}

func cs(t string, d map[string]any) env { return env{"camera-service", t, d} }

func (r *Relay) event(kind string, data any) {
	if r.OnEvent != nil {
		r.OnEvent(kind, data)
	}
}

type Relay struct {
	Sig       Signaler
	DroneHost string // offer.data.host

	// OnAU (opsiyonel): drone'dan gelen her tam H.264 access unit (Annex-B, SEI dahil) için çağrılır.
	// RTP yine AYNEN iletilir; bu yalnızca kayıt/ölçüm içindir. Drone track goroutine'inden çağrılır.
	OnAU func(au []byte)
	// OnEvent (opsiyonel): tanılama olayları (codec/fmtp, SDP). kind: drone_track | sdp
	OnEvent func(kind string, data any)
	// Stats (opsiyonel, nil güvenli): paket/AU gecikme ve kayıp ölçümü (/status). RTP yolu değişmez.
	Stats *latency.Stats

	// P2 (opsiyonel): DialWorker ayarlıysa video AR worker'dan geçer (process.go). nil ise P1 saf aktarım.
	DialWorker func(arworker.Handlers) (*arworker.Client, error)
	// OnProcessed: worker çıkışı (SEI geri yazılmış AU) + kare poz bilgisi + giriş damgası. Kayıt içindir; yavaş olmamalı.
	OnProcessed func(o arworker.AUOut, au []byte, in sei.Stamp)
	// Telemetry (opsiyonel): doluysa her AU için kareye eşlenmiş drone durumu alınıp worker'a iletilir (dünyaya çapalama, docs/ANCHOR.md).
	// *dronepose.Client bunu sağlar. Alınamazsa AU telemetrisiz gider.
	Telemetry TelemetrySource
	// ProcStats (opsiyonel): worker hattı sayaçları (/status).
	ProcStats *ProcStats

	proc *procState

	mu       sync.Mutex
	api      *webrtc.API
	drone    *webrtc.PeerConnection
	ralph    *webrtc.PeerConnection
	local    *webrtc.TrackLocalStaticRTP
	remote   *webrtc.TrackRemote
	droneSet bool
	starting bool // startDrone çalışıyor (tekrarlayan status'ler drone ayağını yeniden kurmasın)
	pendingD []webrtc.ICECandidateInit
	pendingR []webrtc.ICECandidateInit
	ralphSet bool
}

func New(sig Signaler, droneHost string) (*Relay, error) {
	m := &webrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		return nil, err
	}
	// NACK / RTCP raporları / TWCC: bunlar olmadan paket kaybında video bozulur (interceptor kaydı şart).
	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, ir); err != nil {
		return nil, err
	}
	return &Relay{Sig: sig, DroneHost: droneHost,
		api: webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(ir))}, nil
}

var _ camws.Handler = (*Relay)(nil)

func candOf(e camws.Envelope) (webrtc.ICECandidateInit, bool) {
	var d struct {
		Candidate struct {
			Candidate     string `json:"candidate"`
			SdpMid        string `json:"sdpMid"`
			SdpMLineIndex uint16 `json:"sdpMLineIndex"`
		} `json:"candidate"`
	}
	if json.Unmarshal(e.Data, &d) != nil || d.Candidate.Candidate == "" {
		return webrtc.ICECandidateInit{}, false
	}
	mid, idx := d.Candidate.SdpMid, d.Candidate.SdpMLineIndex
	return webrtc.ICECandidateInit{Candidate: d.Candidate.Candidate, SDPMid: &mid, SDPMLineIndex: &idx}, true
}

func sendCand(send func(any) error, c *webrtc.ICECandidate) {
	if c == nil {
		return
	}
	j := c.ToJSON()
	mid, idx := "0", uint16(0)
	if j.SDPMid != nil {
		mid = *j.SDPMid
	}
	if j.SDPMLineIndex != nil {
		idx = *j.SDPMLineIndex
	}
	_ = send(cs("candidate", map[string]any{"candidate": map[string]any{"candidate": j.Candidate, "sdpMid": mid, "sdpMLineIndex": idx}}))
}

// candGate: yerel ICE adayları, SDP (offer/answer) karşı tarafa GİTMEDEN önce gönderilmez; libwebrtc
// remote description yokken gelen adayı reddeder. Open() sonrası bekleyenler sırayla akar.
type candGate struct {
	mu   sync.Mutex
	open bool
	q    []*webrtc.ICECandidate
	send func(any) error
}

func (g *candGate) Add(c *webrtc.ICECandidate) {
	if c == nil {
		return
	}
	g.mu.Lock()
	if !g.open {
		g.q = append(g.q, c)
		g.mu.Unlock()
		return
	}
	g.mu.Unlock()
	sendCand(g.send, c)
}

func (g *candGate) Open() {
	g.mu.Lock()
	g.open = true
	q := g.q
	g.q = nil
	g.mu.Unlock()
	for _, c := range q {
		sendCand(g.send, c)
	}
}

// OnDrone: drone'un camera-service mesajları (status / answer / candidate).
func (r *Relay) OnDrone(e camws.Envelope) bool {
	switch e.Type {
	case "status":
		var s struct{ Streaming, Restarting bool }
		_ = json.Unmarshal(e.Data, &s)
		// RALPH (CameraServiceSignalingChannel) offer'ı ANCAK "streaming=true && !restarting" status'unu görünce
		// gönderir; bu yüzden status HER ZAMAN aynen RALPH'a iletilir (tüketilmez). Drone ayağı paralel kurulur.
		if s.Streaming && !s.Restarting {
			// Drone status'u tekrar gönderebilir: zaten bağlı/bağlanıyorsa drone ayağı YENİDEN kurulmaz
			// (aksi halde her status videoyu keser).
			go r.ensureDrone()
		} else {
			r.closeDrone()
		}
		return false
	case "answer":
		var d struct {
			SDP string `json:"sdp"`
		}
		_ = json.Unmarshal(e.Data, &d)
		r.event("sdp", map[string]any{"from": "drone_answer", "sdp": d.SDP})
		r.mu.Lock()
		pc := r.drone
		r.mu.Unlock()
		if pc == nil {
			return true
		}
		if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: d.SDP}); err != nil {
			log.Printf("[rtc] drone answer: %v", err)
			return true
		}
		r.mu.Lock()
		r.droneSet = true
		pend := r.pendingD
		r.pendingD = nil
		r.mu.Unlock()
		for _, c := range pend {
			_ = pc.AddICECandidate(c)
		}
		return true
	case "candidate":
		if c, ok := candOf(e); ok {
			r.mu.Lock()
			pc, set := r.drone, r.droneSet
			if !set {
				r.pendingD = append(r.pendingD, c)
			}
			r.mu.Unlock()
			if pc != nil && set {
				_ = pc.AddICECandidate(c)
			}
		}
		return true
	}
	return false // başka camera-service mesajları aynen RALPH'a gider
}

// ensureDrone drone ayağı yoksa (ve kurulmuyorsa) kurar; varsa dokunmaz.
func (r *Relay) ensureDrone() {
	r.mu.Lock()
	if r.drone != nil || r.starting {
		r.mu.Unlock()
		return
	}
	r.starting = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.starting = false
		r.mu.Unlock()
	}()
	r.startDrone()
}

// procFor worker hattını (DialWorker ayarlıysa) tembel kurar.
func (r *Relay) procFor() *procState {
	if r.DialWorker == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.proc == nil {
		r.proc = newProc(r)
	}
	return r.proc
}

// requestKeyframe drone'a PLI gönderir (yeni RALPH bağlantısı / track yeni geldi: IDR beklemeden başlasın).
func (r *Relay) requestKeyframe() {
	r.mu.Lock()
	d, tr := r.drone, r.remote
	r.mu.Unlock()
	if d != nil && tr != nil {
		_ = d.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(tr.SSRC())}})
	}
}

func (r *Relay) startDrone() {
	r.closeDrone()
	pc, err := r.api.NewPeerConnection(webrtc.Configuration{}) // LAN: iceServers yok
	if err != nil {
		log.Printf("[rtc] drone pc: %v", err)
		return
	}
	if _, err = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		return
	}
	gate := &candGate{send: r.Sig.SendToDrone}
	pc.OnICECandidate(gate.Add)
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		if st != webrtc.PeerConnectionStateFailed && st != webrtc.PeerConnectionStateClosed {
			return
		}
		r.mu.Lock() // ölü bağlantı: bir sonraki status yeniden kurabilsin
		if r.drone == pc {
			r.drone, r.remote = nil, nil
		}
		r.mu.Unlock()
	})
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		r.mu.Lock()
		r.remote = tr
		if r.local == nil {
			r.local, _ = webrtc.NewTrackLocalStaticRTP(tr.Codec().RTPCodecCapability, "video", "ar-proxy")
		}
		local := r.local
		r.mu.Unlock()
		c := tr.Codec()
		r.event("drone_track", map[string]any{"mime": c.MimeType, "fmtp": c.SDPFmtpLine,
			"clock_rate": c.ClockRate, "payload_type": c.PayloadType, "ssrc": uint32(tr.SSRC())})
		r.requestKeyframe() // RALPH bu sırada zaten bağlıysa ilk IDR'yi beklemesin
		proc := r.procFor()
		if proc != nil {
			proc.onNewTrack()
		}

		var (
			depkt   codecs.H264Packet
			au      []byte
			lastSeq uint16
			haveSeq bool
		)
		for { // RTP'yi AYNEN aktar (SEI akışın içinde)
			pkt, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			tIn := time.Now()
			ts := pkt.Timestamp
			gap := haveSeq && pkt.SequenceNumber != lastSeq+1
			if proc == nil {
				_ = local.WriteRTP(pkt)
			} else {
				proc.forwardRaw(local, pkt) // pass modunda aynen (seq yeniden numaralı), active modunda worker çıkışı gider
			}
			r.Stats.Packet(tIn, time.Now()) // proxy içi kalış süresi (nil güvenli)
			if gap {                        // kayıp: yarım AU'yu at
				r.Stats.Gap(pkt.SequenceNumber - lastSeq - 1)
				au, depkt = nil, codecs.H264Packet{}
				if proc != nil {
					proc.onGap()
				}
			}
			lastSeq, haveSeq = pkt.SequenceNumber, true
			if pkt.Marker {
				r.Stats.AU(tIn)
			}
			if r.OnAU == nil && proc == nil {
				continue
			}
			if b, err := depkt.Unmarshal(pkt.Payload); err == nil {
				au = append(au, b...)
			}
			if pkt.Marker && len(au) > 0 {
				t0 := time.Now()
				if r.OnAU != nil {
					r.OnAU(au)
				}
				if proc != nil {
					proc.onAU(local, au, ts)
				}
				r.Stats.OnAU(time.Since(t0)) // OnAU bu goroutine'i tıkıyorsa burada görünür
				au = nil
			}
		}
	})
	r.mu.Lock()
	r.drone, r.droneSet = pc, false
	r.mu.Unlock()

	offer, err := pc.CreateOffer(nil)
	if err != nil || pc.SetLocalDescription(offer) != nil {
		return
	}
	_ = r.Sig.SendToDrone(cs("offer", map[string]any{"sdp": offer.SDP, "host": r.DroneHost}))
	gate.Open()
}

// Close oturum bitince iki PeerConnection'ı da kapatır.
func (r *Relay) Close() {
	r.mu.Lock()
	pr := r.proc
	r.mu.Unlock()
	if pr != nil {
		pr.close()
	}
	r.closeDrone()
	r.mu.Lock()
	pc := r.ralph
	r.ralph = nil
	r.mu.Unlock()
	if pc != nil {
		_ = pc.Close()
	}
}

func (r *Relay) closeDrone() {
	r.mu.Lock()
	pc := r.drone
	r.drone, r.remote = nil, nil
	r.mu.Unlock()
	if pc != nil {
		_ = pc.Close()
	}
}

// OnRalph: RALPH'ın camera-service mesajları (offer / candidate). RALPH offerer, proxy answerer.
func (r *Relay) OnRalph(e camws.Envelope) bool {
	switch e.Type {
	case "offer":
		var d struct {
			SDP string `json:"sdp"`
		}
		_ = json.Unmarshal(e.Data, &d)
		r.event("sdp", map[string]any{"from": "ralph_offer", "sdp": d.SDP})
		// Yeni offer = yeni PeerConnection (RALPH reconnect'te aynı WS üzerinden yeniden offer verir):
		// eski adaylar atılır. Mesajlar sırayla işlendiği için yeni adaylar bundan SONRA gelir.
		r.mu.Lock()
		r.pendingR, r.ralphSet = nil, false
		r.mu.Unlock()
		go r.answerRalph(d.SDP)
		return true
	case "candidate":
		if c, ok := candOf(e); ok {
			r.mu.Lock()
			pc, set := r.ralph, r.ralphSet
			if !set {
				r.pendingR = append(r.pendingR, c)
			}
			r.mu.Unlock()
			if pc != nil && set {
				_ = pc.AddICECandidate(c)
			}
		}
		return true
	}
	return false // başka camera-service mesajları aynen drone'a gider
}

func (r *Relay) answerRalph(sdp string) {
	r.mu.Lock()
	if r.ralph != nil {
		_ = r.ralph.Close()
	}
	r.ralphSet = false
	if r.local == nil { // drone akışı henüz gelmedi: H.264 yerel track'i şimdiden aç
		r.local, _ = webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{
			MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
		}, "video", "ar-proxy")
	}
	local := r.local
	r.mu.Unlock()

	pc, err := r.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		log.Printf("[rtc] ralph pc: %v", err)
		return
	}
	gate := &candGate{send: r.Sig.SendToRalph}
	pc.OnICECandidate(gate.Add)
	if err = pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sdp}); err != nil {
		log.Printf("[rtc] ralph offer: %v", err)
		return
	}
	sender, err := pc.AddTrack(local)
	if err != nil {
		log.Printf("[rtc] ralph addtrack: %v", err)
		return
	}
	go func() { // RALPH'tan RTCP: PLI/FIR'i drone'a ilet
		for {
			pkts, _, err := sender.ReadRTCP()
			if err != nil {
				return
			}
			for _, p := range pkts {
				switch p.(type) {
				case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
					if pr := r.procFor(); pr != nil && pr.keyframeRequested() {
						continue // worker encoder'ı IDR üretir; drone'a gitmez
					}
					r.requestKeyframe()
				}
			}
		}
	}()
	ans, err := pc.CreateAnswer(nil)
	if err != nil {
		log.Printf("[rtc] ralph answer: %v", err)
		return
	}
	if err := pc.SetLocalDescription(ans); err != nil {
		log.Printf("[rtc] ralph setlocal: %v", err)
		return
	}
	r.mu.Lock()
	r.ralph, r.ralphSet = pc, true
	pend := r.pendingR
	r.pendingR = nil
	r.mu.Unlock()
	r.event("sdp", map[string]any{"from": "proxy_answer_to_ralph", "sdp": ans.SDP})
	_ = r.Sig.SendToRalph(cs("answer", map[string]any{"sdp": ans.SDP}))
	gate.Open()
	for _, c := range pend {
		_ = pc.AddICECandidate(c)
	}
	r.requestKeyframe() // yeni RALPH bağlantısı: drone'dan hemen IDR iste
}
