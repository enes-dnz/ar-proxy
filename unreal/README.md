# Unreal renderer (AR-RS/1 sunucusu), adım adım

**Durum:** worker tarafı (istemci, protokol, sahte sunucu, doğrulama aracı) testli. Bu klasördeki C++ eklenti **derlenmedi ve denenmedi**:
ilk derlemede hata çıkabilir (API adları sürümler arasında değişir). Hata çıktısını ar-proxy deposuna/bana yapıştır.
Protokol: `docs/RENDER_PROTOCOL.md`.

## 1. Gereksinimler
- Unreal Engine 5.x (kaynaktan derlenmiş ya da Launcher). Linux'ta `Setup.sh`, `GenerateProjectFiles.sh`, `make`; editör: `Engine/Binaries/Linux/UnrealEditor`.
- **C++ proje** (Blueprint-only proje eklentiyi derleyemez): Editor → Games → Blank → *C++*; starter content kapalı.
- Vulkan'lı GPU (`vulkaninfo --summary`).

## 2. Eklentiyi projeye koy
```
cp -r <ar-proxy>/unreal/ARRenderServer <Proje>/Plugins/
<Motor>/GenerateProjectFiles.sh -project="<Proje>/<Proje>.uproject" -game      # ya da .uproject sağ tık → Generate project files
```
Projeyi derle (editörden "Compile" ya da `make <Proje>Editor`), editörü aç; Plugins penceresinde *AR Render Server* etkin olmalı.

## 3. Alfa kanalı (şeffaf zemin için şart)
`<Proje>/Config/DefaultEngine.ini`:
```
[/Script/Engine.RendererSettings]
r.PostProcessing.PropagateAlpha=2
```
Editörü yeniden başlat (Project Settings → Rendering → "Enable alpha channel support in post processing" ile de görünür). Bunu yapmazsan katman
her yerde opak gelir; `render_probe.py` "server px" sayısı tüm kareyi gösterir.

## 4. Harita
1. Boş level; **DirectionalLight** (güneş: `scene.json` `light.sun_az_deg` / `sun_elev_deg`), **SkyLight** (cubemap/HDRI ya da Captured Scene).
2. **AARRenderServerActor** (Place Actors → "AR Render Server") ekle. Özellikler: `Port` 7100, `bUseCalibrationBox` ✔ (ilk doğrulama için), `ExposureBias` 0.
3. Editor Preferences → General → Performance → **"Use Less CPU when in Background" kapalı** (yoksa odak başka pencerede kare hızı düşer, gecikme artar).
4. Play (PIE) ya da *Standalone Game*. Log: `AR-RS/1 dinleniyor: port 7100`.

## 5. Doğrula (Unreal'a karşı bağımsız referans)
```
python3 tools/arworker/render_probe.py --addr tcp:127.0.0.1:7100 --out probe_out
```
Beklenen: `PROBE: GEÇTİ` (IoU ≥ 0.9 her pozda). PNG'lerde sol sunucu, sağ referans.

| belirti | olası sebep |
|---|---|
| Bazı pozlarda sol/sağ ayna, IoU düşük | kamera `right`/`up` karışıklığı ya da level'da kamera ölçeği/negatif scale |
| Hep aynı yönde kayma (Δmerkez) | araç pozisyonu/yaw uygulanmıyor; `ground_cm`/`center_cm` birim (cm) kontrolü |
| Siluet büyük/küçük | FOV: SceneCapture `FOVAngle` yatay; RT boyutu `HELLO.width/height` ile aynı mı |
| "server px" tüm kare | `PropagateAlpha` etkin değil; atmosfer/sis kapalı mı; zemin görünür mü (yalnızca araç `ShowOnlyActors`'ta) |
| Kenarlarda koyu/aydınlık hale | `bOutputIsPremultiplied` değerini çevir |
| Parlaklık kareden kareye değişiyor | manuel pozlama uygulanmadı; `ExposureBias`/PostProcess ayarlarını kontrol et |

## 6. Gerçek araç
FBX/GLB'yi içe aktar (ölçek: metre/gerçek boyut), **pivotu taban ortasında** bir aktör yap, haritaya koy, `VehicleActor`'a ata,
`bUseCalibrationBox`'u kapat. Model kutu olmadığı için IoU düşer; PNG'lere gözle bak (yön, ölçü, zemine oturma). Model boyutu `scene.json`
`car.length_m/width_m/height_m` ile uyuşmalı (worker aynı kutuya göre yerleştirir).

## 7. Zincire bağla
```
python3 tools/arworker/worker.py --listen /tmp/ar-worker.sock --renderer tcp:127.0.0.1:7100   # ya da AR_RENDERER=...
AR_WORKER=/tmp/ar-worker.sock ./ar-proxy
```
`/status` → `worker.worker_total_ms`; worker meta'sında `render_ms`. Unreal render süresi bütçeyi (≤ 80 ms) doğrudan yer; `ReadPixels` GPU'yu bekler (v1).

## Bilinen eksikler (v1)
- Zemin gölgesi yok (yalnızca araç render edilir); gölge yakalayıcı malzeme ve HDRI ışığı sonraki adım.
- Async geri okuma (FRHIGPUTextureReadback) yok; sürüm farkı hataları olabilir.
- Tek istemci; çözünürlük HELLO ile belirlenir.
