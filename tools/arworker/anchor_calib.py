#!/usr/bin/env python3
"""Çevrimdışı çapa/montaj kestirimi (docs/ANCHOR.md aşama 2). Girdi: AR_TELEMETRY=1 ile alınmış kayıt klasörü (video.h264 + events.jsonl).
  python3 anchor_calib.py --rec ../../rec/<zaman> [--scene ../../scene.json] [--out mount.json] [--stride 2]
Adımlar: videodan kare + SEI damgası -> marker PnP (saha pozu) -> telemetri ile ts_mono_ns eşle (pose_skew düzeltmeli) -> gimbal kuralı seç -> montaj + çapa kestir
-> 'marker yok' benzetimiyle odometri kalitesi -> KARAR. Marker görünürken drone'u her eksende ±20° çevirdiğin bir kayıt gerekir."""
import argparse
import json
import os
import sys

import av
import cv2
import numpy as np

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(HERE, "..", "p0"))
sys.path.insert(0, HERE)
import anchor as A  # noqa: E402
import pose_eval  # noqa: E402
import scenefile as sf  # noqa: E402
from seiutil import parse_sei  # noqa: E402


def load_telemetry(events_path):
    by_ts, by_seq = {}, {}
    with open(events_path, encoding="utf-8") as f:
        for ln in f:
            try:
                o = json.loads(ln)
            except ValueError:
                continue
            if o.get("kind") != "telemetry":
                continue
            d = o["data"]
            by_ts[d["ts_mono_ns"]] = d
            by_seq[d["seq"]] = d
    return by_ts, by_seq


def apply_skew(R_EB, p, tel):
    """pose_skew_ns > 0: örnek kareden eski. Gövde açısal hızı ve NED hızıyla kareye ileri taşı."""
    sk = tel.get("pose_skew_ns", 0) / 1e9
    if abs(sk) > 0.2:
        return None
    w = np.array([tel.get("rollspeed", 0.0), tel.get("pitchspeed", 0.0), tel.get("yawspeed", 0.0)], float)
    v = np.array(tel.get("v", [0, 0, 0]), float)
    return R_EB @ A.exp_so3(w * sk), p + v * sk


def frames_with_stamps(video_path, stride=1, max_frames=None):
    """(seq, ts_mono_ns, BGR) üretir. Çözücüde B-kare yok varsayımı: paket başına bir kare, sırayla."""
    c = av.open(video_path, format="h264")
    n = 0
    for pkt in c.demux(video=0):
        if pkt.size == 0:
            continue
        st = parse_sei(bytes(pkt))
        for fr in pkt.decode():
            n += 1
            if st is None or (n - 1) % stride:
                continue
            yield st[0], st[1], fr.to_ndarray(format="bgr24")
            if max_frames and n >= max_frames:
                return


