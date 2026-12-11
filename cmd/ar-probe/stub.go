//go:build !pion

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "ar-probe WebRTC gerektirir: go build -tags pion ./cmd/ar-probe")
	os.Exit(2)
}
