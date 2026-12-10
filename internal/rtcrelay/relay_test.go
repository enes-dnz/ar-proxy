//go:build pion

package rtcrelay_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"

	"sky/tools/ar-proxy/internal/camws"
	"sky/tools/ar-proxy/internal/rtcrelay"
	"sky/tools/ar-proxy/internal/sei"
)

type wsEnv struct {
	Extension string          `json:"extension"`
	Type      string          `json:"type"`
	Data      json.RawMessage `json:"data"`
}

type safeWS struct {
	mu sync.Mutex
	c  *websocket.Conn
}

func (s *safeWS) send(typ string, data any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.c.WriteJSON(map[string]any{"extension": "camera-service", "type": typ, "data": data})
}

func newAPI(t *testing.T) *webrtc.API {
	m := &webrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	se := webrtc.SettingEngine{}
	se.SetIncludeLoopbackCandidate(true)
	return webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithSettingEngine(se))
}

func candMsg(c *webrtc.ICECandidate) map[string]any {
	j := c.ToJSON()
	return map[string]any{"candidate": map[string]any{"candidate": j.Candidate, "sdpMid": "0", "sdpMLineIndex": 0}}
}

func addCand(pc *webrtc.PeerConnection, raw json.RawMessage) {
	var d struct {
		Candidate struct {
			Candidate string `json:"candidate"`
		} `json:"candidate"`
	}
	if json.Unmarshal(raw, &d) == nil && d.Candidate.Candidate != "" {
		_ = pc.AddICECandidate(webrtc.ICECandidateInit{Candidate: d.Candidate.Candidate})
	}
}

func tsFor(seq uint32) int64 { return int64(seq)*1_000_000 + 12345 }

// Sahte drone: WebSocket'e bağlanınca "streaming" bildirir, proxy'nin offer'ına cevap verir,
// sonra her karesine MVC SEI damgası koyarak H.264 akıtır.
func fakeDrone(t *testing.T) *httptest.Server {
	api := newAPI(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up := websocket.Upgrader{}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		ws := &safeWS{c: c}
		ws.send("status", map[string]any{"streaming": true, "restarting": false})
		var pc *webrtc.PeerConnection
		stop := make(chan struct{})
		defer close(stop)
		for {
			var e wsEnv
			if err := c.ReadJSON(&e); err != nil {
				return
			}
			switch e.Type {
			case "offer":
				var d struct{ SDP string }
				json.Unmarshal(e.Data, &d)
				pc, _ = api.NewPeerConnection(webrtc.Configuration{})
				tr, _ := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{
					MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
					SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"}, "video", "drone")
				pc.AddTrack(tr)
				pc.OnICECandidate(func(c *webrtc.ICECandidate) {
					if c != nil {
						ws.send("candidate", candMsg(c))
					}
				})
				if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: d.SDP}); err != nil {
					t.Errorf("drone offer: %v", err)
					return
				}
				ans, _ := pc.CreateAnswer(nil)
				pc.SetLocalDescription(ans)
				ws.send("answer", map[string]any{"sdp": ans.SDP})
				go func() { // 30 fps, her kare: SPS+PPS+SEI(seq)+IDR
					for seq := uint32(1); ; seq++ {
						select {
						case <-stop:
							return
						case <-time.After(33 * time.Millisecond):
						}
						au := []byte{0, 0, 0, 1, 0x67, 0x42, 0xe0, 0x1f, 0xda, 0x05, 0x07, 0xe8}
						au = append(au, 0, 0, 0, 1, 0x68, 0xce, 0x3c, 0x80)
						au = append(au, sei.Build(sei.Stamp{Seq: seq, TsMonoNs: tsFor(seq), Kind: 0})...)
						au = append(au, 0, 0, 0, 1, 0x65, 0x88, 0x84, 0x00, 0x10, 0xff)
						_ = tr.WriteSample(media.Sample{Data: au, Duration: 33 * time.Millisecond})
					}
				}()
			case "candidate":
				if pc != nil {
					addCand(pc, e.Data)
				}
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Uçtan uca P1: sahte drone -> proxy(rtcrelay) -> sahte RALPH. Video RTP aynen geçmeli,
// SEI damgası (seq, ts_mono_ns) uçtan uca özdeş kalmalı.
func TestRelayEndToEndSEIIdentical(t *testing.T) {
	drone := fakeDrone(t)
	rl := &camws.Relay{
		Drone: strings.TrimPrefix(drone.URL, "http://"),
		NewHandler: func(s *camws.Session) camws.Handler {
			h, err := rtcrelay.New(s, "127.0.0.1")
			if err != nil {
				t.Fatal(err)
			}
			return h
		},
	}
	px := httptest.NewServer(rl)
	defer px.Close()

	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(px.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ws := &safeWS{c: c}

	api := newAPI(t)
	pc, _ := api.NewPeerConnection(webrtc.Configuration{})
	defer pc.Close()
	pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			ws.send("candidate", candMsg(c))
		}
	})

	stamps := make(chan sei.Stamp, 64)
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		var pk codecs.H264Packet
		var au []byte
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			out, err := pk.Unmarshal(p.Payload)
			if err == nil {
				au = append(au, out...)
			}
			if p.Marker {
				if st, ok := sei.Parse(au); ok {
					select {
					case stamps <- st:
					default:
					}
				}
				au = nil
			}
		}
	})
	_ = rtp.Header{}

	// RALPH offerer: offer gönder, answer gelince uygula (aday/status mesajlarını da işle)
	off, _ := pc.CreateOffer(nil)
	pc.SetLocalDescription(off)
	ws.send("offer", map[string]any{"sdp": off.SDP})
	go func() {
		for {
			var e wsEnv
			if err := c.ReadJSON(&e); err != nil {
				return
			}
			switch e.Type {
			case "answer":
				var d struct{ SDP string }
				json.Unmarshal(e.Data, &d)
				if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: d.SDP}); err != nil {
					t.Errorf("ralph answer: %v", err)
				}
			case "candidate":
				addCand(pc, e.Data)
			}
		}
	}()

	deadline := time.After(15 * time.Second)
	got := 0
	for got < 5 {
		select {
		case st := <-stamps:
			if st.TsMonoNs != tsFor(st.Seq) || st.Kind != 0 {
				t.Fatalf("SEI değişti: %+v", st)
			}
			got++
		case <-deadline:
			t.Fatalf("RALPH %d kare aldı (bağlantı/akış kurulamadı)", got)
		}
	}
}
