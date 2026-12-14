#!/usr/bin/env python3
"""Worker uçtan uca öz-sınaması (Go olmadan): sentetik kareleri (tools/p0/synth.py, DOĞRU CEVABI bilinen poz)
H.264'e encode eder, worker protokolüyle gönderir, çıkışı decode eder ve ölçer:
araç noktası hatası (px), kare-kare jitter (ham PnP'ye karşı filtreli), süre (ms), çıkış geçerliliği.
  python3 selftest.py [--frames 250] [--keep]"""
import argparse
import json
import os
import socket
import struct
import subprocess
import sys
import tempfile
import threading
import time
from fractions import Fraction

import av
import cv2
import numpy as np

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(HERE, "..", "p0"))
sys.path.insert(0, HERE)
import pose_eval  # noqa: E402
import scenefile as sf  # noqa: E402
import worker as W  # noqa: E402


def encode_aus(imgs, fps=25, gop=25):
    h, w = imgs[0].shape[:2]
    ctx = av.CodecContext.create("libx264", "w")
    ctx.width, ctx.height, ctx.pix_fmt = w, h, "yuv420p"
    ctx.time_base, ctx.framerate = Fraction(1, fps), Fraction(fps, 1)
    ctx.bit_rate = 2_000_000
    ctx.max_b_frames = 0
    ctx.options = {"preset": "ultrafast", "tune": "zerolatency", "profile": "high",
                   "x264-params": f"repeat-headers=1:keyint={gop}:min-keyint={gop}:scenecut=0:bframes=0"}
    ctx.open()
    aus = []
    for i, im in enumerate(imgs):
        f = av.VideoFrame.from_ndarray(im, format="bgr24")
        f.pts = i
        data = b"".join(bytes(p) for p in ctx.encode(f))
        aus.append(data)
    data = b"".join(bytes(p) for p in ctx.encode(None))
    if data:
        aus[-1] += data
    return aus


def decode_all(aus):
    ctx = av.CodecContext.create("h264", "r")
    out = []
    for au in aus:
        for fr in ctx.decode(av.Packet(au)):
            out.append(fr.to_ndarray(format="bgr24"))
    return out


