"""scene.json okuyucu ve geometri yardımcıları. Matematik internal/scene (Go) ile BİREBİR aynıdır:
saha çerçevesi NED (x kuzey, y doğu, z aşağı); tag köşeleri TL,TR,BR,BL (tag'e önden bakana göre)."""
import json
import math

import numpy as np


def load(path):
    with open(path, encoding="utf-8") as f:
        s = json.load(f)
    s.setdefault("tag_family", "tag36h11")
    for t in s["tags"]:
        if "facing_yaw_deg" not in t:
            raise ValueError(f"tag {t['id']}: facing_yaw_deg eksik")
    return s


def tag_corners(t):
    """4x3, saha çerçevesi; internal/scene Tag.Corners() ile aynı."""
    yaw = math.radians(t["facing_yaw_deg"])
    n = np.array([math.cos(yaw), math.sin(yaw), 0.0])
    up = np.array([0.0, 0.0, -1.0])
    r = np.cross(up, n)
    h = t["size_m"] / 2
    p = np.array(t["pos"], float)
    return np.array([p - h * r + h * up, p + h * r + h * up, p + h * r - h * up, p - h * r - h * up])


def cam_matrix(cam):
    return np.array([[cam["fx"], 0, cam["cx"]], [0, cam["fy"], cam["cy"]], [0, 0, 1.0]])


def cam_dist(cam):
    d = cam.get("dist") or [0, 0, 0, 0, 0]
    return np.array(d, float)


def look_at(pos, target):
    """OpenCV kamera (x sağ, y aşağı, z ileri) için rvec, tvec (saha -> kamera)."""
    import cv2
    pos, target = np.array(pos, float), np.array(target, float)
    f = target - pos
    f /= np.linalg.norm(f)
    r = np.cross([0, 0, 1.0], f)
    r /= np.linalg.norm(r)
    d = np.cross(f, r)
    R = np.vstack([r, d, f])
    rvec, _ = cv2.Rodrigues(R)
    return rvec, (-R @ pos).reshape(3, 1)


def car_points(scene):
    """Aracın kutu köşeleri (8) + anchor noktaları, saha çerçevesinde."""
    c = scene["car"]
    yaw = math.radians(c.get("yaw_deg", 0))
    cs, sn = math.cos(yaw), math.sin(yaw)
    pos = np.array(c["pos"], float)

    def loc(x, y, z):
        return pos + np.array([cs * x - sn * y, sn * x + cs * y, z])

    L, W, H = c["length_m"] / 2, c["width_m"] / 2, c["height_m"] / 2
    box = np.array([loc(x, y, z) for z in (H, -H) for x in (-L, L) for y in (-W, W)])
    anc = np.array([loc(*a["local"]) for a in scene.get("anchors", [])]).reshape(-1, 3)
    return box, anc


def tag_family_dict(name):
    import cv2
    m = {"tag36h11": cv2.aruco.DICT_APRILTAG_36h11, "tag25h9": cv2.aruco.DICT_APRILTAG_25h9,
         "tag16h5": cv2.aruco.DICT_APRILTAG_16h5}
    return cv2.aruco.getPredefinedDictionary(m[name])
