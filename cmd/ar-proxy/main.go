// ar-proxy: Sky Lite drone ile GCS (RALPH) arasına giren AR vekili. PLAN.md / INTERFACES.md ile uyumlu.
// Tek port: h2c gRPC + HTTP/1.1 REST + WebSocket(/ws/ext). Tarayıcı paneli YOK (istemci yerel gRPC uygulaması).
package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"sky/tools/ar-proxy/internal/camws"
	"sky/tools/ar-proxy/internal/clocksync"
	"sky/tools/ar-proxy/internal/config"
	"sky/tools/ar-proxy/internal/dronepose"
	"sky/tools/ar-proxy/internal/grpcproxy"
	"sky/tools/ar-proxy/internal/recorder"
	"sky/tools/ar-proxy/internal/scene"
)

func main() {
	cfg := config.Load()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	rec, err := recorder.Open(cfg.RecDir)
	if err != nil {
		log.Fatalf("recorder: %v", err)
	}
	defer rec.Close()
	log.Printf("kayıt: %s", rec.Dir())

	sc, err := scene.Load(cfg.SceneCfg)
	if err != nil {
		log.Printf("sahne yüklenemedi (%v): boş sahne, araç yok", err)
		sc = scene.New()
	}
	rec.Event("scene", map[string]any{"tags": sc.Tags, "car": sc.Car, "anchors": sc.AnchorsField()})

	if cfg.ClockSyncS > 0 {
		hdr := http.Header{}
		for _, kv := range cfg.ProbeHeaders {
			if k, v, ok := strings.Cut(kv, "="); ok {
				hdr.Set(strings.TrimSpace(k), strings.TrimSpace(v))
			}
		}
		pr := &clocksync.Prober{Drone: cfg.Drone, Header: hdr, Est: clk, Interval: time.Duration(cfg.ClockSyncS) * time.Second, Log: log.Printf}
		go pr.Run(ctx)
		go func() { // kayıt: çevrimdışı hizalama için ofset izi
			t := time.NewTicker(10 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if sn := clk.Snapshot(); sn["synced"] == true {
						rec.Event("clock", sn)
					}
				}
			}
		}()
		log.Printf("saat ofseti sondası AÇIK (GetSyncData, %d sn)", cfg.ClockSyncS)
	}

	if cfg.Telemetry {
		hdr := http.Header{}
		for _, kv := range cfg.ProbeHeaders {
			if k, v, ok := strings.Cut(kv, "="); ok {
				hdr.Set(strings.TrimSpace(k), strings.TrimSpace(v))
			}
		}
		telem = dronepose.NewRecorder(dronepose.NewClient(cfg.Drone, hdr), func(kind string, v map[string]any) { rec.Event(kind, v) }, log.Printf)
		go telem.Run(ctx)
		log.Printf("telemetri kaydı AÇIK: her kare için GetSyncData -> events.jsonl \"telemetry\" (docs/ANCHOR.md)")
	}

	grpc := grpcproxy.New(cfg.Drone, rec)
	grpc.RecordResponses = cfg.Tap

	relay := &camws.Relay{Drone: cfg.Drone, NewHandler: newCameraHandlers(cfg, rec)}

	mux := http.NewServeMux()
	mux.Handle("/ws/ext", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			relay.ServeHTTP(w, r)
			return
		}
		grpc.ServeHTTP(w, r)
	}))
	mux.Handle("/", grpc)

	srv := &http.Server{Addr: cfg.Listen, Handler: mux, Protocols: new(http.Protocols)}
	srv.Protocols.SetHTTP1(true)
	srv.Protocols.SetUnencryptedHTTP2(true)

	go func() { // yerel durum ucu (dashboard değil)
		m := http.NewServeMux()
		m.HandleFunc("/status", func(w http.ResponseWriter, _ *http.Request) {
			enc := json.NewEncoder(w)
			enc.SetIndent("", "  ")
			enc.Encode(map[string]any{
				"drone": cfg.Drone, "grpc_active": grpc.Active.Load(), "requests": grpc.Requests.Load(),
				"ws_sessions": relay.Sessions.Load(), "drone_streaming_sessions": relay.Streaming.Load(),
				"video_aus": videoAUs.Load(), "video_aus_with_sei": seiAUs.Load(),
				"rec_video_dropped": rec.VideoDropped(), "rec_event_dropped": rec.EventDropped(),
				"relay": relayStats.Snapshot(), "worker": procSnapshot(), "clock": clk.Snapshot(), "telemetry": telem.Snapshot(),
				"rec_video_ar_dropped": rec.VideoARDropped(),
			})
		})
		log.Println(http.ListenAndServe(cfg.Status, m))
	}()

	go func() {
		<-ctx.Done()
		sh, c := context.WithTimeout(context.Background(), 3*time.Second)
		defer c()
		srv.Shutdown(sh)
	}()
	log.Printf("dinleniyor %s -> drone %s", cfg.Listen, cfg.Drone)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
