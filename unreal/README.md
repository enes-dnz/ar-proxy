# Unreal renderer (AR-RS/1 sunucusu), adım adım

**Durum:** worker tarafı (istemci, protokol, sahte sunucu, doğrulama aracı) testli. C++ eklenti Arch Linux + UE 5.x kaynak derlemesinde derlendi ve
`AR-RS/1 dinleniyor` loglanıyor; koordinat zincirinin Unreal'da doğruluğu `render_probe.py` ile §5'te sınanır. Başka sürümde derleme hatası çıkarsa
API adları sürümler arası değişebilir: hata çıktısını ar-proxy deposuna bildir.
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

**"Engine modules are out of date and cannot be compiled while the engine is running"** (editör "missing modules" derken): editörü kapat ve terminalden derle,
motorun eskimiş modülleri de derlenir (ilk seferde uzun sürer; `tmux` içinde çalıştır):
```
<Motor>/Engine/Build/BatchFiles/Linux/Build.sh <Proje>Editor Linux Development -project="<Proje>/<Proje>.uproject" 2>&1 | tee build.log
<Motor>/Engine/Binaries/Linux/UnrealEditor "<Proje>/<Proje>.uproject"
```
İlk açılışta shader derlemesi de uzun sürer; sonraki açılışlar DerivedDataCache'ten hızlıdır.

## 3. Alfa kanalı (şeffaf zemin için şart)
`<Proje>/Config/DefaultEngine.ini`:
```
[/Script/Engine.RendererSettings]
r.PostProcessing.PropagateAlpha=2
```
Editörü yeniden başlat (Project Settings → Rendering → "Enable alpha channel support in post processing" ile de görünür). Bunu yapmazsan katman
her yerde opak gelir; `render_probe.py` "server px" sayısı tüm kareyi gösterir.

## 4. Harita
**Otomatik (önerilen, tıklamasız):** `scripts/ar.sh` kayıtlı harita bulamazsa Unreal içinde `unreal/tools/make_map.py`'yi çalıştırır:
DirectionalLight + SkyLight + AR Render Server (Port 7100, Use Calibration Box açık) ile `/Game/Maps/ARMap`'i kurup kaydeder ve editörü kapatır
(`AR_AUTOMAP=0` ile kapatılır). Python Editor Script Plugin etkin olmalı (UE5'te varsayılan). Denenmedi: API adları sürüme göre değişebilir; başarısız olursa
betik editörü normal modda açıp aşağıdaki elle kurulumu ister. Elle kurulum:

1. Boş level; **DirectionalLight** (güneş: `scene.json` `light.sun_az_deg` / `sun_elev_deg`), **SkyLight** (cubemap/HDRI ya da Captured Scene).
2. **AARRenderServerActor** (Place Actors → "AR Render Server") ekle. Özellikler: `Port` 7100, `bUseCalibrationBox` ✔ (ilk doğrulama için), `ExposureBias` 0.
   Özellikler yalnızca aktör haritada SEÇİLİYKEN Details panelinde "AR" bölümünde görünür (bulamazsan Details arama kutusuna `Calibration` yaz;
   aktör Place Actors'ta çıkmazsa Content Browser → Settings → Show C++ Classes → `ARRenderServer/Public/ARRenderServerActor`'ı sürükle).
   Aktörün/ışıkların konumu önemsizdir: kamera her karede worker'ın pozuna taşınır; küpü ve aracı eklenti kendisi yerleştirir (elle küp/araç koyma).
3. Editor Preferences → General → Performance → **"Use Less CPU when in Background" kapalı** (yoksa odak başka pencerede kare hızı düşer, gecikme artar).
4. Play (PIE) ya da *Standalone Game*. Log: `AR-RS/1 dinleniyor: port 7100`.

## 5. Doğrula (Unreal'a karşı bağımsız referans)
```
python3 tools/arworker/render_probe.py --addr tcp:127.0.0.1:7100 --out probe_out
```
(Python bağımlılıkları için `tools/arworker/README.md`'deki venv adımı. Probe yalnızca kamera/araç bölümlerini okur; eski şemalı `scene.json`'da
`scene.example.json`'a uyarıyla döner.) Beklenen: `PROBE: GEÇTİ` (IoU ≥ 0.9 her pozda). PNG'lerde sol sunucu, sağ referans.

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
