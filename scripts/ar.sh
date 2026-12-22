#!/usr/bin/env bash
# ar.sh: AR zincirinin hepsini tek komutla hazırlar ve başlatır.
#
#   scripts/ar.sh                 # = up
#   scripts/ar.sh up [--no-ap] [--no-unreal] [--no-probe] [--rebuild-unreal] [--no-wifi] [--drone SSID] [--choose-drone]
#   scripts/ar.sh setup           # yalnızca kurulum/derleme (internet gerekenler); hiçbir şey başlatmaz
#   scripts/ar.sh drone           # drone Wi-Fi ağını tara/seç/kaydet
#   AR_ANCHOR=1 scripts/ar.sh up  # dünyaya çapalama: marker görünmese de araç sabit (docs/ANCHOR.md; önce kayıt + anchor_calib.py ile montaj)
#   scripts/ar.sh status | down | logs [unreal|worker|proxy] | probe | gate
#
# up sırası (internet gerektirenler EN BAŞTA: sahte AP açılınca wifi internet gider):
#   1) eksik paketler (pacman)   2) Go: ar-proxy + ar-probe   3) Python venv + bağımlılıklar
#   4) Unreal: motor derli mi, eklenti projeye senkron + derleme, alfa ayarı
#   5) Unreal'ı başlat, port 7100'ü bekle, render_probe ile doğrula
#   6) drone Wi-Fi'ına bağlan (SSID seç; DRONE_LINK=wifi) ve sahte drone AP'sini AYNI kartta, AYNI kanalda aç (scripts/ap-up.sh)
#   7) worker   8) proxy   9) özet
# Her şey tmux oturumu "ar" içinde pencereler olarak çalışır: `tmux attach -t ar`. Loglar: .run/*.log
#
# Ayarlar: scripts/ar.env (ilk çalıştırmada otomatik üretilir, düzenleyebilirsin). Ortam değişkeni dosyadan önceliklidir.
# DENENMEDİ olanlar (bu betiği yazarken bu makine yoktu): gerçek pacman/nmcli/hostapd/Unreal derlemesi. Mantık stub'larla sınandı.
set -uo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT" || exit 1
RUN="$ROOT/.run"
mkdir -p "$RUN"
ENV_FILE=${AR_ENV_FILE:-$ROOT/scripts/ar.env}
SESSION=${AR_TMUX_SESSION:-ar}

if [[ -t 1 ]]; then R=$'\e[31m' G=$'\e[32m' Y=$'\e[33m' B=$'\e[1m' N=$'\e[0m'; else R='' G='' Y='' B='' N=''; fi
say() { echo "${B}[ar]${N} $*"; }
ok() { echo "${G}[ar] ✓${N} $*"; }
warn() { echo "${Y}[ar] !${N} $*" >&2; }
die() { echo "${R}[ar] HATA:${N} $*" >&2; exit 1; }
step() { echo; echo "${B}== $* ==${N}"; }

# ---------------------------------------------------------------------------------------------------- ayarlar
CONF_VARS=(UE_ENGINE UE_PROJECT UE_MAP UE_ENV AR_DRONE AR_LISTEN AR_STATUS RENDER_PORT WORKER_SOCK WITH_AP WITH_UNREAL RUN_PROBE GO_BUILD_FLAGS GATE_ARGS
	DRONE_LINK DRONE_SSID DRONE_SSID_PATTERN DRONE_PASS DRONE_PORT DRONE_ADDR STA_IF AP_IF AP_SSID AP_PASS AP_ADDR AP_UP AP_DOWN)

load_config() {
	local v
	declare -gA ENVSAVE=()
	for v in "${CONF_VARS[@]}"; do [[ -v $v ]] && ENVSAVE[$v]=${!v}; done
	# shellcheck disable=SC1090
	[[ -f $ENV_FILE ]] && source "$ENV_FILE"
	for v in "${!ENVSAVE[@]}"; do printf -v "$v" '%s' "${ENVSAVE[$v]}"; done # ortam değişkeni dosyadan baskın

	: "${UE_ENGINE:=$HOME/IdeaProjects/UnrealEngine}"
	if [[ -z ${UE_PROJECT:-} ]]; then
		UE_PROJECT=$(find "$HOME" -maxdepth 5 -name 'ARRender.uproject' -not -path '*/.cache/*' -print -quit 2>/dev/null || true)
	fi
	: "${UE_PROJECT:=}" "${UE_MAP:=}" "${UE_ENV:=}"
	: "${AR_LISTEN:=:80}" "${AR_STATUS:=127.0.0.1:9090}"
	: "${RENDER_PORT:=7100}" "${WORKER_SOCK:=/tmp/ar-worker.sock}"
	: "${WITH_AP:=1}" "${WITH_UNREAL:=1}" "${RUN_PROBE:=1}" "${GO_BUILD_FLAGS:=}" "${GATE_ARGS:=}"
	: "${DRONE_LINK:=wifi}" "${DRONE_SSID:=}" "${DRONE_SSID_PATTERN:=MVCSKYLITE-}" "${DRONE_PASS:=}" "${DRONE_PORT:=80}" "${DRONE_ADDR:=}"
	: "${STA_IF:=}" "${AP_IF:=ap0}" "${AP_SSID:=MVCSKYLITE-AR}" "${AP_PASS:=}" "${AP_ADDR:=}"
	: "${AP_UP:=$ROOT/scripts/ap-up.sh}" "${AP_DOWN:=$ROOT/scripts/ap-down.sh}"
	if [[ $DRONE_LINK == eth ]]; then
		: "${AR_DRONE:=192.168.2.10:80}" # drone PC'ye kablolu (eno1)
	else
		if [[ -n ${AR_DRONE:-} && ! -v "ENVSAVE[AR_DRONE]" ]]; then
			WARN_LEGACY_DRONE=$AR_DRONE # eski (kablolu) ayar dosyasındaki değer Wi-Fi modunda yok sayılır; Wi-Fi'dan bulunur
			unset AR_DRONE
		fi
		[[ -n $DRONE_ADDR ]] && AR_DRONE=$DRONE_ADDR
		if [[ -z ${AR_DRONE:-} && -f $RUN/net.env ]]; then
			# shellcheck disable=SC1091
			source "$RUN/net.env" # önceki 'up'ın bulduğu drone adresi (status/gate/probe için)
		fi
	fi
	: "${AR_DRONE:=}"
	export AR_DRONE AR_LISTEN AR_STATUS
}

