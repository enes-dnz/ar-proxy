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
from remote_renderer import RemoteRenderer  # noqa: E402
from anchor_live import LiveAnchor  # noqa: E402

# Köşe inceltme: "subpix" gerçek zamanlıdır (~3 ms/kare, 640x360); "apriltag" daha hassas ama ~15-30x yavaş
# (1 CPU'da ~50-90 ms/kare: gecikme bütçesini yer). tools/arworker/selftest.py ile karşılaştır.
TAG_REFINE = os.environ.get("AR_TAG_REFINE", "subpix")
# Codec backend'i: AR_ENCODER=auto|libx264|h264_nvenc, AR_DECODER=auto|h264|h264_cuvid.
# auto: encoder için NVENC açılabiliyorsa NVENC, değilse libx264; decoder için CPU h264 (640x360'ta ~0.6 ms; NVDEC'in
# PCIe kopyası bu çözünürlükte kazandırmaz, 1080p+ için AR_DECODER=h264_cuvid dene: bench_codec.py ile ölç).
# Seçilen backend açılamazsa (sürücü yok, NVENC oturum sınırı...) libx264/h264'e düşer ve loglanır.
# Renderer: AR_RENDERER=box (varsayılan, sahte kutu) | tcp:host:port | /unix/soket (Unreal render sunucusu, AR-RS/1;
# docs/RENDER_PROTOCOL.md). AR_RENDER_TIMEOUT_MS (40): render sunucusu bu sürede yanıtlamazsa son katman birkaç kare tutulur.
# AR_RENDERER_FALLBACK=box: render sunucusu yokken/yetişemezken kutu çiz (varsayılan: araçsız düz video).
RENDERER_SPEC = os.environ.get("AR_RENDERER", "box")
# Dünyaya çapalama (docs/ANCHOR.md): AR_ANCHOR=1 + proxy'de AR_ANCHOR=1 (telemetri AU_IN ile gelir). Montaj: AR_MOUNT_FILE (anchor_calib.py çıktısı);
# yoksa NOMİNAL montaj (kalibre edilmemiş: araç kayabilir) kullanılır ve uyarılır. Kapalıyken davranış değişmez.
ANCHOR = os.environ.get("AR_ANCHOR", "0") == "1"
MOUNT_FILE = os.environ.get("AR_MOUNT_FILE", os.path.join(HERE, "..", "..", "mount.json"))
ENCODER_PREF = os.environ.get("AR_ENCODER", "auto")
DECODER_PREF = os.environ.get("AR_DECODER", "auto")
PROTO = 1
T_HELLO, T_READY, T_AU_IN, T_AU_OUT, T_FORCE_KEY, T_NEED_KEY, T_SCENE = 1, 2, 3, 4, 5, 6, 7
F_KEY, F_DISCONT, F_DROPPED, F_TEL = 1, 2, 4, 8
MAX_FRAME = 16 << 20


def make_detector(family, refine=None):
    refine = refine or TAG_REFINE
    p = cv2.aruco.DetectorParameters()
    p.cornerRefinementMethod = {"subpix": cv2.aruco.CORNER_REFINE_SUBPIX, "apriltag": cv2.aruco.CORNER_REFINE_APRILTAG,
                                "none": cv2.aruco.CORNER_REFINE_NONE}[refine]
    p.aprilTagQuadDecimate = 1.0
    return cv2.aruco.ArucoDetector(sf.tag_family_dict(family), p)


def encoder_options(name, gop):
    if name == "h264_nvenc":
        # p1 = en hızlı, tune ll = düşük gecikme, B-kare/lookahead yok, forced-idr: pict_type=I gerçek IDR üretir.
        return {"preset": "p1", "tune": "ll", "zerolatency": "1", "rc": "cbr", "delay": "0", "rc-lookahead": "0",
                "forced-idr": "1", "profile": "high"}
    return {"preset": "ultrafast", "tune": "zerolatency", "profile": "high",
            "x264-params": f"repeat-headers=1:keyint={gop}:min-keyint={gop}:scenecut=0:bframes=0:aud=0:sliced-threads=1"}


