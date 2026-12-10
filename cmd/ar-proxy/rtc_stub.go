//go:build !pion

package main

import (
	"sky/tools/ar-proxy/internal/camws"
	"sky/tools/ar-proxy/internal/recorder"
)

// pion'suz derlemede camera-service signaling aynen iletilir (medya drone<->RALPH doğrudan akar).
func newCameraHandlers(string, *recorder.Recorder) func(*camws.Session) camws.Handler { return nil }
