#!/usr/bin/env python3
"""AR worker (P2): ar-proxy'den gelen H.264 access unit'leri decode eder, AprilTag PnP ile kamera pozunu
kestirir, poz filtresinden geçirir, aracı çizer (renderer) ve yeniden encode edip geri yollar.
Protokol: docs/WORKER.md (internal/arworker/wire.go ile bayt bayt uyumlu). Her bağlantı bağımsız oturumdur.

  python3 worker.py --listen /tmp/ar-worker.sock          # ar-proxy: AR_WORKER=/tmp/ar-worker.sock
  python3 worker.py --listen tcp:127.0.0.1:7000           # ar-proxy: AR_WORKER=tcp:127.0.0.1:7000

SEI damgası (MVC-SYNC-TS-001) worker'a ait DEĞİL: encoder çıkışı SEI içermez, Go tarafı girişteki damgayı geri yazar."""
import argparse
import json
import os
import socket
import socketserver
import struct
import sys
import threading
import time
from fractions import Fraction

import av
import cv2
import numpy as np

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(HERE, "..", "p0"))
sys.path.insert(0, HERE)
import pose_eval  # noqa: E402  (tools/p0)
import scenefile as sf  # noqa: E402
from posefilter import PoseFilter  # noqa: E402
from renderer import BoxRenderer  # noqa: E402

# Köşe inceltme: "subpix" gerçek zamanlıdır (~3 ms/kare, 640x360); "apriltag" daha hassas ama ~15-30x yavaş
# (1 CPU'da ~50-90 ms/kare: gecikme bütçesini yer). tools/arworker/selftest.py ile karşılaştır.
TAG_REFINE = os.environ.get("AR_TAG_REFINE", "subpix")
PROTO = 1
T_HELLO, T_READY, T_AU_IN, T_AU_OUT, T_FORCE_KEY, T_NEED_KEY, T_SCENE = 1, 2, 3, 4, 5, 6, 7
F_KEY, F_DISCONT, F_DROPPED = 1, 2, 4
MAX_FRAME = 16 << 20


def make_detector(family, refine=None):
    refine = refine or TAG_REFINE
    p = cv2.aruco.DetectorParameters()
    p.cornerRefinementMethod = {"subpix": cv2.aruco.CORNER_REFINE_SUBPIX, "apriltag": cv2.aruco.CORNER_REFINE_APRILTAG,
                                "none": cv2.aruco.CORNER_REFINE_NONE}[refine]
    p.aprilTagQuadDecimate = 1.0
    return cv2.aruco.ArucoDetector(sf.tag_family_dict(family), p)


def read_exact(sock, n):
    buf = bytearray()
    while len(buf) < n:
        c = sock.recv(n - len(buf))
        if not c:
            raise EOFError
        buf += c
    return bytes(buf)


def read_frame(sock):
    (n,) = struct.unpack(">I", read_exact(sock, 4))
    if n < 1 or n > MAX_FRAME:
        raise ValueError(f"geçersiz çerçeve uzunluğu {n}")
    b = read_exact(sock, n)
    return b[0], b[1:]


def write_frame(sock, typ, body=b""):
    sock.sendall(struct.pack(">I", 1 + len(body)) + bytes([typ]) + body)


def au_out(id_, rtp_ts, flags, pose, au=b""):
    meta = json.dumps(pose, separators=(",", ":")).encode()
    return struct.pack(">IIBH", id_, rtp_ts, flags, len(meta)) + meta + au


