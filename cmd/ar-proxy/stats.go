package main

import "sync/atomic"

// Drone'dan gelen video sayaçları (/status). pion'suz derlemede artmaz (medya proxy'den geçmez).
var videoAUs, seiAUs atomic.Uint64
