#!/usr/bin/env bash
# Sahte drone AP'si: RALPH'ın taradığı MVCSKYLITE* ağını bu PC yayınlar; RALPH'ın drone sandığı adres
# (varsayılan 10.0.2.100) PC'dedir ve ar-proxy orada dinler. Gerçek drone PC'ye kablolu (eno1) bağlıdır.
#
#   sudo scripts/ap-up.sh          # AP + DHCP'yi başlat
#   scripts/run-proxy.sh           # sonra proxy'yi başlat
#   sudo scripts/ap-down.sh        # bitince geri al (internet wifi'ına döner)
#
# Ortam değişkenleri (hepsi opsiyonel):
#   AP_IF=ap0  STA_IF=wlan0  SSID=MVCSKYLITE-AR  PASS=Dyn@m1c5  HW_MODE=g  CHANNEL=6  COUNTRY=TR
#   AP_ADDR=10.0.2.100/24  DHCP_RANGE=10.0.2.101,10.0.2.150,12h  SKIP_STA_RELEASE=1
#
# SKIP_STA_RELEASE=1 ile STA_IF açık kalır (ör. drone'un Wi-Fi'ına bağlı); CHANNEL verilmezse STA'nın kanalı kullanılır.
# Not: kart "managed + AP" için tek kanala izin veriyor ve TR'de 5 GHz 36-64 kanallarında AP yasak
# (NO-IR). Bu yüzden STA_IF (internet wifi'ı) AP açılırken bırakılır; varsayılan 2.4 GHz kanal 6.
set -euo pipefail

AP_IF=${AP_IF:-ap0}
STA_IF=${STA_IF:-wlan0}
SSID=${SSID:-MVCSKYLITE-AR}
PASS=${PASS:-Dyn@m1c5}
HW_MODE=${HW_MODE:-g}
CHANNEL_GIVEN=${CHANNEL:+1}
CHANNEL=${CHANNEL:-6}
COUNTRY=${COUNTRY:-TR}
AP_ADDR=${AP_ADDR:-10.0.2.100/24}
DHCP_RANGE=${DHCP_RANGE:-10.0.2.101,10.0.2.150,12h}
RUN_DIR=/run/ar-proxy
HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

if [[ $EUID -ne 0 ]]; then
	exec sudo -E "$0" "$@"
fi

for c in hostapd dnsmasq ip iw; do
	command -v "$c" >/dev/null || { echo "eksik: $c (pacman -S hostapd dnsmasq iw)"; exit 1; }
