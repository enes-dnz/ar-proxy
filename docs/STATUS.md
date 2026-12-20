# Durum: PNG planına göre (2026-12-11)

Kapsam kararları: **pembe kısım (ToF `SetVirtualObstacles`) şimdilik YOK**. Tag'ler duvarda, belli aralık ve
yükseklikte; uçuş hep aynı yerde; tag'ler kareden çıkmaz (poz kopması senaryosu tasarımda yok sayılır).
Araç görseli Unreal Engine ile üretilir.

| PNG kutusu | Durum |
|---|---|
| h2c reverse proxy (RPC + metadata aynen) | var, testli |
| `/ws/ext` köprüsü | **yeniden yazıldı:** RALPH başına 1:1 drone oturumu, başlıklar taşınır, camera-service dışı/tüketilmeyen mesaj bayt bayt geçer, ilk mesajlar kaybolmaz |
| Ingest (pion WebRTC) + SEI okuma | var; **uçtan uca loopback testi geçiyor** (sahte drone → proxy → sahte RALPH, SEI özdeş). NACK/TWCC interceptor'ları eklendi, ICE adayları SDP'den önce gitmiyor |
| Camera pose (AprilTag PnP) | **var, worker içinde** (`tools/arworker`: PnP + Kalman/α-β filtre, güven kapısı). Sentetikte doğrulandı; gerçek kalibrasyon/kayıt yok |
| Renderer (Unreal) | **protokol + worker istemcisi + sahte sunucu + doğrulama aracı hazır ve testli** (`docs/RENDER_PROTOCOL.md`, `AR_RENDERER=tcp:...`); Unreal eklentisi (`unreal/`) Arch'ta derlendi ve AR-RS/1 sunucusu 7100'de dinliyor; **`render_probe.py` doğrulaması (koordinat zinciri) henüz sonuçlanmadı** |
| NVENC/encode + SEI kopyası | **var (libx264, CPU)**: worker encode eder, Go SEI'yi geri yazar, RTP paketler, PLI→FORCE_KEY. NVENC kodu var (seçilebilir, otomatik geri düşüş), GPU'da denenmedi |
| Scene manager | var: tag (yönlü, `facing_yaw_deg`), kamera intrinsics, ışık, araç modeli yolu, anchor |
| Clock (CM4 ofseti) | **var:** `internal/clocksync` (`GetSyncData` sondası, ±RTT/2, drift izli); `/status` `clock`, kayıtta `clock` olayı |
| Recorder (truth) | düzeltildi: 250 ms'de bir diske yazılır, `t_wall_ns`, sıkıştırılmış/büyük komutlar da kayıtlı. Video yazımı artık video yolundan ayrı (kuyruk + arka plan yazıcı, asla bloklanmaz; taşarsa `rec_video_dropped` artar). Worker açıkken `video_ar.h264` (kompozit) ve kare başına `pose` olayı da yazılır |
| Gecikme ölçümü (kapı: eklenen ≤ 80 ms) | **araç hazır, gerçek drone ile ölçülmedi:** `ar-probe pair|run|compare` (`docs/LATENCY_GATE.md`); proxy içi pay `/status` → `relay`, mutlak `capture_to_proxy_in/out_ms` |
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

## Gerçek drone ile ilk oturum (2026-12-10)
Sahte AP (`scripts/ap-up.sh`) + proxy ile RALPH değişmeden bağlandı: `ws_sessions=1`, `drone_streaming_sessions=1`, 253 AU'nun
253'ünde SEI okundu (`video_aus_with_sei`). Drone video: H.264 `profile-level-id=42001f` fmtp, payload type 102, 90 kHz;
akışın kendisi High profil, 640x360, 25 fps (`ffprobe video.h264`). RALPH yeniden bağlanınca ikinci `drone_track` (yeni SSRC) görüldü,
yani drone ayağı yeniden kuruldu. Koddaki sabit `42e01f` fmtp'si (RALPH offer'ı drone'dan önce gelirse) gerçek değerden farklı ama RALPH ile çalıştı.

