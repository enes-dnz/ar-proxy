"""Çapalama çekirdeği testleri (sentetik drone). python3 -m unittest test_anchor -v"""
import math
import time
import unittest

import numpy as np

import anchor as A
import anchor_sim as SIM


def pose_error(fit_, S, truth):
    R, C = A.predict(fit_.theta, S, fit_.conv, fit_.K)
    rot = np.degrees(np.linalg.norm(A.log_so3(np.einsum("nji,njk->nik", R, truth.R_FC)), axis=1))
    pos = np.linalg.norm(C - truth.C, axis=1) * 100
    return float(np.sqrt(np.mean(rot ** 2))), float(np.sqrt(np.mean(pos ** 2)))


class Core(unittest.TestCase):
    def test_quat_roundtrip(self):
        R = A.Rz(0.7) @ A.Ry(-0.3) @ A.Rx(0.2)
        np.testing.assert_allclose(A.quat_to_R(A.R_to_quat(R)[None])[0], R, atol=1e-9)

    def test_log_exp(self):
        v = np.array([0.3, -0.2, 0.5])
        np.testing.assert_allclose(A.log_so3(A.exp_so3(v))[0], v, atol=1e-9)

    def test_recovers_mount_and_anchor_with_outliers(self):
        S, T = SIM.simulate(T=30, seed=1)
        t0 = time.time()
        f = A.fit(S)
        self.assertLess(time.time() - t0, 20)
        rot, pos = pose_error(f, S, T)
        self.assertLess(rot, 0.5, f"dönüş {rot:.2f}°")
        self.assertLess(pos, 4.0, f"konum {pos:.1f} cm")
        np.testing.assert_allclose(np.degrees(f.mount[:3]), np.degrees(T.rc), atol=0.7)
        self.assertAlmostEqual(math.degrees(f.anchors[0, 0]), math.degrees(T.anchors[0, 0]), delta=0.6)
        np.testing.assert_allclose(f.anchors[0, 1:], T.anchors[0, 1:], atol=0.05)
        self.assertGreater(f.inlier_frac, 0.9)

    def test_convention_search_picks_true_rule(self):
        conv = A.GimbalConv("xyz", 1, -1, 1)
        S, T = SIM.simulate(T=30, seed=2, conv=conv, gimbal_amp_deg=(18, 30, 22))
        fits, span, ambiguous = A.fit_conventions(S)
        self.assertEqual(fits[0].conv.key(), conv.key(), [f.conv.key() for f in fits[:3]])
        self.assertFalse(ambiguous)

    def test_static_gimbal_is_reported_ambiguous(self):
        S, T = SIM.simulate(T=20, seed=3, gimbal_amp_deg=(0, 0, 0))
        _, span, ambiguous = A.fit_conventions(S, [A.GimbalConv(), A.GimbalConv("zyx", 1, -1, 1)])
        self.assertTrue(ambiguous)
        self.assertLess(span, 3.0)

    def test_ekf_reset_creates_new_anchor_shared_mount(self):
        S, T = SIM.simulate(T=40, seed=4, resets=(0.5,))
        self.assertEqual(int(S.seg.max()), 1)
        f = A.fit(S)
        rot, pos = pose_error(f, S, T)
        self.assertLess(rot, 0.6)
        self.assertLess(pos, 5.0)
        for k in range(2):
            self.assertAlmostEqual(math.degrees(f.anchors[k, 0]), math.degrees(T.anchors[k, 0]), delta=1.0)

    def test_coasting_error_grows_with_drift(self):
        S0, T0 = SIM.simulate(T=40, seed=5)
        S1, T1 = SIM.simulate(T=40, seed=5, drift_psi_deg_s=0.4, drift_pos_cm_sqrt_s=6.0)
        f0, f1 = A.fit(S0), A.fit(S1)
        c0, c1 = A.coast_eval(S0, f0), A.coast_eval(S1, f1)
        self.assertIn(10, c0)
        self.assertLess(c0[10]["car_px_p95"], 30, c0[10])           # kaymasız: 10 sn sonra bile küçük
        self.assertGreater(c1[10]["car_px_p95"], 2 * c0[10]["car_px_p95"])
        self.assertGreater(c1[10]["car_px_p95"], c1[2]["car_px_p95"])  # hata zamanla büyür

    def test_verdicts(self):
        S, T = SIM.simulate(T=30, seed=6)
        f = A.fit(S)
        text, d = A.report(f, S, coast=A.coast_eval(S, f))
        self.assertEqual(d["verdict"], "KULLANILABİLİR", text)
        Sb, Tb = SIM.simulate(T=30, seed=6, drift_psi_deg_s=1.5, drift_pos_cm_sqrt_s=25.0)
        fb = A.fit(Sb)
        _, db = A.report(fb, Sb, coast=A.coast_eval(Sb, fb))
        self.assertIn(db["verdict"], ("ZAYIF", "SINIRLI"), db)

    def test_static_drone_is_insufficient_data(self):
        S, T = SIM.simulate(T=20, seed=7, static=True, gimbal_amp_deg=(0, 0, 0))
        f = A.fit(S)
        _, d = A.report(f, S)
        self.assertEqual(d["verdict"], "YETERSİZ_VERİ")


