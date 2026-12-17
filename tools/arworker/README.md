# tools/arworker: P2 AR worker (decode -> tag poz -> filtre -> render -> encode)

ar-proxy'nin (Go) piksel işini yapan süreci. Protokol: `docs/WORKER.md`.

```
# Arch gibi dağıtımlarda sistem Python'una pip izin vermez (PEP 668): sanal ortam kur (deponun kökünde)
python3 -m venv .venv && source .venv/bin/activate     # her yeni terminalde: source .venv/bin/activate
pip install -r tools/arworker/requirements.txt
cd tools/arworker
python3 worker.py --listen /tmp/ar-worker.sock        # proxy: AR_WORKER=/tmp/ar-worker.sock ./ar-proxy
python3 selftest.py                                    # Go'suz uçtan uca ölçüm (sentetik, doğru cevap bilinen)
```

- `worker.py` sunucu (her bağlantı = bir RALPH oturumu: kendi decoder/encoder/poz filtresi).
- `posefilter.py` konum Kalman (sabit hız) + dönüş α-β filtresi, güven kapısı, kısa süreli poz tutma.
- `anchor.py` / `anchor_calib.py` / `anchor_sim.py`: dünyaya çapalama (kamera montajı + odometri kalitesi, `docs/ANCHOR.md`); `python3 -m unittest test_anchor`.
- `renderer.py` arayüz + sahte kutu renderer (`AR_RENDERER=box`). `remote_renderer.py` uzak renderer istemcisi (`AR_RENDERER=tcp:host:port`, AR-RS/1: `docs/RENDER_PROTOCOL.md`).
- `mock_render_server.py` Unreal'sız sahte sunucu ve koordinat referansı; `render_probe.py` bir render sunucusunu (Unreal) bu referansa karşı doğrular; `python3 -m unittest test_remote_renderer`.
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
