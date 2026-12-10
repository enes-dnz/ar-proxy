#!/usr/bin/env python3
"""Tag'leri gerçek boyutta A4 sayfalara bölerek basılabilir PDF üretir (tag36h11 vb.).
Yazıcı kenarları basmadığı için sayfalar --overlap kadar bindirilir: sayfaları üst üste yapıştır,
siyah kenarları hizala, fazlalığı kes. Kesme/hizalama:
  - Soldan veya üstten komşusu olan sayfada KES çizgisi vardır: çizginin dışındaki (beyaz) kenarı kes.
  - Komşu sayfada aynı yerde HİZA çizgisi vardır: kesilmiş sayfanın kesik kenarını o çizgiye oturt
    (alt-üst desen/siyah kenarlar da hizalanmalı), bantla yapıştır. Önce satırları, sonra satırları birleştir.
Yazdırırken ÖLÇEKLEME KAPALI (%100 / 'gerçek boyut').
Siyah karenin gerçek kenarı çıktıda yazar; scene.json size_m'e bunu (cetvelle doğrulayıp) gir."""
import argparse
import math

import cv2
import numpy as np
from PIL import Image

import scenefile

A4_MM = (210.0, 297.0)


def mm2px(mm, dpi):
    return int(round(mm / 25.4 * dpi))


def build_marker(family, tag_id, size_m, dpi, margin_cells):
    d = scenefile.tag_family_dict(family)
    cells = d.markerSize + 2  # veri + siyah çerçeve
    cell_px = max(1, round(size_m / cells / 0.0254 * dpi))
    m = cv2.aruco.generateImageMarker(d, tag_id, cells * cell_px, borderBits=1)
    mg = int(round(margin_cells * cell_px))
    img = np.full((m.shape[0] + 2 * mg, m.shape[1] + 2 * mg), 255, np.uint8)
    img[mg:mg + m.shape[0], mg:mg + m.shape[1]] = m
    return img, cells * cell_px / dpi * 0.0254


def dashed(page, p0, p1, dpi, gray=128):
    """İnce kesik çizgi (kes / hizala kılavuzu)."""
    (x0, y0), (x1, y1) = p0, p1
    n = int(max(abs(x1 - x0), abs(y1 - y0)))
    step, on = mm2px(4, dpi), mm2px(2, dpi)
    for k in range(0, n, step):
        a, b = k, min(k + on, n)
        t0, t1 = a / max(n, 1), b / max(n, 1)
        cv2.line(page, (int(x0 + (x1 - x0) * t0), int(y0 + (y1 - y0) * t0)),
                 (int(x0 + (x1 - x0) * t1), int(y0 + (y1 - y0) * t1)), gray, max(2, dpi // 150))


def pages(img, dpi, printable_mm, overlap_mm, label=""):
    pw, ph = mm2px(printable_mm[0], dpi), mm2px(printable_mm[1], dpi)
    ov = mm2px(overlap_mm, dpi)
    H, W = img.shape
    nc = max(1, math.ceil((W - ov) / (pw - ov)))
    nr = max(1, math.ceil((H - ov) / (ph - ov)))
    off = ((A4_MM[0] - printable_mm[0]) / 2, (A4_MM[1] - printable_mm[1]) / 2)
    ox, oy = mm2px(off[0], dpi), mm2px(off[1], dpi)
    out = []
    for r in range(nr):
        for c in range(nc):
            page = np.full((mm2px(A4_MM[1], dpi), mm2px(A4_MM[0], dpi)), 255, np.uint8)
            x0, y0 = c * (pw - ov), r * (ph - ov)
            t = img[y0:y0 + ph, x0:x0 + pw]
            page[oy:oy + t.shape[0], ox:ox + t.shape[1]] = t
            th, tw = t.shape
            # KES çizgisi: soldan/üstten komşusu olan sayfada içerik kenarı (bunun DIŞINI kes: beyaz yazıcı kenarı)
            if c > 0:
                dashed(page, (ox, oy), (ox, oy + th), dpi)
            if r > 0:
                dashed(page, (ox, oy), (ox + tw, oy), dpi)
            # HİZA çizgisi: sağ/alt komşunun kesilmiş kenarının oturacağı yer
            if c < nc - 1:
                dashed(page, (ox + pw - ov, oy), (ox + pw - ov, oy + th), dpi)
            if r < nr - 1:
                dashed(page, (ox, oy + ph - ov), (ox + tw, oy + ph - ov), dpi)
            cv2.putText(page, f"{label} satir {r+1}/{nr} sutun {c+1}/{nc}", (ox + 20, oy - 12), cv2.FONT_HERSHEY_SIMPLEX,
                        0.8, 90, 2, cv2.LINE_AA)
            out.append(((r, c), Image.fromarray(page)))
    return nr, nc, out


def parse_ids(s):
    ids = []
    for p in s.split(","):
        a, _, b = p.partition("-")
        ids += list(range(int(a), int(b or a) + 1))
    return ids


if __name__ == "__main__":
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--family", default="tag36h11")
    ap.add_argument("--ids", default="0-5", help="ör. 0-5 veya 0,2,7")
    ap.add_argument("--size-cm", type=float, default=34, help="siyah karenin kenarı")
    ap.add_argument("--margin-cells", type=float, default=0.5, help="beyaz çerçeve (hücre)")
    ap.add_argument("--dpi", type=int, default=300)
    ap.add_argument("--printable-mm", default="200x287", help="A4'te yazıcının basabildiği alan")
    ap.add_argument("--overlap-mm", type=float, default=10)
    ap.add_argument("--out", default="tags.pdf")
    a = ap.parse_args()
    pm = tuple(float(x) for x in a.printable_mm.split("x"))
    allp = []
    for i in parse_ids(a.ids):
        img, real = build_marker(a.family, i, a.size_cm / 100, a.dpi, a.margin_cells)
        nr, nc, ps = pages(img, a.dpi, pm, a.overlap_mm, f"ID {i}")
        print(f"ID {i}: siyah kare {real*100:.2f} cm, toplam {img.shape[1]/a.dpi*2.54:.1f} cm, {nr}x{nc}={nr*nc} sayfa")
        allp += [p for _, p in ps]
    allp[0].save(a.out, save_all=True, append_images=allp[1:], resolution=a.dpi)
    print(f"{len(allp)} sayfa -> {a.out}  (sayfa sırası: ID başına satır satır, soldan sağa)")
