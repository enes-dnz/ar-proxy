#!/usr/bin/env bash
# ap-up.sh'ı geri alır: hostapd/dnsmasq durur, internet wifi'ı (STA_IF) geri gelir. Tekrar çalıştırmak zararsız.
#   sudo scripts/ap-down.sh [--quiet]
# NO_RESTORE_STA=1 ile wifi'ı geri bağlamaz.
set -uo pipefail

AP_IF=${AP_IF:-ap0}
STA_IF=${STA_IF:-wlan0}
RUN_DIR=/run/ar-proxy
QUIET=
[[ ${1:-} == --quiet ]] && QUIET=1
say() { [[ -n $QUIET ]] || echo "[ap-down] $*"; }

if [[ $EUID -ne 0 ]]; then
	exec sudo -E "$0" "$@"
fi

stop_pid() { # pidfile adı
	local f=$RUN_DIR/$1.pid pid
	[[ -f $f ]] || return 0
	pid=$(cat "$f" 2>/dev/null || true)
	if [[ -n $pid ]] && kill -0 "$pid" 2>/dev/null; then
		kill "$pid" 2>/dev/null || true
		for _ in $(seq 1 20); do kill -0 "$pid" 2>/dev/null || break; sleep 0.1; done
		kill -9 "$pid" 2>/dev/null || true
		say "$1 durduruldu"
	fi
	rm -f "$f"
}

stop_pid dnsmasq
stop_pid hostapd

if [[ -f $RUN_DIR/created_ap ]]; then
	iw dev "$AP_IF" del 2>/dev/null || true # ap-up oluşturduysa sil
else
	ip link set "$AP_IF" down 2>/dev/null || true
fi
rm -rf "$RUN_DIR"

if [[ -z ${NO_RESTORE_STA:-} ]]; then
	if command -v nmcli >/dev/null; then
		nmcli dev set "$STA_IF" managed yes 2>/dev/null || true
		ip link set "$STA_IF" up 2>/dev/null || true
		say "$STA_IF geri bağlanıyor"
		timeout 20 nmcli dev connect "$STA_IF" >/dev/null 2>&1 || say "$STA_IF otomatik bağlanamadı (NetworkManager kendisi deneyecek)"
	else
		ip link set "$STA_IF" up 2>/dev/null || true
	fi
fi
say "tamam"
