// Package camws: /ws/ext WebSocket köprüsü (RALPH <-> drone).
// extension=="camera-service" dışındaki her mesaj OLDUĞU GİBİ (aynı mesaj tipi, aynı bayt) iletilir.
// camera-service (WebRTC signaling) mesajları Handler'a verilir; Handler ilgilenmezse (false) yine aynen iletilir.
package camws

import (
	"context"
	"encoding/json"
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

// Handler camera-service signaling'ini üstlenir (örn. WebRTC relay). true = mesajı ben tükettim.
type Handler interface {
	OnDrone(env Envelope) bool
	OnRalph(env Envelope) bool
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

type Relay struct {
	Drone   string // host:port
	Handler Handler

	mu    sync.RWMutex
	drone *conn
	ralph *conn

	DroneStreaming atomic.Bool
}

var up = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

func (r *Relay) get() (d, a *conn) { r.mu.RLock(); defer r.mu.RUnlock(); return r.drone, r.ralph }

func (r *Relay) SendToDrone(env any) error { return r.sendJSON(true, env) }
func (r *Relay) SendToRalph(env any) error { return r.sendJSON(false, env) }

func (r *Relay) sendJSON(toDrone bool, env any) error {
	b, err := json.Marshal(env)
	if err != nil {
		return err
	}
	d, a := r.get()
	c := a
	if toDrone {
		c = d
	}
	if c == nil {
		return websocket.ErrCloseSent
	}
	return c.write(websocket.TextMessage, b)
}

func (r *Relay) peek(raw []byte) (Envelope, bool) {
	var e Envelope
	if json.Unmarshal(raw, &e) != nil || e.Extension != "camera-service" {
		return e, false
	}
	return e, true
}

// ServeHTTP RALPH'ın /ws/ext bağlantısını kabul eder.
func (r *Relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	ws, err := up.Upgrade(w, req, nil)
	if err != nil {
		return
	}
	c := &conn{c: ws}
	r.mu.Lock()
	if r.ralph != nil {
		r.ralph.c.Close()
	}
	r.ralph = c
	r.mu.Unlock()
	log.Printf("[ws] RALPH bağlandı")
	defer func() {
		r.mu.Lock()
		if r.ralph == c {
			r.ralph = nil
		}
		r.mu.Unlock()
		ws.Close()
		log.Printf("[ws] RALPH ayrıldı")
	}()
	for {
		mt, raw, err := ws.ReadMessage()
		if err != nil {
			return
		}
		if env, ok := r.peek(raw); ok && r.Handler != nil && r.Handler.OnRalph(env) {
			continue
		}
		if d, _ := r.get(); d != nil {
			_ = d.write(mt, raw)
		}
	}
}

// RunDrone drone'un /ws/ext'ine bağlanır; kopunca 2.5 sn'de bir yeniden dener.
func (r *Relay) RunDrone(ctx context.Context) {
	for ctx.Err() == nil {
		ws, _, err := websocket.DefaultDialer.DialContext(ctx, "ws://"+r.Drone+"/ws/ext", nil)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2500 * time.Millisecond):
			}
			continue
		}
		c := &conn{c: ws}
		r.mu.Lock()
		r.drone = c
		r.mu.Unlock()
		log.Printf("[ws] drone bağlandı: %s", r.Drone)

		for {
			mt, raw, err := ws.ReadMessage()
			if err != nil {
				break
			}
			if env, ok := r.peek(raw); ok {
				if env.Type == "status" {
					var s struct{ Streaming, Restarting bool }
					_ = json.Unmarshal(env.Data, &s)
					r.DroneStreaming.Store(s.Streaming && !s.Restarting)
				}
				if r.Handler != nil && r.Handler.OnDrone(env) {
					continue
				}
			}
			if _, a := r.get(); a != nil {
				_ = a.write(mt, raw)
			}
		}
		r.mu.Lock()
		if r.drone == c {
			r.drone = nil
		}
		r.mu.Unlock()
		r.DroneStreaming.Store(false)
		ws.Close()
	}
}
