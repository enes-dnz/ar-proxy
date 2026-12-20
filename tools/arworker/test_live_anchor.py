"""Canlı çapa testleri (sentetik drone): marker görünürken kilitle, görünmezken odometriden sabit tut, EKF reset/aykırı/telemetri kaybı.
  python3 -m unittest test_live_anchor -v"""
import math
import unittest

import cv2
import numpy as np

import anchor as A
import anchor_live as L
import anchor_sim as SIM


def make_tel(S, i, resets=(0, 0, 0, 0, 0), valid=True):
    q = A.R_to_quat(S.R_EB[i])
    p, g = S.p_E[i], S.gimbal_deg[i]
    return {"pose": {"valid": valid, "has_quat": True, "q_w": q[0], "q_x": q[1], "q_y": q[2], "q_z": q[3], "ned_x": p[0], "ned_y": p[1], "ned_z": p[2],
                     "vx": 0.0, "vy": 0.0, "vz": 0.0, "rollspeed": 0.0, "pitchspeed": 0.0, "yawspeed": 0.0,
                     "gimbal_roll_deg": g[0], "gimbal_pitch_deg": g[1], "gimbal_yaw_deg": g[2], "has_gimbal": True,
                     "reset_xy": resets[0], "reset_z": resets[1], "reset_vxy": resets[2], "reset_vz": resets[3], "reset_heading": resets[4], "has_resets": True},
            "pose_skew_ns": 0}


def make_meas(S, i, reproj=0.5, tags=5):
    R_cf = S.R_obs[i].T
    return (cv2.Rodrigues(R_cf)[0].ravel(), -R_cf @ S.C_obs[i], reproj, tags)


def err_vs_truth(rv, tv, T, i):
    R_cf = cv2.Rodrigues(np.asarray(rv, float).reshape(3, 1))[0]
    R_fc, C = R_cf.T, -R_cf.T @ np.asarray(tv, float)
    rot = math.degrees(np.linalg.norm(A.log_so3(R_fc.T @ T.R_FC[i])))
    return rot, float(np.linalg.norm(C - T.C[i]) * 100)


def run(S, T, visible, la, resets_of=lambda i: (0, 0, 0, 0, 0), tel_ok=lambda i: True, bad=lambda i: False, hz=25):
    out = []
    for i in range(len(S)):
        meas = make_meas(S, i) if visible(i) else None
        if meas is not None and bad(i):
            meas = (meas[0] + 0.4, meas[1] + np.array([0.5, -0.4, 0.3]), 0.6, 5)  # aykırı PnP
        tel = make_tel(S, i, resets_of(i)) if tel_ok(i) else None
        rv, tv, st, info = la.update(i / hz, meas, tel)
        out.append((rv, tv, st, info))
    return out


def sim_mount(T):
    return np.concatenate([T.rc, T.lb, T.lg])


