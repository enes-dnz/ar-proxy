package config

import (
	"os"
	"strings"
)

type Config struct {
	Listen   string   // GCS'in bağlandığı adres (drone portu 80'in yerine geçer)
	Drone    string   // host:port, gerçek drone (mos-proxy :80)
	RecDir   string   // truth kayıtları (Recorder)
	Status   string   // yerel durum/sağlık adresi (tarayıcı dashboard'u DEĞİL)
	SceneCfg string   // sahne tanımı (surveyed tag'ler, araç, anchor)
	Tap      []string // yanıtları events.jsonl'e yazılacak RPC yol alt dizgileri (AR_TAP, virgüllü)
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
