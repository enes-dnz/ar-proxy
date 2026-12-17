# Dünyaya çapalama: marker görünmese de araç sabit kalsın

**İstek:** drone elde markerlara bakınca araç yerleşir; sonra marker görünmese bile (yere koyunca, kalkışta, uçuşta) araç dünyada sabit kalır.

## Yöntem: çapalama (anchoring), SLAM değil
1. Markerlar görünürken marker pozu (saha çerçevesi) ile drone'un o anki odometrisi (EKF çerçevesi) birlikte okunur. İkisi arasındaki sabit dönüşüm,
   saha çerçevesinin EKF çerçevesine göre yeridir: **çapa** (gravity hizalıysa yalnızca yaw ψ ve 3 öteleme).
2. Marker yokken kamera pozu = çapa × odometri(duruş + EKF konumu + gimbal açısı). Araç saha çerçevesinde sabit durur.
3. Markerlar tekrar görününce çapa yavaşça düzeltilir (kayma birikmez). Çıktı IMU'dan geldiği için pürüzsüzdür; marker gürültüsü sallanması azalır.

**Neden SLAM değil:** drone zaten VIO/EKF konumu yayınlıyor (`camera.proto` DronePose: quaternion, `ned_x/y/z`, hız, gimbal, reset sayaçları; proto'daki
VIO girişi drone'da bir VIO tüketicisi olduğunu düşündürüyor, ekiple doğrula). Proxy'de ikinci bir SLAM: CPU/GPU'yu (Unreal ile paylaşılıyor) yer, gecikme bütçesini
zorlar, ölçek/yeniden konumlama sorunları getirir ve yine aynı çapaya muhtaç kalır. SLAM ancak ölçüm odometrinin yetmediğini gösterirse (içeride EKF konumu
metrelerce kayıyor ya da sürekli reset oluyorsa) düşünülür.

## Gimbal
Kamera gövdeye gimbal ile bağlı: kamera duruşu = gövde duruşu (`q`) × gimbal mil açıları (`gimbal_*_deg`) × sabit montaj dönüşümü. Montaj (kameranın gimbale göre sabit
duruşu, gimbal işaret kuralları, gövde-kamera kaldıraç kolu) bilinmiyor; marker görünürken drone'u elde çevirdiğin bir kayıttan **bir kez** kestirilir ve dosyaya yazılır.

## Risk ve bilinmeyenler (ölçülecek)
- İçeride/elde EKF konumunun kalitesi (optik akış/VIO): kayma, sıçrama, kalkışta davranış.
- EKF reset (`resets` sayaçları): değişince çapa geçersiz, yeniden marker görmek gerekir.
- Gimbal ölçüm gecikmesi (`gimbal_age_ms`) ve örnek-kare farkı (`pose_skew_ns`): hız ile ekstrapolasyon.

## Aşama 1: veri kaydı (bu sürüm)
`AR_TELEMETRY=1` ile proxy her video karesi için `GetSyncData(ts=SEI damgası, without_depth)` çağırır ve `events.jsonl` içine `telemetry` olayı yazar
(alanlar: `seq, ts_mono_ns, pose_ts_mono_ns, pose_skew_ns, valid, q, ned, v, roll/pitch/yaw, gimbal_deg, gimbal_age_ms, resets, range_down_m ...`).
`/status` → `telemetry` (çağrı sayısı, hata, `call_ms`, `abs_skew_ms`). Kapalıyken hiçbir şey çağrılmaz.

Kayıt prosedürü (marker kayıtta görünür olmalı; `scene.json` gerçek şemada olmalı ama kayıt için şart değil, poz sonra çevrimdışı hesaplanır):
```
AR_TELEMETRY=1 scripts/ar.sh up        # RALPH bağlı olsun (video akarken kayıt tutulur)
```
1. Drone elde, 3+ marker kadrajda. ~20 sn yavaşça **her eksende** ±20-30° çevir (yaw, pitch, roll), biraz ileri-geri/yukarı-aşağı götür. Gimbal'ı da oynat (RALPH'tan).
2. Markerlar görünürken drone'u masaya/zemine koy, 10 sn bekle; sonra elle kaldır, 10 sn yürüt.
3. Mümkünse bir kısa uçuş (marker görünür bölgede başla, sonra bakışı markerlardan çevir, geri dön).
4. `scripts/ar.sh down`. Kayıt: `rec/<zaman>/` (`video.h264`, `events.jsonl`). Kontrol: `grep -c '"telemetry"' rec/*/events.jsonl` ve `jq .telemetry <(curl -s 127.0.0.1:9090/status)`.

## Aşama 2: çevrimdışı montaj + odometri kalite raporu (hazır, sentetikte doğrulandı)
```
source .venv/bin/activate && cd tools/arworker
python3 anchor_calib.py --rec ../../rec/<zaman> --scene ../../scene.json --out mount.json
```
Kayıttaki `video.h264`'den kare ve SEI damgası okunur, marker pozu (AprilTag PnP) hesaplanır, `events.jsonl` telemetrisiyle `ts_mono_ns` ile eşlenir (pose_skew açısal hız/hız ile
kareye taşınır), gimbal işaret/sıra kuralı (16 aday) veriden seçilir, montaj (kamera-gimbal dönüşü + iki kaldıraç kolu) ve çapa (psi + öteleme; EKF reset başına bir çapa) sağlam
(Huber) Levenberg-Marquardt ile kestirilir. Sonra **"marker yok" benzetimi**: her pencerenin ilk 3 sn'sinde çapa kestirilir, sonrası yalnızca odometriyle tahmin edilir, 2/5/10/20 sn
sonra dönüş/konum hatası ve araç kayması (px, 5 m'de) raporlanır. KARAR: `KULLANILABİLİR | SINIRLI | ZAYIF | YETERSİZ_VERİ`.
`YETERSİZ_VERİ` = drone'u her eksende ±20° çevirmediğin kayıt (montaj belirsiz). Model, çözücü ve simülatör: `anchor.py`, `anchor_sim.py`, testler `test_anchor.py`
(bilinen montaj/çapa/kayma/reset/gimbal kuralı/aykırı değer ve sentetik kayıt klasörü). Bu aşama gerçek veriyle HİÇ çalışmadı.

3. Canlı kaynaştırma (worker): telemetriyi AU_IN ile ilet, çapa kestirici + kısa süreli marker düzeltmesi, EKF reset yönetimi; sentetik drone simülasyonuyla test.