def build_samples(rec_dir, scene, stride=2, min_tags=2, max_reproj=3.0, max_frames=None, log=print):
    tel_ts, tel_seq = load_telemetry(os.path.join(rec_dir, "events.jsonl"))
    if not tel_ts:
        raise SystemExit("events.jsonl içinde 'telemetry' olayı yok: AR_TELEMETRY=1 ile kayıt alındı mı?")
    tags = {t["id"]: sf.tag_corners(t) for t in scene["tags"]}
    K, dist = sf.cam_matrix(scene["camera"]), sf.cam_dist(scene["camera"])
    det = pose_eval.make_detector(scene.get("tag_family", "tag36h11"))
    rows, stats = [], {"frames": 0, "no_stamp": 0, "marker": 0, "good_marker": 0, "no_tel": 0, "invalid_tel": 0, "skew_bad": 0, "no_gimbal": 0, "no_quat": 0}
    prev = None
    last_resets, seg = None, 0
    video = os.path.join(rec_dir, "video.h264")
    if not os.path.exists(video):
        raise SystemExit(f"{video} yok")
    for seq, ts, img in frames_with_stamps(video, stride, max_frames):
        stats["frames"] += 1
        r = pose_eval.estimate(det, img, tags, K, dist, prev)
        if r is None:
            continue
        rv, tv, rp, used = r
        prev = (rv, tv)
        stats["marker"] += 1
        if len(used) < min_tags or rp > max_reproj:
            continue
        stats["good_marker"] += 1
        tel = tel_ts.get(ts) or tel_seq.get(seq)
        if tel is None:
            stats["no_tel"] += 1
            continue
        if not tel.get("valid") or not tel.get("has_quat"):
            stats["invalid_tel" if not tel.get("valid") else "no_quat"] += 1
            continue
        if not tel.get("has_gimbal"):
            stats["no_gimbal"] += 1
        q = np.array(tel["q"], float)[None]
        sk = apply_skew(A.quat_to_R(q)[0], np.array(tel["ned"], float), tel)
        if sk is None:
            stats["skew_bad"] += 1
            continue
        R_EB, p_E = sk
        res = tuple(tel.get("resets", (0, 0, 0, 0, 0)))
        if last_resets is not None and res != last_resets:
            seg += 1
        last_resets = res
        R_cf = cv2.Rodrigues(np.asarray(rv, float).reshape(3, 1))[0]
        sr, sp = A.sigmas_from_pnp([rp], [len(used)])
        rows.append((ts / 1e9, R_cf.T, -R_cf.T @ np.asarray(tv, float).reshape(3), sr[0], sp[0], R_EB, p_E, tel.get("gimbal_deg", [0, 0, 0]), seg, tel.get("pose_skew_ns", 0) / 1e6))
    if len(rows) < 30:
        raise SystemExit(f"yetersiz eşleşen örnek ({len(rows)}): {stats}")
    S = A.Samples(np.array([r[0] for r in rows]), np.stack([r[1] for r in rows]), np.stack([r[2] for r in rows]), np.array([r[3] for r in rows]),
                  np.array([r[4] for r in rows]), np.stack([r[5] for r in rows]), np.stack([r[6] for r in rows]), np.array([r[7] for r in rows], float),
                  np.array([r[8] for r in rows], int), {"skew_ms": np.array([r[9] for r in rows])})
    log(f"kare: {stats['frames']}  marker bulunan: {stats['marker']}  iyi marker: {stats['good_marker']}  eşleşen örnek: {len(rows)}")
    bad = {k: v for k, v in stats.items() if k in ("no_tel", "invalid_tel", "skew_bad", "no_gimbal", "no_quat") and v}
    if bad:
        log(f"  atılan/uyarı: {bad}")
    log(f"  |pose_skew| ms: p50 {np.percentile(np.abs(S.extra['skew_ms']), 50):.1f}  p95 {np.percentile(np.abs(S.extra['skew_ms']), 95):.1f}   EKF reset segmenti: {int(S.seg.max()) + 1}")
    return S


def analyse(S, f_px=370.0, log=print):
    fits, g_span, ambiguous = A.fit_conventions(S)
    best = fits[0]
    log("gimbal kuralı sıralaması (maliyet): " + ", ".join(f"{f.conv.key()}={f.cost:.0f}" for f in fits[:4]))
    coast = A.coast_eval(S, best, f_px=f_px)
    text, d = A.report(best, S, fits, g_span, ambiguous, coast)
    return best, text, d, coast


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--rec", required=True, help="kayıt klasörü (rec/<zaman>)")
    ap.add_argument("--scene", default=os.path.join(HERE, "..", "..", "scene.json"))
    ap.add_argument("--out", default="mount.json")
    ap.add_argument("--stride", type=int, default=2, help="her N. kare (varsayılan 2)")
    ap.add_argument("--min-tags", type=int, default=2)
    ap.add_argument("--max-reproj", type=float, default=3.0)
    ap.add_argument("--max-frames", type=int, default=None)
    a = ap.parse_args()
    scene_path = a.scene if os.path.exists(a.scene) else os.path.join(HERE, "..", "..", "scene.example.json")
    scene = sf.load(scene_path)
    if scene_path.endswith("scene.example.json"):
        print("UYARI: scene.example.json kullanılıyor; marker konumları gerçek değilse sonuçlar anlamsızdır", file=sys.stderr)
    S = build_samples(a.rec, scene, a.stride, a.min_tags, a.max_reproj, a.max_frames)
    best, text, d, coast = analyse(S, f_px=float(scene["camera"].get("fx", 370.0)))
    print(text)
    out = {"mount": A.theta_to_json(best), "decision": d, "coast": {str(k): v for k, v in coast.items()}}
    with open(a.out, "w", encoding="utf-8") as f:
        json.dump(out, f, indent=1, ensure_ascii=False)
    print(f"\nyazıldı: {a.out}")
    return 0 if d["verdict"] in ("KULLANILABİLİR", "SINIRLI") else 1


if __name__ == "__main__":
    sys.exit(main())
