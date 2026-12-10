package config

import (
	"os"
	"strconv"
	"strings"
)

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
