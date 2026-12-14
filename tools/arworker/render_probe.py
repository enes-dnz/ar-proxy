#!/usr/bin/env python3
"""Render sunucusu doğrulaması: bilinen pozlarda sunucudan (Unreal) katman ister, bağımsız referansla (mock_render_server.render_layer,
Unreal koordinatlarında hesap) karşılaştırır. Unreal'da `bUseCalibrationBox` açıkken (aynı boyutta küp) araç siluetleri örtüşmeli;
yön/ayna/ölçek/konum/FOV hatası IoU'yu düşürür. Her poz için yan yana PNG yazar (sol: sunucu, sağ: referans).
  python3 render_probe.py --addr tcp:127.0.0.1:7100 [--scene ../../scene.json] [--out probe_out] [--min-iou 0.9]
Çıkış kodu: 0 geçti, 1 kaldı."""
import argparse
import json
import math
import os
import socket
import sys

import cv2
import numpy as np

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(HERE, "..", "p0"))
sys.path.insert(0, HERE)
import mock_render_server as M  # noqa: E402
import render_proto as P  # noqa: E402
import scenefile as sf  # noqa: E402


def load_scene_lenient(path):
    """Probe yalnızca kamera ve araç bölümlerini kullanır; tag'ler (facing_yaw_deg vb.) burada doğrulanmaz."""
    with open(path, encoding="utf-8") as f:
        s = json.load(f)
    for k in ("camera", "car"):
        if k not in s:
            raise SystemExit(f"{path}: '{k}' bölümü yok")
    for k in ("width", "height", "fx", "fy", "cx", "cy"):
        if k not in s["camera"]:
            raise SystemExit(f"{path}: camera.{k} yok")
    for k in ("pos", "length_m", "width_m", "height_m"):
        if k not in s["car"]:
            raise SystemExit(f"{path}: car.{k} yok")
    if not any(t.get("facing_yaw_deg") is not None for t in s.get("tags", [])) and s.get("tags"):
        print(f"uyarı: {path} tag'lerinde facing_yaw_deg yok; probe için sorun değil ama worker bu sahneyi yükleyemez "
              "(scene.example.json'a bak)", file=sys.stderr)
    return s


def probe_poses(scene):
    c = np.array(scene["car"]["pos"], float)
    out = []
    for az in range(0, 360, 45):  # çevresinde 8 yön: ayna/yaw hatası burada görünür
        a = math.radians(az)
        out.append((f"az{az:03d}", sf.look_at(c + np.array([9 * math.cos(a), 9 * math.sin(a), -2.5]), c)))
    out.append(("yakin_on", sf.look_at(c + np.array([5, 0.0, -1.2]), c)))
    out.append(("ust", sf.look_at(c + np.array([0.01, 0.0, -10.0]), c)))
    return out


def connect(addr, hello_bytes):
    if addr.startswith("tcp:"):
        host, port = addr[4:].rsplit(":", 1)
        s = socket.create_connection((host, int(port)), timeout=5)
        s.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
    else:
        s = socket.socket(socket.AF_UNIX)
        s.settimeout(5)
        s.connect(addr)
    P.write_frame(s, P.T_HELLO, hello_bytes)
    typ, body = P.read_frame(s)
    if typ != P.T_READY:
        raise RuntimeError(f"READY beklenirken tür {typ}")
    return s, json.loads(body)