class Live(unittest.TestCase):
    def test_locks_then_holds_car_while_markers_hidden(self):
        S, T = SIM.simulate(T=40, seed=21)
        la = L.LiveAnchor(sim_mount(T), T.conv, log=lambda *a: None)
        vis = lambda i: i < 8 * 25 or i >= 28 * 25  # 8-28 sn marker YOK
        out = run(S, T, vis, la)
        states = [o[2] for o in out]
        self.assertIn("locking", states)
        self.assertEqual(states[30], "anchored_vis")
        hidden = range(10 * 25, 27 * 25)
        self.assertTrue(all(states[i] == "anchored_odo" for i in hidden), set(states[i] for i in hidden))
        errs = [err_vs_truth(out[i][0], out[i][1], T, i) for i in hidden]
        self.assertLess(max(e[0] for e in errs), 1.0, "marker yokken dönüş hatası")
        self.assertLess(max(e[1] for e in errs), 6.0, "marker yokken konum hatası (cm)")
        # geçişlerde sıçrama yok: ardışık çıktılar arası konum farkı küçük
        C = np.array([-cv2.Rodrigues(np.asarray(o[0], float).reshape(3, 1))[0].T @ o[1] if o[0] is not None else np.full(3, np.nan) for o in out])
        steps = np.linalg.norm(np.diff(C[30:], axis=0), axis=1)
        self.assertLess(np.nanmax(steps), 0.08, "poz sıçradı")

    def test_never_locks_without_markers(self):
        S, T = SIM.simulate(T=10, seed=22)
        la = L.LiveAnchor(sim_mount(T), T.conv, log=lambda *a: None)
        out = run(S, T, lambda i: False, la)
        self.assertTrue(all(o[0] is None for o in out))

    def test_ekf_reset_invalidates_anchor_until_markers_return(self):
        S, T = SIM.simulate(T=40, seed=23, resets=(0.5,))
        la = L.LiveAnchor(sim_mount(T), T.conv, log=lambda *a: None)
        vis = lambda i: i < 8 * 25 or i >= 28 * 25
        rs = lambda i: (0, 0, 0, 0, 0) if i < 20 * 25 else (1, 0, 0, 0, 1)  # reset t=20 sn (örnek %50), markerlar yokken
        out = run(S, T, vis, la, resets_of=rs)
        self.assertEqual(out[19 * 25][2], "anchored_odo")
        after = [out[i] for i in range(20 * 25 + 5, 27 * 25)]
        self.assertTrue(all(o[0] is None for o in after), "reset sonrası marker yokken poz üretilmemeli (çapa geçersiz)")
        self.assertEqual(out[27 * 25][2], "reset")
        recov = range(28 * 25 + 10, 39 * 25)
        self.assertTrue(all(out[i][0] is not None for i in recov))
        errs = [err_vs_truth(out[i][0], out[i][1], T, i) for i in recov]
        self.assertLess(max(e[0] for e in errs), 1.5)
        self.assertLess(max(e[1] for e in errs), 8.0)

    def test_bad_marker_measurements_do_not_corrupt_anchor(self):
        S, T = SIM.simulate(T=30, seed=24, outliers=0.0)
        la = L.LiveAnchor(sim_mount(T), T.conv, log=lambda *a: None)
        out = run(S, T, lambda i: True, la, bad=lambda i: i > 100 and i % 20 == 0)
        errs = [err_vs_truth(out[i][0], out[i][1], T, i) for i in range(len(S)) if out[i][0] is not None and i > 60]
        self.assertLess(np.percentile([e[1] for e in errs], 95), 6.0)
        self.assertLess(np.percentile([e[0] for e in errs], 95), 1.2)

    def test_telemetry_loss_falls_back_and_recovers(self):
        S, T = SIM.simulate(T=30, seed=25)
        la = L.LiveAnchor(sim_mount(T), T.conv, log=lambda *a: None)
        out = run(S, T, lambda i: i < 6 * 25 or i > 20 * 25, la, tel_ok=lambda i: not (10 * 25 <= i < 14 * 25))
        self.assertTrue(all(out[i][0] is None and out[i][2] == "no_tel" for i in range(10 * 25 + 1, 14 * 25)))
        e = err_vs_truth(out[16 * 25][0], out[16 * 25][1], T, 16 * 25)
        self.assertLess(e[1], 6.0)  # telemetri geri gelince çapa hâlâ geçerli

    def test_invalid_telemetry_is_ignored(self):
        self.assertIsNone(L.parse_tel({"pose": {"valid": False, "has_quat": True}}))
        self.assertIsNone(L.parse_tel({"pose": {"valid": True, "has_quat": False}}))
        self.assertIsNone(L.parse_tel({"pose": {"valid": True, "has_quat": True, "q_w": 0, "q_x": 0, "q_y": 0, "q_z": 0}}))

    def test_skew_compensation_moves_sample_forward(self):
        base = {"valid": True, "has_quat": True, "q_w": 1, "q_x": 0, "q_y": 0, "q_z": 0, "ned_x": 1.0, "ned_y": 0, "ned_z": 0, "vx": 2.0, "yawspeed": 0.5}
        a = L.parse_tel({"pose": base, "pose_skew_ns": 0})
        b = L.parse_tel({"pose": base, "pose_skew_ns": 100_000_000})  # örnek kareden 100 ms eski
        self.assertAlmostEqual(b["p_E"][0] - a["p_E"][0], 0.2, places=6)
        self.assertAlmostEqual(math.degrees(np.linalg.norm(A.log_so3(a["R_EB"].T @ b["R_EB"]))), math.degrees(0.05), places=3)

    def test_mount_file_roundtrip(self):
        import json
        import tempfile
        S, T = SIM.simulate(T=30, seed=26)
        f = A.fit(S)
        with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as fh:
            json.dump({"mount": A.theta_to_json(f)}, fh)
        la = L.LiveAnchor.from_file(fh.name, log=lambda *a: None)
        np.testing.assert_allclose(np.concatenate([la.rc, la.lb, la.lg]), f.mount, atol=1e-9)
        self.assertEqual(la.conv.key(), f.conv.key())
        import os
        os.unlink(fh.name)


if __name__ == "__main__":
    unittest.main()
