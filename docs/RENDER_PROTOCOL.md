# Uzak renderer protokolü AR-RS/1

Worker (`tools/arworker`, istemci) ↔ render sunucusu (Unreal eklentisi `unreal/ARRenderServer` ya da `mock_render_server.py`).
Worker her karede kamera pozunu yollar, **ideal pinhole** (kare piksel, ana nokta merkez) bir **şeffaf zeminli araç katmanı** alır;
gerçek kameraya (ana nokta kayması, fx≠fy, lens bozulması) çevirmeyi ve videoyla birleştirmeyi worker yapar (`remote_renderer.py`).

Seçim: `AR_RENDERER=tcp:HOST:PORT` (ya da unix soket yolu; varsayılan `box` = sahte kutu). `AR_RENDER_TIMEOUT_MS` (40),
`AR_RENDERER_FALLBACK=box`. Her worker oturumu kendi bağlantısını açar; Unreal aynı anda tek istemci kabul eder.

## Çerçeve
`u32 BE uzunluk (tür baytı dahil) | u8 tür | gövde`. Çok baytlı değerler big-endian, float32 IEEE-754 BE.

| tür | yön | gövde |
|---|---|---|
| 1 HELLO | W→R | JSON: `proto, width, height, fov_h_deg, vehicle{model, center_cm[3], ground_cm[3], yaw_deg, length_m, width_m, height_m}, light{...}` |
| 2 READY | R→W | JSON `{proto:1, engine, accepts_resize}` |
| 3 FRAME_REQ | W→R | `id u32 \| flags u8 \| pos[3] f32 \| fwd[3] f32 \| right[3] f32 \| up[3] f32` (53 bayt) |
| 4 FRAME_RESP | R→W | `id u32 \| flags u8 \| w u16 \| h u16 \| BGRA8 w*h*4` (satır satır, üstten alta) |
| 5 ERROR | R→W | JSON `{msg}` |

HELLO her bağlantıda ve çözünürlük/kalibrasyon/sahne değişince yeniden gönderilir. RESP `flags` bit0 = RGB alfa ile çarpılmış (premultiplied);
değilse worker çarpar. Alfa = kaplama; gölge = siyah RGB + kısmi alfa. FRAME_RESP `w,h` HELLO ile aynı olmalı.
Worker yanıtı `timeout` içinde alamazsa son katmanı en çok 3 kare tutar, sonra araçsız (ya da kutu) devam eder; geç gelen eski `id`'ler atılır.

## Koordinatlar (en kritik kısım)
- Saha (scene.json): NED, sağ-elli, metre: x kuzey, y doğu, z **aşağı**. Araç `pos` = kutu merkezi, `yaw_deg` x→y yönünde.
- Protokol: Unreal dünyası, sol-elli, santimetre: **X=kuzey, Y=doğu, Z=yukarı**. Dönüşüm `(n, e, d) → (100n, 100e, −100d)`. Üstten bakınca
  iki çerçeve aynı görünür (kuzey ileri, doğu sağ): ayna yok, yalnızca Z işareti döner. Yaw işareti aynı (Unreal yaw X→Y).
- Kamera: `pos` konum (cm); `fwd, right, up` birim vektörler (Unreal çerçevesinde). Unreal'da dönüş `FRotationMatrix::MakeFromXZ(fwd, up)`.
- `vehicle.center_cm` kutu merkezi; `ground_cm` merkezin kutu tabanına (zemine) izdüşümü. Model pivotu taban ortasındaysa `ground_cm`'e yerleştirilir.
- FOV: `fov_h_deg` yatay, `2·atan(w / 2fx)`; render hedefi `w×h`.

## Doğrulama
`tools/arworker/render_probe.py --addr tcp:HOST:PORT`: 10 bilinen pozda sunucu katmanını, Unreal koordinatlarında bağımsız hesap yapan referansla
(`mock_render_server.render_layer`) karşılaştırır (alfa maskesi IoU + ağırlık merkezi kayması, yan yana PNG). Unreal'da `bUseCalibrationBox`
açıkken (aracın boyutunda küp) IoU ≥ 0.9 beklenir. Aynalı kamera, yanlış yaw, yanlış ölçek/FOV testlerde yakalanır (`test_remote_renderer.py`).