def open_encoder(name, w, h, fps, kbps, gop):
    ctx = av.CodecContext.create(name, "w")
    ctx.width, ctx.height, ctx.pix_fmt = w, h, "yuv420p"
    ctx.time_base, ctx.framerate = Fraction(1, fps), Fraction(fps, 1)
    ctx.bit_rate = kbps * 1000
    ctx.max_b_frames = 0
    ctx.gop_size = gop
    ctx.options = encoder_options(name, gop)
    ctx.open()
    return ctx


_probe_cache = {}


def probe_encoder(name):
    """name gerçekten çalışıyor mu (açıl + birkaç kare encode et). Sonuç süreç boyunca önbelleğe alınır."""
    if name not in _probe_cache:
        try:
            ctx = open_encoder(name, 256, 144, 25, 500, 25)
            n = 0
            for i in range(4):
                f = av.VideoFrame.from_ndarray(np.full((144, 256, 3), 40 * i, np.uint8), format="bgr24")
                f.pts = i
                n += len(ctx.encode(f))
            n += len(ctx.encode(None))
            _probe_cache[name] = (n > 0, "" if n > 0 else "çıktı üretmedi")
        except Exception as e:  # PyAV'de FFmpegError, PermissionError (NVENC sürücüsüz) vb. ayrı sınıflardan gelir
            _probe_cache[name] = (False, f"{type(e).__name__}: {e}")
    return _probe_cache[name]


def probe_decoder(name):
    key = "dec:" + name
    if key not in _probe_cache:
        try:
            enc = open_encoder("libx264", 256, 144, 25, 500, 25)
            data = b""
            for i in range(3):
                f = av.VideoFrame.from_ndarray(np.full((144, 256, 3), 40 * i, np.uint8), format="bgr24")
                f.pts = i
                data += b"".join(bytes(p) for p in enc.encode(f))
            data += b"".join(bytes(p) for p in enc.encode(None))
            dec = av.CodecContext.create(name, "r")
            ok = bool(dec.decode(av.Packet(data)))
            _probe_cache[key] = (ok, "" if ok else "kare üretmedi")
        except Exception as e:
            _probe_cache[key] = (False, f"{type(e).__name__}: {e}")
    return _probe_cache[key]


def choose_encoder(pref=None, log=print):
    pref = pref or ENCODER_PREF
    cands = ["h264_nvenc", "libx264"] if pref == "auto" else [pref] + (["libx264"] if pref != "libx264" else [])
    for c in cands:
        ok, why = probe_encoder(c)
        if ok:
            return c
        if pref != "auto" or c != "libx264":
            log(f"[worker] encoder {c} kullanılamıyor ({why}); sıradakine geçiliyor")
    return "libx264"


def choose_decoder(pref=None, log=print):
    pref = pref or DECODER_PREF
    if pref in ("auto", "h264"):
        return "h264"
    ok, why = probe_decoder(pref)
    if ok:
        return pref
    log(f"[worker] decoder {pref} kullanılamıyor ({why}); CPU h264'e dönülüyor")
    return "h264"


