package config

import (
	"os"
	"strconv"
	"strings"
)

// atoi0 0'a izin verir ("kapalı").
func atoi0(v string, d int) int {
	if n, err := strconv.Atoi(v); err == nil && n >= 0 {
		return n
	}
	return d
}

func atoi(v string, d int) int {
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return n
	}
	return d
}

type Config struct {
	Listen   string   // GCS'in bağlandığı adres (drone portu 80'in yerine geçer)
	Drone    string   // host:port, gerçek drone (mos-proxy :80)
	RecDir   string   // truth kayıtları (Recorder)
	Status   string   // yerel durum/sağlık adresi (tarayıcı dashboard'u DEĞİL)
	SceneCfg string   // sahne tanımı (surveyed tag'ler, araç, anchor)
	Tap      []string // yanıtları events.jsonl'e yazılacak RPC yol alt dizgileri (AR_TAP, virgüllü)

	// P2 worker hattı. Worker == "" ise kapalı (P1 saf aktarım).
	Worker  string // unix soket yolu, ya da "tcp:host:port" (AR_WORKER)
	EncKbps int    // worker encoder bitrate'i (AR_ENC_KBPS)
	EncGOP  int    // worker encoder IDR aralığı, kare (AR_ENC_GOP)
	FPS     int    // beklenen kare hızı (AR_FPS)

	// Saat ofseti sondası (GetSyncData). ClockSyncS == 0 ise kapalı.
	ClockSyncS   int      // sonda aralığı, sn (AR_CLOCKSYNC_S, varsayılan 2; 0 = kapalı)
	Anchor       bool     // AR_ANCHOR=1: dünyaya çapalama: her AU'ya drone durumu eklenir, worker marker yokken odometriden poz üretir (docs/ANCHOR.md)
	Telemetry    bool     // AR_TELEMETRY=1: her kare için drone durumunu (GetSyncData) kaydet (docs/ANCHOR.md)
	ProbeHeaders []string // "ad=değer" (AR_PROBE_HEADERS): drone gRPC kimlik başlıkları gerekiyorsa (x-fm-session, mvc-caller...)
}

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func Load() Config {
	return Config{
		Listen:   env("AR_LISTEN", ":80"),
		Drone:    env("AR_DRONE", "10.0.2.100:80"),
		RecDir:   env("AR_REC_DIR", "./rec"),
		Status:   env("AR_STATUS", "127.0.0.1:9090"),
		SceneCfg: env("AR_SCENE", "./scene.json"),
		Tap:      split(env("AR_TAP", "GetStreamQuality,GetStatus")),

		Worker:  env("AR_WORKER", ""),
		EncKbps: atoi(env("AR_ENC_KBPS", "1500"), 1500),
		EncGOP:  atoi(env("AR_ENC_GOP", "25"), 25),
		FPS:     atoi(env("AR_FPS", "25"), 25),

		ClockSyncS:   atoi0(env("AR_CLOCKSYNC_S", "2"), 2),
		ProbeHeaders: split(env("AR_PROBE_HEADERS", "")),
		Telemetry:    env("AR_TELEMETRY", "0") == "1",
		Anchor:       env("AR_ANCHOR", "0") == "1",
	}
}

func split(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
