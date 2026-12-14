#!/usr/bin/env python3
"""Sahte render sunucusu (AR-RS/1): Unreal'sız hat denemesi + Unreal'ın DOĞRULUK REFERANSI.
Aracı HELLO'daki yerleşimle UNREAL koordinatlarında (cm, sol-elli) kutu olarak, ideal pinhole kamerayla çizer; yani
saha/cv2 matematiğinden bağımsız bir hesap yapar. render_probe.py aynı pozlarda Unreal çıkışını bununla karşılaştırır.
  python3 mock_render_server.py --listen tcp:127.0.0.1:7100"""
import argparse
import json
import math
import os
import socket
import socketserver
import sys
import threading

import cv2
import numpy as np

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import render_proto as P  # noqa: E402

FACES = [  # (köşe indeksleri, BGR renk): indeks = 4*zi + 2*xi + yi; z: (üst, alt), x: (arka, ön), y: (sol, sağ)
    ((0, 1, 3, 2), (200, 200, 200)), ((4, 5, 7, 6), (90, 90, 90)), ((0, 1, 5, 4), (60, 60, 220)),
    ((2, 3, 7, 6), (60, 60, 160)), ((0, 2, 6, 4), (60, 200, 60)), ((1, 3, 7, 5), (200, 80, 60))]


def box_corners_ue(veh):
    """Araç kutusunun 8 köşesi, Unreal dünyası (cm). yaw X'ten Y'ye."""
    cx, cy, cz = veh["center_cm"]
    yaw = math.radians(veh["yaw_deg"])
    cs, sn = math.cos(yaw), math.sin(yaw)
    L, W, H = veh["length_m"] * 50, veh["width_m"] * 50, veh["height_m"] * 50
    out = []
    for z in (H, -H):
        for x in (-L, L):
            for y in (-W, W):
                out.append([cx + cs * x - sn * y, cy + sn * x + cs * y, cz + z])
    return np.array(out)


def render_layer(hello, req):
    """Premultiplied BGRA (h,w,4) katman; ideal pinhole (kare piksel, ana nokta merkez, HFOV hello'dan)."""
    w, h = hello["width"], hello["height"]
    f = w / (2 * math.tan(math.radians(hello["fov_h_deg"]) / 2))
    out = np.zeros((h, w, 4), np.uint8)
    veh = hello["vehicle"]

    def proj(pts):
        d = pts - req["pos_cm"]
        xc, yc, zc = d @ req["right"], d @ req["up"], d @ req["fwd"]
        ok = zc > 5.0
        zs = np.where(ok, zc, 1.0)
        return np.stack([f * xc / zs + w / 2, h / 2 - f * yc / zs], 1), zc, ok

    # zemin gölgesi: kutu tabanının zemine (z = ground) yarı saydam siyah izi
    box = box_corners_ue(veh)
    foot = box[4:8].copy()
    foot[:, 2] = veh["ground_cm"][2]
    pf, _, okf = proj(foot)
    if okf.all():
        hull = cv2.convexHull(pf.astype(np.float32)).astype(np.int32)
        cv2.fillConvexPoly(out, hull, (0, 0, 0, 90), cv2.LINE_8)
    p, zc, ok = proj(box)
    if not ok.all():
        return out
    order = sorted(range(len(FACES)), key=lambda i: -np.mean(zc[list(FACES[i][0])]))  # uzaktan yakına (painter)
    for i in order:
        idx, col = FACES[i]
        # arkaya bakan yüzü atla: yüz normali kameraya doğru mu
        q = box[list(idx)]
        n = np.cross(q[1] - q[0], q[3] - q[0])
        if np.dot(n, q.mean(0) - box.mean(0)) < 0:
            n = -n
        if np.dot(n, req["pos_cm"] - q.mean(0)) <= 0:
            continue
        cv2.fillConvexPoly(out, p[list(idx)].astype(np.int32), (*col, 255), cv2.LINE_8)
    return out


class Handler(socketserver.BaseRequestHandler):
    def handle(self):
        s = self.request
        s.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1) if s.family == socket.AF_INET else None
        hello = None
        try:
            while True:
                typ, body = P.read_frame(s)
                if typ == P.T_HELLO:
                    hello = json.loads(body)
                    if hello.get("proto") != P.PROTO:
                        raise ValueError(f"protokol {hello.get('proto')}")
                    P.write_frame(s, P.T_READY, json.dumps({"proto": P.PROTO, "engine": "mock-box", "accepts_resize": False}).encode())
                elif typ == P.T_FRAME_REQ and hello:
                    req = P.unpack_request(body)
                    if self.server.delay_s:
                        threading.Event().wait(self.server.delay_s)
                    P.write_frame(s, P.T_FRAME_RESP, P.pack_response(req["id"], self.server.render_fn(hello, req)))
        except (EOFError, ConnectionError, BrokenPipeError):
            pass
        except Exception as e:
            print(f"[mock-render] oturum hatası: {type(e).__name__}: {e}", flush=True)


class TCPServer(socketserver.ThreadingMixIn, socketserver.TCPServer):
    daemon_threads = True
    allow_reuse_address = True
    delay_s = 0.0
    render_fn = staticmethod(render_layer)  # testler yanlış sunucu taklidi için değiştirir


class UnixServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True
    delay_s = 0.0
    render_fn = staticmethod(render_layer)


def make_server(listen, delay_s=0.0):
    if listen.startswith("tcp:"):
        host, port = listen[4:].rsplit(":", 1)
        srv = TCPServer((host, int(port)), Handler)
    else:
        if os.path.exists(listen):
            os.unlink(listen)
        srv = UnixServer(listen, Handler)
    srv.delay_s = delay_s
    return srv


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--listen", default="tcp:127.0.0.1:7100")
    ap.add_argument("--delay-ms", type=float, default=0.0, help="yapay render gecikmesi (zaman aşımı denemeleri için)")
    a = ap.parse_args()
    srv = make_server(a.listen, a.delay_ms / 1000)
    print(f"[mock-render] dinleniyor {a.listen}", flush=True)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