def make_renderer(spec=None, log=print):
    spec = spec or RENDERER_SPEC
    if spec == "box":
        return BoxRenderer()
    fb = BoxRenderer() if os.environ.get("AR_RENDERER_FALLBACK") == "box" else None
    return RemoteRenderer(spec, timeout_s=float(os.environ.get("AR_RENDER_TIMEOUT_MS", "40")) / 1000, fallback=fb, log=log)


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
    def __init__(self, sock, renderer_factory=make_renderer, log=print):
        self.sock, self.log = sock, log
        self.renderer = renderer_factory()
        self.dec = None
        self.dec_name, self.enc_name = "h264", "libx264"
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
        self.live = None
        if ANCHOR:
            try:
                self.live = LiveAnchor.from_file(MOUNT_FILE, log=self.log) if os.path.exists(MOUNT_FILE) else LiveAnchor(log=self.log)
                if self.live.nominal:
                    self.log(f"[worker] UYARI: {MOUNT_FILE} yok: NOMİNAL kamera montajı kullanılıyor (anchor_calib.py ile kalibre et)")
            except Exception as e:  # noqa: BLE001
                self.log(f"[worker] çapa başlatılamadı ({type(e).__name__}: {e}); yalnızca görsel poz")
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
        ctx = av.CodecContext.create(self.dec_name, "r")
        if self.dec_name == "h264":
            ctx.thread_type = "SLICE"
            ctx.options = {"flags": "low_delay"}
        self.dec = ctx

    def new_encoder(self, w, h):
        fps = int(self.hello.get("fps") or 25)
        kbps = int(self.hello.get("bitrate_kbps") or 1500)
        gop = int(self.hello.get("gop") or fps)
        try:
            ctx = open_encoder(self.enc_name, w, h, fps, kbps, gop)
        except Exception as e:  # NVENC oturum sınırı / çözünürlük sınırı gibi çalışma anı hataları
            if self.enc_name == "libx264":
                raise
            self.log(f"[worker] {self.enc_name} {w}x{h} açılamadı ({type(e).__name__}: {e}); libx264'e düşülüyor")
            self.enc_name = "libx264"
            ctx = open_encoder("libx264", w, h, fps, kbps, gop)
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
        self.enc_name, self.dec_name = choose_encoder(log=self.log), choose_decoder(log=self.log)
        write_frame(self.sock, T_READY, json.dumps({"proto": PROTO, "decoder": self.dec_name, "encoder": self.enc_name,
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
        tel = None
        if flags & F_TEL:  # u16 uzunluk | telemetri JSON | AU
            (tl,) = struct.unpack(">H", body[9:11])
            try:
                tel = json.loads(body[11:11 + tl])
            except ValueError:
                tel = None
            au = body[11 + tl:]
        else:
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
        if self.live is not None:  # çapa: kilitliyse poz odometriden (marker yokken de sabit), değilse görsel
            visual = (rv, tv) if rv is not None else None
            rl, tl_, st, info = self.live.update(t_sec, meas, tel, visual)
            pose["anchor"] = st
            if info.get("age_vis_s") is not None:
                pose["anchor_age_vis_s"] = round(float(info["age_vis_s"]), 2)
            if rl is not None:
                rv, tv, state = rl, tl_, "meas" if st == "anchored_vis" else "odo"
        t_pose = time.perf_counter()
        if rv is not None:
            pose["ok"], pose["held"] = True, state not in ("meas", "odo")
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


def make_server(listen, renderer_factory=make_renderer):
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
    ap.add_argument("--renderer", help="box | tcp:host:port | /unix/soket (varsayılan: AR_RENDERER ya da box)")
    ap.add_argument("--encoder", choices=["auto", "libx264", "h264_nvenc"], help="encoder (varsayılan: AR_ENCODER ya da auto)")
    ap.add_argument("--decoder", choices=["auto", "h264", "h264_cuvid"], help="decoder (varsayılan: AR_DECODER ya da auto)")
    ap.add_argument("--tag-refine", choices=["subpix", "apriltag", "none"], help="köşe inceltme (varsayılan: AR_TAG_REFINE ya da subpix)")
    a = ap.parse_args()
    global TAG_REFINE, ENCODER_PREF, DECODER_PREF, RENDERER_SPEC
    RENDERER_SPEC = a.renderer or RENDERER_SPEC
    if a.tag_refine:
        TAG_REFINE = a.tag_refine
    ENCODER_PREF, DECODER_PREF = a.encoder or ENCODER_PREF, a.decoder or DECODER_PREF
    srv = make_server(a.listen)
    print(f"[worker] dinleniyor {a.listen} (renderer={RENDERER_SPEC}, encoder={choose_encoder()}, decoder={choose_decoder()})", flush=True)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
