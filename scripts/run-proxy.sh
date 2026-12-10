#!/usr/bin/env bash
# Proxy'yi DOĞRU etiketle (-tags pion) derler ve sahte AP'deki drone adresinde (:80) çalıştırır.
# Etiket unutulursa medya proxy'yi atlayıp drone'dan RALPH'a doğrudan akar; bu script bunu önler.
#   scripts/run-proxy.sh
# Ortam: AR_DRONE (gerçek drone, varsayılan 192.168.2.10:80)  AR_LISTEN (varsayılan :80)  AR_REC_DIR  AR_SCENE
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

export AR_DRONE=${AR_DRONE:-192.168.2.10:80}
export AR_LISTEN=${AR_LISTEN:-:80}

go build -tags pion -o ar-proxy ./cmd/ar-proxy

# 1024 altı port için yetenek ver (her derlemede dosya yenilendiği için her seferinde gerekir).
port=${AR_LISTEN##*:}
if [[ $port =~ ^[0-9]+$ && $port -lt 1024 ]]; then
	if ! getcap ar-proxy | grep -q cap_net_bind_service; then
		sudo setcap cap_net_bind_service=+ep ./ar-proxy
	fi
fi

[[ -f scene.json ]] || { cp scene.example.json scene.json && echo "[run-proxy] scene.json örnekten oluşturuldu (sahaya göre düzenle)"; }

echo "[run-proxy] dinliyor $AR_LISTEN -> drone $AR_DRONE"
exec ./ar-proxy