class Pipeline(unittest.TestCase):
    """Sentetik KAYIT klasörü (SEI damgalı video.h264 + events.jsonl telemetri) -> anchor_calib boru hattı -> doğru montaj/çapa."""

    def make_recording(self, tmp, frames=110):
        import json
        import os
        import subprocess
        import sys
        from fractions import Fraction

        import av
        import cv2

        import anchor_calib as AC
        import scenefile as sf
        from seiutil import inject_sei

        here = os.path.dirname(os.path.abspath(__file__))
        scene_path = os.path.join(here, "..", "..", "scene.example.json")
        subprocess.run([sys.executable, os.path.join(here, "..", "p0", "synth.py"), "--scene", scene_path, "--out", tmp, "--frames", str(frames)],
                       check=True, stdout=subprocess.DEVNULL)
        truth = json.load(open(os.path.join(tmp, "truth.json")))["frames"]
        imgs = [cv2.imread(os.path.join(tmp, "frames", f"{i:05d}.png")) for i in range(frames)]
        R_FC = np.stack([cv2.Rodrigues(np.array(t["rvec"], float).reshape(3, 1))[0].T for t in truth])
        C = np.stack([-R_FC[i] @ np.array(truth[i]["tvec"], float).reshape(3) for i in range(frames)])
        ts = np.arange(frames) / 25.0
        rng = np.random.default_rng(11)
        conv = A.GimbalConv("zyx", 1, 1, 1)
        rc, lb, lg = np.radians((1.2, -1.5, 0.8)), np.array([0.03, 0.0, -0.05]), np.array([0.02, 0.0, 0.03])
        anchors = np.array([[math.radians(25.0), 1.5, -0.7, 0.2]])
        seg = np.zeros(frames, int)
        R_EB, p_E, g = SIM.telemetry_from_camera(R_FC, C, ts, seg, anchors, conv, rc, lb, lg, rng, gimbal_amp_deg=(12, 15, 10))
        # video.h264: her kare ayrı AU, SEI damgalı (drone ekseni: 5000 sn'den başlar)
        h, w = imgs[0].shape[:2]
        enc = av.CodecContext.create("libx264", "w")
        enc.width, enc.height, enc.pix_fmt = w, h, "yuv420p"
        enc.time_base, enc.framerate = Fraction(1, 25), Fraction(25, 1)
        enc.options = {"preset": "ultrafast", "tune": "zerolatency", "x264-params": "repeat-headers=1:keyint=25:bframes=0:aud=1"}
        enc.open()
        base_ns = 5_000_000_000_000
        events = []
        with open(os.path.join(tmp, "video.h264"), "wb") as vf:
            for i, im in enumerate(imgs):
                f = av.VideoFrame.from_ndarray(im, format="bgr24")
                f.pts = i
                for pk in enc.encode(f):
                    vf.write(inject_sei(bytes(pk), i, base_ns + int(ts[i] * 1e9)))
            for pk in enc.encode(None):
                vf.write(bytes(pk))
        for i in range(frames):
            q = A.R_to_quat(R_EB[i])
            skew = 8_000_000  # örnek kareden 8 ms eski (gerçek sürücüde de böyle olabilir)
            events.append({"t_wall_ns": 0, "t_proxy_ns": 0, "kind": "telemetry", "data": {
                "seq": i, "ts_mono_ns": base_ns + int(ts[i] * 1e9), "pose_ts_mono_ns": base_ns + int(ts[i] * 1e9) - skew, "pose_skew_ns": skew,
                "valid": True, "has_quat": True, "has_gimbal": True, "q": q.tolist(), "ned": p_E[i].tolist(), "v": [0, 0, 0],
                "rollspeed": 0.0, "pitchspeed": 0.0, "yawspeed": 0.0, "gimbal_deg": g[i].tolist(), "resets": [0, 0, 0, 0, 0]}})
        with open(os.path.join(tmp, "events.jsonl"), "w") as ef:
            for e in events:
                ef.write(json.dumps(e) + "\n")
        return sf.load(scene_path), R_FC, C

    def test_recording_to_report(self):
        import tempfile

        import anchor_calib as AC
        with tempfile.TemporaryDirectory() as tmp:
            scene, R_FC, C = self.make_recording(tmp)
            S = AC.build_samples(tmp, scene, stride=1, log=lambda *a: None)
            self.assertGreater(len(S), 80)           # marker + telemetri eşleşti
            self.assertEqual(int(S.seg.max()), 0)
            best, text, d, coast = AC.analyse(S, f_px=float(scene["camera"]["fx"]), log=lambda *a: None)
            self.assertEqual(best.conv.key(), "zyx+r+p+y", text)
            self.assertLess(best.rms_rot_deg, 1.5, text)
            self.assertLess(best.rms_pos_cm, 12, text)
            self.assertIn("KARAR:", text)
            self.assertAlmostEqual(math.degrees(best.anchors[0, 0]), 25.0, delta=3.0)


if __name__ == "__main__":
    unittest.main()
