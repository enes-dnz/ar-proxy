"""Uzak renderer istemcisi: worker her karede kamera pozunu AR-RS/1 ile render sunucusuna (Unreal) yollar, ideal pinhole
BGRA katmanını alır, gerçek kameraya (K, bozulma) çevirip videoya birleştirir. Renderer arayüzüyle uyumludur:
draw(img_bgr, rvec, tvec, K, dist, scene) -> img_bgr."""
import socket
import struct
import time

import cv2
import numpy as np

import render_proto as P


def build_maps(w, h, K, dist, f_ideal):
    """Gerçek kamera pikseli (bozulmalı, K) -> ideal pinhole katmanındaki kaynak koordinatı. Ana nokta kayması, fx != fy ve
    radyal/teğetsel bozulma tek remap'te giderilir."""
    xs, ys = np.meshgrid(np.arange(w), np.arange(h))
    pts = np.stack([xs, ys], -1).reshape(-1, 1, 2).astype(np.float32)
    n = cv2.undistortPoints(pts, np.asarray(K, float), np.asarray(dist, float))  # normalize (x/z, y/z), bozulmasız
    mx = (f_ideal * n[:, 0, 0] + w / 2).reshape(h, w).astype(np.float32)
    my = (f_ideal * n[:, 0, 1] + h / 2).reshape(h, w).astype(np.float32)
    return mx, my


def composite(img, layer_premul):
    a = layer_premul[..., 3:4].astype(np.float32) / 255.0
    out = layer_premul[..., :3].astype(np.float32) + img.astype(np.float32) * (1.0 - a)
    return np.clip(out + 0.5, 0, 255).astype(np.uint8)


class RemoteRenderer:
    name = "remote"

    def __init__(self, addr, timeout_s=0.05, max_stale=3, fallback=None, log=print):
        self.addr, self.timeout_s, self.max_stale, self.fallback, self.log = addr, timeout_s, max_stale, fallback, log
        self.sock = None
        self.next_try = 0.0
        self.hello_key = None
        self.maps = None
        self.layer, self.layer_age = None, 0
        self.id = 0
        self.stats = {"ok": 0, "timeout": 0, "stale": 0, "error": 0, "reconnect": 0, "skipped": 0}
        self.last_render_ms = 0.0

    def close(self):
        if self.sock is not None:
            try:
                self.sock.close()
            except OSError:
                pass
            self.sock = None

    # --- bağlantı ---------------------------------------------------------------------------------------------
    def _close(self):
        if self.sock is not None:
            try:
                self.sock.close()
            except OSError:
                pass
        self.sock, self.hello_key, self.next_try = None, None, time.monotonic() + 1.0

    def _connect(self, w, h, K, dist, scene):
        if self.addr.startswith("tcp:"):
            host, port = self.addr[4:].rsplit(":", 1)
            s = socket.create_connection((host, int(port)), timeout=1.0)
            s.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
        else:
            s = socket.socket(socket.AF_UNIX)
            s.settimeout(1.0)
            s.connect(self.addr)
        s.settimeout(2.0)
        P.write_frame(s, P.T_HELLO, P.pack_hello(w, h, K, scene))
        typ, body = P.read_frame(s)
        if typ != P.T_READY:
            s.close()
            raise ValueError(f"READY yerine tür {typ}")
        self.sock = s
        self.stats["reconnect"] += 1
        self.log(f"[render] bağlandı: {self.addr} ({body.decode(errors='replace')[:120]})")

    def _ensure(self, w, h, K, dist, scene):
        if self.sock is None:
            if time.monotonic() < self.next_try:
                return False
            try:
                self._connect(w, h, K, dist, scene)
            except (OSError, ValueError, EOFError) as e:
                self.next_try = time.monotonic() + 1.0
                self.log(f"[render] bağlanılamadı {self.addr}: {e}")
                return False
        key = (w, h, tuple(np.ravel(K)), tuple(np.ravel(dist)), id(scene))
        if key != self.hello_key:  # çözünürlük/kalibrasyon/sahne değişti
            if self.hello_key is not None:
                P.write_frame(self.sock, P.T_HELLO, P.pack_hello(w, h, K, scene))
                typ, _ = P.read_frame(self.sock)
                if typ != P.T_READY:
                    raise ValueError("yeniden HELLO reddedildi")
            f_ideal = w / (2 * np.tan(np.radians(P.fov_h_deg(w, K[0, 0])) / 2))
            self.maps = build_maps(w, h, K, dist, f_ideal)
            self.hello_key = key
            self.layer, self.layer_age = None, 0
        return True

    # --- çizim ------------------------------------------------------------------------------------------------
    def _request(self, pos, fwd, right, up):
        self.id = (self.id + 1) & 0xFFFFFFFF
        want = self.id
        t0 = time.perf_counter()
        P.write_frame(self.sock, P.T_FRAME_REQ, P.pack_request(want, pos, fwd, right, up))
        deadline = t0 + self.timeout_s
        while True:
            left = deadline - time.perf_counter()
            if left <= 0:
                raise TimeoutError
            self.sock.settimeout(left)
            typ, body = P.read_frame(self.sock)
            if typ == P.T_ERROR:
                self.log(f"[render] sunucu hatası: {body[:200]!r}")
                raise ValueError("sunucu hatası")
            if typ != P.T_FRAME_RESP:
                continue
            id_, flags, bgra = P.unpack_response(body)
            if id_ != want:  # gecikmiş eski yanıt: at
                continue
            self.last_render_ms = (time.perf_counter() - t0) * 1e3
            return flags, bgra

    def draw(self, img, rvec, tvec, K, dist, scene):
        h, w = img.shape[:2]
        try:
            if not self._ensure(w, h, K, dist, scene):
                self.stats["skipped"] += 1
                return self._fallback(img, rvec, tvec, K, dist, scene)
            pos, fwd, right, up = P.camera_basis_ue(rvec, tvec)
            flags, bgra = self._request(pos, fwd, right, up)
            if bgra.shape[:2] != (h, w):
                raise ValueError(f"katman boyutu {bgra.shape[1]}x{bgra.shape[0]}, beklenen {w}x{h}")
            layer = bgra
            if not flags & P.FLAG_PREMULTIPLIED:
                layer = layer.copy()
                layer[..., :3] = (layer[..., :3].astype(np.float32) * layer[..., 3:4] / 255.0 + 0.5).astype(np.uint8)
            self.layer = cv2.remap(layer, self.maps[0], self.maps[1], cv2.INTER_LINEAR, borderMode=cv2.BORDER_CONSTANT, borderValue=(0, 0, 0, 0))
            self.layer_age = 0
            self.stats["ok"] += 1
            return composite(img, self.layer)
        except TimeoutError:
            self.stats["timeout"] += 1
        except (OSError, ValueError, EOFError, struct.error) as e:
            self.stats["error"] += 1
            self.log(f"[render] hata: {type(e).__name__}: {e}")
            self._close()
        # render yetişmedi/koptu: kısa süre eski katmanı göster (titreme yerine 1-3 kare gecikme), sonra fallback
        if self.layer is not None and self.layer_age < self.max_stale:
            self.layer_age += 1
            self.stats["stale"] += 1
            return composite(img, self.layer)
        return self._fallback(img, rvec, tvec, K, dist, scene)

    def _fallback(self, img, rvec, tvec, K, dist, scene):
        return self.fallback.draw(img, rvec, tvec, K, dist, scene) if self.fallback else img