done
[[ ${#PASS} -ge 8 ]] || { echo "PASS en az 8 karakter olmalı"; exit 1; }

# STA (ör. drone'un Wi-Fi'ı) açık kalıyorsa AP aynı kanalda olmak zorunda (kart: managed+AP için #channels <= 1).
if [[ -n ${SKIP_STA_RELEASE:-} && -z $CHANNEL_GIVEN ]]; then
	read -r sta_ch sta_mhz < <(iw dev "$STA_IF" info 2>/dev/null | sed -n 's/.*channel \([0-9]*\) (\([0-9]*\) MHz).*/\1 \2/p')
	if [[ -n ${sta_ch:-} ]]; then
		CHANNEL=$sta_ch
		HW_MODE=g
		((sta_mhz >= 4900)) && HW_MODE=a
		echo "[ap-up] $STA_IF kanal $CHANNEL ($sta_mhz MHz) üzerinde: AP aynı kanala alındı"
	fi
fi

mkdir -p "$RUN_DIR"
if [[ -f $RUN_DIR/hostapd.pid ]] && kill -0 "$(cat "$RUN_DIR/hostapd.pid")" 2>/dev/null; then
	echo "AP zaten çalışıyor. Önce: sudo $HERE/ap-down.sh"
	exit 1
fi

fail() {
	echo "HATA: $*" >&2
	"$HERE/ap-down.sh" --quiet || true
	exit 1
}

# 1) AP arayüzü yoksa STA_IF'in phy'sinde oluştur (ap-down yalnızca kendi oluşturduğunu siler).
if ! ip link show "$AP_IF" >/dev/null 2>&1; then
	PHY=$(iw dev "$STA_IF" info 2>/dev/null | awk '/wiphy/ {print "phy" $2}')
	[[ -n $PHY ]] || fail "$STA_IF'in phy'si bulunamadı; AP_IF/STA_IF değişkenlerini kontrol et"
	iw phy "$PHY" interface add "$AP_IF" type __ap || fail "$AP_IF oluşturulamadı"
	touch "$RUN_DIR/created_ap"
fi

# 2) Kart tek kanal izin verdiği için internet wifi'ını bırak (drone kablolu, etkilenmez).
if [[ -z ${SKIP_STA_RELEASE:-} ]]; then
	echo "[ap-up] $STA_IF bırakılıyor (wifi internet gider; geri almak için ap-down.sh)"
	if command -v nmcli >/dev/null; then
		nmcli dev set "$STA_IF" managed no 2>/dev/null || true
	fi
	ip link set "$STA_IF" down || true
fi

# 3) AP arayüzünü hazırla.
command -v nmcli >/dev/null && nmcli dev set "$AP_IF" managed no 2>/dev/null || true
ip addr flush dev "$AP_IF"
ip addr add "$AP_ADDR" dev "$AP_IF"
ip link set "$AP_IF" up

# 4) hostapd
cat >"$RUN_DIR/hostapd.conf" <<CONF
interface=$AP_IF
driver=nl80211
ssid=$SSID
country_code=$COUNTRY
ieee80211d=1
hw_mode=$HW_MODE
channel=$CHANNEL
ieee80211n=1
wmm_enabled=1
auth_algs=1
wpa=2
wpa_key_mgmt=WPA-PSK
wpa_passphrase=$PASS
rsn_pairwise=CCMP
CONF
chmod 600 "$RUN_DIR/hostapd.conf"
hostapd -B -P "$RUN_DIR/hostapd.pid" -f "$RUN_DIR/hostapd.log" "$RUN_DIR/hostapd.conf" >/dev/null ||
	{ tail -n 15 "$RUN_DIR/hostapd.log" 2>/dev/null || true; fail "hostapd başlamadı"; }

# AP gerçekten yayına girene kadar bekle (SSID görünmeli).
ok=
for _ in $(seq 1 40); do
	if iw dev "$AP_IF" info 2>/dev/null | grep -q "ssid $SSID"; then ok=1; break; fi
	sleep 0.25
done
if [[ -z $ok ]]; then
	tail -n 20 "$RUN_DIR/hostapd.log" 2>/dev/null || true
	fail "AP yayına girmedi (kanal/NO-IR? HW_MODE=g CHANNEL=6 dene; wlan0 gerçekten kapalı mı?)"
fi

# 5) DHCP (DNS kapalı; RALPH zaten yalnızca drone IP'sine gider)
GW=${AP_ADDR%/*}
dnsmasq --interface="$AP_IF" --bind-interfaces --except-interface=lo --port=0 \
	--dhcp-range="$DHCP_RANGE" --dhcp-option=3,"$GW" \
	--dhcp-leasefile="$RUN_DIR/dnsmasq.leases" --pid-file="$RUN_DIR/dnsmasq.pid" \
	--log-dhcp --log-facility="$RUN_DIR/dnsmasq.log" || fail "dnsmasq başlamadı (başka bir DHCP sunucusu :67'yi tutuyor olabilir)"

echo "[ap-up] hazır: SSID=$SSID  IP=$AP_ADDR  kanal=$CHANNEL ($HW_MODE)"
echo "        sıradaki: scripts/run-proxy.sh   |   kontrol: scripts/status.sh -w"
echo "        loglar: $RUN_DIR/{hostapd,dnsmasq}.log   (bağlanan cihaz: iw dev $AP_IF station dump)"
