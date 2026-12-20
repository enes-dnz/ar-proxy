"""Worker uçtan uca: gerçek H.264 kareler + telemetri (AU_IN F_TEL) -> marker kaybolunca (kareler karartıldı) poz odometriden sabit kalmalı.
Çapa kapalıyken aynı senaryoda poz kaybolur. python3 -m unittest test_worker_anchor -v"""
import json
import math
import os
import socket
import struct
import subprocess
import sys
import tempfile
import threading
import unittest

import cv2
import numpy as np

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(HERE, "..", "p0"))
sys.path.insert(0, HERE)
import anchor as A  # noqa: E402
import anchor_sim as SIM  # noqa: E402
import scenefile as sf  # noqa: E402
import selftest as ST  # noqa: E402
import worker as W  # noqa: E402

FRAMES, DARK = 150, range(60, 115)


def build(tmp):
    scene_path = os.path.join(HERE, "..", "..", "scene.example.json")
    subprocess.run([sys.executable, os.path.join(HERE, "..", "p0", "synth.py"), "--scene", scene_path, "--out", tmp, "--frames", str(FRAMES)], check=True, stdout=subprocess.DEVNULL)
    truth = json.load(open(os.path.join(tmp, "truth.json")))["frames"]
    imgs = [cv2.imread(os.path.join(tmp, "frames", f"{i:05d}.png")) for i in range(FRAMES)]
    rng = np.random.default_rng(5)
    for i in DARK:  # marker görünmez: tag'siz gürültülü gri kare
        imgs[i] = np.clip(120 + rng.normal(0, 6, imgs[i].shape), 0, 255).astype(np.uint8)
    R_FC = np.stack([cv2.Rodrigues(np.array(t["rvec"], float).reshape(3, 1))[0].T for t in truth])
    C = np.stack([-R_FC[i] @ np.array(truth[i]["tvec"], float).reshape(3) for i in range(FRAMES)])
    ts = np.arange(FRAMES) / 25.0
    conv = A.GimbalConv()
    rc, lb, lg = np.radians((1.0, -1.2, 0.6)), np.array([0.03, 0, -0.05]), np.array([0.02, 0, 0.03])
    anchors = np.array([[math.radians(25.0), 1.5, -0.7, 0.2]])
    R_EB, p_E, g = SIM.telemetry_from_camera(R_FC, C, ts, np.zeros(FRAMES, int), anchors, conv, rc, lb, lg, np.random.default_rng(6), gimbal_amp_deg=(12, 15, 10))
    mount = {"mount": {"gimbal_conv": {"order": "zyx", "sr": 1, "sp": 1, "sy": 1}, "rc_rotvec_rad": rc.tolist(), "lever_body_m": lb.tolist(), "lever_gimbal_m": lg.tolist()}}
    mpath = os.path.join(tmp, "mount.json")
    json.dump(mount, open(mpath, "w"))
    tels = []
    for i in range(FRAMES):
        q = A.R_to_quat(R_EB[i])
        tels.append({"pose": {"valid": True, "has_quat": True, "q_w": q[0], "q_x": q[1], "q_y": q[2], "q_z": q[3], "ned_x": p_E[i][0], "ned_y": p_E[i][1], "ned_z": p_E[i][2],
                              "gimbal_roll_deg": g[i][0], "gimbal_pitch_deg": g[i][1], "gimbal_yaw_deg": g[i][2], "has_gimbal": True, "has_resets": True},
                     "pose_skew_ns": 0})
    return scene_path, imgs, C, tels, mpath


def run_worker(scene_path, imgs, tels, anchor, mpath):
    W.ANCHOR, W.MOUNT_FILE = anchor, mpath
    W.RENDERER_SPEC = "box"
    scene = sf.load(scene_path)
    tmp = tempfile.mkdtemp()
    sock_path = os.path.join(tmp, "w.sock")
    srv = W.make_server(sock_path)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    c = socket.socket(socket.AF_UNIX)
    c.connect(sock_path)
    W.write_frame(c, W.T_HELLO, json.dumps({"proto": 1, "fps": 25, "bitrate_kbps": 2000, "gop": 25, "scene": scene}).encode())
    typ, _ = W.read_frame(c)
    assert typ == W.T_READY
    aus = ST.encode_aus(imgs)
    metas = []
    for i, au in enumerate(aus):
        tb = json.dumps(tels[i]).encode()
        fl = W.F_KEY if i % 25 == 0 else 0
        if anchor:
            body = struct.pack(">IIB", i, 90000 + i * 3600, fl | W.F_TEL) + struct.pack(">H", len(tb)) + tb + au
        else:
            body = struct.pack(">IIB", i, 90000 + i * 3600, fl) + au
        W.write_frame(c, W.T_AU_IN, body)
        while True:
            typ, b = W.read_frame(c)
            if typ == W.T_AU_OUT:
                break
        id_, ts, flags, ml = struct.unpack(">IIBH", b[:11])
        metas.append(json.loads(b[11:11 + ml]))
    c.close()
    srv.shutdown()
    srv.server_close()
    return metas


class WorkerAnchor(unittest.TestCase):
    def test_pose_survives_marker_blackout_only_with_anchor(self):
        with tempfile.TemporaryDirectory() as tmp:
            scene_path, imgs, C, tels, mpath = build(tmp)
            on = run_worker(scene_path, imgs, tels, True, mpath)
            off = run_worker(scene_path, imgs, tels, False, mpath)
        probe = range(75, 112)  # karartmanın ortası: görsel filtrenin tutma süresi (1 sn) dolmuş
        self.assertTrue(all(on[i]["ok"] for i in probe), [on[i].get("anchor") for i in probe][:5])
        self.assertTrue(all(on[i].get("anchor") == "anchored_odo" for i in probe), {on[i].get("anchor") for i in probe})
        err = [np.linalg.norm(np.array(on[i]["pos"]) - C[i]) * 100 for i in probe]
        self.assertLess(max(err), 12.0, f"karartmada konum hatası cm: {max(err):.1f}")
        self.assertFalse(any(off[i]["ok"] for i in range(90, 112)), "çapa kapalıyken marker yokken poz tutulmamalı (tutma süresi 1 sn dolunca)")
        self.assertTrue(all(m.get("anchor") is None for m in off))
        # karartmadan önce ve sonra marker görünürken de poz doğru
        self.assertTrue(all(on[i]["ok"] for i in range(30, 150) if i not in DARK))


if __name__ == "__main__":
    unittest.main()
