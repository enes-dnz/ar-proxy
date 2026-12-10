//go:build pion

package main

import (
	"log"

	"sky/tools/ar-proxy/internal/camws"
	"sky/tools/ar-proxy/internal/rtcrelay"
)

func newCameraHandler(rl *camws.Relay, droneAddr string) camws.Handler {
	host := droneAddr
	for i := 0; i < len(droneAddr); i++ {
		if droneAddr[i] == ':' {
			host = droneAddr[:i]
			break
		}
	}
	r, err := rtcrelay.New(rl, host)
	if err != nil {
		log.Fatalf("rtcrelay: %v", err)
	}
	return r
}
