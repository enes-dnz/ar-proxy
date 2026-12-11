//go:build pion

// Package viewer: RALPH'ı taklit eden WebRTC izleyici (camera-service WebSocket sinyalleşmesi + recvonly video).
// Gecikme kapısı ölçümü için (cmd/ar-probe): her tam access unit'in varış anını ve SEI damgasını bildirir.
// Hedef drone'un kendisi (doğrudan) ya da ar-proxy olabilir; protokol aynıdır (proxy sinyalleşmeyi aynen iletir).
package viewer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"

	"sky/tools/ar-proxy/internal/arworker"
	"sky/tools/ar-proxy/internal/sei"
)

type Config struct {
	URL          string      // ws://host[:port]/ws/ext (drone) ya da proxy'nin WebSocket adresi
	Header       http.Header // RALPH'ın el sıkışma başlıkları (Authorization, x-fm-session, mvc-caller...)
	Subprotocols []string
	Loopback     bool // yalnızca testler: loopback ICE adayı
	// OnAU her tam access unit'te (marker paketi geldiğinde) çağrılır; yavaş olmamalı.
	OnAU func(AU)
	Log  func(format string, args ...any)
}

type AU struct {
	Arrival time.Time
	Bytes   int
	Key     bool
	HasSEI  bool
	Stamp   sei.Stamp
}

type env struct {
	Extension string          `json:"extension"`
	Type      string          `json:"type"`
	Data      json.RawMessage `json:"data"`
}

// Run bağlanır, "status streaming" görünce offer verir, ctx bitene ya da WebSocket kopana dek AU'ları bildirir.
func Run(ctx context.Context, cfg Config) error {
	logf := cfg.Log
	if logf == nil {
		logf = func(string, ...any) {}
	}
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second, Subprotocols: cfg.Subprotocols}
	c, _, err := d.DialContext(ctx, cfg.URL, cfg.Header)
	if err != nil {
		return fmt.Errorf("viewer: %w", err)
	}
	defer c.Close()

	m := &webrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		return err
	}
	se := webrtc.SettingEngine{}
	if cfg.Loopback {
		se.SetIncludeLoopbackCandidate(true)
	}
	api := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithSettingEngine(se))

	var wmu sync.Mutex
	send := func(typ string, data any) {
		wmu.Lock()
		defer wmu.Unlock()
		_ = c.WriteJSON(map[string]any{"extension": "camera-service", "type": typ, "data": data})
	}
	var mu sync.Mutex
	var pc *webrtc.PeerConnection
	defer func() {
		mu.Lock()
		if pc != nil {
			pc.Close()
		}
		mu.Unlock()
	}()

	offer := func() error {
		mu.Lock()
		defer mu.Unlock()
		if pc != nil {
			pc.Close()
		}
		p, err := api.NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			return err
		}
		pc = p
		if _, err := p.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
			return err
		}
		p.OnICECandidate(func(ic *webrtc.ICECandidate) {
			if ic != nil {
				j := ic.ToJSON()
				send("candidate", map[string]any{"candidate": map[string]any{"candidate": j.Candidate, "sdpMid": "0", "sdpMLineIndex": 0}})
			}
		})
		p.OnConnectionStateChange(func(s webrtc.PeerConnectionState) { logf("[viewer] bağlantı: %s", s) })
		p.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
			var pk codecs.H264Packet
			var au []byte
			for {
				rp, _, err := tr.ReadRTP()
				if err != nil {
					return
				}
				now := time.Now() // varış: AU'nun SON paketi okunduğu an
				if out, err := pk.Unmarshal(rp.Payload); err == nil {
					au = append(au, out...)
				}
				if rp.Marker && len(au) > 0 {
					ev := AU{Arrival: now, Bytes: len(au), Key: arworker.AUHasIDR(au)}
					ev.Stamp, ev.HasSEI = sei.Parse(au)
					if cfg.OnAU != nil {
						cfg.OnAU(ev)
					}
					au = nil
				}
			}
		})
		off, err := p.CreateOffer(nil)
		if err != nil {
			return err
		}
		if err := p.SetLocalDescription(off); err != nil {
			return err
		}
		send("offer", map[string]any{"sdp": off.SDP})
		return nil
	}

	go func() { <-ctx.Done(); c.Close() }()
	signalled := false
	for {
		var e env
		if err := c.ReadJSON(&e); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("viewer: websocket: %w", err)
		}
		switch e.Type {
		case "status":
			var st struct{ Streaming, Restarting bool }
			_ = json.Unmarshal(e.Data, &st)
			if st.Streaming && !st.Restarting && !signalled {
				signalled = true
				if err := offer(); err != nil {
					return err
				}
			} else if !(st.Streaming && !st.Restarting) {
				signalled = false
			}
		case "answer":
			var a struct{ SDP string }
			_ = json.Unmarshal(e.Data, &a)
			mu.Lock()
			p := pc
			mu.Unlock()
			if p == nil {
				return errors.New("viewer: offer'sız answer")
			}
			if err := p.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: a.SDP}); err != nil {
				return fmt.Errorf("viewer: answer: %w", err)
			}
		case "candidate":
			var cd struct {
				Candidate struct {
					Candidate string `json:"candidate"`
				} `json:"candidate"`
			}
			mu.Lock()
			p := pc
			mu.Unlock()
			if p != nil && json.Unmarshal(e.Data, &cd) == nil && cd.Candidate.Candidate != "" {
				_ = p.AddICECandidate(webrtc.ICECandidateInit{Candidate: cd.Candidate.Candidate})
			}
		}
	}
}
