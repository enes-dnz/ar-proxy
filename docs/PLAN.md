# AR proxy: var olmayan bir araç etrafında gerçek uçuş

Drone ile GCS arasındaki GPU'lu PC, canlı videoya sanal araç çizer (surveyed AprilTag'lere sabit). Geri kalan her şey aynen geçer.

**Durum:** teklif · onay bekliyor · 2026-12-08

## Akış
Drone (CM4/MOS): `camera-service` (H.264 WebRTC + StreamMedia, çekim SEI'si), `mos-proxy :80` (h2c: FM, telemetri, dds, guardian … gRPC).
AR proxy PC (Linux + NVIDIA): Ingest + NVDEC (pion WebRTC, SEI oku) → Camera pose (AprilTag PnP) → Renderer (GPU; glTF araç, gölge, HDRI) → NVENC + SEI kopyası (seq, ts_mono_ns değişmez). h2c reverse proxy: her RPC'yi ve metadata baytını aynen iletir; yalnızca videoyu araya alır (`StreamMedia`, `/ws/ext`, `x-fm-session` korunur). Scene manager (marker'lar, araç, anchor noktaları). Recorder (truth: kompozit video + SEI, kare başına poz, sahne, anchor noktaları, iletilen her komut).
GCS uygulaması (değişmez, native gRPC): videoda YOLO → araç anchor noktaları → plandan waypoint'ler → artımlı drift düzeltmesi. Komutlar değişmeden gider: `Send · StagePlan · RunPlan · OpenSession · KeepAlive`.
Test sahası: boş araç yeri, etrafında surveyed AprilTag'ler (cm doğruluk), EIS kapalı, kamera intrinsics bir kez kalibre.

**Pembe kısım (ToF `SetVirtualObstacles` → guardian) henüz implemente edilmedi; opsiyonel.** Drone telemetrisi de ilk sürümde karıştırılmıyor.

## Fazlar
| Faz | İş | Kapı (ölçülen) |
|---|---|---|
| P0 offline | Kamerayı kalibre et; boş sahada tag'li yörünge uç; 5+ araç modelini kayıtlı karelere render et (Blender); kendi YOLO'muzu çalıştır | Render'lı araçta YOLO gerçek görüntüye yakın; araçtaki marker poz jitter'ı. Gerçek zamanlı renderer'ı seç |
| P1 passthrough | h2c forward + WebRTC relay + SEI kopyası, render yok | İstemci değişmeden çalışır; eklenen gecikme ≤ 80 ms; SEI uçtan uca özdeş |
| P2 canlı render | Decode → poz → render → encode; StreamMedia yeniden yazımı; recorder. Operatör uçurur, istemci sadece izler | Araç ekranda sabit (araçta px hatası); istemci canlı tespit eder |
| P4 kampanya | İstemci muayene planını sanal araçlar etrafında uçurur, birkaç model, her biri n ≥ 5 | Model başına tespit oranı, anchor hatası (cm), waypoint hatası (truth'a göre) |

## Kararlar ve açık işler
Karar: istemci native gRPC uygulaması (tarayıcı paneli yok) · çapa surveyed AprilTag'ler, asla EKF çerçevesi değil · EIS testlerde kapalı.
Açık: GPU PC (RTX 4070 sınıfı veya üstü) ve yeri · araç modelleri (kütüphane, lisans, istemcinin YOLO sınıflarına uyan anchor etiketleri) · truth kuralı (istemcinin beklenen-waypoint kuralı).

## Riskler
Render'lı araçlar YOLO'ya gerçekten farklı görünebilir (P0 kapısı P2'den önce karar verir) · orbit sırasında marker'lar kareden çıkabilir: etrafa yerleştir · yeniden encode kalite/gecikme katar: preset ve bitrate'i eşle, P1'de ölç · drone'un kendi kaydı gerçek kameradan gelir (araç yok); proxy'nin kaydı truth'tur.