write_default_config() {
	[[ -f $ENV_FILE ]] && return 0
	cat >"$ENV_FILE" <<EOF
# scripts/ar.sh ayarları (otomatik üretildi; düzenle). Ortam değişkeni bunu geçersiz kılar.
UE_ENGINE="$UE_ENGINE"            # kaynaktan derlenmiş Unreal Engine klasörü
UE_PROJECT="$UE_PROJECT"          # .uproject tam yolu
UE_MAP=""                          # boş: projede en son kaydedilen .umap (örn. /Game/Maps/Test)
UE_ENV=""                          # editöre ek ortam (örn. SDL_VIDEODRIVER=x11)
DRONE_LINK="$DRONE_LINK"          # wifi: PC drone'un Wi-Fi'ına bağlanır (SSID seçilir) | eth: drone kablolu (192.168.2.10)
DRONE_SSID="$DRONE_SSID"          # boş: taranıp seçilir (seçim buraya kaydedilir); değiştirmek: scripts/ar.sh drone
DRONE_PASS=""                      # boş: önce varsayılan (AP ile aynı), olmazsa sorulur; NetworkManager profili saklar
DRONE_ADDR=""                      # boş: drone adresi Wi-Fi ağ geçidinden bulunur (host:port ile zorlanabilir)
AP_ADDR=""                         # boş: drone ağıyla çakışmayan otomatik seçilir (10.0.2.100/24 ya da 192.168.77.1/24...)
AR_LISTEN="$AR_LISTEN"            # proxy dinleme (RALPH'ın drone sandığı adres: AP'nin ağ geçidi, port 80)
RENDER_PORT=$RENDER_PORT
WITH_AP=$WITH_AP                  # 1: sahte drone AP'sini aç (eth modunda wifi internet gider; wifi modunda aynı kartta, aynı kanalda)
WITH_UNREAL=$WITH_UNREAL          # 0: Unreal'sız, sahte kutu renderer
RUN_PROBE=$RUN_PROBE              # 1: Unreal açılınca render_probe ile doğrula
GATE_ARGS=""                       # ar-probe pair'e ek bayraklar, örn: -H x-fm-session=... -H mvc-caller=...
# AP ayarı için ortam: SSID PASS CHANNEL AP_IF STA_IF (bkz. scripts/ap-up.sh)
EOF
	say "ayar dosyası üretildi: $ENV_FILE"
}

# ---------------------------------------------------------------------------------------------------- yardımcılar
need_sudo() {
	[[ $EUID -eq 0 ]] && return 0
	command -v sudo >/dev/null || die "sudo yok"
	sudo -n true 2>/dev/null || { say "sudo parolası gerekiyor (paket kurulumu / AP / setcap)"; sudo -v || die "sudo alınamadı"; }
}

wait_port() { # host port saniye [etiket]
	local h=$1 p=$2 t=$3 i
	for ((i = 0; i < t; i++)); do
		if timeout 1 bash -c "exec 3<>/dev/tcp/$h/$p" 2>/dev/null; then return 0; fi
		sleep 1
	done
	return 1
}

win_alive() { tmux has-session -t "$SESSION" 2>/dev/null && tmux list-windows -t "$SESSION" -F '#W' | grep -qx "$1"; }

# start_win AD "komut": tmux penceresinde çalıştırır; log: .run/AD.log; aynı adlı pencere varsa yeniler.
start_win() {
	local name=$1 cmd=$2
	cat >"$RUN/$name.sh" <<EOF
#!/usr/bin/env bash
cd "$ROOT"
echo "[ar] \$(date +%T) $name başlıyor" | tee -a "$RUN/$name.log"
$cmd 2>&1 | tee -a "$RUN/$name.log"
echo "[ar] \$(date +%T) $name BİTTİ (çıkış: \${PIPESTATUS[0]})" | tee -a "$RUN/$name.log"
read -r -p "[enter: pencereyi kapat] " _
EOF
	chmod +x "$RUN/$name.sh"
	if ! tmux has-session -t "$SESSION" 2>/dev/null; then
		tmux new-session -d -s "$SESSION" -n "$name" "bash $RUN/$name.sh"
	else
		win_alive "$name" && tmux kill-window -t "$SESSION:$name"
		tmux new-window -d -t "$SESSION:" -n "$name" "bash $RUN/$name.sh"
	fi
}

proj_dir() { dirname "$UE_PROJECT"; }
proj_name() { basename "$UE_PROJECT" .uproject; }
unreal_running() { pgrep -f "UnrealEditor.*$(proj_name)" >/dev/null 2>&1; }

stop_unreal() {
	win_alive unreal && tmux kill-window -t "$SESSION:unreal" 2>/dev/null
	if unreal_running; then
		pkill -f "UnrealEditor.*$(proj_name)" 2>/dev/null
		for _ in $(seq 20); do unreal_running || break; sleep 0.5; done
		unreal_running && pkill -9 -f "UnrealEditor.*$(proj_name)" 2>/dev/null
	fi
	return 0
}

