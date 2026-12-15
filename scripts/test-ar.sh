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
export RENDER_PORT=$RP WORKER_SOCK=$T/w.sock UE_ENGINE=$T/UE UE_PROJECT=$T/proj/ARRender.uproject WITH_AP=0
PASS=0 FAIL=0
cleanup() { "$ROOT/scripts/ar.sh" down >/dev/null 2>&1; rm -rf "$T"; }
trap cleanup EXIT
check() { # açıklama, komut...
	local d=$1
	shift
	if "$@"; then echo "  ok   $d"; PASS=$((PASS + 1)); else echo "  FAIL $d"; FAIL=$((FAIL + 1)); fi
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

echo
echo "sonuç: $PASS geçti, $FAIL kaldı"
[[ $FAIL -eq 0 ]]
