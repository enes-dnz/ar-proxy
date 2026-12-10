#!/usr/bin/env python3
"""Kayıtlı video/kare dizisinde tag tabanlı kamera pozu (PnP) ve jitter raporu — P0 kapısının poz ayağı.
Girdi: --video x.mp4|x.h264 veya --frames dir; --scene scene.json (camera + tags).
--truth truth.json (synth.py çıktısı) verilirse gerçek hata da hesaplanır. Yoksa yalnızca
yeniden izdüşüm hatası (reproj) ve kare-kare poz titreşimi (jitter) raporlanır.
Araç etkisi: araç kutusu/anchor noktaları kestirilen poz ile izdüşürülür; px hatası ve jitter'ı
bildirilir (kapı: 'araçtaki marker poz jitter'ı')."""
import argparse
import glob
import json
import sys

import cv2
import numpy as np

import scenefile as sf


def frames_from(a):
    if a.video:
        cap = cv2.VideoCapture(a.video)
        while True:
            ok, im = cap.read()
            if not ok:
                return
            yield im
    else:
        for p in sorted(glob.glob(f"{a.frames}/*.png") + glob.glob(f"{a.frames}/*.jpg")):
            yield cv2.imread(p)


def make_detector(family):
    p = cv2.aruco.DetectorParameters()
    p.cornerRefinementMethod = cv2.aruco.CORNER_REFINE_APRILTAG
    p.aprilTagQuadDecimate = 1.0
    return cv2.aruco.ArucoDetector(sf.tag_family_dict(family), p)


def reproj(obj, img, rv, tv, K, dist):
    pr, _ = cv2.projectPoints(obj, rv, tv, K, dist)
    return float(np.sqrt(np.mean(np.sum((pr.reshape(-1, 2) - img) ** 2, 1))))


def estimate(det, im, tags, K, dist, prev=None):
    g = cv2.cvtColor(im, cv2.COLOR_BGR2GRAY) if im.ndim == 3 else im
    corners, ids, _ = det.detectMarkers(g)
    if ids is None:
        return None
    obj, img, used = [], [], []
    for c, i in zip(corners, ids.ravel()):
        if int(i) in tags:
            obj.append(tags[int(i)])
            img.append(c.reshape(4, 2))
            used.append(int(i))
    if not used:
        return None
    obj, img = np.concatenate(obj).astype(np.float64), np.concatenate(img).astype(np.float64)
    ok, rv, tv = cv2.solvePnP(obj, img, K, dist, flags=cv2.SOLVEPNP_SQPNP)
    if not ok:
        return None
    cands = [cv2.solvePnPRefineLM(obj, img, K, dist, rv, tv)]
    if prev is not None:  # tag'ler koplanarken çözüm ikili belirsiz: önceki pozdan da başla
        ok2, rv2, tv2 = cv2.solvePnP(obj, img, K, dist, prev[0].copy(), prev[1].copy(), True, cv2.SOLVEPNP_ITERATIVE)
        if ok2:
            cands.append((rv2, tv2))
    scored = [(reproj(obj, img, r, t, K, dist), r, t) for r, t in cands]
    best = min(scored, key=lambda x: x[0])
    if prev is not None:  # kıyaslanabilir yeniden izdüşüm hatalarında sürekliliği seç
        near = [c for c in scored if c[0] <= max(1.5 * best[0], best[0] + 0.5)]
        best = min(near, key=lambda c: np.linalg.norm(cam_center(c[1], c[2]) - cam_center(*prev)))
    return best[1], best[2], best[0], used


def cam_center(rv, tv):
    R = cv2.Rodrigues(rv)[0]
    return (-R.T @ tv).ravel()


def rot_deg(rv1, rv2):
    R = cv2.Rodrigues(rv1)[0] @ cv2.Rodrigues(rv2)[0].T
    return float(np.degrees(np.arccos(np.clip((np.trace(R) - 1) / 2, -1, 1))))


