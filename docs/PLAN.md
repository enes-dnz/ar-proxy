# AR proxy: var olmayan bir araç etrafında gerçek uçuş

Drone ile GCS arasındaki GPU'lu PC, canlı videoya sanal araç çizer (surveyed AprilTag'lere sabit). Geri kalan her şey aynen geçer.

**Durum:** teklif · onay bekliyor · 2026-12-08

## Akış
Drone (CM4/MOS): `camera-service` (H.264 WebRTC + StreamMedia, çekim SEI'si), `mos-proxy :80` (h2c: FM, telemetri, dds, guardian … gRPC).
AR proxy PC (Linux + NVIDIA): Ingest + NVDEC (pion WebRTC, SEI oku) → Camera pose (AprilTag PnP) → Renderer (GPU; glTF araç, gölge, HDRI) → NVENC + SEI kopyası (seq, ts_mono_ns değişmez). h2c reverse proxy: her RPC'yi ve metadata baytını aynen iletir; yalnızca videoyu araya alır (`StreamMedia`, `/ws/ext`, `x-fm-session` korunur). Scene manager (marker'lar, araç, anchor noktaları). Recorder (truth: kompozit video + SEI, kare başına poz, sahne, anchor noktaları, iletilen her komut).
GCS uygulaması (değişmez, native gRPC): kendi tespit ve waypoint mantığını çalıştırır; proxy bunu görmez, yalnızca videoyu değiştirir. Komutlar değişmeden gider: `Send · StagePlan · RunPlan · OpenSession · KeepAlive`.
Test sahası: boş araç yeri, etrafında surveyed AprilTag'ler (cm doğruluk), EIS kapalı, kamera intrinsics bir kez kalibre.

**Pembe kısım (ToF `SetVirtualObstacles` → guardian) henüz implemente edilmedi; opsiyonel.** Drone telemetrisi de ilk sürümde karıştırılmıyor.

## Fazlar
| Faz | İş | Kapı (ölçülen) |
|---|---|---|
| P0 offline | Kamerayı kalibre et; boş sahada tag'li yörünge uç; araç modelini kayıtlı karelere render et; poz jitter'ını ölç | Araçtaki marker poz jitter'ı kabul edilebilir; gerçek zamanlı renderer seçildi |
| P1 passthrough | h2c forward + WebRTC relay + SEI kopyası, render yok | İstemci değişmeden çalışır; eklenen gecikme ≤ 80 ms; SEI uçtan uca özdeş |
| P2 canlı render | Decode → poz → render → encode; recorder (kompozit video + kare başına poz). Operatör uçurur, istemci sadece izler | Araç ekranda sabit (araçta px hatası); eklenen gecikme ≤ 80 ms |

## Kararlar ve açık işler
Karar: istemci native gRPC uygulaması (tarayıcı paneli yok) · çapa surveyed AprilTag'ler, asla EKF çerçevesi değil · EIS testlerde kapalı.
Açık: GPU PC (RTX 4070 sınıfı veya üstü) ve yeri · araç modelleri (kütüphane, lisans).

## Riskler
Render'lı araç istemcinin tespitine gerçek araçtan farklı görünebilir (istemci tarafında doğrulanır, proxy kapsamı dışı) · orbit sırasında marker'lar kareden çıkabilir: etrafa yerleştir · yeniden encode kalite/gecikme katar: preset ve bitrate'i eşle, P1'de ölç · drone'un kendi kaydı gerçek kameradan gelir (araç yok); proxy'nin kaydı truth'tur.
