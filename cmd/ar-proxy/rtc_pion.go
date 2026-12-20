//go:build pion

package main

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"sky/tools/ar-proxy/internal/arworker"
	"sky/tools/ar-proxy/internal/camws"
	"sky/tools/ar-proxy/internal/config"
	"sky/tools/ar-proxy/internal/dronepose"
	"sky/tools/ar-proxy/internal/recorder"
	"sky/tools/ar-proxy/internal/rtcrelay"
	"sky/tools/ar-proxy/internal/sei"
)

var procStats = rtcrelay.NewProcStats()

func procSnapshot() any { return procStats.Snapshot() }

// workerDialer AR_WORKER ayarlıysa her RALPH oturumu için worker'a bağlanan işlevi üretir (yoksa nil: P1 saf aktarım).
// Worker her bağlantıda bağımsız bir oturum (kendi decoder/encoder/poz filtresi) açar.
func workerDialer(cfg config.Config) func(arworker.Handlers) (*arworker.Client, error) {
	if cfg.Worker == "" {
		return nil
	}
	network, addr := "unix", cfg.Worker
	if strings.HasPrefix(addr, "tcp:") {
		network, addr = "tcp", strings.TrimPrefix(addr, "tcp:")
	}
	hello := arworker.Hello{FPS: cfg.FPS, BitrateKbps: cfg.EncKbps, GOP: cfg.EncGOP} // Width/Height 0: akıştan (SPS)
	if b, err := os.ReadFile(cfg.SceneCfg); err == nil && json.Valid(b) {
		hello.Scene = b
	}
	log.Printf("AR worker hattı AÇIK: %s %s (bağlanamazsa saf aktarım sürer)", network, addr)
	return func(h arworker.Handlers) (*arworker.Client, error) {
		return arworker.Dial(network, addr, hello, h, 2*time.Second)
	}
}

// newCameraHandlers her RALPH oturumu için ayrı bir WebRTC rölesi üretir. Drone'dan gelen video
// (RTP aynen aktarılırken) ayrıca access unit olarak recorder'a yazılır: video.h264 (SPS/PPS/SEI görmek
// ve P0 için gerçek görüntü). Aynı anda birden çok RALPH oturumu varsa akışlar aynı dosyada karışır.
// Worker açıksa işlenmiş (araçlı) video video_ar.h264'e, kare başına poz "pose" olayı olarak kaydedilir.
func newCameraHandlers(cfg config.Config, rec *recorder.Recorder) func(*camws.Session) camws.Handler {
	host, _, err := net.SplitHostPort(cfg.Drone)
	if err != nil {
		host = cfg.Drone
	}
	dial := workerDialer(cfg)
	var tsrc rtcrelay.TelemetrySource
	if cfg.Anchor && dial != nil {
		hdr := http.Header{}
		for _, kv := range cfg.ProbeHeaders {
			if k, v, ok := strings.Cut(kv, "="); ok {
				hdr.Set(strings.TrimSpace(k), strings.TrimSpace(v))
			}
		}
		tsrc = dronepose.NewClient(cfg.Drone, hdr)
		log.Printf("dünyaya çapalama AÇIK: her kare için drone durumu worker'a iletilir (worker'da AR_ANCHOR=1 de olmalı)")
	}
	return func(s *camws.Session) camws.Handler {
		r, err := rtcrelay.New(s, host)
		if err != nil {
			log.Printf("rtcrelay: %v (oturum saf aktarımla devam eder)", err)
			return nil
		}
		r.Stats = relayStats
		r.OnAU = func(au []byte) {
			videoAUs.Add(1)
			if st, ok := sei.Parse(au); ok {
				seiAUs.Add(1)
				now := time.Now()
				relayStats.SEI(now, st.TsMonoNs)
				if telem != nil {
					telem.Submit(st.Seq, st.TsMonoNs)
				}
				if ms, ok := captureAgeMs(st.TsMonoNs, now); ok {
					relayStats.CaptureIn(ms)
				}
			}
			rec.Video(au) // asla bloklanmaz; kuyruk taşarsa rec_video_dropped artar
		}
		r.OnEvent = rec.Event
		if dial != nil {
			r.DialWorker, r.ProcStats, r.Telemetry = dial, procStats, tsrc
			r.OnProcessed = func(o arworker.AUOut, au []byte, in sei.Stamp) {
				rec.VideoAR(au)
				ev := map[string]any{"seq": in.Seq, "ts_mono_ns": in.TsMonoNs, "rtp_ts": o.RTPTS, "key": o.Key(), "pose": o.Pose}
				if ms, ok := captureAgeMs(in.TsMonoNs, time.Now()); ok {
					relayStats.CaptureOut(ms)
					ev["cap_to_out_ms"] = ms
				}
				rec.Event("pose", ev)
			}
		}
		return r
	}
}
