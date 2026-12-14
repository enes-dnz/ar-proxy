"""Uzak renderer (Unreal) protokolü AR-RS/1: worker (istemci) <-> render sunucusu. Ayrıntı: docs/RENDER_PROTOCOL.md.

Çerçeve worker protokolüyle aynı: u32 BE uzunluk (tür baytı dahil) | u8 tür | gövde. Tüm çok baytlı değerler big-endian,
float32 = IEEE-754 BE. Koordinat: Unreal dünya çerçevesi, santimetre. Saha NED (x kuzey, y doğu, z AŞAĞI, sağ-elli)
-> Unreal (X=kuzey, Y=doğu, Z=YUKARI, sol-elli): (n, e, d) -> (n, e, -d). Üstten bakınca iki çerçeve de aynı görünür
(kuzey ileri, doğu sağ), yani ayna yok; yalnızca Z işareti döner."""
import json
import math
import struct

import cv2
import numpy as np

PROTO = 1
T_HELLO, T_READY, T_FRAME_REQ, T_FRAME_RESP, T_ERROR = 1, 2, 3, 4, 5
FLAG_PREMULTIPLIED = 1  # FRAME_RESP: RGB alfa ile çarpılmış
MAX_FRAME = 64 << 20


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


# --- koordinat dönüşümü -----------------------------------------------------------------------------------------
def ned_to_ue_point_cm(p):
    return np.array([p[0] * 100.0, p[1] * 100.0, -p[2] * 100.0])


def ned_to_ue_dir(d):
    return np.array([d[0], d[1], -d[2]], float)


def camera_basis_ue(rvec, tvec):
    """OpenCV (saha -> kamera: x_cam = R x + t) pozundan Unreal kamera konumu (cm) ve ileri/sağ/yukarı birim vektörleri.
    Kamera eksenlerinin saha koordinatındaki yönleri R'nin SATIRLARIDIR (sağ, aşağı, ileri)."""
    R = cv2.Rodrigues(np.asarray(rvec, float).reshape(3, 1))[0]
    c = -R.T @ np.asarray(tvec, float).reshape(3)
    right, down, fwd = R[0], R[1], R[2]
    return (ned_to_ue_point_cm(c), ned_to_ue_dir(fwd), ned_to_ue_dir(right), ned_to_ue_dir(-down))


def fov_h_deg(width, fx):
    return math.degrees(2 * math.atan(width / (2.0 * fx)))


def vehicle_hello(scene):
    """HELLO.vehicle: Unreal'da aracın yerleşimi. center = kutu merkezi, ground = merkezin zemine (kutu tabanı) izdüşümü.
    Model pivotu taban ortasındaysa ground_cm'e yerleştirilir. yaw_deg: x'ten y'ye (Unreal yaw ile aynı yön)."""
    c = scene["car"]
    center = ned_to_ue_point_cm(c["pos"])
    ground = center.copy()
    ground[2] = center[2] - c["height_m"] * 100.0 / 2
    return {"model": c.get("model", ""), "center_cm": center.tolist(), "ground_cm": ground.tolist(),
            "yaw_deg": float(c.get("yaw_deg", 0.0)), "length_m": c["length_m"], "width_m": c["width_m"], "height_m": c["height_m"]}


def pack_hello(width, height, K, scene):
    h = {"proto": PROTO, "width": int(width), "height": int(height), "fov_h_deg": fov_h_deg(width, K[0, 0]),
         "vehicle": vehicle_hello(scene), "light": scene.get("light", {})}
    return json.dumps(h, separators=(",", ":")).encode()


# --- kare isteği / yanıtı -----------------------------------------------------------------------------------------
_REQ = struct.Struct(">IB12f")


def pack_request(id_, pos_cm, fwd, right, up, flags=0):
    return _REQ.pack(id_ & 0xFFFFFFFF, flags, *np.concatenate([pos_cm, fwd, right, up]).astype(float))


def unpack_request(b):
    if len(b) != _REQ.size:
        raise ValueError(f"kare isteği {len(b)} bayt, beklenen {_REQ.size}")
    v = _REQ.unpack(b)
    a = np.array(v[2:])
    return {"id": v[0], "flags": v[1], "pos_cm": a[0:3], "fwd": a[3:6], "right": a[6:9], "up": a[9:12]}


def pack_response(id_, bgra, flags=FLAG_PREMULTIPLIED):
    h, w = bgra.shape[:2]
    return struct.pack(">IBHH", id_ & 0xFFFFFFFF, flags, w, h) + np.ascontiguousarray(bgra, np.uint8).tobytes()


def unpack_response(b):
    id_, flags, w, h = struct.unpack(">IBHH", b[:9])
    if len(b) != 9 + w * h * 4:
        raise ValueError(f"kare yanıtı {len(b)} bayt, beklenen {9 + w * h * 4}")
    return id_, flags, np.frombuffer(b, np.uint8, offset=9).reshape(h, w, 4)