def pct(x, q):
    return float(np.percentile(x, q)) if len(x) else float("nan")


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    g = ap.add_mutually_exclusive_group(required=True)
    g.add_argument("--video")
    g.add_argument("--frames")
    ap.add_argument("--scene", default="../../scene.example.json")
    ap.add_argument("--truth")
    ap.add_argument("--out", help="kare başına sonuç JSON")
    ap.add_argument("--no-track", action="store_true", help="önceki pozu kullanma (kare bağımsız)")
    a = ap.parse_args()
    scene = sf.load(a.scene)
    K, dist = sf.cam_matrix(scene["camera"]), sf.cam_dist(scene["camera"])
    tags = {t["id"]: sf.tag_corners(t) for t in scene["tags"]}
    det = make_detector(scene["tag_family"])
    box, anc = sf.car_points(scene)
    carpts = np.vstack([anc, box]) if len(anc) else box
    truth = json.load(open(a.truth))["frames"] if a.truth else None

    rows, n, prev = [], 0, None
    for i, im in enumerate(frames_from(a)):
        n += 1
        e = estimate(det, im, tags, K, dist, None if a.no_track else prev)
        if e is None:
            rows.append({"frame": i, "ok": False})
            prev = None
            continue
        rv, tv, rep, used = e
        prev = (rv, tv)
        row = {"frame": i, "ok": True, "tags": used, "reproj_px": rep, "cam": cam_center(rv, tv).tolist(),
               "rvec": rv.ravel().tolist(), "tvec": tv.ravel().tolist()}
        proj, _ = cv2.projectPoints(carpts, rv, tv, K, dist)
        row["_car"] = proj.reshape(-1, 2)
        if truth:
            t = truth[i]
            trv, ttv = np.array(t["rvec"]).reshape(3, 1), np.array(t["tvec"]).reshape(3, 1)
            row["pos_err_m"] = float(np.linalg.norm(cam_center(rv, tv) - cam_center(trv, ttv)))
            row["rot_err_deg"] = rot_deg(rv, trv)
            tp, _ = cv2.projectPoints(carpts, trv, ttv, K, dist)
            row["car_err_px"] = float(np.sqrt(np.mean(np.sum((proj.reshape(-1, 2) - tp.reshape(-1, 2)) ** 2, 1))))
            row["_err"] = (proj - tp).reshape(-1, 2)
        rows.append(row)

    ok = [r for r in rows if r["ok"]]
    rep = {"frames": n, "detected": len(ok), "detect_rate": len(ok) / max(1, n),
           "tags_per_frame_mean": float(np.mean([len(r["tags"]) for r in ok])) if ok else 0,
           "reproj_px_median": pct([r["reproj_px"] for r in ok], 50)}
    # jitter: ardışık İKİ başarılı kare arası araç noktalarının izdüşüm farkı, hareketi çıkarmak için
    # ikinci türev (x[i+1] - 2x[i] + x[i-1]) / sqrt(6) -> yüksek frekans RMS (px)
    cons = [(rows[i - 1], rows[i], rows[i + 1]) for i in range(1, len(rows) - 1)
            if rows[i - 1]["ok"] and rows[i]["ok"] and rows[i + 1]["ok"]]
    if cons:
        d2 = [np.sqrt(np.mean(np.sum((c[2]["_car"] - 2 * c[1]["_car"] + c[0]["_car"]) ** 2, 1)) / 6) for c in cons]
        rep["car_jitter_px_rms"] = float(np.sqrt(np.mean(np.square(d2))))
        c2 = [np.linalg.norm(np.array(c[2]["cam"]) - 2 * np.array(c[1]["cam"]) + np.array(c[0]["cam"])) / np.sqrt(6) for c in cons]
        rep["cam_jitter_mm_rms"] = float(1000 * np.sqrt(np.mean(np.square(c2))))
    if truth and ok:
        for k, u in (("pos_err_m", "m"), ("rot_err_deg", "deg"), ("car_err_px", "px")):
            v = [r[k] for r in ok]
            rep[k] = {"median": pct(v, 50), "p95": pct(v, 95), "max": float(max(v))}
        # kare-kare hata titreşimi: sabit sapma jitter değildir, hata değişimi jitter'dır
        ce = [np.sqrt(np.mean(np.sum((c[2]["_err"] - 2 * c[1]["_err"] + c[0]["_err"]) ** 2, 1)) / 6) for c in cons]
        if ce:
            rep["car_err_jitter_px_rms"] = float(np.sqrt(np.mean(np.square(ce))))
    print(json.dumps(rep, indent=2, ensure_ascii=False))
    if a.out:
        for r in rows:
            r.pop("_car", None), r.pop("_err", None)
        json.dump({"summary": rep, "frames": rows}, open(a.out, "w"))
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