### Gecikme nasıl okunur (`scripts/status.sh -w`)
- `pkt_residence_us`: paketin proxy içinde kalışı (ReadRTP -> WriteRTP). Proxy'nin kendi payı; loopback'te onlarca µs, gerçekte p99 ≪ 1 ms beklenir.
- `on_au_us`: OnAU (kayıt/SEI) süresi. Büyükse video yolu tıkanıyor demektir; recorder ayrıldığı için küçük olmalı.
- `au_interval_ms`: AU varış aralığı (25 fps ≈ 40 ms; p99/max jitter).
- `owd_rel_ms`: SEI `ts_mono_ns`'ten göreli tek yön gecikme (pencere minimumuna göre). Mutlak değerler: `capture_to_proxy_in_ms` / `capture_to_proxy_out_ms` (clocksync ofsetiyle).
- `lost_pkts`: drone -> proxy ayağındaki RTP kaybı.
- ≤ 80 ms kapısı: `ar-probe pair` (aynı makinede doğrudan + proxy'li iki izleyici, SEI ile eşli) ya da `run` + `compare`; ayrıntı `docs/LATENCY_GATE.md`.

## Son değişiklikler
- Drone `status` mesajı tekrar gelince drone ayağı artık yeniden kurulmuyor (`ensureDrone`; testli). Ölü PeerConnection (failed/closed) bir sonraki status'ta yeniden kurulur.
- Yeni RALPH bağlantısında ve drone track'i gelince drone'a PLI gidiyor (ilk IDR'yi beklemeden).
- `grpcproxy.frameTap` 16 MiB'den büyük çerçevede izlemeyi bırakıyor (veri aynen geçer).
- Kayıt: drone yanıtları (`AR_TAP`), drone video akışı (`video.h264`), codec/fmtp ve SDP tanı olayları, `/status` içinde `video_aus` sayaçları.

## Tek komutla çalıştırma (2026-12-15)
`scripts/ar.sh` (bkz. README): paketleri tamamlar, proxy/ar-probe derler, venv kurar, Unreal motorunu (yoksa) ve proje+eklentiyi derler, `PropagateAlpha=2` ayarını yazar,
Unreal'ı başlatıp `render_probe` ile doğrular, sahte drone AP'sini açar, worker ve proxy'yi tmux'ta başlatır. `scripts/test-ar.sh` akışı sahte Unreal ile sınar (13 kontrol).
Gerçek pacman/hostapd/Unreal derlemesi/Wi-Fi bu betikle burada denenemedi; mantık stub'larla sınandı.

## Ağ topolojisi: drone Wi-Fi'dan (2026-12-16)
`scripts/ar.sh`: drone hotspot'unu tarar ve seçtirir (`MVCSKYLITE-*`), NM profiliyle bağlanır, drone adresini ağ geçidinden bulur, sahte AP'yi AYNI kartta
drone'un kanalında açar (AP alt ağı çakışmasızsa 10.0.2.100/24, değilse 192.168.77.1/24 vb.), `down` önceki internet Wi-Fi'ını geri bağlar. Kablolu mod: `DRONE_LINK=eth`.
Sahte nmcli/iw/ap-up ile 35 kontrol geçti. **Gerçek Wi-Fi ile denenmedi:** aynı kartta STA+AP, kanal paylaşımının gecikmeye etkisi, drone hotspot parolası varsayımı.

## Dünyaya çapalama (marker görünmese de araç sabit): `docs/ANCHOR.md`
Aşama 1 hazır: `AR_TELEMETRY=1` ile kare başına drone durumu (`GetSyncData`: quaternion, EKF konumu, gimbal, reset sayaçları) kayda yazılır.
Aşama 2 hazır (sentetikte doğrulandı, gerçek veriyle denenmedi): `tools/arworker/anchor_calib.py` kayıttan montaj + odometri kalite raporu ve KARAR üretir.
Aşama 3 hazır (`AR_ANCHOR=1`, varsayılan kapalı, sentetikte doğrulandı): proxy her AU'ya drone durumunu ekler, worker marker yokken odometriden poz üretir. Sıradaki: gerçek kayıtla aşama 2 raporu ve canlı deneme. SLAM şimdilik gerekmiyor (gerekçe ANCHOR.md'de).

## Kalan işler (proxy kapsamı)
**Kod**
1. Unreal tarafı: motor ve eklenti derlendi, sunucu dinliyor. Sıradaki: `render_probe.py` ile koordinat doğrulaması (kalibrasyon küpü, `unreal/README.md` §5),
   sonra gerçek araç modeli. Worker tarafı hazır (`AR_RENDERER=tcp:HOST:PORT`). Eksikler: zemin gölgesi, async geri okuma.

**Saha / donanım (kod değil)**
2. Kamera kalibrasyonu (`tools/p0/calibrate.py`), duvar tag'leri + `scene.json`, tag'li uçuş kaydı.
3. Gerçek poz testi: `pose_eval.py --video`; `AR_TAG_REFINE=subpix` ile `apriltag` karşılaştırması.
4. Gecikme kapısı gerçek drone ile (P1 ve P2): `ar-probe pair` (`docs/LATENCY_GATE.md`).
5. NVENC/NVDEC'i GPU'lu makinede doğrula: `tools/arworker/bench_codec.py`, `AR_ENCODER=h264_nvenc`.
6. RALPH'ta pass→active geçişinde SPS/PPS değişiminin MediaCodec'te sorun çıkarmadığını doğrula.

**Opsiyonel:** pembe kısım (ToF `SetVirtualObstacles`).

## P0 araçları ve sentetik bulgular (tools/p0)
Saha hazır olmadan, bilinen poza sahip sentetik kareler (`synth.py`) üzerinde `pose_eval.py` ile ölçüldü
(640x360, HFOV 82° VARSAYIMI, 34 cm tag36h11, gürültü+bulanıklık):
- Tüm tag'ler araç arkasında tek duvarda ve araç tavanının altındaysa araç tag'leri kapatır; tag'ler tavanın (1.5 m) üstünde olmalı.
- tag36h11 8x8 hücre: 18 cm (tek A4) tag ~3 m'den uzakta güvenilmez; 34 cm (2x2 A4) ~5-6 m. `tag_range.py` ile hesapla.
- Varsayılan yerleşimle (6 tag, duvar y=-3, z=-2/-3 m): tespit %100, araç noktası izdüşüm hatası medyan ~1.9 px, p95 ~13.6 px,
  araç hatası jitter'ı ~5 px RMS (ham PnP, filtresiz). Yani P2'de poz filtresi (ve tag sayısı düşünce güven kapısı) şart.
- Koplanar tag'ler az sayıda ve uzakta ikili poz belirsizliğine düşer; `pose_eval.py` önceki pozla süreklilik seçer.
Gerçek kalibrasyon ve gerçek tag'li kayıtla `pose_eval.py --video` ile tekrar ölçülecek.

## P2 iskeleti (2026-12-11): ayrıntı `docs/WORKER.md`
- `internal/arworker` (soket protokolü, istemci, sahte worker), `internal/rtcrelay/process.go` (pass/active geçişi, SEI geri yazma,
  paketleme, düşüş→pass), `tools/arworker` (Python worker: PyAV decode/encode, poz, filtre, kutu renderer). `AR_WORKER` boşsa P1.
- Testler (`go test -tags pion ./...`): sahte worker ile SEI özdeşliği, worker çökünce pass-through, geç başlayan worker, GERÇEK H.264 ->
  Python worker -> RTP -> ffmpeg decode (`-xerror`), Go istemci <-> Python worker bayt uyumu.
- Bulgu: `CORNER_REFINE_APRILTAG` 1 CPU'da 50-90 ms/kare; `SUBPIX` ~3 ms ve sentetikte filtreyle jitter 6.96 -> 0.81 px (medyan hata 1.75 -> 2.99 px).
  Worker toplamı ~6 ms. Varsayılan subpix; gerçek kayıtta apriltag ile karşılaştır.
- Sentetik poz filtresi: sabit α'lı SLERP hareketli kamerada ~13 px bias yaptı; dönüş α-β (açısal hızlı) filtreye çevrildi.
- Saat ofseti (2026-12-11): `internal/clocksync`, `GetSyncData(ts_mono_ns=0)` yanıtındaki sunucu "şimdi"si ile NTP tarzı ofset (±RTT/2, drift izli).
  `/status` `clock`, `capture_to_proxy_in/out_ms`, kayıtta `clock` olayı.
- Gecikme kapısı: `ar-probe pair|run|compare` (`docs/LATENCY_GATE.md`). Loopback sahte drone ile eşli ölçüm: P1 P95 ~10 ms, gerçek Python worker
  ile P95 ~15 ms (1 vCPU, yalnızca düzeneğin çalıştığının kanıtı; gerçek ölçüm drone ile).
- Codec: `AR_ENCODER`/`AR_DECODER` (NVENC/NVDEC seçilebilir, açılamazsa CPU'ya düşer). CPU libx264 ultrafast, 1 vCPU: 640x360 1.7 ms, 1280x720 6.9 ms, 1920x1080 13.7 ms.
- Kalanlar yukarıdaki "Kalan işler" bölümünde.
