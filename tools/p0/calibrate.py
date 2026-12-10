#!/usr/bin/env python3
"""Drone kamerası iç parametre kalibrasyonu (satranç tahtası). EIS KAPALI, odak/çözünürlük sabit.
  python3 calibrate.py --print-board board.pdf          # A4 yatay, 10x7 kare, 25 mm (PDF önerilir; .png de olur)
  python3 calibrate.py --images 'calib/*.png' [--scene ../../scene.json]   # camera.json (+ sahneyi günceller)
  python3 calibrate.py --selftest                       # sentetik doğrulama (köşe tespiti hariç)
Tahtayı kadrajın her yerine, farklı açı/mesafede (30-40 kare) göster; tahta düz bir yüzeye yapışık olsun.
Beklenen RMS yeniden izdüşüm hatası < ~0.5 px."""
import argparse
import glob
import json
import sys

import cv2
import numpy as np


def board_points(cols, rows, sq):
    p = np.zeros((cols * rows, 3), np.float32)
    p[:, :2] = np.mgrid[0:cols, 0:rows].T.reshape(-1, 2) * sq
    return p


def calibrate(obj_pts, img_pts, size, fix_k3=False):
    flags = cv2.CALIB_FIX_K3 if fix_k3 else 0
    rms, K, d, _, _ = cv2.calibrateCamera(obj_pts, img_pts, size, None, None, flags=flags)
    return rms, K, d.ravel()


def result(rms, K, d, size, n):
    return {"width": size[0], "height": size[1], "fx": float(K[0, 0]), "fy": float(K[1, 1]), "cx": float(K[0, 2]),
            "cy": float(K[1, 2]), "dist": [float(x) for x in (list(d) + [0] * 5)[:5]], "rms_px": float(rms), "views": n}


def print_board(path, cols, rows, sq_mm, dpi=300):
    w, h = int(297 / 25.4 * dpi), int(210 / 25.4 * dpi)
    sq = int(sq_mm / 25.4 * dpi)
    img = np.full((h, w), 255, np.uint8)
    ox, oy = (w - (cols + 1) * sq) // 2, (h - (rows + 1) * sq) // 2
    for r in range(rows + 1):
        for c in range(cols + 1):
            if (r + c) % 2 == 0:
                img[oy + r * sq:oy + (r + 1) * sq, ox + c * sq:ox + (c + 1) * sq] = 0
    from PIL import Image  # DPI bilgisi gömülü yaz: PDF A4 yatay sayfa, PNG 300 dpi meta
    Image.fromarray(img).save(path, resolution=dpi, dpi=(dpi, dpi))
    print(f"{path}: {cols+1}x{rows+1} kare, {sq_mm} mm ({dpi} dpi, A4 yatay); ölçeksiz yazdır, kareyi cetvelle doğrula")


def selftest():
    rng = np.random.default_rng(3)
    K0 = np.array([[368.1, 0, 321.5], [0, 366.9, 178.2], [0, 0, 1.0]])
    d0 = np.array([-0.18, 0.05, 0.0006, -0.0004, 0.0])
    cols, rows, sq = 9, 6, 0.025
    obj = board_points(cols, rows, sq)
    O, I = [], []
    while len(O) < 35:
        rv = rng.uniform(-0.5, 0.5, 3) + np.array([0, 0, 0])
        tv = np.array([rng.uniform(-0.12, 0.12), rng.uniform(-0.07, 0.07), rng.uniform(0.35, 0.9)])
        p, _ = cv2.projectPoints(obj, rv, tv, K0, d0)
        p = p.reshape(-1, 2)
        if p[:, 0].min() < 5 or p[:, 0].max() > 635 or p[:, 1].min() < 5 or p[:, 1].max() > 355:
            continue
        O.append(obj)
        I.append((p + rng.normal(0, 0.3, p.shape)).astype(np.float32).reshape(-1, 1, 2))
    rms, K, d = calibrate(O, I, (640, 360))
    ef = abs(K[0, 0] - K0[0, 0]) / K0[0, 0]
    print(f"selftest: fx={K[0,0]:.1f} (gerçek {K0[0,0]}), hata {ef*100:.2f}%, rms {rms:.3f}px, k1={d[0]:.3f}")
    return 0 if ef < 0.015 and rms < 0.5 else 1


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--images")
    ap.add_argument("--board", default="9x6", help="İÇ köşe sayısı (sütun x satır)")
    ap.add_argument("--square-mm", type=float, default=25)
    ap.add_argument("--out", default="camera.json")
    ap.add_argument("--scene", help="verilirse bu scene.json'daki camera bloğu güncellenir")
    ap.add_argument("--free-k3", action="store_true", help="k3'ü serbest bırak (varsayılan: sabit; 640x360 ve ~30 karede k3 aşırı uyar)")
    ap.add_argument("--print-board")
    ap.add_argument("--selftest", action="store_true")
    a = ap.parse_args()
    cols, rows = (int(x) for x in a.board.split("x"))
    if a.selftest:
        return selftest()
    if a.print_board:
        print_board(a.print_board, cols, rows, a.square_mm)
        return 0
    if not a.images:
        ap.error("--images gerekli")
    obj = board_points(cols, rows, a.square_mm / 1000)
    O, I, size = [], [], None
    for p in sorted(glob.glob(a.images)):
        im = cv2.imread(p, cv2.IMREAD_GRAYSCALE)
        if im is None:
            continue
        if size and (im.shape[1], im.shape[0]) != size:
            print(f"{p}: boyut farklı, atlandı")
            continue
        size = (im.shape[1], im.shape[0])
        ok, c = cv2.findChessboardCornersSB(im, (cols, rows), cv2.CALIB_CB_EXHAUSTIVE | cv2.CALIB_CB_ACCURACY)
        print(f"{p}: {'ok' if ok else 'tahta yok'}")
        if ok:
            O.append(obj)
            I.append(c.astype(np.float32))
    if len(O) < 10:
        print(f"yetersiz kare ({len(O)} < 10)")
        return 1
    rms, K, d = calibrate(O, I, size, not a.free_k3)
    res = result(rms, K, d, size, len(O))
    json.dump(res, open(a.out, "w"), indent=2)
    print(json.dumps(res, indent=2))
    if a.scene:
        s = json.load(open(a.scene, encoding="utf-8"))
        s["camera"] = {k: res[k] for k in ("width", "height", "fx", "fy", "cx", "cy", "dist")}
        json.dump(s, open(a.scene, "w"), indent=2, ensure_ascii=False)
        print(f"{a.scene} camera bloğu güncellendi")
    if rms > 0.8:
        print("UYARI: rms yüksek; EIS açık mı, tahta düz mü, kareler bulanık mı?")
    return 0


if __name__ == "__main__":
    sys.exit(main())
