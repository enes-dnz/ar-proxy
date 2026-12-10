# P0 çevrimdışı araçlar

Saha videosu olmadan da çalışır: `synth.py` bilinen kamera pozlarıyla sentetik kareler üretir,
`pose_eval.py` aynı kareler (veya gerçek kayıt) üzerinde tag-PnP pozunu ve jitter'ı raporlar.

```
pip install -r requirements.txt
python3 tag_range.py --hfov 82                      # tag boyutu / menzil tablosu (HFOV'u kalibrasyondan sonra düzelt)
python3 tag_sheet.py --ids 0-5 --size-cm 34 --out tags.pdf   # her tag 2x2 A4, gerçek boyut
python3 calibrate.py --print-board board.png        # satranç tahtası, A4
python3 calibrate.py --images 'calib/*.png' --scene ../../scene.json
python3 synth.py --out /tmp/s --frames 150          # sentetik yörünge + truth.json
python3 pose_eval.py --frames /tmp/s/frames --truth /tmp/s/truth.json --scene ../../scene.example.json
python3 pose_eval.py --video ../../rec/<zaman>/video.h264   # gerçek kayıt (truth yok: reproj + jitter)
```

Tag basımı: A4 yazıcı kenarı basmaz (PDF'te 5 mm beyaz kenar vardır); her tag 4 sayfaya bölünür, içerik 10 mm bindirilir.
1. %100 / "gerçek boyut" yazdır (sığdır/ölçekle KAPALI).
2. Soldan veya üstten komşusu olan sayfalarda gri KES çizgisi var: çizginin dışındaki beyaz kenarı kes.
3. Komşu sayfadaki gri HİZA çizgisine kesik kenarı oturt, desen/siyah kenarlar hizalı olsun, bantla.
4. Sert, düz bir levhaya (köpük levha, MDF) yapıştır; kıvrık kâğıt poz hatası yapar.
5. Siyah karenin kenarını cetvelle ölç, `scene.json` `size_m`'e yaz.

Bilinen sınırlar:
- `synth.py` mercek bozulması çizmez ve tag'ler yalnızca dikey (duvar) yüzeylerdedir (`facing_yaw_deg`).
- Tüm tag'ler aynı duvardaysa poz çözümü uzakta ve az tag'de ikili belirsiz olabilir; `pose_eval.py`
  önceki pozla süreklilik seçer. Tag'ler araç tavanının üstünde ve tag-drone mesafesi <= ~7 m olmalı.
- `pose_eval.py` ham PnP'dir (filtre yok). `car_err_jitter_px_rms` P2'de poz filtresi gerektiğini gösterir.
