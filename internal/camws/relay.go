// Package camws: /ws/ext WebSocket köprüsü (RALPH <-> drone).
//
// Her RALPH bağlantısı için drone'a AYRI bir bağlantı açılır (1:1 oturum). RALPH'ın istek başlıkları
// (x-fm-session, mvc-caller, Authorization, Cookie ...) ve alt protokolü drone'a taşınır; drone'un ilk
// mesajları da oturum kurulduğu anda RALPH'a gider (kaybolmaz).
//
// extension=="camera-service" dışındaki her mesaj OLDUĞU GİBİ (aynı mesaj tipi, aynı bayt) iletilir.
// camera-service (WebRTC signaling) mesajları Handler'a verilir; Handler tüketmezse (false) yine aynen iletilir.
package camws

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

type Envelope struct {
	Extension string          `json:"extension"`
	Type      string          `json:"type"`
	Data      json.RawMessage `json:"data"`
}

// Handler bir oturumun camera-service signaling'ini üstlenir (örn. WebRTC relay).
// true = mesajı ben tükettim (iletme); false = aynen ilet.
type Handler interface {
	OnDrone(env Envelope) bool
	OnRalph(env Envelope) bool
	Close()
}

type conn struct {
	c  *websocket.Conn
	mu sync.Mutex
}

func (c *conn) write(mt int, b []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return c.c.WriteMessage(mt, b)
}

// Session bir RALPH bağlantısı ile ona eşlik eden drone bağlantısıdır.
type Session struct {
	Header http.Header // RALPH'ın el sıkışma başlıkları (salt okunur)

	ralph, drone *conn
	streaming    atomic.Bool
	owner        *Relay
}

func (s *Session) send(c *conn, env any) error {
	b, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return c.write(websocket.TextMessage, b)
}

func (s *Session) SendToDrone(env any) error { return s.send(s.drone, env) }
func (s *Session) SendToRalph(env any) error { return s.send(s.ralph, env) }

func (s *Session) setStreaming(v bool) {
	if s.streaming.Swap(v) != v {
		if v {
			s.owner.Streaming.Add(1)
		} else {
			s.owner.Streaming.Add(-1)
		}
	}
}

type Relay struct {
	Drone string // host:port
	// NewHandler her oturum için signaling işleyicisi üretir; nil ya da nil dönerse saf aktarım.
	NewHandler func(s *Session) Handler

	Sessions  atomic.Int64 // açık RALPH oturumu
	Streaming atomic.Int64 // drone'u "streaming" bildiren oturum
}

var up = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

// El sıkışmaya ait ya da hop-by-hop başlıklar drone'a taşınmaz (gorilla kendisi yazar).
var skipHeader = map[string]bool{
	"Upgrade": true, "Connection": true, "Host": true, "Content-Length": true,
	"Sec-Websocket-Key": true, "Sec-Websocket-Version": true, "Sec-Websocket-Extensions": true,
	"Sec-Websocket-Protocol": true, "Sec-Websocket-Accept": true,
}

func forwardHeader(in http.Header) http.Header {
	out := http.Header{}
	for k, vv := range in {
		if skipHeader[http.CanonicalHeaderKey(k)] {
			continue
		}
		out[k] = append([]string(nil), vv...)
	}
	return out
}

var cameraMarker = []byte("camera-service")

// peek yalnızca camera-service zarfını ayrıştırır; diğer mesajlar için JSON'a hiç dokunmaz.
func peek(mt int, raw []byte) (Envelope, bool) {
	var e Envelope
	if mt != websocket.TextMessage || !bytes.Contains(raw, cameraMarker) {
		return e, false
	}
	if json.Unmarshal(raw, &e) != nil || e.Extension != "camera-service" {
		return e, false
	}
	return e, true
}

// ServeHTTP RALPH'ın /ws/ext bağlantısını kabul eder ve drone'a eşlik eden bağlantıyı açar.
func (r *Relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second, Subprotocols: websocket.Subprotocols(req)}
	dws, resp, err := d.DialContext(req.Context(), "ws://"+r.Drone+"/ws/ext", forwardHeader(req.Header))
	if err != nil {
		code := http.StatusBadGateway
		if resp != nil {
			code = resp.StatusCode // drone reddettiyse aynı kodu ilet (örn. 401/403)
		}
		http.Error(w, "drone /ws/ext: "+err.Error(), code)
		return
	}
	var rh http.Header
	if p := dws.Subprotocol(); p != "" {
		rh = http.Header{"Sec-Websocket-Protocol": {p}}
	}
	rws, err := up.Upgrade(w, req, rh)
	if err != nil {
		dws.Close()
		return
	}

	s := &Session{Header: req.Header, ralph: &conn{c: rws}, drone: &conn{c: dws}, owner: r}
	var h Handler
	if r.NewHandler != nil {
		h = r.NewHandler(s)
	}
	r.Sessions.Add(1)
	log.Printf("[ws] oturum açıldı: RALPH %s <-> drone %s", req.RemoteAddr, r.Drone)

	done := make(chan struct{}, 2)
	go func() { pump(s, s.drone, s.ralph, true, h); done <- struct{}{} }()  // drone -> ralph
	go func() { pump(s, s.ralph, s.drone, false, h); done <- struct{}{} }() // ralph -> drone
	<-done
	// bir taraf kapandı: ikisini de kapat, diğer pompa da çıksın
	rws.Close()
	dws.Close()
	<-done
	if h != nil {
		h.Close()
	}
	s.setStreaming(false)
	r.Sessions.Add(-1)
	log.Printf("[ws] oturum kapandı: RALPH %s", req.RemoteAddr)
}

// pump from'dan okur, to'ya yazar. fromDrone: from drone mu (status izleme + OnDrone).
func pump(s *Session, from, to *conn, fromDrone bool, h Handler) {
	for {
		mt, raw, err := from.c.ReadMessage()
		if err != nil {
			var ce *websocket.CloseError
			if errors.As(err, &ce) { // kapanış kodunu karşı tarafa taşı
				_ = to.c.WriteControl(websocket.CloseMessage,
					websocket.FormatCloseMessage(ce.Code, ce.Text), time.Now().Add(time.Second))
			}
			return
		}
		if env, ok := peek(mt, raw); ok {
			if fromDrone && env.Type == "status" {
				var st struct{ Streaming, Restarting bool }
				_ = json.Unmarshal(env.Data, &st)
				s.setStreaming(st.Streaming && !st.Restarting)
			}
			if h != nil {
				consumed := false
				if fromDrone {
					consumed = h.OnDrone(env)
				} else {
					consumed = h.OnRalph(env)
				}
				if consumed {
					continue
				}
			}
		}
		if to.write(mt, raw) != nil {
			return
		}
	}
}
