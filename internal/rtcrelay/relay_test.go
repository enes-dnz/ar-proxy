//go:build pion

package rtcrelay_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"

	"sky/tools/ar-proxy/internal/camws"
	"sky/tools/ar-proxy/internal/latency"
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

// droneAU (opsiyonel): sahte drone'un k. karesi için gerçek H.264 AU'su (SEI'siz). nil ise sahte NAL'lar.
// ralphOnAU (opsiyonel): sahte RALPH'ın aldığı her tam AU. Yalnızca gerçek-codec testleri ayarlar (seri koşar).
var (
	droneAU   func(seq uint32) []byte
	ralphOnAU func([]byte)
)

// Sahte drone: WebSocket'e bağlanınca "streaming" bildirir, proxy'nin offer'ına cevap verir,
// sonra her karesine MVC SEI damgası koyarak H.264 akıtır.
func fakeDrone(t *testing.T, repeatStatus bool, offers *atomic.Int32) *httptest.Server {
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
		if repeatStatus { // gerçek drone status'u tekrar gönderebilir
			go func() {
				for {
					select {
					case <-stop:
						return
					case <-time.After(150 * time.Millisecond):
						ws.send("status", map[string]any{"streaming": true, "restarting": false})
					}
				}
			}()
		}
		for {
			var e wsEnv
			if err := c.ReadJSON(&e); err != nil {
				return
			}
			switch e.Type {
			case "offer":
				offers.Add(1)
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
						var au []byte
						if droneAU != nil {
							au = sei.Inject(droneAU(seq), sei.Stamp{Seq: seq, TsMonoNs: tsFor(seq), Kind: 0})
						} else {
							au = []byte{0, 0, 0, 1, 0x67, 0x42, 0xe0, 0x1f, 0xda, 0x05, 0x07, 0xe8}
							au = append(au, 0, 0, 0, 1, 0x68, 0xce, 0x3c, 0x80)
							au = append(au, sei.Build(sei.Stamp{Seq: seq, TsMonoNs: tsFor(seq), Kind: 0})...)
							au = append(au, 0, 0, 0, 1, 0x65, 0x88, 0x84, 0x00, 0x10, 0xff)
						}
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

// ralphClient gerçek RALPH'ın (CameraServiceSignalingChannel + WebRtcClient) davranışını taklit eder:
// offerer'dır; drone'dan "status streaming=true && !restarting" görmeden offer GÖNDERMEZ;
// reconnect'te yeni PeerConnection ile aynı WebSocket üzerinden YENİDEN offer verir.
type ralphClient struct {
	t      *testing.T
	ws     *safeWS
	c      *websocket.Conn
	api    *webrtc.API
	stamps chan sei.Stamp

	mu      sync.Mutex
	pc      *webrtc.PeerConnection
	offered bool
}

func newRalph(t *testing.T, proxyURL string) *ralphClient {
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(proxyURL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	r := &ralphClient{t: t, ws: &safeWS{c: c}, c: c, api: newAPI(t), stamps: make(chan sei.Stamp, 256)}
	t.Cleanup(func() {
		c.Close()
		r.mu.Lock()
		if r.pc != nil {
			r.pc.Close()
		}
		r.mu.Unlock()
	})
	go r.readLoop()
	return r
}

func (r *ralphClient) offer() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pc != nil {
		r.pc.Close()
	}
	pc, _ := r.api.NewPeerConnection(webrtc.Configuration{})
	r.pc = pc
	pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			r.ws.send("candidate", candMsg(c))
		}
	})
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		var pk codecs.H264Packet
		var au []byte
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			if out, err := pk.Unmarshal(p.Payload); err == nil {
				au = append(au, out...)
			}
			if p.Marker {
				if ralphOnAU != nil {
					ralphOnAU(append([]byte(nil), au...))
				}
				if st, ok := sei.Parse(au); ok {
					select {
					case r.stamps <- st:
					default:
					}
				}
				au = nil
			}
		}
	})
	off, _ := pc.CreateOffer(nil)
	pc.SetLocalDescription(off)
	r.ws.send("offer", map[string]any{"sdp": off.SDP})
}

func (r *ralphClient) readLoop() {
	signalled := false
	for {
		var e wsEnv
		if err := r.c.ReadJSON(&e); err != nil {
			return
		}
		switch e.Type {
		case "status":
			var st struct{ Streaming, Restarting bool }
			json.Unmarshal(e.Data, &st)
			if st.Streaming && !st.Restarting && !signalled {
				signalled = true
				r.offer() // onOpen() -> maybeStartNegotiation()
			} else if !(st.Streaming && !st.Restarting) {
				signalled = false
			}
		case "answer":
			var d struct{ SDP string }
			json.Unmarshal(e.Data, &d)
			r.mu.Lock()
			pc := r.pc
			r.mu.Unlock()
			if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: d.SDP}); err != nil {
				r.t.Errorf("ralph answer: %v", err)
			}
		case "candidate":
			r.mu.Lock()
			pc := r.pc
			r.mu.Unlock()
			if pc != nil {
				addCand(pc, e.Data)
			}
		}
	}
}

