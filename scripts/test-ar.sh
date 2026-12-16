#!/usr/bin/env bash
# scripts/ar.sh akışını SAHTE Unreal motoru/projesiyle sınar (gerçek Unreal, AP, pacman gerekmez):
# up -> probe -> idempotent up -> status -> down. Sahte UnrealEditor, mock_render_server'ı (AR-RS/1) çalıştırır.
#   scripts/test-ar.sh            # GO_BUILD_FLAGS / PATH ortamdan gelir
set -uo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
T=$(mktemp -d)
free_port() { python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])'; }
RP=$(free_port) SP=$(free_port) LP=$(free_port)
export AR_ENV_FILE=$T/ar.env AR_TMUX_SESSION=artest$$ AR_STATUS=127.0.0.1:$SP AR_LISTEN=127.0.0.1:$LP AR_DRONE=127.0.0.1:1
export RENDER_PORT=$RP WORKER_SOCK=$T/w.sock UE_ENGINE=$T/UE UE_PROJECT=$T/proj/ARRender.uproject WITH_AP=0 DRONE_LINK=eth
PASS=0 FAIL=0
cleanup() { "$ROOT/scripts/ar.sh" down >/dev/null 2>&1; rm -rf "$T"; }
trap cleanup EXIT
check() { # açıklama, komut...
	local d=$1
	shift
	if "$@"; then echo "  ok   $d"; PASS=$((PASS + 1)); else echo "  FAIL $d"; FAIL=$((FAIL + 1)); [[ -n ${OUT:-} ]] && echo "$OUT" | tail -n 6 | sed 's/^/       | /'; fi
}
has() { grep -q -- "$1" <<<"$OUT"; }

mkdir -p "$T/UE/Engine/Binaries/Linux" "$T/UE/Engine/Build/BatchFiles/Linux" "$T/proj/Content/Maps" "$T/proj/Config" "$T/bin"
cat >"$T/UE/Engine/Binaries/Linux/UnrealEditor" <<EOS
#!/usr/bin/env bash
# sahte editör: -ExecutePythonScript ise haritayı "kurar" (ya da AR_STUB_AUTOMAP_FAIL=1 ile başarısız olur) ve çıkar
if [[ "\$*" == *ExecutePythonScript* ]]; then
	if [[ -n "\${AR_STUB_AUTOMAP_FAIL:-}" ]]; then echo "Python hatası (sahte)" > "\$AR_MAP_RESULT"; exit 0; fi
	mkdir -p "$T/proj/Content/Maps" && touch "$T/proj/Content/Maps/ARMap.umap" && echo OK > "\$AR_MAP_RESULT"; exit 0
