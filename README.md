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
Ortam: `AR_LISTEN, AR_DRONE, AR_REC_DIR, AR_STATUS (127.0.0.1:9090/status), AR_SCENE`.

## Paketler ve faz durumu
| Paket | Görev | Durum |
|---|---|---|
| `internal/grpcproxy` | h2c gRPC + REST ters vekil, metadata/trailer aynen, her komut kaydı | testli (P1) |
| `internal/camws` | `/ws/ext` 1:1 oturum köprüsü (başlıklar taşınır), `camera-service` ayrımı | testli (P1) |
| `internal/sei` | MVC-SYNC-TS-001 parse/inject/strip | testli |
| `internal/recorder` | `events.jsonl` + `video.h264` truth kaydı | testli |
| `internal/scene` | surveyed tag + araç + anchor (saha çerçevesi) | testli |
| `internal/rtcrelay` | pion RTP röle + PLI + NACK/TWCC (`-tags pion`) | uçtan uca loopback testli (SEI özdeş); gerçek drone ile denenmedi |
| `internal/pipeline` | P2 sözleşmeleri (NVDEC / AprilTag PnP / GPU render / NVENC) | yalnızca arayüz |

## Sırada (plandaki fazlar)
- **P0 (offline):** kamera kalibrasyonu, boş sahada tag'li yörünge, 5+ araç modelini kayıtlı karelere render et, YOLO'yu çalıştır; **gerçek zamanlı renderer'ı bu kapı belirler**.
- **P1:** `-tags pion` ile röle, gecikme ölçümü (hedef ≤ 80 ms), SEI özdeşliği.
- **P2:** `pipeline.Stage` içine decode → pose → render → encode.

Güncel durum ve sıradaki işler: `docs/STATUS.md`.
