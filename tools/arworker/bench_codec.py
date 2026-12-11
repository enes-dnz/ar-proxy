#!/usr/bin/env python3
"""Codec backend karşılaştırması: libx264 (CPU) vs h264_nvenc, h264 (CPU) vs h264_cuvid; çözünürlük başına kare süresi.
Hangi makinede koşarsan o makineyi ölçer: GPU'lu iş istasyonunda koştur, çıktıyı bana yapıştır.
  python3 bench_codec.py [--frames 100] [--sizes 640x360,1280x720,1920x1080] [--json]
İçerik gerçek video değil (hareketli gradyan + dikdörtgenler + hafif gürültü): mutlak ms yaklaşık, backend SIRALAMASI anlamlıdır."""
import argparse
import json
import statistics
import sys
import time

import av
import numpy as np

import worker as W


def content(w, h, n):
    rng = np.random.default_rng(0)
    yy, xx = np.mgrid[0:h, 0:w]
    base = ((xx * 255 // w) ^ (yy * 255 // h)).astype(np.uint8)
    for i in range(n):
        f = np.dstack([base, np.roll(base, 30, 1), np.roll(base, 60, 0)]).copy()
        x = (i * 7) % max(w - 80, 1)
        f[h // 3:h // 3 + 60, x:x + 80] = (30, 220, 240)
        f = np.clip(f.astype(np.int16) + rng.integers(-6, 7, f.shape), 0, 255).astype(np.uint8)
        yield f


def pct(v, p):
    return sorted(v)[int(p * (len(v) - 1) + 0.5)]


def bench(w, h, n, enc_name, dec_name):
    fps, kbps, gop = 25, 1500 if h <= 360 else 4000, 25
    enc = W.open_encoder(enc_name, w, h, fps, kbps, gop)
    et, aus = [], []
    for i, img in enumerate(content(w, h, n)):
        vf = av.VideoFrame.from_ndarray(img, format="bgr24")
        vf.pts = i
        t0 = time.perf_counter()
        data = b"".join(bytes(p) for p in enc.encode(vf))
        et.append((time.perf_counter() - t0) * 1e3)
        if data:
            aus.append(data)
    # decode süresi: AYNI akış, istenen decoder ile (BGR dönüşümü dahil: worker bunu da yapar)
    dec = av.CodecContext.create(dec_name, "r")
    dt = []
    for au in aus:
        t0 = time.perf_counter()
        for fr in dec.decode(av.Packet(au)):
            fr.to_ndarray(format="bgr24")
        dt.append((time.perf_counter() - t0) * 1e3)
    kb = sum(len(a) for a in aus) * 8 / 1000 / (len(aus) / fps)
    return {"size": f"{w}x{h}", "encoder": enc_name, "decoder": dec_name, "frames": len(aus),
            "enc_ms_p50": round(statistics.median(et), 2), "enc_ms_p95": round(pct(et, .95), 2),
            "dec_ms_p50": round(statistics.median(dt), 2), "dec_ms_p95": round(pct(dt, .95), 2), "kbps_actual": round(kb)}


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--frames", type=int, default=100)
    ap.add_argument("--sizes", default="640x360,1280x720,1920x1080")
    ap.add_argument("--json", action="store_true")
    a = ap.parse_args()
    encs = [e for e in ("libx264", "h264_nvenc") if W.probe_encoder(e)[0]]
    decs = [d for d in ("h264", "h264_cuvid") if d == "h264" or W.probe_decoder(d)[0]]
    skipped = {e: W.probe_encoder(e)[1] for e in ("libx264", "h264_nvenc") if e not in encs}
    skipped.update({d: W.probe_decoder(d)[1] for d in ("h264_cuvid",) if d not in decs})
    rows = []
    for sz in a.sizes.split(","):
        w, h = map(int, sz.split("x"))
        for e in encs:
            for d in decs:
                rows.append(bench(w, h, a.frames, e, d))
    if a.json:
        print(json.dumps({"rows": rows, "unavailable": skipped}, indent=1, ensure_ascii=False))
        return
    print(f"{'boyut':>10} {'encoder':>11} {'decoder':>10} {'enc p50':>8} {'enc p95':>8} {'dec p50':>8} {'dec p95':>8} {'kbps':>6}")
    for r in rows:
        print(f"{r['size']:>10} {r['encoder']:>11} {r['decoder']:>10} {r['enc_ms_p50']:>8} {r['enc_ms_p95']:>8} {r['dec_ms_p50']:>8} {r['dec_ms_p95']:>8} {r['kbps_actual']:>6}")
    for k, v in skipped.items():
        print(f"(kullanılamıyor) {k}: {v[:100]}", file=sys.stderr)


if __name__ == "__main__":
    main()
