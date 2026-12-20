"""Canlı çapa (docs/ANCHOR.md aşama 3): marker görünürken çapayı (saha <-> EKF çerçevesi) kestirir, görünmezken kamera pozunu drone odometrisinden
(EKF duruşu + konumu + gimbal) üretir; araç saha çerçevesinde sabit kalır. Montaj (anchor_calib.py çıktısı mount.json) bilinmeli.

update(t, meas, tel, visual) -> (rvec, tvec, state, info) ya da (None, None, state, info) (poz üretilemiyor: çağıran görsel filtreye düşer).
meas   : (rvec_cv, tvec_cv, reproj_px, n_tags) saha->kamera OpenCV pozu ya da None
tel    : Go'nun gönderdiği JSON (dronepose.Sample) ya da None
visual : (rvec, tvec) görsel (PoseFilter) çıktısı; yalnızca çapa kilitlenirken yumuşak geçiş içindir (None olabilir)
state  : none | locking | anchored_vis | anchored_odo | reset | no_tel | lost
"""
import json
import math

import cv2
import numpy as np

import anchor as A


def wrap(a):
    return (a + math.pi) % (2 * math.pi) - math.pi


def parse_tel(tel, log=None):
    """Go JSON (dronepose.Sample) -> dict(R_EB, p_E, g_deg, resets) ya da None (geçersiz/eksik). pose_skew, hız/açısal hızla kareye taşınır."""
    if not tel:
        return None
    p = tel.get("pose", tel)
    if not p.get("valid") or not p.get("has_quat"):
        return None
    q = np.array([p["q_w"], p["q_x"], p["q_y"], p["q_z"]], float)
    if not np.isfinite(q).all() or np.linalg.norm(q) < 0.5:
        return None
    R = A.quat_to_R(q[None])[0]
    pos = np.array([p["ned_x"], p["ned_y"], p["ned_z"]], float)
    sk = float(np.clip(tel.get("pose_skew_ns", 0) / 1e9, -0.2, 0.2))
    w = np.array([p.get("rollspeed", 0.0), p.get("pitchspeed", 0.0), p.get("yawspeed", 0.0)], float)
    v = np.array([p.get("vx", 0.0), p.get("vy", 0.0), p.get("vz", 0.0)], float)
    R, pos = R @ A.exp_so3(w * sk), pos + v * sk
    g = [p.get("gimbal_roll_deg", 0.0), p.get("gimbal_pitch_deg", 0.0), p.get("gimbal_yaw_deg", 0.0)] if p.get("has_gimbal") else [0.0, 0.0, 0.0]
    res = (p.get("reset_xy", 0), p.get("reset_z", 0), p.get("reset_vxy", 0), p.get("reset_vz", 0), p.get("reset_heading", 0)) if p.get("has_resets") else None
    return {"R_EB": R, "p_E": pos, "g_deg": np.array(g, float), "resets": res, "has_gimbal": bool(p.get("has_gimbal"))}


