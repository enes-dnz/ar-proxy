"""Kamera poz filtresi (P2). Ham tag PnP pozu kare kare titrer (sentetikte ~5 px RMS araç hatası); araç sabit
durmalı. Konum: eksen başına sabit-hız Kalman (ölçüm gürültüsü reproj/tag sayısına göre ölçeklenir).
Dönüş: açısal hızlı α-β filtresi (sabit α'lı SLERP hareketli kamerayı geriden izler: sentetik testte ~13 px bias yaptı). Güven kapısı: yüksek reproj ya da fiziksel olmayan sıçrama
(koplanar tag'lerde ikili poz belirsizliği) reddedilir; art arda reddedilirse filtre ölçümle yeniden başlar.
Tespit yokken son poz kısa süre (hold_s) hız tahminiyle tutulur, sonra poz geçersiz olur (araç çizilmez)."""
import math

import cv2
import numpy as np


def rodrigues(v):
    return cv2.Rodrigues(np.asarray(v, float).reshape(3, 1))[0]


def rotvec(R):
    return cv2.Rodrigues(R)[0].ravel()


class PoseFilter:
    def __init__(self, accel_sigma=3.0, base_pos_sigma=0.03, max_reproj=6.0, max_jump_m=0.6,
                 max_jump_deg=15.0, reject_reset=8, hold_s=1.0, rot_alpha=0.6):
        self.q_acc, self.base_sigma = accel_sigma, base_pos_sigma
        self.max_reproj, self.max_jump_m, self.max_jump_deg = max_reproj, max_jump_m, max_jump_deg
        self.reject_reset, self.hold_s, self.rot_alpha = reject_reset, hold_s, rot_alpha
        self.reset()

    def reset(self):
        self.x = None            # (3,2): [konum, hız] eksen başına
        self.P = None            # (3,2,2)
        self.R = None            # saha -> kamera dönüşü (3x3)
        self.w = np.zeros(3)     # açısal hız (kamera çerçevesinde değil, dünya tarafında sol çarpım): rad/s
        self.t = None
        self.last_meas_t = None
        self.rejects = 0

    @staticmethod
    def _cam_center(rv, tv):
        R = cv2.Rodrigues(np.asarray(rv, float).reshape(3, 1))[0]
        return (-R.T @ np.asarray(tv, float).reshape(3, 1)).ravel()

    def _predict(self, t):
        dt = 0.04 if self.t is None else min(max(t - self.t, 0.005), 0.25)
        F = np.array([[1, dt], [0, 1]])
        Q = self.q_acc ** 2 * np.array([[dt ** 4 / 4, dt ** 3 / 2], [dt ** 3 / 2, dt ** 2]])
        for i in range(3):
            self.x[i] = F @ self.x[i]
            self.P[i] = F @ self.P[i] @ F.T + Q
        self.R = rodrigues(self.w * dt) @ self.R
        self.t = t
        self._dt = dt

    def update(self, t, meas):
        """t: saniye (monoton). meas: (rvec, tvec, reproj_px, n_tags) ya da None.
        Dönüş: (rvec, tvec, state) state: 'meas' | 'held' | 'rejected' | 'none'; poz yoksa (None, None, 'none')."""
        if self.x is not None:
            self._predict(t)
        if meas is not None:
            rv, tv, rp, ntag = meas
            c = self._cam_center(rv, tv)
            Rm = rodrigues(rv)
            if self.x is None:
                self._init(t, c, Rm)
                return self._out('meas')
            innov = rotvec(Rm @ self.R.T)  # ölçüm ile tahmin arası dönüş farkı (rotasyon vektörü)
            ok = rp <= self.max_reproj
            if ok:
                ok = (np.linalg.norm(c - self.x[:, 0]) <= self.max_jump_m
                      and math.degrees(np.linalg.norm(innov)) <= self.max_jump_deg)
            if ok:
                self.rejects = 0
                self.last_meas_t = t
                sigma = float(np.clip(self.base_sigma * (1 + rp / 2) * math.sqrt(3.0 / max(ntag, 1)), 0.01, 0.5))
                for i in range(3):
                    P, x = self.P[i], self.x[i]
                    S = P[0, 0] + sigma ** 2
                    K = P[:, 0] / S
                    x += K * (c[i] - x[0])
                    self.P[i] = (np.eye(2) - np.outer(K, [1, 0])) @ P
                a = float(np.clip(self.rot_alpha / (1 + rp / 2), 0.08, 0.7))
                b = a * a / (2 - a)  # kritik sönümlü α-β
                self.R = rodrigues(a * innov) @ self.R
                self.w = self.w + b * innov / max(self._dt, 1e-3)
                return self._out('meas')
            self.rejects += 1
            if self.rejects >= self.reject_reset:  # filtre yanlış yerde kalmış olabilir: ölçümle yeniden başla
                self._init(t, c, Rm)
                return self._out('meas')
            return self._out('rejected') if self._fresh(t) else (None, None, 'none')
        if self.x is None:
            return None, None, 'none'
        return self._out('held') if self._fresh(t) else (None, None, 'none')

    def _fresh(self, t):
        return self.last_meas_t is not None and (t - self.last_meas_t) <= self.hold_s

    def _init(self, t, c, Rm):
        self.x = np.stack([c, np.zeros(3)], 1)
        self.P = np.array([np.diag([0.05 ** 2, 1.0]) for _ in range(3)])
        self.R, self.w = Rm, np.zeros(3)
        self.t, self.last_meas_t, self.rejects, self._dt = t, t, 0, 0.04

    def _out(self, state):
        c = self.x[:, 0]
        rv = rotvec(self.R)
        tv = (-self.R @ c.reshape(3, 1)).ravel()
        return rv, tv, state
