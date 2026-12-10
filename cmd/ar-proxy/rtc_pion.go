//go:build pion

package main

import (
	"log"
	"net"

	"sky/tools/ar-proxy/internal/camws"
	"sky/tools/ar-proxy/internal/rtcrelay"
)

// newCameraHandlers her RALPH oturumu için ayrı bir WebRTC rölesi üretir.
func newCameraHandlers(droneAddr string) func(*camws.Session) camws.Handler {
	host, _, err := net.SplitHostPort(droneAddr)
	if err != nil {
		host = droneAddr
	}
	return func(s *camws.Session) camws.Handler {
		r, err := rtcrelay.New(s, host)
		if err != nil {
			log.Printf("rtcrelay: %v (oturum saf aktarımla devam eder)", err)
			return nil
		}
		return r
	}
}