class LiveAnchor:
    def __init__(self, mount=None, conv=A.GimbalConv(), lock_n=8, relock_n=4, tau_s=1.5, max_psi_jump_deg=6.0, max_pos_jump_m=0.6,
                 max_tilt_deg=5.0, max_coast_s=600.0, blend_frames=10, min_tags=2, max_reproj=3.0, log=print):
        m = np.zeros(A.N_MOUNT) if mount is None else np.asarray(mount, float)
        self.rc, self.lb, self.lg = m[0:3], m[3:6], m[6:9]
        self.R_mount = A.R_GC0 @ A.exp_so3(self.rc)
        self.conv = conv
        self.lock_n, self.relock_n, self.tau = lock_n, relock_n, tau_s
        self.max_psi, self.max_pos, self.max_tilt = math.radians(max_psi_jump_deg), max_pos_jump_m, math.radians(max_tilt_deg)
        self.max_coast, self.blend_frames, self.min_tags, self.max_reproj = max_coast_s, blend_frames, min_tags, max_reproj
        self.log = log
        self.nominal = mount is None
        self.reset()

    @classmethod
    def from_file(cls, path, **kw):
        """anchor_calib.py'nin yazdığı mount.json (ya da {'mount': {...}} içeren sonuç dosyası)."""
        with open(path, encoding="utf-8") as f:
            d = json.load(f)
        d = d.get("mount", d)
        gc = d["gimbal_conv"]
        conv = A.GimbalConv(gc["order"], gc["sr"], gc["sp"], gc["sy"])
        m = np.concatenate([d["rc_rotvec_rad"], d["lever_body_m"], d["lever_gimbal_m"]])
        return cls(m, conv, **kw)

    def reset(self):
        self.locked = False
        self.psi, self.t = 0.0, np.zeros(3)
        self.samples = []
        self.last_resets = None
        self.last_vis = None
        self.rejects = 0
        self.last_t = None
        self.blend_left = 0
        self.blend_from = None
        self.warned_gimbal = False
        self.state = "none"

    # ---- odometri: kamera pozu EKF çerçevesinde (çapasız)
    def odo(self, tl):
        R_BG = self.conv.matrices(tl["g_deg"][None])[0]
        R_EC = tl["R_EB"] @ R_BG @ self.R_mount
        C_E = tl["p_E"] + tl["R_EB"] @ (self.lb + R_BG @ self.lg)
        return R_EC, C_E

    @staticmethod
    def _obs(meas):
        rv, tv = np.asarray(meas[0], float).reshape(3), np.asarray(meas[1], float).reshape(3)
        R_cf = cv2.Rodrigues(rv.reshape(3, 1))[0]
        return R_cf.T, -R_cf.T @ tv  # R_FC, C_F

    def _anchor_from(self, meas, R_EC, C_E):
        R_FC, C_F = self._obs(meas)
        M = R_FC @ R_EC.T  # beklenen: saf yaw (yer çekimine hizalı)
        tilt = math.acos(float(np.clip(M[2, 2], -1, 1)))
        psi = math.atan2(M[1, 0], M[0, 0])
        t = C_F - A.Rz(psi) @ C_E
        return psi, t, tilt

    def _good(self, meas):
        return meas is not None and meas[3] >= self.min_tags and meas[2] <= self.max_reproj

    def _pose_out(self, R_EC, C_E):
        R_FC = A.Rz(self.psi) @ R_EC
        C = A.Rz(self.psi) @ C_E + self.t
        return R_FC, C

    def _to_cv(self, R_FC, C):
        R_cf = R_FC.T
        return cv2.Rodrigues(R_cf)[0].ravel(), -R_cf @ C

    def update(self, t, meas, tel, visual=None):
        dt = 0.04 if self.last_t is None else float(np.clip(t - self.last_t, 0.005, 0.5))
        self.last_t = t
        tl = parse_tel(tel)
        info = {"locked": self.locked, "psi_deg": math.degrees(self.psi), "nominal_mount": self.nominal}
        if tl is None:
            self.state = "no_tel" if self.locked else "none"
            info["age_vis_s"] = None if self.last_vis is None else t - self.last_vis
            return None, None, self.state, info
        if not tl["has_gimbal"] and not self.warned_gimbal:
            self.warned_gimbal = True
            self.log("[anchor] telemetride gimbal açısı yok: gimbal sıfır varsayılıyor (stabilize gimbalda araç kayar)")
        # EKF reset: çapa geçersiz
        if tl["resets"] is not None and self.last_resets is not None and tl["resets"] != self.last_resets:
            self.locked, self.samples, self.rejects = False, [], 0
            self.log("[anchor] EKF reset: çapa geçersiz, markerla yeniden kilitlenecek")
            self.state = "reset"
        self.last_resets = tl["resets"]
        R_EC, C_E = self.odo(tl)
        good = self._good(meas)
        psi_o = t_o = None
        if good:
            psi_o, t_o, tilt = self._anchor_from(meas, R_EC, C_E)
            if tilt > self.max_tilt:  # odometri/montaj eğimi marker ile tutmuyor: bu örnek güvenilmez
                good = False
        if not self.locked:
            if good:
                self.samples.append((psi_o, t_o))
                need = self.relock_n if self.state == "reset" else self.lock_n
                if len(self.samples) >= need:
                    ps = np.array([s[0] for s in self.samples])
                    ref = ps[len(ps) // 2]
                    self.psi = ref + float(np.median(wrap(ps - ref)))
                    self.t = np.median(np.stack([s[1] for s in self.samples]), axis=0)
                    self.locked, self.samples, self.rejects = True, [], 0
                    self.last_vis = t
                    if visual is not None:  # görsel poza göre yumuşak geçiş
                        Rv = cv2.Rodrigues(np.asarray(visual[0], float).reshape(3, 1))[0].T
                        Cv = -Rv @ np.asarray(visual[1], float).reshape(3)
                        self.blend_from, self.blend_left = (Rv, Cv), self.blend_frames
                    self.log(f"[anchor] çapa kilitlendi: psi={math.degrees(self.psi):.1f}° t=({self.t[0]:.2f},{self.t[1]:.2f},{self.t[2]:.2f})")
                else:
                    self.state = "locking"
            else:
                if self.state != "reset":
                    self.samples = []
                    self.state = "none"
            if not self.locked:
                return None, None, self.state, {**info, "locked": False}
        # kilitli: marker iyiyse çapayı yavaşça düzelt
        if good:
            dpsi, dt3 = wrap(psi_o - self.psi), t_o - self.t
            if abs(dpsi) > self.max_psi or np.linalg.norm(dt3) > self.max_pos:
                self.rejects += 1
                if self.rejects >= 15:  # tutarlı sapma: çapa yanlış kalmış olabilir, yeniden kilitle
                    self.locked, self.samples, self.rejects = False, [], 0
                    self.state = "reset"
                    self.log("[anchor] marker çapa ile uyuşmuyor: yeniden kilitleniyor")
                    return None, None, self.state, {**info, "locked": False}
            else:
                a = 1 - math.exp(-dt / self.tau)
                self.psi += a * dpsi
                self.t = self.t + a * dt3
                self.rejects = 0
                self.last_vis = t
        age = None if self.last_vis is None else t - self.last_vis
        if age is not None and age > self.max_coast:
            self.state = "lost"
            return None, None, self.state, {**info, "age_vis_s": age}
        R_FC, C = self._pose_out(R_EC, C_E)
        if self.blend_left > 0 and self.blend_from is not None:
            w = self.blend_left / self.blend_frames
            Rf, Cf = self.blend_from
            R_FC = R_FC @ A.exp_so3(w * A.log_so3(R_FC.T @ Rf)[0])
            C = C + w * (Cf - C)
            self.blend_left -= 1
        rv, tv = self._to_cv(R_FC, C)
        self.state = "anchored_vis" if (age is not None and age < 0.3) else "anchored_odo"
        return rv, tv, self.state, {**info, "locked": True, "psi_deg": math.degrees(self.psi), "age_vis_s": age}