class Session:
    def __init__(self, sock, renderer_factory=BoxRenderer, log=print):
        self.sock, self.log = sock, log
        self.renderer = renderer_factory()
        self.dec = None
        self.enc = None
        self.enc_pts = 0
        self.enc_ids = {}
        self.wait_key = True
        self.need_key_sent_at = 0.0
        self.force_key = False
        self.hello = {}
        self.scene = None
        self.tags = {}
        self.K = self.dist = None
        self.det = None
        self.filt = PoseFilter()
        self.prev = None
        self.t0 = None

    # --- kurulum -------------------------------------------------------------------------------------------
    def load_scene(self, raw):
        try:
            s = json.loads(raw) if isinstance(raw, (bytes, str)) else raw
            s.setdefault("tag_family", "tag36h11")
            for t in s["tags"]:
                if "facing_yaw_deg" not in t:
                    raise ValueError(f"tag {t['id']}: facing_yaw_deg eksik")
            tags = {t["id"]: sf.tag_corners(t) for t in s["tags"]}
            K, dist = sf.cam_matrix(s["camera"]), sf.cam_dist(s["camera"])
            det = make_detector(s["tag_family"])
        except Exception as e:  # sahne bozuksa eskisiyle devam et
            self.log(f"[worker] sahne yüklenemedi: {e}")
            return False
        self.scene, self.tags, self.K, self.dist, self.det = s, tags, K, dist, det
        self.filt.reset()
        self.prev = None
        return True

    def new_decoder(self):
        ctx = av.CodecContext.create("h264", "r")
        ctx.thread_type = "SLICE"
        ctx.options = {"flags": "low_delay"}
        self.dec = ctx

    def new_encoder(self, w, h):
        ctx = av.CodecContext.create("libx264", "w")
        fps = int(self.hello.get("fps") or 25)
        ctx.width, ctx.height, ctx.pix_fmt = w, h, "yuv420p"
        ctx.time_base, ctx.framerate = Fraction(1, fps), Fraction(fps, 1)
        ctx.bit_rate = int(self.hello.get("bitrate_kbps") or 1500) * 1000
        ctx.max_b_frames = 0
        gop = int(self.hello.get("gop") or fps)
        ctx.gop_size = gop
        ctx.options = {"preset": "ultrafast", "tune": "zerolatency", "profile": "high",
                       "x264-params": f"repeat-headers=1:keyint={gop}:min-keyint={gop}:scenecut=0:bframes=0:aud=0:sliced-threads=1"}
        ctx.open()
        self.enc, self.enc_pts, self.enc_ids = ctx, 0, {}

    # --- ana döngü -----------------------------------------------------------------------------------------
    def run(self):
        typ, body = read_frame(self.sock)
        if typ != T_HELLO:
            raise ValueError("ilk mesaj HELLO olmalı")
        self.hello = json.loads(body)
        if self.hello.get("proto") != PROTO:
            raise ValueError(f"protokol uyuşmazlığı: {self.hello.get('proto')}")
        if self.hello.get("scene"):
            self.load_scene(self.hello["scene"])
        write_frame(self.sock, T_READY, json.dumps({"proto": PROTO, "decoder": "libavcodec-h264", "encoder": "libx264",
                                                    "renderer": getattr(self.renderer, "name", "?")}).encode())
        while True:
            typ, body = read_frame(self.sock)
            if typ == T_AU_IN:
                self.on_au(body)
            elif typ == T_FORCE_KEY:
                self.force_key = True
            elif typ == T_SCENE:
                self.load_scene(body)

    def need_key(self):
        now = time.monotonic()
        if now - self.need_key_sent_at > 0.2:  # sel olmasın
            self.need_key_sent_at = now
            write_frame(self.sock, T_NEED_KEY)

    def on_au(self, body):
        id_, ts, flags = struct.unpack(">IIB", body[:9])
        au = body[9:]
        t_start = time.perf_counter()
        pose = {"ok": False, "held": False, "tags": 0, "reproj_px": 0.0, "pos": [0, 0, 0], "rvec": [0, 0, 0]}
        if flags & F_DISCONT or self.dec is None:
            self.new_decoder()
            self.wait_key = True
        if self.wait_key and not flags & F_KEY:
            write_frame(self.sock, T_AU_OUT, au_out(id_, ts, F_DROPPED, pose))
            self.need_key()
            return
        self.wait_key = False
        try:
            frames = self.dec.decode(av.Packet(au))
        except av.error.FFmpegError as e:
            self.log(f"[worker] decode hatası: {e}")
            self.wait_key = True
            write_frame(self.sock, T_AU_OUT, au_out(id_, ts, F_DROPPED, pose))
            self.need_key()
            return
        if not frames:
            write_frame(self.sock, T_AU_OUT, au_out(id_, ts, F_DROPPED, pose))
            return
        t_dec = time.perf_counter()
        img = frames[-1].to_ndarray(format="bgr24")
        h, w = img.shape[:2]

        # poz: tag PnP -> filtre. Zaman: RTP zaman damgası (90 kHz), ilk karesine göre.
        if self.t0 is None:
            self.t0 = ts
        t_sec = ((ts - self.t0) & 0xFFFFFFFF) / 90000.0
        meas = None
        if self.scene is not None:
            r = pose_eval.estimate(self.det, img, self.tags, self.K, self.dist, self.prev)
            if r is not None:
                rv, tv, rp, used = r
                self.prev = (rv, tv)
                meas = (rv, tv, rp, len(used))
                pose["tags"], pose["reproj_px"] = len(used), round(float(rp), 3)
        rv, tv, state = self.filt.update(t_sec, meas)
        t_pose = time.perf_counter()
        if rv is not None:
            pose["ok"], pose["held"] = True, state != "meas"
            pose["pos"] = [float(x) for x in pose_eval.cam_center(rv.reshape(3, 1), tv.reshape(3, 1))]
            pose["rvec"] = [float(x) for x in rv]
            img = self.renderer.draw(img, rv, tv, self.K, self.dist, self.scene)
        t_rnd = time.perf_counter()

        # encode
        if self.enc is None or (self.enc.width, self.enc.height) != (w, h):
            self.new_encoder(w, h)
            self.force_key = True
        vf = av.VideoFrame.from_ndarray(img, format="bgr24")
        vf.pts = self.enc_pts
        if self.force_key:
            vf.pict_type = av.video.frame.PictureType.I
            self.force_key = False
        self.enc_ids[self.enc_pts] = id_
        self.enc_pts += 1
        data, key = b"", False
        for p in self.enc.encode(vf):
            data += bytes(p)
            key = key or p.is_keyframe
        t_end = time.perf_counter()
        pose.update(decode_ms=round((t_dec - t_start) * 1e3, 3), pose_ms=round((t_pose - t_dec) * 1e3, 3),
                    render_ms=round((t_rnd - t_pose) * 1e3, 3), encode_ms=round((t_end - t_rnd) * 1e3, 3),
                    total_ms=round((t_end - t_start) * 1e3, 3))
        if not data:  # encoder tamponladı (zerolatency'de beklenmez): giriş id'si için "çıkış yok"
            write_frame(self.sock, T_AU_OUT, au_out(id_, ts, F_DROPPED, pose))
            return
        write_frame(self.sock, T_AU_OUT, au_out(id_, ts, F_KEY if key else 0, pose, data))


