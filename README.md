# ar-proxy (sky/tools/ar-proxy)

Sky Lite drone ile GCS (RALPH) arasına giren Go vekili. Mimari: `docs/PLAN.md` (yönetimin PNG planı).
GCS değişmez. **Drone telemetrisi ve ToF/sanal engel (planın pembe kısmı) bu sürümde YOK** — ihtiyaç olursa sonra eklenecek.

## Çalıştırma
```bash
go test ./...                                      # pion'suz
go test -tags pion ./...                           # + WebRTC röle uçtan uca testi
go build -o ar-proxy ./cmd/ar-proxy               # signaling aynen iletilir (medya doğrudan akar)
# WebRTC röle (video önce proxy'den geçer):
go get github.com/pion/webrtc/v4 github.com/pion/rtcp && go build -tags pion -o ar-proxy ./cmd/ar-proxy
cp scene.example.json scene.json                  # surveyed tag'leri ve aracı sahana göre düzenle
AR_DRONE=10.0.2.100:80 AR_LISTEN=:80 ./ar-proxy   # :80 için setcap cap_net_bind_service veya iptables REDIRECT
```
Ortam: `AR_LISTEN, AR_DRONE, AR_REC_DIR, AR_STATUS (127.0.0.1:9090/status), AR_SCENE, AR_TAP, AR_WORKER (boşsa P2 kapalı), AR_ENC_KBPS, AR_ENC_GOP, AR_FPS, AR_CLOCKSYNC_S, AR_PROBE_HEADERS` (varsayılan `GetStreamQuality,GetStatus`: yolu bu alt dizgileri içeren RPC'lerin drone yanıtları `events.jsonl`'e yazılır).

