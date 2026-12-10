//go:build !pion

package main

import "sky/tools/ar-proxy/internal/camws"

// pion'suz derlemede camera-service signaling aynen iletilir (medya drone<->RALPH doğrudan akar).
func newCameraHandler(*camws.Relay, string) camws.Handler { return nil }
