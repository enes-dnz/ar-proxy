#!/usr/bin/env python3
"""Sentetik P0 verisi: scene.json'daki tag'leri ve araç kutusunu bilinen kamera pozlarıyla çizer.
Çıktı: <out>/frames/%05d.png + truth.json (kare başına saha->kamera rvec/tvec). Gerçek saha videosu
yokken poz kestirimini ve jitter raporunu DOĞRU CEVABI bilinen veriyle sınar.
Yörünge: araca bakan, hedef noktası etrafında yatay yay (--radius, --alt, --az-center, --sweep); varsayılan bakış noktası araç ile tag'lerin ortası.
Gerçekçilik: 2x süper-örnekleme + gauss bulanıklık + gürültü. Mercek bozulması yok (dist = 0 varsayılır)."""
import argparse
import json
import math
import os

import cv2
import numpy as np

import scenefile as sf


def render(scene, rvec, tvec, ss=2, blur=0.8, noise=2.0, rng=None, base=150):
    cam = scene["camera"]
    W, H = cam["width"], cam["height"]
    K = sf.cam_matrix(cam).copy()
    K[:2] *= ss
    K[0, 2] += 0.5 * (ss - 1)  # piksel-merkezi kayması
    K[1, 2] += 0.5 * (ss - 1)
    img = np.full((H * ss, W * ss), base, np.uint8)
    d = sf.tag_family_dict(scene["tag_family"])
    cells = d.markerSize + 2
    px = 40 * cells  # kaynak tag çözünürlüğü
    for t in scene["tags"]:
        m = cv2.aruco.generateImageMarker(d, t["id"], px, borderBits=1)
        mg = px // cells // 2  # 0.5 hücre beyaz çerçeve
        m = cv2.copyMakeBorder(m, mg, mg, mg, mg, cv2.BORDER_CONSTANT, value=255)
        s = m.shape[0]
        src = np.float32([[mg, mg], [s - mg, mg], [s - mg, s - mg], [mg, s - mg]])  # siyah karenin köşeleri
        c3 = sf.tag_corners(t)
        # beyaz çerçeveyle birlikte dörtgeni çizmek için köşeleri hücre payıyla genişlet
        ctr = c3.mean(0)
        ext = ctr + (c3 - ctr) * (s / (s - 2 * mg))
        dst, _ = cv2.projectPoints(ext, rvec, tvec, K, None)
        srcE = np.float32([[0, 0], [s, 0], [s, s], [0, s]])
        Hm = cv2.getPerspectiveTransform(srcE, dst.reshape(4, 2).astype(np.float32))
        cam_c = (cv2.Rodrigues(rvec)[0] @ ctr.reshape(3, 1) + tvec)[2, 0]
        if cam_c <= 0.2:
            continue
        warped = cv2.warpPerspective(m, Hm, (W * ss, H * ss), flags=cv2.INTER_AREA if ss > 1 else cv2.INTER_LINEAR,
                                     borderMode=cv2.BORDER_TRANSPARENT, dst=img)
    box, _ = sf.car_points(scene)
    pts, _ = cv2.projectPoints(box, rvec, tvec, K, None)
    cv2.fillConvexPoly(img, cv2.convexHull(pts.reshape(-1, 2).astype(np.int32)), 60)
    img = cv2.resize(img, (W, H), interpolation=cv2.INTER_AREA)
    if blur > 0:
        img = cv2.GaussianBlur(img, (0, 0), blur)
    if noise > 0:
        rng = rng or np.random.default_rng(0)
        img = np.clip(img.astype(np.float32) + rng.normal(0, noise, img.shape), 0, 255).astype(np.uint8)
    return img


def trajectory(scene, n, radius, alt, az_center, sweep, target):
    car = np.array(scene["car"]["pos"], float)
    if target is None:  # kare: araç ile tag'lerin ortası (ikisi de görünsün)
        tc = np.mean([t["pos"] for t in scene["tags"]], axis=0)
        tgt = (car + tc) / 2
    else:
        tgt = np.array(target, float)
    for i in range(n):
        u = i / max(1, n - 1)
        az = math.radians(az_center + sweep * (u - 0.5))
        p = np.array([tgt[0] + radius * math.cos(az), tgt[1] + radius * math.sin(az), -alt])
        # küçük yükseklik salınımı (elle uçuş gibi)
        p[2] += 0.15 * math.sin(2 * math.pi * u * 3)
        yield sf.look_at(p, tgt)


if __name__ == "__main__":
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--scene", default="../../scene.example.json")
    ap.add_argument("--out", default="synth_out")
    ap.add_argument("--frames", type=int, default=250, help="25 fps'te 10 sn")
    ap.add_argument("--radius", type=float, default=3.5, help="hedefe yatay mesafe, m")
    ap.add_argument("--alt", type=float, default=3.0, help="drone yüksekliği, m (yerden)")
    ap.add_argument("--az-center", type=float, default=90, help="kameranın bulunduğu yön (saha azimut, °: +x'ten +y'ye); duvar y<0 ise 90")
    ap.add_argument("--sweep", type=float, default=60, help="yay genişliği, °")
    ap.add_argument("--target", type=float, nargs=3, help="bakılan nokta (varsayılan araç merkezi)")
    ap.add_argument("--blur", type=float, default=0.8)
    ap.add_argument("--noise", type=float, default=2.0)
    ap.add_argument("--seed", type=int, default=0)
    a = ap.parse_args()
    scene = sf.load(a.scene)
    os.makedirs(f"{a.out}/frames", exist_ok=True)
    rng = np.random.default_rng(a.seed)
    truth = []
    for i, (rv, tv) in enumerate(trajectory(scene, a.frames, a.radius, a.alt, a.az_center, a.sweep, a.target)):
        cv2.imwrite(f"{a.out}/frames/{i:05d}.png", render(scene, rv, tv, blur=a.blur, noise=a.noise, rng=rng))
        truth.append({"frame": i, "rvec": rv.ravel().tolist(), "tvec": tv.ravel().tolist()})
    json.dump({"scene": os.path.abspath(a.scene), "frames": truth}, open(f"{a.out}/truth.json", "w"))
    print(f"{len(truth)} kare -> {a.out}/frames, truth.json")
