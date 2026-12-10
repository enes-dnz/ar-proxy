package camws

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// sahte drone: bağlanır bağlanmaz iki mesaj yollar, gelen ilk mesajı + başlıkları raporlar.
type fakeDrone struct {
	srv *httptest.Server
	got chan string
	hdr chan http.Header
}

func newFakeDrone(t *testing.T) *fakeDrone {
	d := &fakeDrone{got: make(chan string, 8), hdr: make(chan http.Header, 1)}
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.hdr <- r.Header.Clone()
		ws, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		ws.WriteMessage(websocket.TextMessage, []byte(`{"extension":"camera-service","type":"status","data":{"streaming":true}}`))
		ws.WriteMessage(websocket.TextMessage, []byte(`{"extension":"telemetry","x":1}`))
		for {
			_, m, err := ws.ReadMessage()
			if err != nil {
				return
			}
			d.got <- string(m)
		}
	}))
	t.Cleanup(d.srv.Close)
	return d
}

func addr(s *httptest.Server) string { return strings.TrimPrefix(s.URL, "http://") }

func dialProxy(t *testing.T, px *httptest.Server, h http.Header) *websocket.Conn {
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(px.URL, "http"), h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func read(t *testing.T, c *websocket.Conn) string {
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, m, err := c.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	return string(m)
}

// Saf aktarım: drone'un ilk mesajları (RALPH bağlanmadan önce gönderilmiş gibi) kaybolmaz, başlıklar taşınır,
// RALPH -> drone mesajı bayt bayt gelir, status izlenir.
func TestSessionPassthrough(t *testing.T) {
	d := newFakeDrone(t)
	rl := &Relay{Drone: addr(d.srv)}
	px := httptest.NewServer(rl)
	defer px.Close()

	c := dialProxy(t, px, http.Header{"X-Fm-Session": {"abc"}, "Mvc-Caller": {"ralph"}})

	if m := read(t, c); !strings.Contains(m, `"status"`) {
		t.Fatal(m)
	}
	if m := read(t, c); m != `{"extension":"telemetry","x":1}` {
		t.Fatal(m)
	}
	h := <-d.hdr
	if h.Get("X-Fm-Session") != "abc" || h.Get("Mvc-Caller") != "ralph" {
		t.Fatalf("başlıklar taşınmadı: %v", h)
	}
	if rl.Streaming.Load() != 1 || rl.Sessions.Load() != 1 {
		t.Fatalf("durum: streaming=%d sessions=%d", rl.Streaming.Load(), rl.Sessions.Load())
	}
	const cmd = `{"extension":"fm",  "cmd":"x"}` // boşluklar korunmalı
	c.WriteMessage(websocket.TextMessage, []byte(cmd))
	select {
	case m := <-d.got:
		if m != cmd {
			t.Fatal(m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("drone mesajı almadı")
	}
}

type fakeHandler struct {
	ralphSeen, droneSeen chan string
	closed               chan struct{}
}

func (f *fakeHandler) OnDrone(e Envelope) bool { f.droneSeen <- e.Type; return e.Type == "status" }
func (f *fakeHandler) OnRalph(e Envelope) bool { f.ralphSeen <- e.Type; return e.Type == "offer" }
func (f *fakeHandler) Close()                  { close(f.closed) }

// Handler yalnızca tükettiği mesajı keser; tüketmediği camera-service mesajı aynen akar.
func TestHandlerConsumesOnlyWhatItWants(t *testing.T) {
	d := newFakeDrone(t)
	fh := &fakeHandler{ralphSeen: make(chan string, 8), droneSeen: make(chan string, 8), closed: make(chan struct{})}
	rl := &Relay{Drone: addr(d.srv), NewHandler: func(*Session) Handler { return fh }}
	px := httptest.NewServer(rl)
	defer px.Close()
	c := dialProxy(t, px, nil)

	// drone status'u tüketildi: RALPH'a yalnızca telemetri gelir
	if m := read(t, c); m != `{"extension":"telemetry","x":1}` {
		t.Fatal(m)
	}
	c.WriteMessage(websocket.TextMessage, []byte(`{"extension":"camera-service","type":"offer","data":{}}`))
	c.WriteMessage(websocket.TextMessage, []byte(`{"extension":"camera-service","type":"set-bitrate","data":{"kbps":900}}`))
	select {
	case m := <-d.got:
		if !strings.Contains(m, "set-bitrate") {
			t.Fatalf("offer sızdı ya da yanlış mesaj: %s", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("tüketilmeyen camera-service mesajı iletilmedi")
	}
	select {
	case m := <-d.got:
		t.Fatalf("tüketilen offer drone'a gitti: %s", m)
	case <-time.After(200 * time.Millisecond):
	}
	c.Close()
	select {
	case <-fh.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("oturum kapanınca Handler.Close çağrılmadı")
	}
}

// Drone erişilemezse RALPH el sıkışması başarısız olur (sessiz kabul yok).
func TestDroneDownRejectsRalph(t *testing.T) {
	rl := &Relay{Drone: "127.0.0.1:1"}
	px := httptest.NewServer(rl)
	defer px.Close()
	_, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(px.URL, "http"), nil)
	if err == nil {
		t.Fatal("bağlantı kabul edildi")
	}
	if resp == nil || resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("beklenen 502, gelen %v", resp)
	}
}