def jitter(series):
    """İkinci türev tabanlı yüksek frekans RMS (pose_eval.py ile aynı yöntem). series: (N, P, 2)"""
    d2 = [np.sqrt(np.mean(np.sum((series[i + 1] - 2 * series[i] + series[i - 1]) ** 2, 1)) / 6) for i in range(1, len(series) - 1)]
    return float(np.sqrt(np.mean(np.square(d2)))) if d2 else float("nan")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--frames", type=int, default=250, help="25 fps'te 10 sn (synth.py sürüş hızı kare sayısına bağlı: 250 gerçekçi)")
    ap.add_argument("--scene", default=os.path.join(HERE, "..", "..", "scene.example.json"))
    ap.add_argument("--keep", action="store_true")
    ap.add_argument("--json", action="store_true", help="yalnızca özet JSON")
    ap.add_argument("--renderer", default="box", help="box | mock (süreç içi sahte render sunucusu, AR-RS/1 uzak renderer yolu) | tcp:host:port")
    a = ap.parse_args()

    tmp = tempfile.mkdtemp(prefix="arworker_")
    subprocess.run([sys.executable, os.path.join(HERE, "..", "p0", "synth.py"), "--scene", a.scene, "--out", tmp,
                    "--frames", str(a.frames)], check=True, stdout=subprocess.DEVNULL)
    truth = json.load(open(os.path.join(tmp, "truth.json")))["frames"]
    imgs = [cv2.imread(os.path.join(tmp, "frames", f"{i:05d}.png")) for i in range(a.frames)]
    scene = sf.load(a.scene)
    K, dist = sf.cam_matrix(scene["camera"]), sf.cam_dist(scene["camera"])
    box, anc = sf.car_points(scene)
    carpts = np.vstack([anc, box]) if len(anc) else box

    aus = encode_aus(imgs)
    sock_path = os.path.join(tmp, "w.sock")
    if a.renderer == "mock":
        import mock_render_server as MR
        rsrv = MR.make_server(os.path.join(tmp, "r.sock"))
        threading.Thread(target=rsrv.serve_forever, daemon=True).start()
        W.RENDERER_SPEC = os.path.join(tmp, "r.sock")
    else:
        W.RENDERER_SPEC = a.renderer
    srv = W.make_server(sock_path)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    c = socket.socket(socket.AF_UNIX)
    c.connect(sock_path)
    W.write_frame(c, W.T_HELLO, json.dumps({"proto": 1, "fps": 25, "bitrate_kbps": 2000, "gop": 25, "scene": scene}).encode())
    typ, body = W.read_frame(c)
    assert typ == W.T_READY, typ

    outs, aus_out, rtt = [], [], []
    for i, au in enumerate(aus):
        fl = W.F_KEY if i % 25 == 0 else 0
        t0 = time.perf_counter()
        W.write_frame(c, W.T_AU_IN, struct.pack(">IIB", i, 90000 + i * 3600, fl) + au)
        while True:
            typ, body = W.read_frame(c)
            if typ == W.T_AU_OUT:
                break
        rtt.append((time.perf_counter() - t0) * 1e3)
        id_, ts, flags, ml = struct.unpack(">IIBH", body[:11])
        meta = json.loads(body[11:11 + ml])
        outs.append({"id": id_, "ts": ts, "flags": flags, "pose": meta, "au": body[11 + ml:]})
        aus_out.append(body[11 + ml:])
    c.close()
    srv.shutdown()

    # --- ölçüm ----------------------------------------------------------------------------------------------
    rep = {"frames_in": len(aus), "frames_out": sum(1 for o in outs if not o["flags"] & W.F_DROPPED)}
    rep["first_out_is_key"] = bool(outs[0]["flags"] & W.F_KEY)
    rep["ids_in_order"] = [o["id"] for o in outs] == list(range(len(aus)))
    dec = decode_all([o["au"] for o in outs if o["au"]])
    rep["decodable_frames"] = len(dec)
    diff = [float(np.mean(np.abs(d.astype(np.int16) - im.astype(np.int16)))) for d, im in zip(dec, imgs)]
    rep["mean_abs_pixel_diff_vs_input"] = round(float(np.mean(diff)), 3)  # araç çizildiyse > sıkıştırma gürültüsü

    # ham PnP (karşılaştırma): gönderilen (H.264'ten geçmiş) karelerde
    tags = {t["id"]: sf.tag_corners(t) for t in scene["tags"]}
    det = pose_eval.make_detector(scene["tag_family"])
    raw_proj, flt_proj, tru_proj, prev = [], [], [], None
    for i, (im, o) in enumerate(zip(decode_all(aus), outs)):
        trv, ttv = np.array(truth[i]["rvec"]).reshape(3, 1), np.array(truth[i]["tvec"]).reshape(3, 1)
        tp = cv2.projectPoints(carpts, trv, ttv, K, dist)[0].reshape(-1, 2)
        e = pose_eval.estimate(det, im, tags, K, dist, prev)
        if e is not None:
            prev = (e[0], e[1])
            raw_proj.append(cv2.projectPoints(carpts, e[0], e[1], K, dist)[0].reshape(-1, 2))
        else:
            raw_proj.append(None)
        p = o["pose"]
        if p["ok"]:
            R = cv2.Rodrigues(np.array(p["rvec"]).reshape(3, 1))[0]
            cpos = np.array(p["pos"]).reshape(3, 1)
            tv = -R @ cpos
            flt_proj.append(cv2.projectPoints(carpts, np.array(p["rvec"]).reshape(3, 1), tv, K, dist)[0].reshape(-1, 2))
        else:
            flt_proj.append(None)
        tru_proj.append(tp)

    def stats(proj):
        idx = [i for i, p in enumerate(proj) if p is not None]
        err = [float(np.sqrt(np.mean(np.sum((proj[i] - tru_proj[i]) ** 2, 1)))) for i in idx]
        errs = np.array([proj[i] - tru_proj[i] for i in idx])  # sabit sapma değil, değişim jitter'dır
        return {"rate": round(len(idx) / len(proj), 3), "car_err_px_median": round(float(np.median(err)), 2),
                "car_err_px_p95": round(float(np.percentile(err, 95)), 2),
                "car_err_jitter_px_rms": round(jitter(errs), 2) if len(errs) > 2 else None}

    if a.renderer != "box":  # uzak renderer: çıkış karesindeki araç siluetini gerçek poz siluetiyle karşılaştır
        ious = []
        for i, (di, do) in enumerate(zip(decode_all(aus), dec)):
            m = np.abs(do.astype(np.int16) - di.astype(np.int16)).max(axis=2) > 60
            hull = np.zeros(m.shape, np.uint8)
            cv2.fillConvexPoly(hull, cv2.convexHull(cv2.projectPoints(box, np.array(truth[i]["rvec"]).reshape(3, 1),
                                                    np.array(truth[i]["tvec"]).reshape(3, 1), K, dist)[0].reshape(-1, 2).astype(np.float32)).astype(np.int32), 1)
            u = np.logical_or(m, hull > 0).sum()
            ious.append(np.logical_and(m, hull > 0).sum() / u if u else 1.0)
        rep["render_silhouette_iou_median"] = round(float(np.median(ious)), 3)
    rep["raw_pnp"], rep["filtered"] = stats(raw_proj), stats(flt_proj)
    tm = [o["pose"].get("total_ms", 0) for o in outs]
    rep["worker_total_ms"] = {"median": round(float(np.median(tm)), 1), "p95": round(float(np.percentile(tm, 95)), 1)}
    rep["stage_ms_median"] = {k: round(float(np.median([o["pose"].get(k, 0) for o in outs])), 1)
                              for k in ("decode_ms", "pose_ms", "render_ms", "encode_ms")}
    rep["roundtrip_ms"] = {"median": round(float(np.median(rtt)), 1), "p95": round(float(np.percentile(rtt, 95)), 1)}
    if not a.keep:
        import shutil
        shutil.rmtree(tmp, ignore_errors=True)
    print(json.dumps(rep, indent=2, ensure_ascii=False))
    f, r = rep["filtered"], rep["raw_pnp"]
    ok = (rep["frames_out"] == rep["frames_in"] and rep["first_out_is_key"] and rep["ids_in_order"]
          and rep["decodable_frames"] == rep["frames_out"] and rep["mean_abs_pixel_diff_vs_input"] > 0.2
          and f["rate"] >= 0.95 and f["car_err_jitter_px_rms"] < 0.8 * r["car_err_jitter_px_rms"]
          and f["car_err_px_median"] < r["car_err_px_median"] * 1.5 + 1.0
          and rep.get("render_silhouette_iou_median", 1.0) > 0.7)
    print("SELFTEST:", "GEÇTİ" if ok else "KALDI", file=sys.stderr)
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