func (r *ralphClient) expectFrames(n int) {
	r.t.Helper()
	deadline := time.After(15 * time.Second)
	// kuyruktaki eski kareleri at, yeni akıştan say
	for len(r.stamps) > 0 {
		<-r.stamps
	}
	for got := 0; got < n; {
		select {
		case st := <-r.stamps:
			if st.TsMonoNs != tsFor(st.Seq) || st.Kind != 0 {
				r.t.Fatalf("SEI değişti: %+v", st)
			}
			got++
		case <-deadline:
			r.t.Fatalf("RALPH %d/%d kare aldı (bağlantı/akış kurulamadı)", got, n)
		}
	}
}

// testStats: ölçüm testi için; nil ise röle ölçüm yapmaz.
var testStats *latency.Stats

func newProxy(t *testing.T) *httptest.Server {
	return newProxyOpts(t, false, new(atomic.Int32), nil, nil)
}

func newProxyOpts(t *testing.T, repeatStatus bool, offers *atomic.Int32, onAU func([]byte), onEvent func(string, any)) *httptest.Server {
	drone := fakeDrone(t, repeatStatus, offers)
	rl := &camws.Relay{
		Drone: strings.TrimPrefix(drone.URL, "http://"),
		NewHandler: func(s *camws.Session) camws.Handler {
			h, err := rtcrelay.New(s, "127.0.0.1")
			if err != nil {
				t.Fatal(err)
			}
			h.OnAU, h.OnEvent = onAU, onEvent
			h.Stats = testStats
			return h
		},
	}
	px := httptest.NewServer(rl)
	t.Cleanup(px.Close)
	return px
}

// Uçtan uca P1: sahte drone -> proxy(rtcrelay) -> gerçekçi sahte RALPH. Video RTP aynen geçmeli,
// SEI damgası (seq, ts_mono_ns) uçtan uca özdeş kalmalı.
func TestRelayEndToEndSEIIdentical(t *testing.T) {
	r := newRalph(t, newProxy(t).URL)
	r.expectFrames(5)
}

// RALPH reconnect'i: yeni status gelmeden, aynı WebSocket üzerinde yeni PeerConnection ile yeniden offer.
func TestRelayRalphReOffer(t *testing.T) {
	r := newRalph(t, newProxy(t).URL)
	r.expectFrames(3)
	r.offer()
	r.expectFrames(3)
}

// Drone status'u tekrar gönderse bile drone ayağı yeniden kurulmamalı (tek offer), akış sürmeli.
func TestRelayRepeatedStatusKeepsDroneLeg(t *testing.T) {
	var offers atomic.Int32
	r := newRalph(t, newProxyOpts(t, true, &offers, nil, nil).URL)
	r.expectFrames(3)
	time.Sleep(1200 * time.Millisecond) // ~8 tekrar status
	r.expectFrames(5)
	if n := offers.Load(); n != 1 {
		t.Fatalf("drone'a %d offer gitti, 1 olmalıydı (status her seferinde ayağı yeniden kuruyor)", n)
	}
}

// OnAU: drone'dan gelen access unit'ler SEI ile birlikte kayda verilmeli; OnEvent codec/SDP tanılarını vermeli.
func TestRelayOnAUAndEvents(t *testing.T) {
	var mu sync.Mutex
	var aus, withSEI int
	kinds := map[string]bool{}
	px := newProxyOpts(t, false, new(atomic.Int32), func(au []byte) {
		mu.Lock()
		defer mu.Unlock()
		aus++
		if st, ok := sei.Parse(au); ok && st.TsMonoNs == tsFor(st.Seq) {
			withSEI++
		}
	}, func(kind string, _ any) {
		mu.Lock()
		kinds[kind] = true
		mu.Unlock()
	})
	r := newRalph(t, px.URL)
	r.expectFrames(5)
	mu.Lock()
	defer mu.Unlock()
	if aus < 5 || withSEI != aus {
		t.Fatalf("OnAU: %d AU, %d SEI'li (hepsi SEI'li olmalı)", aus, withSEI)
	}
	if !kinds["drone_track"] || !kinds["sdp"] {
		t.Fatalf("tanı olayları eksik: %v", kinds)
	}
}

// Ölçüm: akış sürerken paket/AU/SEI örnekleri toplanmalı ve değerler makul olmalı (loopback).
func TestRelayStats(t *testing.T) {
	testStats = latency.New()
	t.Cleanup(func() { testStats = nil })
	st := testStats
	px := newProxyOpts(t, false, new(atomic.Int32), func(au []byte) {
		if s, ok := sei.Parse(au); ok {
			st.SEI(time.Now(), s.TsMonoNs)
		}
	}, nil)
	r := newRalph(t, px.URL)
	r.expectFrames(8)
	snap := st.Snapshot()
	if snap.Pkts == 0 || snap.AUs < 8 {
		t.Fatalf("örnek yok: %+v", snap)
	}
	if snap.PktResidenceUs.N == 0 || snap.PktResidenceUs.P99 <= 0 || snap.PktResidenceUs.P99 > 50_000 {
		t.Fatalf("paket kalış süresi makul değil (loopback'te <50 ms olmalı): %+v", snap.PktResidenceUs)
	}
	if snap.OnAUUs.N == 0 || snap.AUIntervalMs.N == 0 || snap.OWDRelMs.N == 0 {
		t.Fatalf("OnAU/AU aralığı/SEI örneği yok: %+v", snap)
	}
	if snap.LostPkts != 0 {
		t.Fatalf("loopback'te kayıp olmamalı: %d", snap.LostPkts)
	}
}