## Ağ topolojisi (varsayılan: drone Wi-Fi'dan)
```
drone (hotspot MVCSKYLITE-xxxx, 2.4 GHz) --Wi-Fi--> PC wlan0 (istemci) -> ar-proxy -> PC ap0 (MVCSKYLITE-AR, AYNI kart, AYNI kanal) --Wi-Fi--> RALPH tableti
                                                      PC Ethernet = internet (drone ağına varsayılan rota verilmez)
```
`scripts/ar.sh` drone ağını tarar (`MVCSKYLITE-*`), seçtirir (`scripts/ar.sh drone`, `up --drone SSID`; seçim `scripts/ar.env`'e kaydedilir), NetworkManager profiliyle bağlanır
(`ipv4.never-default`, güç tasarrufu kapalı), drone adresini ağ geçidinden bulur, AP'yi drone'un kanalında açar ve AP alt ağını drone'unkiyle çakışmayacak şekilde seçer
(RALPH drone'u ağ geçidinden bulur, adres serbesttir). Kart "managed + AP, tek kanal" kombinasyonunu desteklemeli (`iw list | grep -A8 'valid interface combinations'`).
Kablolu eski düzen: `DRONE_LINK=eth` (drone 192.168.2.10 kablolu, AP için Wi-Fi bırakılır).
**Dikkat:** aynı kartta iki bağlantı aynı kanalı/zaman diliminin paylaşır; gecikmeyi `scripts/ar.sh gate` ile ölç. Gerekirse AP için ikinci (USB) Wi-Fi adaptörü kullan.

## Tek komutla her şey: `scripts/ar.sh`
```
scripts/ar.sh            # = up: paketler, Go derleme, venv, Unreal (derle/başlat), AP, worker, proxy
scripts/ar.sh setup      # yalnızca internet gerektiren kurulumlar (AP açılmadan önce)
scripts/ar.sh status | logs [unreal|worker|proxy] | probe | gate | down
scripts/test-ar.sh       # betiğin kendisini sahte Unreal ile sınar (gerçek Unreal/AP gerekmez)
```
İlk çalıştırmada `scripts/ar.env` üretilir (Unreal motor/proje yolu, drone adresi, bayraklar). Her şey tmux oturumu `ar` içinde çalışır
(`tmux attach -t ar`). Sıra bilerek: internet gerektirenler önce, sahte AP en son (AP wifi interneti bırakır; `scripts/ar.sh down` geri alır).

## Sahte drone AP'si ile bağlanma (RALPH değişmeden), elle

RALPH `MVCSKYLITE*` Wi-Fi'ını tarayıp drone'a bağlanır; bu yüzden PC aynı adı yayınlar ve proxy drone adresinde (`10.0.2.100:80`) durur.
Gerçek drone PC'ye kablolu bağlı olmalı (`AR_DRONE`, varsayılan `192.168.2.10:80`). Gerekenler: `hostapd dnsmasq iw jq`.

```
sudo scripts/ap-up.sh     # AP + DHCP (internet wifi'ı bırakılır; kart tek kanal)
scripts/run-proxy.sh      # -tags pion ile derler, :80 için setcap, çalıştırır
scripts/status.sh -w      # oturum, video, gecikme/kayıp sayaçları
sudo scripts/ap-down.sh   # geri al
```
Ayarlar ortam değişkenleriyle (`SSID`, `HW_MODE`, `CHANNEL`, `AP_ADDR`, ...); ayrıntı script başlıklarında.
TR'de 5 GHz 36-64 kanallarında AP yasak (NO-IR), bu yüzden varsayılan 2.4 GHz kanal 6.

## Gerçek drone'dan veri toplama (P1 / P0 girdisi)
RALPH'ı proxy'ye bağla, bir süre video izle, sonra `rec/<zaman>/` altına bak:
```bash
D=$(ls -d rec/*/ | tail -1)
# 1) GetStreamQuality / GetStatus yanıtları (ham protobuf); proto'su yoksa:
jq -r 'select(.kind=="resp")|[.data.path,.data.pb]|@tsv' $D/events.jsonl
jq -r 'select(.kind=="resp" and (.data.path|contains("GetStreamQuality")))|.data.pb' $D/events.jsonl | head -1 | base64 -d | protoc --decode_raw
# 2) drone'un H.264 akışı (SPS/PPS/SEI dahil, Annex-B) + codec/SDP tanıları
ffprobe -hide_banner $D/video.h264
jq -c 'select(.kind=="drone_track" or .kind=="sdp")' $D/events.jsonl
curl -s 127.0.0.1:9090/status   # video_aus / video_aus_with_sei
```

## Paketler ve faz durumu
| Paket | Görev | Durum |
|---|---|---|
| `internal/grpcproxy` | h2c gRPC + REST ters vekil, metadata/trailer aynen, her komut kaydı | testli (P1) |
| `internal/camws` | `/ws/ext` 1:1 oturum köprüsü (başlıklar taşınır), `camera-service` ayrımı | testli (P1) |
| `internal/sei` | MVC-SYNC-TS-001 parse/inject/strip | testli |
| `internal/recorder` | `events.jsonl` + `video.h264` truth kaydı | testli |
| `internal/scene` | surveyed tag + araç + anchor (saha çerçevesi) | testli |
| `internal/rtcrelay` | pion RTP röle + PLI + NACK/TWCC (`-tags pion`) | uçtan uca loopback testli (SEI özdeş); gerçek drone ile denenmedi |
| `internal/arworker` | worker soket protokolü, istemci, sahte worker | testli (gerçek Python worker ile de) |
| `internal/clocksync` | drone CLOCK_MONOTONIC ofseti (`GetSyncData` sondası) | testli |
| `internal/gate`, `internal/viewer`, `cmd/ar-probe` | gecikme kapısı ölçümü (RALPH benzeri izleyici) | testli |

## Sırada (plandaki fazlar)
- **P0 (offline):** kamera kalibrasyonu, boş sahada tag'li yörünge, araç modelini kayıtlı karelere render et, poz jitter'ı; **gerçek zamanlı renderer'ı bu adım belirler**.
- **P1:** `-tags pion` ile röle, SEI özdeşliği, eklenen gecikme ≤ 80 ms (`ar-probe`, `docs/LATENCY_GATE.md`).
- **P2:** AR worker (`AR_WORKER`, `tools/arworker`, `docs/WORKER.md`): decode → poz → render → encode. Renderer: sahte kutu ya da uzak (`AR_RENDERER=tcp:...`, `docs/RENDER_PROTOCOL.md`, Unreal eklentisi `unreal/`).

Güncel durum ve sıradaki işler: `docs/STATUS.md`.
