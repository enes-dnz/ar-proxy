# tools/arworker: P2 AR worker (decode -> tag poz -> filtre -> render -> encode)

ar-proxy'nin (Go) piksel işini yapan süreci. Protokol: `docs/WORKER.md`.

```
pip install -r requirements.txt
python3 worker.py --listen /tmp/ar-worker.sock        # proxy: AR_WORKER=/tmp/ar-worker.sock ./ar-proxy
python3 selftest.py                                    # Go'suz uçtan uca ölçüm (sentetik, doğru cevap bilinen)
```

- `worker.py` sunucu (her bağlantı = bir RALPH oturumu: kendi decoder/encoder/poz filtresi).
- `posefilter.py` konum Kalman (sabit hız) + dönüş α-β filtresi, güven kapısı, kısa süreli poz tutma.
- `renderer.py` arayüz + sahte kutu renderer. Unreal renderer aynı `draw(img, rvec, tvec, K, dist, scene)` arayüzünü uygular.
- Codec: `AR_ENCODER=auto|libx264|h264_nvenc`, `AR_DECODER=auto|h264|h264_cuvid` (açılamazsa CPU'ya düşer). `python3 bench_codec.py` makinendeki backend'leri ölçer; `python3 -m unittest test_backends`.
- Köşe inceltme: `AR_TAG_REFINE=subpix` (varsayılan, ~3 ms) | `apriltag` (daha hassas, 1 CPU'da 50-90 ms) | `none`.

## selftest sonuçları (sentetik, 250 kare, 1 vCPU, H.264'ten geçmiş kareler)
| | ham PnP (apriltag refine) | worker (subpix + filtre) |
|---|---|---|
| araç hata medyanı | 1.75 px | 2.99 px |
| araç hata p95 | 16.05 px | 10.85 px |
| araç hata jitter (RMS) | 6.96 px | 0.81 px |
| worker süresi (decode+poz+render+encode) | ~54 ms | 6.4 ms medyan, 9.3 p95 |

Bu SENTETİK veridir (HFOV 82° varsayımı, gerçek kalibrasyon ve gerçek tag'li video yok); gerçek kayıtta
`tools/p0/pose_eval.py --video` ile tekrar ölç.
