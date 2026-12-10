#!/usr/bin/env python3
"""Tag boyutu ve kamera odak uzaklığına göre piksel/hücre ve tespit menzili tablosu.
tag36h11 = 8x8 hücre (6x6 veri + siyah çerçeve). Pratik eşik: >= ~3 px/hücre güvenilir, ~2.5 sınır."""
import argparse
import math

ap = argparse.ArgumentParser()
ap.add_argument("--fx", type=float, default=368.1, help="odak (px); 640 genişlikte HFOV 82° ≈ 368")
ap.add_argument("--hfov", type=float, help="verilirse fx = (width/2)/tan(hfov/2)")
ap.add_argument("--width", type=int, default=640)
ap.add_argument("--cells", type=int, default=8)
ap.add_argument("--sizes", default="0.18,0.25,0.34,0.40", help="siyah kare kenarı, m")
a = ap.parse_args()
fx = (a.width / 2) / math.tan(math.radians(a.hfov) / 2) if a.hfov else a.fx
print(f"fx={fx:.1f}px  (tag {a.cells}x{a.cells} hücre)")
print(f"{'tag(cm)':>8} {'px/hücre @2m':>13} {'@4m':>6} {'@6m':>6} | menzil: 3px/hücre  2.5px/hücre")
for s in (float(x) for x in a.sizes.split(",")):
    cell = lambda d: fx * s / a.cells / d
    print(f"{s*100:8.0f} {cell(2):13.1f} {cell(4):6.1f} {cell(6):6.1f} | {fx*s/a.cells/3:12.1f} m {fx*s/a.cells/2.5:11.1f} m")