def run_probe(addr, scene, out_dir=None, min_iou=0.9, mask_alpha=127):
    cam = scene["camera"]
    w, h = int(cam["width"]), int(cam["height"])
    K = sf.cam_matrix(cam)
    hello_b = P.pack_hello(w, h, K, scene)
    hello = json.loads(hello_b)
    s, ready = connect(addr, hello_b)
    rows = []
    bg = np.full((h, w, 3), 128, np.uint8)
    bg[::40, :] = 110
    bg[:, ::40] = 110
    if out_dir:
        os.makedirs(out_dir, exist_ok=True)
    try:
        for i, (name, (rv, tv)) in enumerate(probe_poses(scene)):
            pos, fwd, right, up = P.camera_basis_ue(rv, tv)
            P.write_frame(s, P.T_FRAME_REQ, P.pack_request(i, pos, fwd, right, up))
            while True:
                typ, body = P.read_frame(s)
                if typ == P.T_FRAME_RESP:
                    break
                if typ == P.T_ERROR:
                    raise RuntimeError(f"sunucu hatası: {body[:200]!r}")
            id_, flags, layer = P.unpack_response(body)
            if layer.shape[:2] != (h, w):
                raise RuntimeError(f"katman {layer.shape[1]}x{layer.shape[0]}, beklenen {w}x{h}")
            if not flags & P.FLAG_PREMULTIPLIED:
                layer = layer.copy()
                layer[..., :3] = (layer[..., :3].astype(np.float32) * layer[..., 3:4] / 255.0 + 0.5).astype(np.uint8)
            ref = M.render_layer(hello, {"pos_cm": pos, "fwd": fwd, "right": right, "up": up})
            a, b = layer[..., 3] > mask_alpha, ref[..., 3] > mask_alpha
            u = np.logical_or(a, b).sum()
            iou = float(np.logical_and(a, b).sum() / u) if u else 1.0
            # ağırlık merkezi kayması: IoU'dan farklı olarak yönü söyler (px; + = sağ/aşağı)
            def cen(m):
                ys, xs = np.nonzero(m)
                return (float(xs.mean()), float(ys.mean())) if len(xs) else (float("nan"), float("nan"))
            (ax, ay), (bx, by) = cen(a), cen(b)
            rows.append({"pose": name, "iou": round(iou, 3), "server_px": int(a.sum()), "ref_px": int(b.sum()),
                         "d_centroid_px": [round(ax - bx, 1), round(ay - by, 1)]})
            if out_dir:
                left, right_img = R_comp(bg, layer), R_comp(bg, ref)
                cv2.imwrite(os.path.join(out_dir, f"{i:02d}_{name}.png"), np.hstack([left, right_img]))
    finally:
        s.close()
    ok = all(r["iou"] >= min_iou for r in rows)
    return ok, rows, ready


def R_comp(bg, layer):
    a = layer[..., 3:4].astype(np.float32) / 255.0
    return np.clip(layer[..., :3].astype(np.float32) + bg.astype(np.float32) * (1 - a) + 0.5, 0, 255).astype(np.uint8)


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--addr", required=True, help="tcp:host:port ya da unix soket")
    ap.add_argument("--scene", default=os.path.join(HERE, "..", "..", "scene.json"))
    ap.add_argument("--out", default="probe_out")
    ap.add_argument("--min-iou", type=float, default=0.9)
    a = ap.parse_args()
    example = os.path.join(HERE, "..", "..", "scene.example.json")
    scene_path = a.scene if os.path.exists(a.scene) else example
    try:
        scene = load_scene_lenient(scene_path)
    except SystemExit as e:  # eski şemalı scene.json (camera/car yok): örnek sahneyle devam et, açıkça uyar
        if os.path.abspath(scene_path) == os.path.abspath(example):
            raise
        print(f"uyarı: {e}. Probe için {os.path.basename(example)} kullanılıyor (render sunucusunu sınamak için yeterli).", file=sys.stderr)
        scene_path = example
        scene = load_scene_lenient(scene_path)
    ok, rows, ready = run_probe(a.addr, scene, a.out, a.min_iou)
    print(f"sunucu: {ready}  sahne: {os.path.basename(scene_path)}")
    print(f"{'poz':>10} {'IoU':>6} {'sunucu px':>10} {'ref px':>8} {'Δmerkez (dx,dy)':>18}")
    for r in rows:
        print(f"{r['pose']:>10} {r['iou']:>6} {r['server_px']:>10} {r['ref_px']:>8} {str(r['d_centroid_px']):>18}")
    print("PROBE:", "GEÇTİ" if ok else f"KALDI (min IoU {a.min_iou}); PNG'lere bak: {a.out}/")
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
