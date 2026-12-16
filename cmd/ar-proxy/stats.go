package main

import (
	"sync/atomic"
	"time"

	"sky/tools/ar-proxy/internal/clocksync"
	"sky/tools/ar-proxy/internal/dronepose"
	"sky/tools/ar-proxy/internal/latency"
)

// Drone'dan gelen video sayaçları (/status). pion'suz derlemede artmaz (medya proxy'den geçmez).
var videoAUs, seiAUs atomic.Uint64

// relayStats röle (P1) gecikme/kayıp ölçümü; /status içinde "relay" altında yayınlanır.
var relayStats = latency.New()

// telem (AR_TELEMETRY=1): her video karesi için drone durumunu kayda yazar; nil ise kapalı (Submit nil güvenli değil: önce kontrol et).
var telem *dronepose.Recorder

// clk drone CLOCK_MONOTONIC ekseni <-> bu süreç ofseti (GetSyncData sondası, bkz. internal/clocksync).
var clk = &clocksync.Estimator{}

// captureAgeMs SEI ts_mono_ns'li bir karenin şu ana kadarki yaşı (ms). Ofset yoksa ok=false.
func captureAgeMs(tsMonoNs int64, now time.Time) (float64, bool) {
	at := clocksync.Local(now)
	loc, _, ok := clk.CaptureLocal(tsMonoNs, at)
	if !ok {
		return 0, false
	}
	return float64(at-loc) / 1e6, true
}