class Handler(socketserver.BaseRequestHandler):
    def handle(self):
        peer = "unix" if self.request.family == socket.AF_UNIX else self.client_address
        print(f"[worker] oturum açıldı: {peer}", flush=True)
        try:
            Session(self.request, self.server.renderer_factory).run()
        except (EOFError, ConnectionError, BrokenPipeError):
            pass
        except Exception as e:
            print(f"[worker] oturum hatası: {type(e).__name__}: {e}", flush=True)
        print(f"[worker] oturum kapandı: {peer}", flush=True)


class UnixServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True


class TCPServer(socketserver.ThreadingMixIn, socketserver.TCPServer):
    daemon_threads = True
    allow_reuse_address = True


def make_server(listen, renderer_factory=BoxRenderer):
    if listen.startswith("tcp:"):
        host, port = listen[4:].rsplit(":", 1)
        srv = TCPServer((host, int(port)), Handler)
    else:
        if os.path.exists(listen):
            os.unlink(listen)
        srv = UnixServer(listen, Handler)
    srv.renderer_factory = renderer_factory
    return srv


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--listen", default="/tmp/ar-worker.sock", help="unix soket yolu ya da tcp:host:port")
    ap.add_argument("--tag-refine", choices=["subpix", "apriltag", "none"], help="köşe inceltme (varsayılan: AR_TAG_REFINE ya da subpix)")
    a = ap.parse_args()
    if a.tag_refine:
        global TAG_REFINE
        TAG_REFINE = a.tag_refine
    srv = make_server(a.listen)
    print(f"[worker] dinleniyor {a.listen} (renderer=box)", flush=True)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
