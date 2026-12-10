# Durum: PNG planına göre (2026-12-10)

Kapsam kararları: **pembe kısım (ToF `SetVirtualObstacles`) şimdilik YOK**. Tag'ler duvarda, belli aralık ve
yükseklikte; uçuş hep aynı yerde; tag'ler kareden çıkmaz (poz kopması senaryosu tasarımda yok sayılır).
Araç görseli Unreal Engine ile üretilir.

| PNG kutusu | Durum |
|---|---|
| h2c reverse proxy (RPC + metadata aynen) | var, testli |
| `/ws/ext` köprüsü | **yeniden yazıldı:** RALPH başına 1:1 drone oturumu, başlıklar taşınır, camera-service dışı/tüketilmeyen mesaj bayt bayt geçer, ilk mesajlar kaybolmaz |
| Ingest (pion WebRTC) + SEI okuma | var; **uçtan uca loopback testi geçiyor** (sahte drone → proxy → sahte RALPH, SEI özdeş). NACK/TWCC interceptor'ları eklendi, ICE adayları SDP'den önce gitmiyor |
| Camera pose (AprilTag PnP) | **YOK** (arayüz var) |
| Renderer (Unreal) | **YOK** (arayüz var) |
| NVENC/encode + SEI kopyası | **YOK** (SEI yazma/okuma kodu var, encode yok) |
| Scene manager | kısmen: tag/araç/anchor var; **kamera intrinsics, duvar tag yerleşimi, ışık/HDRI, araç modeli yolu yok** |
| Clock (CM4 ofseti) | **YOK** |
| Recorder (truth) | düzeltildi: 250 ms'de bir diske yazılır, `t_wall_ns`, sıkıştırılmış/büyük komutlar da kayıtlı. Hâlâ yok: kare başına poz, kompozit video (P2 ile) |
| Gecikme ölçümü (P1 kapısı ≤ 80 ms) | **YOK** |
| Pembe: ToF sanal engel | kapsam dışı (sonra) |

## RALPH tarafından doğrulananlar (WebRtcClient / CameraServiceSignalingChannel / SeiTapVideoDecoderFactory / CameraService)
- **Video yalnızca WebRTC'den** gelir (`StreamMedia` RALPH'ta kullanılmıyor) → `StreamMedia` yeniden yazımı gerekmez.
- RALPH **offerer**, tek recvonly video transceiver'ı var. `/ws/ext` üzerinden `status{streaming:true,restarting:false}`
  görmeden offer **göndermez**; stream durunca/restart olunca kapatıp status'u bekler. Bu yüzden proxy drone'un
  `status` mesajlarını **aynen** iletmek zorunda (önceki sürüm tüketiyordu → RALPH hiç offer vermezdi; düzeltildi).
- Reconnect'te RALPH yeni status beklemeden aynı WS üzerinden **yeni offer** verir → röle her offer'da yeni PeerConnection kurar (testli).
- RALPH çözücüsü **donanım MediaCodec**; her access unit'ten MVC SEI `ts_mono_ns`'i okur ve bunu **`GetSyncData(ts_mono_ns)`**
  ile drone'dan derinlik+poz çekmek için kullanır. Encode sonrası SEI'yi birebir geri yazmak ZORUNLU; gRPC aynen geçtiği için eşleşme sürer.
- Derinlik ve poz **gerçek kameradan/ToF'tan** gelir → sanal araç derinlikte görünmez (pembe kısım gelene kadar).
- `GrabFrame` / `TakeSnapshot` / kayıt (`StartRecording`) **gerçek kameradan** üretilir, araba içermez. RALPH `grabFrame()` çağırıyor;
  bunu kullanan bir özellik varsa araç o görüntüde olmaz (gerekirse proxy bu RPC'leri kompozit kareden üretebilir).

## Son değişiklikler
- Drone `status` mesajı tekrar gelince drone ayağı artık yeniden kurulmuyor (`ensureDrone`; testli). Ölü PeerConnection (failed/closed) bir sonraki status'ta yeniden kurulur.
- Yeni RALPH bağlantısında ve drone track'i gelince drone'a PLI gidiyor (ilk IDR'yi beklemeden).
- `grpcproxy.frameTap` 16 MiB'den büyük çerçevede izlemeyi bırakıyor (veri aynen geçer).
- Kayıt: drone yanıtları (`AR_TAP`), drone video akışı (`video.h264`), codec/fmtp ve SDP tanı olayları, `/status` içinde `video_aus` sayaçları.

## Sıradaki işler
1. Gecikme ölçümü (RTP giriş/çıkış, `/status`).
2. Kamera kalibrasyonu + duvar tag yerleşimi (`scene.json` şeması), poz tahmini.
3. Poz → Unreal render süreci (arabayı şeffaf RGBA + gölge olarak, kare başına poz ile), birleştirme.
4. Encode + SEI kopyası + RTP paketleme; PLI'yi encoder'a bağlama.
5. Clock ofseti, recorder'a poz ve kompozit video.
6. `StreamMedia` içindeki video yeniden yazımı (RALPH videoyu oradan da alıyorsa).
