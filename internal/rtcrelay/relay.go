//go:build pion

// Package rtcrelay: P1 WebRTC rölesi. Drone ile PROXY konuşur (offerer, recvonly), RALPH ile PROXY konuşur
// (answerer, sendonly). Video RTP paketleri aynen aktarılır; H.264 SEI akışın içinde olduğundan
// seq/ts_mono_ns uçtan uca özdeş kalır. RALPH'tan gelen PLI drone'a iletilir.
//
// DERLENMEDİ/TEST EDİLMEDİ: sandbox'ta pion modülleri indirilemedi. Derle: go build -tags pion ./...
// (önce: go get github.com/pion/webrtc/v4 github.com/pion/rtcp)
package rtcrelay

import (
	"encoding/json"
	"log"
	"sync"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"

	"sky/tools/ar-proxy/internal/camws"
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

type Relay struct {
	Sig       Signaler
	DroneHost string // offer.data.host

	mu       sync.Mutex
	api      *webrtc.API
	drone    *webrtc.PeerConnection
	ralph    *webrtc.PeerConnection
	local    *webrtc.TrackLocalStaticRTP
	remote   *webrtc.TrackRemote
	droneSet bool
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
			go r.startDrone()
		} else {
			r.closeDrone()
		}
		return false
	case "answer":
		var d struct {
			SDP string `json:"sdp"`
		}
		_ = json.Unmarshal(e.Data, &d)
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
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		r.mu.Lock()
		r.remote = tr
		if r.local == nil {
			r.local, _ = webrtc.NewTrackLocalStaticRTP(tr.Codec().RTPCodecCapability, "video", "ar-proxy")
		}
		local := r.local
		r.mu.Unlock()
		for { // RTP'yi AYNEN aktar (SEI akışın içinde)
			pkt, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			_ = local.WriteRTP(pkt)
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
					r.mu.Lock()
					d, tr := r.drone, r.remote
					r.mu.Unlock()
					if d != nil && tr != nil {
						_ = d.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(tr.SSRC())}})
					}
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
	_ = r.Sig.SendToRalph(cs("answer", map[string]any{"sdp": ans.SDP}))
	gate.Open()
	for _, c := range pend {
		_ = pc.AddICECandidate(c)
	}
}
