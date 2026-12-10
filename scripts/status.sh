#!/usr/bin/env bash
# /status özeti (RALPH bağlıyken video ve gecikme sayaçları).
#   scripts/status.sh        tek seferlik
#   scripts/status.sh -w     saniyede bir yenile
# AR_STATUS (varsayılan 127.0.0.1:9090)
set -euo pipefail
ADDR=${AR_STATUS:-127.0.0.1:9090}
command -v jq >/dev/null || { echo "jq gerekli (pacman -S jq)"; exit 1; }

show() {
	curl -s --max-time 2 "http://$ADDR/status" | jq -r '
		"oturum   ws=\(.ws_sessions) drone_video=\(.drone_streaming_sessions) grpc_aktif=\(.grpc_active) istek=\(.requests)",
		"video    AU=\(.video_aus) SEI_li=\(.video_aus_with_sei)  rtp_paket=\(.relay.pkts) kayip_paket=\(.relay.lost_pkts)",
		"kayıt    video_atilan=\(.rec_video_dropped) olay_atilan=\(.rec_event_dropped)",
		"paket    kalış µs   p50=\(.relay.pkt_residence_us.p50) p95=\(.relay.pkt_residence_us.p95) p99=\(.relay.pkt_residence_us.p99) max=\(.relay.pkt_residence_us.max)",
		"OnAU     süre µs    p50=\(.relay.on_au_us.p50) p95=\(.relay.on_au_us.p95) p99=\(.relay.on_au_us.p99) max=\(.relay.on_au_us.max)",
		"AU aralık ms        p50=\(.relay.au_interval_ms.p50) p95=\(.relay.au_interval_ms.p95) p99=\(.relay.au_interval_ms.p99) max=\(.relay.au_interval_ms.max)",
		"göreli gecikme ms   p50=\(.relay.owd_rel_ms.p50) p95=\(.relay.owd_rel_ms.p95) p99=\(.relay.owd_rel_ms.p99) max=\(.relay.owd_rel_ms.max)"'
}

if [[ ${1:-} == -w ]]; then
	while true; do clear; date +%T; show || echo "proxy'ye ulaşılamıyor ($ADDR)"; sleep 1; done
else
	show
fi
