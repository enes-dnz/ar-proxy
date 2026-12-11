# AR worker protokolü ve P2 hattı

```
drone --RTP--> [rtcrelay] --AU_IN--> worker: decode -> tag PnP -> filtre -> render -> encode --AU_OUT--> [rtcrelay] --RTP--> RALPH
                  |                                                                                   ^
                  +-- SEI damgası (seq, ts_mono_ns) AU_IN'den okunur, AU_OUT'a BİREBİR geri yazılır ----+
```
Go (`internal/rtcrelay/process.go`) RTP <-> access unit çevirir; piksel işi worker'dadır (`tools/arworker`).
`AR_WORKER` boşsa hiçbiri çalışmaz: P1 saf aktarım. Worker bağlantısı oturum (RALPH WebSocket'i) başınadır.

## Soket çerçevesi
`u32 BE uzunluk (tür baytı dahil) | u8 tür | gövde`. Üst sınır 16 MiB. Unix soket ya da `tcp:host:port`.

| tür | yön | gövde |
|---|---|---|
| 1 HELLO | Go→W | JSON `{proto:1, width, height, fps, bitrate_kbps, gop, scene}` (width/height 0 = akıştan) |
| 2 READY | W→Go | JSON `{proto, decoder, encoder, renderer}` |
| 3 AU_IN | Go→W | `id u32 | rtp_ts u32 | flags u8 | Annex-B AU` |
| 4 AU_OUT | W→Go | `id u32 | rtp_ts u32 | flags u8 | meta_len u16 | meta JSON | Annex-B AU` |
| 5 FORCE_KEY | Go→W | boş: sıradaki çıkış IDR (RALPH PLI) |
| 6 NEED_KEY | W→Go | boş: decoder senkronu kaybetti, drone'dan IDR iste |
| 7 SCENE | Go→W | JSON sahne (canlı yenileme) |

Bayraklar: `1` KEY, `2` DISCONT (AU_IN: öncesinde kayıp, decoder sıfırla), `4` DROPPED (AU_OUT: çıkış yok).
AU_OUT meta (`Pose`): `ok, held, tags, reproj_px, pos[3] (kamera merkezi, saha NED), rvec[3], decode_ms, pose_ms, render_ms, encode_ms, total_ms`.
Her AU_IN için tam bir AU_OUT döner (DROPPED dahil), aynı sırayla. Encoder B-kare üretmez, çıkışta SEI YOKTUR.

## Go tarafı davranışı (rtcrelay)
- **pass**: worker yok/bağlanamıyor/IDR bekleniyor → drone RTP'si aynen RALPH'a (seq yeniden numaralanır, sürekli kalır).
- **active**: ilk sağlam IDR'de geçilir; raw RTP gitmez, worker çıkışı gider. Geçişte worker encoder'ına IDR zorlanır.
- Worker kuyruğu dolarsa (`Submit` asla bloklanmaz) ya da RTP kaybı olursa: AU atılır, drone'dan PLI istenir, bir sonraki IDR'ye kadar AU gönderilmez (RALPH bu sürede son kareyi görür).
- Worker kopunca: pass'e dönülür, bozuk P-kareleri RALPH'a gitmesin diye yeni anahtar karenin başına kadar raw RTP tutulur, drone'dan PLI istenir; arka planda saniyede bir yeniden bağlanılır.
- RALPH PLI/FIR: active iken worker'a `FORCE_KEY` (drone'a gitmez), pass iken drone'a.
- Çıkışa girişteki SEI geri yazılır (`sei.Inject`); RALPH `GetSyncData(ts_mono_ns)` eşleşmesi gRPC aynen geçtiği için sürer.
- Kayıt: `video_ar.h264` (işlenmiş akış, ilk kullanımda oluşur) + `events.jsonl` içinde kare başına `pose` olayı.

## Ayarlar
`AR_WORKER` (yol ya da `tcp:h:p`), `AR_ENC_KBPS` (1500), `AR_ENC_GOP` (25), `AR_FPS` (25), `AR_CLOCKSYNC_S` (2; 0 = kapalı), `AR_PROBE_HEADERS`.
Worker tarafı: `AR_ENCODER=auto|libx264|h264_nvenc`, `AR_DECODER=auto|h264|h264_cuvid`, `AR_TAG_REFINE`. READY yanıtı SEÇİLEN backend'i bildirir. `/status` → `worker`
(`active_sessions, submitted, outputs, queue_drop, fallbacks, need_key, pose_ok/held, no_pose, worker_total_ms, submit_to_out_ms`).

## Bilinen riskler (gerçek RALPH ile doğrulanmadı)
1. Pass→active geçişinde SPS/PPS değişir (drone High/640x360, libx264 çıkışı farklı SPS). MediaCodec'in aynı çözünürlükte
   satır-içi SPS değişimini kaldırması beklenir ama RALPH'ta denenmedi.
2. NVENC/NVDEC kodu var (açılamazsa libx264/h264'e düşer, loglanır) ama GPU'lu makinede HİÇ çalıştırılmadı. Sandbox CPU: 360p encode 1.7 ms, 1080p 13.7 ms; `bench_codec.py`.
3. ≤ 80 ms kapısı gerçek drone ile ölçülmedi: `docs/LATENCY_GATE.md` (`ar-probe`).