# ---------------------------------------------------------------------------------------------------- 1) paketler
ensure_packages() {
	step "1/9 paketler"
	declare -A PKG=([go]=go [python3]=python [ffmpeg]=ffmpeg [tmux]=tmux [jq]=jq [curl]=curl [git]=git [rsync]=rsync)
	[[ $WITH_AP == 1 ]] && PKG+=([hostapd]=hostapd [dnsmasq]=dnsmasq [iw]=iw)
	[[ $WITH_UNREAL == 1 ]] && PKG+=([vulkaninfo]=vulkan-tools)
	local missing=() c
	for c in "${!PKG[@]}"; do command -v "$c" >/dev/null || missing+=("${PKG[$c]}"); done
	if ((${#missing[@]})); then
		if command -v pacman >/dev/null; then
			say "eksik paketler kuruluyor: ${missing[*]}"
			need_sudo
			sudo pacman -S --needed --noconfirm "${missing[@]}" || die "pacman başarısız"
		else
			die "eksik paketler: ${missing[*]} (pacman yok; dağıtımına göre kur)"
		fi
	fi
	local gv
	gv=$(go version 2>/dev/null | sed -n 's/.*go1\.\([0-9]*\).*/\1/p')
	[[ -n $gv && $gv -ge 24 ]] || die "Go 1.24+ gerekli (go version: $(go version 2>&1))"
	if [[ $WITH_UNREAL == 1 ]]; then
		vulkaninfo --summary 2>/dev/null | grep -qi "deviceType.*DISCRETE" || warn "Vulkan'da ayrık GPU görünmüyor (vulkaninfo --summary); Unreal yazılım render'a düşebilir"
	fi
	ok "paketler tamam"
}

# ---------------------------------------------------------------------------------------------------- 2) Go
build_go() {
	step "2/9 Go: ar-proxy ve ar-probe"
	# shellcheck disable=SC2086
	go build $GO_BUILD_FLAGS -tags pion -o ar-proxy ./cmd/ar-proxy || die "ar-proxy derlenemedi"
	# shellcheck disable=SC2086
	go build $GO_BUILD_FLAGS -tags pion -o ar-probe ./cmd/ar-probe || die "ar-probe derlenemedi"
	local port=${AR_LISTEN##*:}
	if [[ $port =~ ^[0-9]+$ && $port -lt 1024 ]] && command -v getcap >/dev/null; then
		if ! getcap ar-proxy | grep -q cap_net_bind_service; then
			need_sudo
			sudo setcap cap_net_bind_service=+ep ./ar-proxy || warn "setcap başarısız: proxy :$port'u dinleyemeyebilir"
		fi
	fi
	ok "ar-proxy, ar-probe derlendi"
}

# ---------------------------------------------------------------------------------------------------- 3) Python
ensure_venv() {
	step "3/9 Python ortamı (.venv)"
	[[ -x .venv/bin/python ]] || python3 -m venv .venv || die "venv oluşturulamadı"
	local h
	h=$(sha256sum tools/arworker/requirements.txt | cut -d' ' -f1)
	if [[ $(cat .venv/.req-hash 2>/dev/null) != "$h" ]]; then
		say "pip bağımlılıkları kuruluyor"
		.venv/bin/pip install -q -r tools/arworker/requirements.txt || die "pip install başarısız"
		echo "$h" >.venv/.req-hash
	fi
	ok "venv hazır"
}

# ---------------------------------------------------------------------------------------------------- 4) Unreal
plugin_hash() { (cd unreal/ARRenderServer && find . -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum | cut -d' ' -f1); }

set_alpha_ini() { # DefaultEngine.ini: r.PostProcessing.PropagateAlpha=2 (idempotent)
	.venv/bin/python - "$1" <<'PY'
import os, sys
p = sys.argv[1]
sec, key = "[/Script/Engine.RendererSettings]", "r.PostProcessing.PropagateAlpha"
lines = open(p, encoding="utf-8").read().split("\n") if os.path.exists(p) else []
try:
    i = next(k for k, l in enumerate(lines) if l.strip() == sec)
except StopIteration:
    lines += ["", sec, f"{key}=2"]
else:
    j = i + 1
    while j < len(lines) and not lines[j].strip().startswith("["):
        if lines[j].split("=")[0].strip() == key:
            lines[j] = f"{key}=2"
            break
        j += 1
    else:
        lines.insert(i + 1, f"{key}=2")
os.makedirs(os.path.dirname(p), exist_ok=True)
open(p, "w", encoding="utf-8").write("\n".join(lines).rstrip("\n") + "\n")
PY
}

ensure_unreal() {
	step "4/9 Unreal (motor, eklenti, ayarlar)"
	[[ -d $UE_ENGINE ]] || die "Unreal Engine klasörü yok: $UE_ENGINE (scripts/ar.env içinde UE_ENGINE; klonlama için GitHub'da Epic hesabı bağlı olmalı)"
	[[ -f $UE_PROJECT ]] || die "Unreal projesi bulunamadı (UE_PROJECT='$UE_PROJECT'). scripts/ar.env içinde .uproject yolunu ver"
	local editor=$UE_ENGINE/Engine/Binaries/Linux/UnrealEditor
	if [[ ! -x $editor || ${REBUILD_UNREAL:-0} == 1 ]]; then
		warn "Unreal Editor derlenecek (saatler sürebilir; terminali kapatma). Log: $RUN/engine-build.log"
		(
			cd "$UE_ENGINE" || exit 1
			[[ -f .ar-setup-done ]] || { ./Setup.sh && touch .ar-setup-done; } || exit 1
			./GenerateProjectFiles.sh || exit 1
			make ShaderCompileWorker UnrealEditor
		) 2>&1 | tee "$RUN/engine-build.log"
		[[ -x $editor ]] || die "motor derlemesi başarısız (log: $RUN/engine-build.log)"
	fi
	ok "motor hazır: $editor"

	local pdir pname plug_dst
	pdir=$(proj_dir)
	pname=$(proj_name)
	plug_dst=$pdir/Plugins/ARRenderServer
	local want have
	want=$(plugin_hash)
	have=$(cat "$pdir/.ar-plugin-hash" 2>/dev/null || true)
	if [[ $want != "$have" || ! -d $plug_dst ]]; then
		say "eklenti projeye senkronlanıyor: $plug_dst"
		mkdir -p "$plug_dst"
		rsync -a --delete --exclude Binaries --exclude Intermediate unreal/ARRenderServer/ "$plug_dst/" || die "eklenti kopyalanamadı"
		rm -f "$pdir/.ar-plugin-hash" # derleme başarılı olunca yazılır
	fi
	if [[ ! -f $pdir/.ar-plugin-hash || ${REBUILD_UNREAL:-0} == 1 ]]; then
		stop_unreal # editör açıkken modüller derlenemez ("Engine modules are out of date...")
		say "proje + eklenti derleniyor: ${pname}Editor (log: $RUN/project-build.log)"
		"$UE_ENGINE/Engine/Build/BatchFiles/Linux/Build.sh" "${pname}Editor" Linux Development -project="$UE_PROJECT" 2>&1 | tee "$RUN/project-build.log"
		grep -q "Result: Succeeded" "$RUN/project-build.log" || die "proje derlemesi başarısız; hata satırları: grep -n 'error' $RUN/project-build.log | head"
		echo "$want" >"$pdir/.ar-plugin-hash"
	fi
	set_alpha_ini "$pdir/Config/DefaultEngine.ini"
	ok "proje hazır, PropagateAlpha=2 ayarlı"
}

detect_map() {
	if [[ -n $UE_MAP ]]; then echo "$UE_MAP"; return 0; fi
	local f
	f=$(find "$(proj_dir)/Content" -name '*.umap' -not -path '*__External*' -printf '%T@ %p\n' 2>/dev/null | sort -nr | head -1 | cut -d' ' -f2-)
	[[ -n $f ]] || return 1
	f=${f#"$(proj_dir)/Content/"}
	echo "/Game/${f%.umap}"
}

# automap: kayıtlı harita yoksa Unreal içinde Python script'iyle /Game/Maps/ARMap kurulup kaydedilir (tıklama gerekmez).
automap() {
	local editor=$UE_ENGINE/Engine/Binaries/Linux/UnrealEditor res=$RUN/automap.result
	say "harita yok: Unreal içinde otomatik kuruluyor (editör kısa süre açılıp kendiliğinden kapanır; en çok 10 dk). Log: $RUN/automap.log"
	stop_unreal
	rm -f "$res"
	# shellcheck disable=SC2086
	env $UE_ENV AR_MAP_RESULT="$res" AR_RENDER_PORT="$RENDER_PORT" timeout 600 "$editor" "$UE_PROJECT" \
		-ExecutePythonScript="$ROOT/unreal/tools/make_map.py" -nosplash -log >"$RUN/automap.log" 2>&1
	if [[ $(cat "$res" 2>/dev/null) == OK ]] && detect_map >/dev/null; then
		ok "harita kuruldu ve kaydedildi: $(detect_map)"
		return 0
	fi
	warn "otomatik harita başarısız: $(head -c 400 "$res" 2>/dev/null) (ayrıntı: $RUN/automap.log; Python Editor Script Plugin etkin mi?)"
	return 1
}

start_unreal() {
	step "5/9 Unreal başlat ve doğrula"
	local map editor=$UE_ENGINE/Engine/Binaries/Linux/UnrealEditor cmd waitmsg
	map=$(detect_map) || map=""
	if [[ -z $map && ${AR_AUTOMAP:-1} == 1 ]] && ! wait_port 127.0.0.1 "$RENDER_PORT" 1; then
		automap && map=$(detect_map) || map=""
	fi
	if wait_port 127.0.0.1 "$RENDER_PORT" 1; then
		ok "render sunucusu zaten dinliyor (127.0.0.1:$RENDER_PORT)"
	else
		if [[ -n $map ]]; then
			say "harita: $map"
			cmd="$UE_ENV \"$editor\" \"$UE_PROJECT\" \"$map\" -game -windowed -ResX=960 -ResY=540 -nosplash -log"
			waitmsg="AR-RS/1 sunucusu bekleniyor (ilk açılışta shader derlemesi uzun sürebilir; en çok 15 dk)"
		else
			warn "projede kayıtlı harita (.umap) yok (aranan: $(proj_dir)/Content/**/*.umap). Editör normal modda açılıyor."
			warn "SEN: level'a 'AR Render Server' aktörünü koy (Port $RENDER_PORT, Use Calibration Box ✔), Ctrl+S ile kaydet ve Play'e bas (Alt+P)."
			warn "Betik portu bekliyor; Play'e basınca devam eder. Sonraki çalıştırmalarda kayıtlı harita -game modunda kendiliğinden açılır."
			cmd="$UE_ENV \"$editor\" \"$UE_PROJECT\" -log"
			waitmsg="Play'e basmanı bekliyorum (en çok 15 dk)"
		fi
		start_win unreal "$cmd"
		say "$waitmsg"
		local i
		for ((i = 0; i < 900; i++)); do
			wait_port 127.0.0.1 "$RENDER_PORT" 1 && break
			if ((i > 15)) && ! unreal_running; then
				tail -n 25 "$RUN/unreal.log" 2>/dev/null
				die "Unreal beklenmedik şekilde kapandı (log: $RUN/unreal.log). AR Render Server aktörü haritada mı?"
			fi
			((i % 30 == 29)) && say "... hâlâ bekleniyor (${i}s)"
		done
		wait_port 127.0.0.1 "$RENDER_PORT" 1 || die "render sunucusu 15 dk içinde açılmadı (log: $RUN/unreal.log)"
		ok "render sunucusu dinliyor: 127.0.0.1:$RENDER_PORT"
	fi
	if [[ $RUN_PROBE == 1 ]]; then
		say "render_probe (koordinat zinciri doğrulaması, kalibrasyon küpü açık olmalı)"
		if .venv/bin/python tools/arworker/render_probe.py --addr "tcp:127.0.0.1:$RENDER_PORT" --scene scene.example.json --out "$RUN/probe_out" >"$RUN/probe.log" 2>&1; then
			ok "render_probe GEÇTİ"
		else
			warn "render_probe KALDI (sorun olabilir; devam ediliyor). Çıktı: $RUN/probe.log, PNG'ler: $RUN/probe_out/"
			tail -n 14 "$RUN/probe.log" >&2
			warn "gerçek araç modeli kullanıyorsan IoU zaten düşer (kalibrasyon küpü kapalıysa beklenen)."
		fi
	fi
}

# ---------------------------------------------------------------------------------------------------- 6) AP
ap_running() {
	local d=${AR_AP_RUN_DIR:-/run/ar-proxy} pid
	[[ -f $d/hostapd.pid ]] || return 1
	pid=$(cat "$d/hostapd.pid" 2>/dev/null)
	[[ -n $pid ]] && { kill -0 "$pid" 2>/dev/null || [[ -d /proc/$pid ]]; }
}

# --- drone Wi-Fi (DRONE_LINK=wifi): PC drone'un hotspot'una bağlanır; AP aynı karttan, aynı kanalda yayınlanır ---------------------
sta_if() {
	[[ -n $STA_IF ]] && { echo "$STA_IF"; return 0; }
	nmcli -t -f DEVICE,TYPE dev 2>/dev/null | awk -F: -v ap="$AP_IF" '$2=="wifi" && $1!=ap {print $1; exit}'
}

save_conf() { # KEY VAL: ayar dosyasında güncelle ya da ekle
	local k=$1 v=$2
	[[ -f $ENV_FILE ]] || return 0
	if grep -q "^$k=" "$ENV_FILE"; then sed -i "s|^$k=.*|$k=\"$v\"|" "$ENV_FILE"; else echo "$k=\"$v\"" >>"$ENV_FILE"; fi
}

scan_drones() { # SSID<TAB>SİNYAL<TAB>KANAL; sinyale göre azalan, tekrarsız, kendi AP'miz hariç
	nmcli -t -f SSID,SIGNAL,CHAN dev wifi list ifname "$1" --rescan yes 2>/dev/null |
		awk -F: -v pat="$DRONE_SSID_PATTERN" -v self="$AP_SSID" 'index($1, pat)==1 && $1!=self {print $1 "\t" $2 "\t" $3}' |
		sort -t$'\t' -k2,2nr | awk -F'\t' '!seen[$1]++'
}

choose_ssid() { # stdout: seçilen SSID (menü stderr'e)
	local names=() labels=() ssid sig chan
	while IFS=$'\t' read -r ssid sig chan; do
		names+=("$ssid")
		labels+=("$ssid  (sinyal $sig, kanal $chan)")
	done < <(scan_drones "$1")
	((${#names[@]})) || { warn "'$DRONE_SSID_PATTERN*' drone ağı bulunamadı (drone açık ve yakın mı?)"; return 1; }
	if ((${#names[@]} == 1)); then echo "${names[0]}"; return 0; fi
	if [[ ! -t 0 || ! -t 2 ]]; then
		warn "birden çok drone ağı var (${names[*]}); DRONE_SSID=... ya da --drone SSID ver"
		return 1
	fi
	local label
	PS3="Drone seç (numara): "
	select label in "${labels[@]}"; do
		[[ -n $label ]] && { echo "${names[REPLY - 1]}"; return 0; }
	done
	return 1
}

ip2int() { local a b c d; IFS=. read -r a b c d <<<"$1"; echo $(((a << 24) | (b << 16) | (c << 8) | d)); }
cidr_overlap() { # a.b.c.d/n a.b.c.d/m -> 0 çakışıyor
	local ia=${1%/*} la=${1#*/} ib=${2%/*} lb=${2#*/} l mask
	l=$((la < lb ? la : lb))
	mask=$(((0xFFFFFFFF << (32 - l)) & 0xFFFFFFFF))
	(($(($(ip2int "$ia") & mask)) == $(($(ip2int "$ib") & mask))))
}

choose_ap_addr() { # drone ağıyla çakışmayan AP adresi (RALPH drone'u ağ geçidinden bulur; adres serbest)
	if [[ -n $AP_ADDR ]]; then
		[[ -n ${STA_CIDR:-} ]] && cidr_overlap "$AP_ADDR" "$STA_CIDR" && warn "AP_ADDR ($AP_ADDR) drone ağıyla ($STA_CIDR) çakışıyor"
		echo "$AP_ADDR"
		return 0
	fi
	local c
	for c in 10.0.2.100/24 192.168.77.1/24 172.30.77.1/24 10.77.77.1/24; do
		[[ -n ${STA_CIDR:-} ]] && cidr_overlap "$c" "$STA_CIDR" && continue
		echo "$c"
		return 0
	done
	die "çakışmasız AP adresi bulunamadı; AP_ADDR ver"
}

drone_gateway() {
	local sta=$1 gw opt
	gw=$(nmcli -g IP4.GATEWAY dev show "$sta" 2>/dev/null | head -1)
	if [[ -n $gw && $gw != -- ]]; then echo "$gw"; return 0; fi
	opt=$(nmcli -g DHCP4.OPTION dev show "$sta" 2>/dev/null | sed 's/ | /\n/g')
	gw=$(awk -F' = ' '$1=="routers" {print $2; exit}' <<<"$opt" | awk '{print $1}')
	[[ -z $gw ]] && gw=$(awk -F' = ' '$1=="dhcp_server_identifier" {print $2; exit}' <<<"$opt" | awk '{print $1}')
	[[ -z $gw ]] && gw=$(ip -4 route show dev "$sta" 2>/dev/null | awk '/ via / {print $3; exit}')
	[[ -n $gw ]] || return 1
	echo "$gw"
}

pause_other_wifi() { # drone'a bağlıyken NM'nin ofis/ev Wi-Fi'ına geri atlamasını engelle
	local type auto uuid name
	while IFS=: read -r type auto uuid name; do
		[[ $type == 802-11-wireless && $auto == yes && $name != ar-drone-* ]] || continue
		if nmcli con modify uuid "$uuid" connection.autoconnect no >/dev/null 2>&1; then
			echo "$uuid" >>"$RUN/paused-wifi"
		fi
	done < <(nmcli -t -f TYPE,AUTOCONNECT,UUID,NAME con show 2>/dev/null)
}

connect_drone() {
	step "6/9 drone Wi-Fi"
	command -v nmcli >/dev/null || die "nmcli yok (NetworkManager gerekli)"
	local sta ssid prof prev addr gw i pass
	sta=$(sta_if)
	[[ -n $sta ]] || die "Wi-Fi arayüzü bulunamadı (STA_IF ver)"
	[[ -n ${WARN_LEGACY_DRONE:-} ]] && warn "ayar dosyasındaki AR_DRONE=$WARN_LEGACY_DRONE (kablolu) Wi-Fi modunda yok sayıldı; drone adresi Wi-Fi'dan bulunacak"
	ssid=$DRONE_SSID
	if [[ -z $ssid || ${CHOOSE_DRONE:-0} == 1 ]]; then
		say "drone ağları taranıyor ($DRONE_SSID_PATTERN*)..."
		ssid=$(choose_ssid "$sta") || die "drone ağı seçilemedi"
		PERSIST_DRONE=1
	fi
	prof="ar-drone-$ssid"
	prev=$(nmcli -t -f NAME,DEVICE con show --active 2>/dev/null | awk -F: -v d="$sta" '$2==d {print $1; exit}')
	[[ -n $prev && $prev != ar-drone-* ]] && echo "$prev" >"$RUN/prev-wifi"
	pause_other_wifi
	if ! nmcli -t -f NAME con show 2>/dev/null | grep -qx "$prof"; then
		pass=${DRONE_PASS:-${AP_PASS:-Dyn@m1c5}}
		nmcli con add type wifi ifname "$sta" con-name "$prof" ssid "$ssid" wifi-sec.key-mgmt wpa-psk wifi-sec.psk "$pass" \
			ipv4.never-default yes ipv6.method ignore connection.autoconnect no 802-11-wireless.powersave 2 >/dev/null ||
			die "NetworkManager profili oluşturulamadı"
	fi
	say "'$ssid' ağına bağlanılıyor ($sta)"
	if ! nmcli -w 30 con up id "$prof" ifname "$sta" >/dev/null 2>&1; then
		[[ -t 0 && -t 2 ]] || die "'$ssid' bağlantısı kurulamadı (parola? DRONE_PASS ver)"
		read -rsp "'$ssid' Wi-Fi parolası: " pass
		echo
		nmcli con modify "$prof" wifi-sec.psk "$pass" || die "parola yazılamadı"
		nmcli -w 30 con up id "$prof" ifname "$sta" >/dev/null 2>&1 || die "'$ssid' bağlantısı kurulamadı (parola yanlış ya da drone menzil dışı)"
	fi
	for ((i = 0; i < 30; i++)); do
		addr=$(nmcli -g IP4.ADDRESS dev show "$sta" 2>/dev/null | head -1)
		[[ -n $addr ]] && break
		sleep 1
	done
	[[ -n $addr ]] || die "'$ssid' bağlandı ama IP alınamadı (drone DHCP vermiyor mu?)"
	echo "DRONE_PROFILE='$prof'" >"$RUN/net.env" # bundan sonra bir hata olsa bile 'down' Wi-Fi'ı geri alabilsin
	if [[ -z ${AR_DRONE:-} ]]; then
		gw=$(drone_gateway "$sta") || {
			warn "DHCP seçenekleri: $(nmcli -g DHCP4.OPTION dev show "$sta" 2>/dev/null | tr '\n' ';')"
			die "drone adresi bulunamadı (adres $addr). Elle ver: DRONE_ADDR=<drone-ip>:80 scripts/ar.sh up ... ; Wi-Fi'ı geri almak: scripts/ar.sh down"
		}
		AR_DRONE=$gw:$DRONE_PORT
	fi
	[[ ${PERSIST_DRONE:-0} == 1 ]] && save_conf DRONE_SSID "$ssid" # yalnızca bağlantı başarılı olunca (menü ya da --drone seçimi)
	local ch freq
	read -r ch freq < <(iw dev "$sta" info 2>/dev/null | sed -n 's/.*channel \([0-9]*\) (\([0-9]*\) MHz).*/\1 \2/p')
	STA_IF=$sta STA_CIDR=$addr STA_CHANNEL=${ch:-} STA_FREQ=${freq:-}
	{
		echo "AR_DRONE='$AR_DRONE'"
		echo "STA_IF='$STA_IF' STA_CIDR='$STA_CIDR' STA_CHANNEL='${STA_CHANNEL}' STA_FREQ='${STA_FREQ}'"
		echo "DRONE_PROFILE='$prof'"
	} >"$RUN/net.env"
	export AR_DRONE
	ok "drone Wi-Fi: $ssid  adres $addr  drone $AR_DRONE  kanal ${STA_CHANNEL:-?} (${STA_FREQ:-?} MHz)"
	if ! ip -4 route show default 2>/dev/null | grep -v " dev $sta" | grep -q .; then
		warn "başka bir internet yolu yok (Ethernet bağlı değil mi?): bu Wi-Fi drone'a ait, internet bu sırada yok"
	fi
}

restore_wifi() { # wifi modunda: drone profilini bırak, duraklatılan profilleri aç, önceki Wi-Fi'a dön
	[[ -f $RUN/net.env || -f $RUN/paused-wifi || -f $RUN/prev-wifi ]] || return 0
	# shellcheck disable=SC1091
	[[ -f $RUN/net.env ]] && source "$RUN/net.env"
	command -v nmcli >/dev/null || return 0
	[[ -n ${DRONE_PROFILE:-} ]] && nmcli con down id "$DRONE_PROFILE" >/dev/null 2>&1
	if [[ -f $RUN/paused-wifi ]]; then
		local u
		while read -r u; do
			[[ -n $u ]] && nmcli con modify uuid "$u" connection.autoconnect yes >/dev/null 2>&1
		done < <(sort -u "$RUN/paused-wifi")
		rm -f "$RUN/paused-wifi"
	fi
	if [[ -f $RUN/prev-wifi ]]; then
		local prev
		prev=$(cat "$RUN/prev-wifi")
		nmcli -w 20 con up id "$prev" >/dev/null 2>&1 && ok "önceki Wi-Fi geri bağlandı: $prev" || warn "'$prev' otomatik bağlanamadı (NetworkManager deneyecek)"
		rm -f "$RUN/prev-wifi"
	fi
	rm -f "$RUN/net.env"
}

load_net_state() { # connect_drone başka bir çalıştırmada yapıldıysa STA bilgisini oku (AR_DRONE'u ezmeden)
	[[ -z ${STA_CIDR:-} && -f $RUN/net.env ]] || return 0
	local keep=$AR_DRONE
	# shellcheck disable=SC1091
	source "$RUN/net.env"
	[[ -n $keep ]] && AR_DRONE=$keep
	return 0
}

setup_ralph_redirect() { # RALPH sabit 10.0.2.100'e gider; ap0 farklı alt ağdaysa yerel proxy portuna yönlendir
	local dst=${RALPH_DRONE_IP:-10.0.2.100} port=${AR_LISTEN##*:} ap_ip
	[[ $port =~ ^[0-9]+$ ]] || port=80
	ap_ip=$(ip -4 -o addr show dev "$AP_IF" 2>/dev/null | awk '{sub(/\/.*/,"",$4); print $4; exit}')
	[[ -n $ap_ip && $ap_ip != "$dst" ]] || return 0
	command -v iptables >/dev/null || { warn "iptables yok; RALPH yönlendirmesi ($dst:$port -> :$port) eklenemedi"; return 0; }
	need_sudo
	if ! sudo iptables -t nat -C PREROUTING -i "$AP_IF" -d "$dst" -p tcp --dport "$port" -j REDIRECT --to-ports "$port" 2>/dev/null; then
		sudo iptables -t nat -A PREROUTING -i "$AP_IF" -d "$dst" -p tcp --dport "$port" -j REDIRECT --to-ports "$port" || die "iptables REDIRECT kuralı eklenemedi"
	fi
	{
		echo "REDIR_IF='$AP_IF'"
		echo "REDIR_DST='$dst'"
		echo "REDIR_PORT='$port'"
	} >"$RUN/redirect.env"
	ok "RALPH yönlendirmesi aktif: $AP_IF ($dst:$port -> :$port)"
}

clear_ralph_redirect() {
	[[ -f $RUN/redirect.env ]] || return 0
	local REDIR_IF="" REDIR_DST="" REDIR_PORT=""
	# shellcheck disable=SC1091
	source "$RUN/redirect.env"
	if [[ -n $REDIR_IF && -n $REDIR_DST && -n $REDIR_PORT ]] && command -v iptables >/dev/null; then
		need_sudo
		while sudo iptables -t nat -C PREROUTING -i "$REDIR_IF" -d "$REDIR_DST" -p tcp --dport "$REDIR_PORT" -j REDIRECT --to-ports "$REDIR_PORT" 2>/dev/null; do
			sudo iptables -t nat -D PREROUTING -i "$REDIR_IF" -d "$REDIR_DST" -p tcp --dport "$REDIR_PORT" -j REDIRECT --to-ports "$REDIR_PORT" || break
		done
		ok "RALPH yönlendirmesi temizlendi ($REDIR_IF $REDIR_DST:$REDIR_PORT)"
	fi
	rm -f "$RUN/redirect.env"
}

start_ap() {
	step "6b/9 sahte drone AP'si"
	load_net_state
	if ap_running; then
		ok "AP zaten açık"
	elif [[ $DRONE_LINK == wifi ]]; then
		local addr base hw=g
		addr=$(choose_ap_addr)
		base=${addr%.*}
		[[ ${STA_FREQ:-0} -ge 4900 ]] && hw=a
		[[ ${STA_FREQ:-0} -ge 5170 && ${STA_FREQ:-0} -le 5330 ]] && warn "drone 5 GHz kanal ${STA_CHANNEL} üzerinde: TR'de 5 GHz 36-64'te AP yasak (NO-IR), AP açılmayabilir; ikinci Wi-Fi adaptörü gerekebilir"
		say "AP aynı karttan, drone ile aynı kanalda (${STA_CHANNEL:-?}) açılıyor: SSID=$AP_SSID adres=$addr"
		need_sudo
		env SKIP_STA_RELEASE=1 STA_IF="$STA_IF" AP_IF="$AP_IF" SSID="$AP_SSID" ${AP_PASS:+PASS="$AP_PASS"} \
			${STA_CHANNEL:+CHANNEL="$STA_CHANNEL"} HW_MODE="$hw" AP_ADDR="$addr" DHCP_RANGE="${base}.101,${base}.150,12h" \
			"$AP_UP" || die "AP açılamadı (kart aynı anda STA+AP desteklemiyor olabilir: iw list | grep -A8 'valid interface combinations')"
	else
		warn "AP açılıyor: wifi internet bırakılır (kart tek kanal). Kablolu internetin varsa etkilenmez. Geri almak: scripts/ar.sh down"
		need_sudo
		"$AP_UP" || die "AP açılamadı (scripts/ap-up.sh çıktısına bak)"
	fi
	setup_ralph_redirect
	local dh=${AR_DRONE%:*}
	if ping -c1 -W2 "$dh" >/dev/null 2>&1; then ok "drone erişilebilir: $dh"; else warn "drone ($dh) ping'e yanıt vermiyor: bağlantı/IP kontrol et. Proxy yine de başlatılıyor."; fi
}

# ---------------------------------------------------------------------------------------------------- 7-8) worker + proxy
pick_scene() {
	SCENE=scene.json
	if ! .venv/bin/python - <<'PY' 2>/dev/null; then
import json, sys
sys.path.insert(0, "tools/p0")
import scenefile as sf
s = sf.load("scene.json")
assert "camera" in s and "car" in s
PY
		SCENE=scene.example.json
		warn "scene.json yok ya da eski şemalı: ÖRNEK sahne kullanılıyor ($SCENE). Tag konumları gerçek değil: poz sonuçları anlamsız olur. Yeni şemaya geçir (docs/STATUS.md, scene.example.json)."
	fi
}

start_worker() {
	step "7/9 worker"
	local rend="box"
	[[ $WITH_UNREAL == 1 ]] && rend="tcp:127.0.0.1:$RENDER_PORT"
	start_win worker "source .venv/bin/activate && cd tools/arworker && AR_ENCODER=\${AR_ENCODER:-auto} AR_ANCHOR=\"${AR_ANCHOR:-0}\" ${AR_MOUNT_FILE:+AR_MOUNT_FILE=\"$AR_MOUNT_FILE\"} python3 worker.py --listen \"$WORKER_SOCK\" --renderer \"$rend\""
	local i
	for ((i = 0; i < 30; i++)); do [[ -S $WORKER_SOCK ]] && break; sleep 0.5; done
	[[ -S $WORKER_SOCK ]] || { tail -n 15 "$RUN/worker.log" 2>/dev/null; die "worker soketi oluşmadı: $WORKER_SOCK"; }
	ok "worker dinliyor: $WORKER_SOCK (renderer=$rend)"
}

start_proxy() {
	step "8/9 proxy"
	[[ -n $AR_DRONE ]] || die "drone adresi yok (AR_DRONE/DRONE_ADDR ya da Wi-Fi bağlantısı)"
	pick_scene
	start_win proxy "AR_DRONE=\"$AR_DRONE\" AR_LISTEN=\"$AR_LISTEN\" AR_STATUS=\"$AR_STATUS\" AR_SCENE=\"$SCENE\" AR_WORKER=\"$WORKER_SOCK\" AR_REC_DIR=\"$ROOT/rec\" AR_TELEMETRY=\"${AR_TELEMETRY:-0}\" AR_ANCHOR=\"${AR_ANCHOR:-0}\" AR_PROBE_HEADERS=\"${AR_PROBE_HEADERS:-}\" ./ar-proxy"
	if wait_port "${AR_STATUS%:*}" "${AR_STATUS##*:}" 20; then
		ok "proxy ayakta: dinleme $AR_LISTEN -> drone $AR_DRONE (sahne: $SCENE)"
	else
		tail -n 15 "$RUN/proxy.log" 2>/dev/null
		die "proxy başlamadı (log: $RUN/proxy.log)"
	fi
}

# ---------------------------------------------------------------------------------------------------- komutlar
cmd_status() {
	local w
	echo "${B}tmux oturumu '$SESSION':${N}"
	if tmux has-session -t "$SESSION" 2>/dev/null; then tmux list-windows -t "$SESSION" -F '  #{window_name}'; else echo "  (yok)"; fi
	echo "${B}portlar:${N}"
	for w in "127.0.0.1 $RENDER_PORT render(Unreal)" "${AR_STATUS%:*} ${AR_STATUS##*:} proxy-status"; do
		# shellcheck disable=SC2086
		set -- $w
		if wait_port "$1" "$2" 1; then echo "  ${G}açık${N}  $3 ($1:$2)"; else echo "  ${R}kapalı${N} $3 ($1:$2)"; fi
	done
	[[ -S $WORKER_SOCK ]] && echo "  ${G}açık${N}  worker ($WORKER_SOCK)" || echo "  ${R}kapalı${N} worker ($WORKER_SOCK)"
	ap_running && echo "  ${G}açık${N}  sahte drone AP ($AP_SSID)" || echo "  ${Y}kapalı${N} sahte drone AP"
	if [[ $DRONE_LINK == wifi ]] && command -v nmcli >/dev/null; then
		local sta
		sta=$(sta_if)
		echo "${B}drone Wi-Fi ($sta):${N} $(nmcli -g GENERAL.CONNECTION dev show "$sta" 2>/dev/null | head -1)  adres $(nmcli -g IP4.ADDRESS dev show "$sta" 2>/dev/null | head -1)  drone ${AR_DRONE:-?}"
	fi
	if command -v jq >/dev/null && s=$(curl -s --max-time 2 "http://$AR_STATUS/status"); then
		echo "${B}proxy /status:${N}"
		echo "$s" | jq -r '"  oturum  ws=\(.ws_sessions) drone_video=\(.drone_streaming_sessions)  AU=\(.video_aus) SEI=\(.video_aus_with_sei)",
			"  worker  aktif_oturum=\(.worker.active_sessions // "-") çıkış=\(.worker.outputs // "-") düşüş=\(.worker.fallbacks // "-") süre_p95_ms=\(.worker.worker_total_ms.p95 // "-")",
			"  saat    senkron=\(.clock.synced // false) belirsizlik_ms=\(.clock.uncertainty_ms // "-")",
			"  gecikme yakalanma->proxy çıkış p95 ms=\(.relay.capture_to_proxy_out_ms.p95 // "-")"'
	fi
}

cmd_down() {
	step "kapatılıyor"
	tmux has-session -t "$SESSION" 2>/dev/null && tmux kill-session -t "$SESSION" && ok "tmux oturumu kapandı"
	if [[ -f $UE_PROJECT ]]; then stop_unreal; fi
	rm -f "$WORKER_SOCK"
	clear_ralph_redirect
	if ap_running; then
		need_sudo
		if [[ $DRONE_LINK == wifi ]]; then NO_RESTORE_STA=1 "$AP_DOWN" --quiet && ok "AP kapandı"; else "$AP_DOWN" && ok "AP kapandı, wifi geri alınıyor"; fi
	fi
	[[ $DRONE_LINK == wifi ]] && restore_wifi
	ok "tamam"
}

cmd_logs() {
	local f="$RUN/${1:-proxy}.log"
	[[ -f $f ]] || die "log yok: $f (unreal|worker|proxy)"
	exec tail -n 60 -f "$f"
}

cmd_probe() {
	ensure_venv
	exec .venv/bin/python tools/arworker/render_probe.py --addr "tcp:127.0.0.1:$RENDER_PORT" --scene scene.example.json --out "$RUN/probe_out"
}

cmd_gate() { # eşli gecikme ölçümü: doğrudan drone vs proxy
	[[ -x ./ar-probe ]] || die "ar-probe yok: önce scripts/ar.sh setup"
	local pport=${AR_LISTEN##*:}
	say "eşli gecikme ölçümü 60 sn (drone ${AR_DRONE} <-> proxy 127.0.0.1:$pport); RALPH başka izleyici olarak bağlı olmamalı"
	# shellcheck disable=SC2086
	./ar-probe pair -direct "ws://$AR_DRONE/ws/ext" -proxy "ws://127.0.0.1:$pport/ws/ext" -dur 60s -out "$RUN/gate.json" $GATE_ARGS
}

cmd_drone() { # drone ağını tara, seç ve ayar dosyasına kaydet (bağlanmaz)
	command -v nmcli >/dev/null || die "nmcli yok"
	local sta ssid
	sta=$(sta_if)
	[[ -n $sta ]] || die "Wi-Fi arayüzü bulunamadı"
	ssid=$(choose_ssid "$sta") || die "drone ağı seçilemedi"
	save_conf DRONE_SSID "$ssid"
	ok "seçildi ve kaydedildi: $ssid (bağlanmak için: scripts/ar.sh up)"
}

cmd_setup() {
	ensure_packages
	build_go
	ensure_venv
	[[ $WITH_UNREAL == 1 ]] && ensure_unreal
	ok "kurulum tamam. Başlatmak için: scripts/ar.sh up"
}

cmd_up() {
	local a
	for a in "$@"; do
		case $a in
		--no-ap) WITH_AP=0 ;;
		--no-unreal) WITH_UNREAL=0 ;;
		--no-probe) RUN_PROBE=0 ;;
		--rebuild-unreal) REBUILD_UNREAL=1 ;;
		--no-wifi) NO_WIFI=1 ;;
		--choose-drone) CHOOSE_DRONE=1 ;;
		--drone) shift_next=1 ;;
		--drone=*) DRONE_SSID=${a#--drone=} PERSIST_DRONE=1 ;;
		*) if [[ ${shift_next:-0} == 1 ]]; then DRONE_SSID=$a PERSIST_DRONE=1 shift_next=0; else die "bilinmeyen seçenek: $a"; fi ;;
		esac
	done
	cmd_setup
	[[ $WITH_UNREAL == 1 ]] && start_unreal
	[[ $DRONE_LINK == wifi && ${NO_WIFI:-0} != 1 ]] && connect_drone
	[[ $WITH_AP == 1 ]] && start_ap
	start_worker
	start_proxy
	step "9/9 özet"
	cmd_status
	echo
	ok "hazır. RALPH'ı sahte drone AP'sine bağla; loglar: tmux attach -t $SESSION   (pencere değiştir: Ctrl+b n; çık: Ctrl+b d)"
	echo "   durum: scripts/ar.sh status   gecikme kapısı: scripts/ar.sh gate   kapat: scripts/ar.sh down"
}

main() {
	local cmd=${1:-up}
	[[ $# -gt 0 ]] && shift
	case $cmd in help | -h | --help) sed -n '2,17p' "${BASH_SOURCE[0]}"; exit 0 ;; esac
	load_config
	write_default_config
	case $cmd in
	up) cmd_up "$@" ;;
	setup) cmd_setup ;;
	drone) cmd_drone ;;
	status) cmd_status ;;
	down) cmd_down ;;
	logs) cmd_logs "$@" ;;
	probe) cmd_probe ;;
	gate) cmd_gate ;;
	*) die "bilinmeyen komut: $cmd (up|setup|drone|status|down|logs|probe|gate)" ;;
	esac
}
main "$@"