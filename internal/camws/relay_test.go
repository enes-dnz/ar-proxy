package camws

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// RALPH -> proxy -> sahte drone: camera-service dışı mesaj bayt bayt iletilmeli,
// drone camera-service status'u DroneStreaming'i güncellemeli.
func TestRelayPassthrough(t *testing.T) {
	got := make(chan string, 4)
	drone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, _ := up.Upgrade(w, r, nil)
		ws.WriteMessage(websocket.TextMessage, []byte(`{"extension":"camera-service","type":"status","data":{"streaming":true}}`))
		ws.WriteMessage(websocket.TextMessage, []byte(`{"extension":"telemetry","x":1}`))
		_, m, _ := ws.ReadMessage()
		got <- string(m)
	}))
	defer drone.Close()

	rl := &Relay{Drone: strings.TrimPrefix(drone.URL, "http://")}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go rl.RunDrone(ctx)
	px := httptest.NewServer(rl)
	defer px.Close()

	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(px.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// camera-service dışı mesaj (drone->ralph) aynen gelmeli; camera-service (Handler yok) de aynen
	for i := 0; i < 2; i++ {
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, _, err := c.ReadMessage(); err != nil {
			t.Fatal(err)
		}
	}
	if !rl.DroneStreaming.Load() {
		t.Fatal("status izlenmedi")
	}
	c.WriteMessage(websocket.TextMessage, []byte(`{"extension":"fm","cmd":"x"}`))
	select {
	case m := <-got:
		if m != `{"extension":"fm","cmd":"x"}` {
			t.Fatal(m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("drone mesajı almadı")
	}
}