fi
exec_py=$ROOT/.venv/bin/python; [[ -x \$exec_py ]] || exec_py=python3
\$exec_py $ROOT/tools/arworker/mock_render_server.py --listen tcp:127.0.0.1:$RP
EOS
printf '#!/usr/bin/env bash\necho "Result: Succeeded"\n' >"$T/UE/Engine/Build/BatchFiles/Linux/Build.sh"
if ! command -v vulkaninfo >/dev/null; then printf '#!/usr/bin/env bash\necho "deviceType = PHYSICAL_DEVICE_TYPE_DISCRETE_GPU"\n' >"$T/bin/vulkaninfo"; fi
chmod +x "$T"/UE/Engine/Binaries/Linux/UnrealEditor "$T"/UE/Engine/Build/BatchFiles/Linux/Build.sh
chmod +x "$T"/bin/* 2>/dev/null || true
export PATH=$T/bin:$PATH
echo '{}' >"$T/proj/ARRender.uproject"
touch "$T/proj/Content/Maps/Test.umap"
printf '[/Script/Engine.RendererSettings]\nr.Foo=1\n' >"$T/proj/Config/DefaultEngine.ini"

echo "== up"
OUT=$("$ROOT/scripts/ar.sh" up 2>&1)
check "up hatasız bitti" has "hazır. RALPH"
check "render_probe geçti" has "render_probe GEÇTİ"
check "eklenti projeye kopyalandı" test -f "$T/proj/Plugins/ARRenderServer/ARRenderServer.uplugin"
check "alfa ayarı yazıldı, eski ayar korundu" bash -c "grep -q 'PropagateAlpha=2' '$T/proj/Config/DefaultEngine.ini' && grep -q 'r.Foo=1' '$T/proj/Config/DefaultEngine.ini'"
check "worker soketi var" test -S "$WORKER_SOCK"
check "proxy /status yanıt veriyor" curl -sf --max-time 2 "http://$AR_STATUS/status" -o /dev/null

echo "== tekrar up (idempotent)"
OUT=$("$ROOT/scripts/ar.sh" up --no-probe 2>&1)
check "Unreal yeniden başlatılmadı" has "zaten dinliyor"
check "eklenti yeniden derlenmedi" bash -c "! grep -q 'derleniyor: ARRender' <<<\"\$0\"" "$OUT"
check "ini'de tek PropagateAlpha satırı" bash -c "[[ \$(grep -c PropagateAlpha '$T/proj/Config/DefaultEngine.ini') == 1 ]]"

echo "== status"
OUT=$("$ROOT/scripts/ar.sh" status 2>&1)
check "pencereler: unreal worker proxy" bash -c "grep -q unreal <<<\"\$0\" && grep -q worker <<<\"\$0\" && grep -q proxy <<<\"\$0\"" "$OUT"

echo "== down"
"$ROOT/scripts/ar.sh" down >/dev/null 2>&1
sleep 1
check "tmux oturumu kapandı" bash -c "! tmux has-session -t '$AR_TMUX_SESSION' 2>/dev/null"
check "worker soketi silindi" bash -c "[[ ! -S '$WORKER_SOCK' ]]"
check "render portu kapandı" bash -c "! timeout 1 bash -c 'exec 3<>/dev/tcp/127.0.0.1/$RP' 2>/dev/null"

echo "== haritasız proje: otomatik harita kurulmalı (Python script)"
"$ROOT/scripts/ar.sh" down >/dev/null 2>&1
rm -f "$T/proj/Content/Maps/"*.umap
OUT=$("$ROOT/scripts/ar.sh" up --no-probe 2>&1)
check "otomatik harita çalıştı" has "harita kuruldu ve kaydedildi: /Game/Maps/ARMap"
check "harita kaydedildi" test -f "$T/proj/Content/Maps/ARMap.umap"
check "ve zincir ayakta" has "hazır. RALPH"

echo "== otomatik harita başarısız: editör normal modda açılmalı, betik ölmemeli"
"$ROOT/scripts/ar.sh" down >/dev/null 2>&1
rm -f "$T/proj/Content/Maps/"*.umap
OUT=$(AR_STUB_AUTOMAP_FAIL=1 "$ROOT/scripts/ar.sh" up --no-probe 2>&1)
check "başarısızlık bildirildi" has "otomatik harita başarısız"
check "normal modda açıldı" has "kayıtlı harita (.umap) yok"
check "yine de ayağa kalktı" has "hazır. RALPH"

echo "== drone Wi-Fi modu (sahte nmcli/iw/ap-up): SSID seçimi, kanal takibi, çakışmasız AP adresi"
"$ROOT/scripts/ar.sh" down >/dev/null 2>&1
export STUB_DIR=$T/stub AR_AP_RUN_DIR=$T/aprun
mkdir -p "$STUB_DIR" "$AR_AP_RUN_DIR" "$T/wbin"
printf 'MVCSKYLITE-7E1BFB:55:2\nMVC_GUEST:75:2\nMVCSKYLITE-5FFC56:90:2\nMVC:63:40\nMVCSKYLITE-AR:99:2\n' >"$STUB_DIR/scan.txt"
echo "Home-WiFi:wlan0" >"$STUB_DIR/active.txt"
echo "Home-WiFi" >"$STUB_DIR/profiles.txt"
cat >"$T/wbin/nmcli" <<'EOS'
#!/usr/bin/env bash
echo "nmcli $*" >>"$STUB_DIR/nmcli.log"
cmd="$*"
case "$cmd" in
"-t -f DEVICE,TYPE dev") printf 'wlan0:wifi\neno1:ethernet\nlo:loopback\n' ;;
"-t -f SSID,SIGNAL,CHAN dev wifi list ifname wlan0 --rescan yes") cat "$STUB_DIR/scan.txt" ;;
"-t -f NAME,DEVICE con show --active") cat "$STUB_DIR/active.txt" ;;
"-t -f NAME con show") cat "$STUB_DIR/profiles.txt" ;;
"con add type wifi"*) sed -n 's/.*con-name \([^ ]*\) .*/\1/p' <<<"$cmd" >>"$STUB_DIR/profiles.txt" ;;
"-w "*" con up id "*) n=${cmd#*con up id }; echo "${n%% *}:wlan0" >"$STUB_DIR/active.txt" ;;
"con down id "*) : >"$STUB_DIR/active.txt" ;;
"-g IP4.ADDRESS dev show wlan0") echo "${STUB_STA_CIDR:-10.0.2.105/24}" ;;
"-g IP4.GATEWAY dev show wlan0") echo "${STUB_GW:-10.0.2.100}" ;;
"-g GENERAL.CONNECTION dev show wlan0") cut -d: -f1 "$STUB_DIR/active.txt" ;;
esac
exit 0
EOS
printf '#!/usr/bin/env bash\n[[ "$*" == "-4 route show default" ]] && echo "default via 192.168.1.1 dev eno1"\nexit 0\n' >"$T/wbin/ip"
printf '#!/usr/bin/env bash\n[[ "$*" == "dev wlan0 info" ]] && printf "Interface wlan0\\n\\twiphy 0\\n\\tchannel 2 (2417 MHz), width: 20 MHz, center1: 2417 MHz\\n"\nexit 0\n' >"$T/wbin/iw"
cat >"$T/wbin/ap-up-stub" <<'EOS'
#!/usr/bin/env bash
env | grep -E '^(CHANNEL|HW_MODE|SKIP_STA_RELEASE|AP_ADDR|DHCP_RANGE|STA_IF|SSID|AP_IF)=' | sort >"$STUB_DIR/apup.env"
mkdir -p "$AR_AP_RUN_DIR"
sleep 600 >/dev/null 2>&1 &
echo $! >"$AR_AP_RUN_DIR/hostapd.pid"
EOS
cat >"$T/wbin/ap-down-stub" <<'EOS'
#!/usr/bin/env bash
echo "NO_RESTORE_STA=${NO_RESTORE_STA:-} args=$*" >>"$STUB_DIR/apdown.log"
[[ -f "$AR_AP_RUN_DIR/hostapd.pid" ]] && kill "$(cat "$AR_AP_RUN_DIR/hostapd.pid")" 2>/dev/null
rm -rf "$AR_AP_RUN_DIR"
EOS
for c in hostapd dnsmasq; do printf '#!/usr/bin/env bash\nexit 0\n' >"$T/wbin/$c"; done # paket denetimi için
chmod +x "$T"/wbin/*
export PATH=$T/wbin:$PATH DRONE_LINK=wifi WITH_AP=1 STA_IF=wlan0 AP_UP=$T/wbin/ap-up-stub AP_DOWN=$T/wbin/ap-down-stub
unset AR_DRONE
sudo() { :; } # ar.sh need_sudo: test ortamında gerçek sudo'ya gerek yok
export -f sudo 2>/dev/null || true

OUT=$("$ROOT/scripts/ar.sh" up --no-probe </dev/null 2>&1)
check "birden çok drone ağı ve etkileşim yok: açık hata" has "birden çok drone ağı"
check "kendi AP'miz (MVCSKYLITE-AR) listeye girmedi" bash -c "! grep -q 'MVCSKYLITE-AR' <<<\"\$0\"" "$OUT"

: >"$STUB_DIR/nmcli.log"
OUT=$("$ROOT/scripts/ar.sh" up --no-probe --drone MVCSKYLITE-5FFC56 </dev/null 2>&1)
check "seçilen drone'a bağlandı" has "drone Wi-Fi: MVCSKYLITE-5FFC56"
check "drone adresi ağ geçidinden bulundu" has "drone 10.0.2.100:80"
check "NM profili internet rotası almıyor" grep -q "ipv4.never-default yes" "$STUB_DIR/nmcli.log"
check "AP kanalı drone kanalına eşit (2, g)" bash -c "grep -qx 'CHANNEL=2' '$STUB_DIR/apup.env' && grep -qx 'HW_MODE=g' '$STUB_DIR/apup.env'"
check "STA açık kalıyor (SKIP_STA_RELEASE=1)" grep -qx "SKIP_STA_RELEASE=1" "$STUB_DIR/apup.env"
check "alt ağ çakışması: AP adresi 10.0.2.100 değil" bash -c "grep -qx 'AP_ADDR=192.168.77.1/24' '$STUB_DIR/apup.env' && grep -qx 'DHCP_RANGE=192.168.77.101,192.168.77.150,12h' '$STUB_DIR/apup.env'"
check "proxy drone adresiyle başlatıldı" grep -q 'AR_DRONE="10.0.2.100:80"' "$ROOT/.run/proxy.sh"
check "seçim ayar dosyasına kaydedildi" grep -q 'DRONE_SSID="MVCSKYLITE-5FFC56"' "$AR_ENV_FILE"

"$ROOT/scripts/ar.sh" down >/dev/null 2>&1
check "down: AP kapandı, STA'ya dokunulmadı (NO_RESTORE_STA=1)" grep -q "NO_RESTORE_STA=1" "$STUB_DIR/apdown.log"
check "down: önceki internet Wi-Fi'ı geri bağlandı" grep -q "con up id Home-WiFi" "$STUB_DIR/nmcli.log"

echo "-- etkileşimli menü (pty): sinyale göre sıralı liste, numara ile seçim, ayar dosyasına kayıt"
sed -i 's/^DRONE_SSID=.*/DRONE_SSID=""/' "$AR_ENV_FILE"
OUT=$(python3 - "$ROOT/scripts/ar.sh" <<'PYEOF' 2>&1
import os, pty, sys, time, select
pid, fd = pty.fork()
if pid == 0:
    os.execv(sys.argv[1], [sys.argv[1], "drone"])
buf = b""
sent = False
end = time.time() + 20
while time.time() < end:
    r, _, _ = select.select([fd], [], [], 0.5)
    if r:
        try:
            d = os.read(fd, 4096)
        except OSError:
            break
        if not d:
            break
        buf += d
        if b"numara" in buf and not sent:
            os.write(fd, b"2\n")  # sinyale göre 2. sıra: MVCSKYLITE-7E1BFB
            sent = True
print(buf.decode(errors="replace"))
PYEOF
)
check "menü sinyale göre sıralı (5FFC56 önde)" bash -c "grep -n 'MVCSKYLITE' <<<\"\$0\" | head -2 | tr '\n' ' ' | grep -q '1) MVCSKYLITE-5FFC56.*2) MVCSKYLITE-7E1BFB'" "$OUT"
check "2. numara kaydedildi" grep -q 'DRONE_SSID="MVCSKYLITE-7E1BFB"' "$AR_ENV_FILE"

echo "-- drone başka alt ağda (192.168.4.0/24): AP varsayılan adresini korur"
export STUB_STA_CIDR=192.168.4.20/24 STUB_GW=192.168.4.1
OUT=$("$ROOT/scripts/ar.sh" up --no-probe </dev/null 2>&1)
check "DRONE_SSID kayıtlı: sormadan bağlandı" has "drone 192.168.4.1:80"
check "AP adresi 10.0.2.100/24" grep -qx "AP_ADDR=10.0.2.100/24" "$STUB_DIR/apup.env"
"$ROOT/scripts/ar.sh" down >/dev/null 2>&1

echo
echo "sonuç: $PASS geçti, $FAIL kaldı"
[[ $FAIL -eq 0 ]]
