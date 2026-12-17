"""Sentetik drone simülatörü (anchor.py doğrulaması): bilinen montaj + çapa + gürültü + kayma + EKF reset ile Samples üretir."""
import math
from dataclasses import dataclass

import numpy as np

import anchor as A


@dataclass
class Truth:
    conv: A.GimbalConv
    rc: np.ndarray
    lb: np.ndarray
    lg: np.ndarray
    anchors: np.ndarray       # (K,4) psi,tx,ty,tz
    R_FC: np.ndarray          # gerçek kamera duruşu (N,3,3)
    C: np.ndarray             # gerçek kamera merkezi (N,3)


def look_at_R(C, target):
    f = np.asarray(target, float) - C
    f /= np.linalg.norm(f)
    right = np.cross([0, 0, 1.0], f)
    right /= np.linalg.norm(right)
    down = np.cross(f, right)
    return np.stack([right, down, f], 1)


def simulate(T=40.0, hz=25, seed=0, conv=A.GimbalConv(), rc_deg=(1.5, -2.0, 1.0), lb=(0.03, 0.0, -0.05), lg=(0.02, 0.0, 0.03),
             psi_deg=37.0, t=(2.0, -1.0, 0.3), rot_amp_deg=(8, 15, 25), trans_amp=0.6, gimbal_amp_deg=(10, 12, 8),
             att_noise_deg=0.2, pos_noise=0.01, pnp_rot_deg=0.4, pnp_pos=0.02, outliers=0.03,
             drift_psi_deg_s=0.0, drift_pos_cm_sqrt_s=0.0, resets=(), static=False):
    """resets: örnek oranları (0-1) olarak EKF reset anları; her reset'te çapa rastgele (psi, t) sıçrar, segment artar."""
    rng = np.random.default_rng(seed)
    n = int(T * hz)
    ts = np.arange(n) / hz
    rc = np.radians(rc_deg)
    lb, lg = np.asarray(lb, float), np.asarray(lg, float)
    seg = np.zeros(n, int)
    for r in resets:
        seg[int(r * n):] += 1
    K = int(seg.max()) + 1
    anchors = np.zeros((K, 4))
    anchors[0] = [math.radians(psi_deg), *t]
    for k in range(1, K):
        anchors[k] = [anchors[0, 0] + rng.uniform(-0.6, 0.6), *(np.asarray(t) + rng.uniform(-0.8, 0.8, 3))]

    # gerçek kamera yolu (saha çerçevesi): hedefe bakan, ±rot_amp dönen, ±trans_amp giden el hareketi
    base = np.array([-6.0, 0.0, -1.5])
    ra = np.radians(rot_amp_deg) * (0.0 if static else 1.0)
    C = np.empty((n, 3))
    R_FC = np.empty((n, 3, 3))
    for i, tt in enumerate(ts):
        d = np.array([math.sin(0.31 * tt), math.sin(0.23 * tt + 1), 0.5 * math.sin(0.17 * tt + 2)]) * trans_amp * (0.0 if static else 1.0)
        C[i] = base + d
        R0 = look_at_R(C[i], [0, 0, -1.0])
        w = np.array([ra[0] * math.sin(0.41 * tt + 0.3), ra[1] * math.sin(0.27 * tt + 1.1), ra[2] * math.sin(0.19 * tt + 2.0)])
        R_FC[i] = R0 @ A.exp_so3(w)
    R_EB_n, p_E_n, g = telemetry_from_camera(R_FC, C, ts, seg, anchors, conv, rc, lb, lg, rng, gimbal_amp_deg, drift_psi_deg_s, drift_pos_cm_sqrt_s,
                                             att_noise_deg, pos_noise, hz)
    # PnP ölçümü (marker): gürültü + aykırı değerler
    R_obs = np.stack([R_FC[i] @ A.exp_so3(rng.normal(0, math.radians(pnp_rot_deg), 3)) for i in range(n)])
    C_obs = C + rng.normal(0, pnp_pos, (n, 3))
    bad = rng.random(n) < outliers
    for i in np.where(bad)[0]:
        R_obs[i] = R_obs[i] @ A.exp_so3(rng.normal(0, math.radians(15), 3))
        C_obs[i] += rng.normal(0, 0.5, 3)
    S = A.Samples(ts, R_obs, C_obs, np.full(n, math.radians(pnp_rot_deg)), np.full(n, pnp_pos), R_EB_n, p_E_n, g, seg)
    return S, Truth(conv, rc, lb, lg, anchors, R_FC, C)


def telemetry_from_camera(R_FC, C, ts, seg, anchors, conv, rc, lb, lg, rng, gimbal_amp_deg=(10, 12, 8), drift_psi_deg_s=0.0, drift_pos_cm_sqrt_s=0.0,
                          att_noise_deg=0.2, pos_noise=0.01, hz=25):
    """Gerçek kamera yolundan (saha) drone'un EKF telemetrisini (duruş, konum, gimbal) üretir: simülasyonun ters yönü."""
    n = len(ts)
    g = np.stack([gimbal_amp_deg[0] * np.sin(0.3 * ts), -20 + gimbal_amp_deg[1] * np.sin(0.17 * ts + 1), gimbal_amp_deg[2] * np.sin(0.23 * ts + 2)], 1)
    R_BG = conv.matrices(g)
    R_mount = A.R_GC0 @ A.exp_so3(rc)
    psi_t = anchors[seg, 0] + np.radians(drift_psi_deg_s) * ts
    pos_drift = np.cumsum(rng.normal(0, drift_pos_cm_sqrt_s / 100 / math.sqrt(hz), (n, 3)), axis=0)
    R_FE = np.stack([A.Rz(p) for p in psi_t])
    t_seg = anchors[seg, 1:4]
    R_BC = R_BG @ R_mount
    R_EB = np.einsum("nji,njk->nik", R_FE, R_FC) @ np.swapaxes(R_BC, 1, 2)
    lever = lb[None] + np.einsum("nij,j->ni", R_BG, lg)
    p_E = np.einsum("nji,nj->ni", R_FE, C - t_seg) - np.einsum("nij,nj->ni", R_EB, lever) + pos_drift
    R_EB_n = np.stack([R_EB[i] @ A.exp_so3(rng.normal(0, math.radians(att_noise_deg), 3)) for i in range(n)])
    p_E_n = p_E + rng.normal(0, pos_noise, (n, 3))
    return R_EB_n, p_E_n, g
