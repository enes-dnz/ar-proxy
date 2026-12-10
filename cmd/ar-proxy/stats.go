package main

import (
	"sync/atomic"

	"sky/tools/ar-proxy/internal/latency"
)

// Drone'dan gelen video sayaçları (/status). pion'suz derlemede artmaz (medya proxy'den geçmez).
var videoAUs, seiAUs atomic.Uint64

// relayStats röle (P1) gecikme/kayıp ölçümü; /status içinde "relay" altında yayınlanır.
var relayStats = latency.New()
