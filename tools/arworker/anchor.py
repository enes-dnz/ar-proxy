"""Dünyaya çapalama çekirdeği (docs/ANCHOR.md): drone odometrisi (EKF duruşu + konumu + gimbal) ile marker pozu arasındaki sabit ilişkiyi kestirir.

Çerçeveler: F saha (scene.json, NED benzeri, yer çekimine hizalı), E drone EKF yerel NED'i, B gövde FRD, G gimbal, C kamera (OpenCV: x sağ, y aşağı, z ileri).
R_ab: b koordinatlarını a'ya çeviren dönüş (sütunlar = b eksenlerinin a'daki yönü).

İleri model (kamera -> saha):
    R_FC = Rz(psi) · R_EB(q) · R_BG(gimbal) · R_GC0 · Exp(rc)
    C_F  = Rz(psi) · (p_E + R_EB · (l_b + R_BG · l_g)) + t
psi, t: ÇAPA (saha çerçevesinin EKF çerçevesine göre yeri; yer çekimi hizalı varsayımı: yalnızca yaw). EKF reset olunca yeni çapa gerekir (segment).
rc, l_b, l_g: MONTAJ (kameranın gimbale, gimbalın gövdeye göre sabit duruşu/konumu); drone başına bir kez kestirilir.
Gözlem: marker PnP (saha -> kamera: x_c = R x_f + t_cv) -> R_FC_obs = R^T, C_obs = -R^T t_cv.
"""
import math
from dataclasses import dataclass, field

import numpy as np

# kamera eksenlerinin gimbal çerçevesindeki yönü: x_c = G y (sağ), y_c = G z (aşağı), z_c = G x (ileri)
R_GC0 = np.array([[0.0, 0.0, 1.0], [1.0, 0.0, 0.0], [0.0, 1.0, 0.0]])


# --------------------------------------------------------------------------------------------- SO(3) yardımcıları
def Rx(a):
    c, s = math.cos(a), math.sin(a)
    return np.array([[1, 0, 0], [0, c, -s], [0, s, c]])


def Ry(a):
    c, s = math.cos(a), math.sin(a)
    return np.array([[c, 0, s], [0, 1, 0], [-s, 0, c]])


def Rz(a):
    c, s = math.cos(a), math.sin(a)
    return np.array([[c, -s, 0], [s, c, 0], [0, 0, 1]])


def exp_so3(v):
    th = float(np.linalg.norm(v))
    if th < 1e-12:
        return np.eye(3) + skew(v)
    k = np.asarray(v, float) / th
    K = skew(k)
    return np.eye(3) + math.sin(th) * K + (1 - math.cos(th)) * (K @ K)


def skew(v):
    return np.array([[0, -v[2], v[1]], [v[2], 0, -v[0]], [-v[1], v[0], 0]])


def log_so3(R):
    """(N,3,3) -> (N,3) dönme vektörü."""
    R = np.asarray(R, float)
    if R.ndim == 2:
        R = R[None]
    c = np.clip((np.trace(R, axis1=1, axis2=2) - 1) / 2, -1, 1)
    ang = np.arccos(c)
    v = np.stack([R[:, 2, 1] - R[:, 1, 2], R[:, 0, 2] - R[:, 2, 0], R[:, 1, 0] - R[:, 0, 1]], 1) / 2
    s = np.sin(ang)
    k = np.where(s > 1e-7, ang / np.maximum(s, 1e-12), 1.0)
    return v * k[:, None]


def quat_to_R(q):
    """(N,4) [w,x,y,z] (gövde FRD -> NED) -> (N,3,3)."""
    q = np.asarray(q, float)
    q = q / np.linalg.norm(q, axis=1, keepdims=True)
    w, x, y, z = q.T
    R = np.empty((len(q), 3, 3))
    R[:, 0, 0] = 1 - 2 * (y * y + z * z)
    R[:, 0, 1] = 2 * (x * y - z * w)
    R[:, 0, 2] = 2 * (x * z + y * w)
    R[:, 1, 0] = 2 * (x * y + z * w)
    R[:, 1, 1] = 1 - 2 * (x * x + z * z)
    R[:, 1, 2] = 2 * (y * z - x * w)
    R[:, 2, 0] = 2 * (x * z - y * w)
    R[:, 2, 1] = 2 * (y * z + x * w)
    R[:, 2, 2] = 1 - 2 * (x * x + y * y)
    return R


def R_to_quat(R):
    """(3,3) -> [w,x,y,z] (testler için)."""
    t = np.trace(R)
    if t > 0:
        s = math.sqrt(t + 1) * 2
        q = [0.25 * s, (R[2, 1] - R[1, 2]) / s, (R[0, 2] - R[2, 0]) / s, (R[1, 0] - R[0, 1]) / s]
    elif R[0, 0] > R[1, 1] and R[0, 0] > R[2, 2]:
        s = math.sqrt(1 + R[0, 0] - R[1, 1] - R[2, 2]) * 2
        q = [(R[2, 1] - R[1, 2]) / s, 0.25 * s, (R[0, 1] + R[1, 0]) / s, (R[0, 2] + R[2, 0]) / s]
    elif R[1, 1] > R[2, 2]:
        s = math.sqrt(1 + R[1, 1] - R[0, 0] - R[2, 2]) * 2
        q = [(R[0, 2] - R[2, 0]) / s, (R[0, 1] + R[1, 0]) / s, 0.25 * s, (R[1, 2] + R[2, 1]) / s]
    else:
        s = math.sqrt(1 + R[2, 2] - R[0, 0] - R[1, 1]) * 2
        q = [(R[1, 0] - R[0, 1]) / s, (R[0, 2] + R[2, 0]) / s, (R[1, 2] + R[2, 1]) / s, 0.25 * s]
    q = np.array(q)
    return q / np.linalg.norm(q)


# --------------------------------------------------------------------------------------------- gimbal kuralı
@dataclass(frozen=True)
class GimbalConv:
    """Gimbal mil açılarından R_BG: sıra ('zyx' = Rz(yaw)Ry(pitch)Rx(roll), 'xyz' = Rx(roll)Ry(pitch)Rz(yaw)) ve işaretler."""
    order: str = "zyx"
    sr: int = 1
    sp: int = 1
    sy: int = 1

    def matrices(self, g_deg):
        g = np.radians(np.asarray(g_deg, float))
        out = np.empty((len(g), 3, 3))
        for i, (r, p, y) in enumerate(g):
            r, p, y = self.sr * r, self.sp * p, self.sy * y
            out[i] = Rz(y) @ Ry(p) @ Rx(r) if self.order == "zyx" else Rx(r) @ Ry(p) @ Rz(y)
        return out

    def key(self):
        return f"{self.order}{'+' if self.sr > 0 else '-'}r{'+' if self.sp > 0 else '-'}p{'+' if self.sy > 0 else '-'}y"


ALL_CONVENTIONS = [GimbalConv(o, a, b, c) for o in ("zyx", "xyz") for a in (1, -1) for b in (1, -1) for c in (1, -1)]


# --------------------------------------------------------------------------------------------- veri
@dataclass
class Samples:
    """Kare başına eşlenmiş gözlem + telemetri (hepsi (N,...) dizileri). Bütün konumlar metre, zaman saniye."""
    t: np.ndarray            # (N,)
    R_obs: np.ndarray        # (N,3,3) R_FC (kamera -> saha), marker PnP
    C_obs: np.ndarray        # (N,3) kamera merkezi, saha
    sig_r: np.ndarray        # (N,) rad
    sig_p: np.ndarray        # (N,) m
    R_EB: np.ndarray         # (N,3,3) gövde -> EKF NED (skew düzeltmeli)
    p_E: np.ndarray          # (N,3) EKF yerel konum
    gimbal_deg: np.ndarray   # (N,3) roll, pitch, yaw
    seg: np.ndarray          # (N,) EKF reset segmenti (0..K-1)
    extra: dict = field(default_factory=dict)

    def __len__(self):
        return len(self.t)

    def bg(self, conv):
        """R_BG (N,3,3): kural başına bir kez hesaplanır (çözücü binlerce kez çağırır)."""
        cache = self.extra.setdefault("_bg", {})
        k = conv.key()
        if k not in cache:
            cache[k] = conv.matrices(self.gimbal_deg)
        return cache[k]

    def subset(self, idx):
        idx = np.asarray(idx)
        return Samples(self.t[idx], self.R_obs[idx], self.C_obs[idx], self.sig_r[idx], self.sig_p[idx], self.R_EB[idx], self.p_E[idx],
                       self.gimbal_deg[idx], self.seg[idx],
                       {k: (v[idx] if isinstance(v, np.ndarray) and len(v) == len(self) else v) for k, v in self.extra.items() if k != "_bg"})


def sigmas_from_pnp(reproj_px, ntags, base_rot_deg=0.35, base_pos_m=0.03):
    f = (1 + np.asarray(reproj_px, float) / 2) * np.sqrt(3.0 / np.maximum(np.asarray(ntags, float), 1))
    return np.radians(base_rot_deg) * f, base_pos_m * f


# --------------------------------------------------------------------------------------------- model + çözücü
N_MOUNT = 9  # rc(3) l_b(3) l_g(3)


def unpack(theta, K):
    mount = theta[:N_MOUNT]
    anchors = theta[N_MOUNT:].reshape(K, 4)  # psi, tx, ty, tz
    return mount, anchors


def predict(theta, S: Samples, conv: GimbalConv, K: int):
    mount, anchors = unpack(theta, K)
    rc, lb, lg = mount[0:3], mount[3:6], mount[6:9]
    R_BG = S.bg(conv)
    R_mount = R_GC0 @ exp_so3(rc)
    psi = anchors[S.seg, 0]
    t = anchors[S.seg, 1:4]
    c, s = np.cos(psi), np.sin(psi)
    Rz_all = np.zeros((len(S), 3, 3))
    Rz_all[:, 0, 0], Rz_all[:, 0, 1], Rz_all[:, 1, 0], Rz_all[:, 1, 1], Rz_all[:, 2, 2] = c, -s, s, c, 1.0
    R_FC = Rz_all @ S.R_EB @ R_BG @ R_mount
    lever = lb[None, :] + np.einsum("nij,j->ni", R_BG, lg)
    C = np.einsum("nij,nj->ni", Rz_all, S.p_E + np.einsum("nij,nj->ni", S.R_EB, lever)) + t
    return R_FC, C


@dataclass
class Priors:
    rc_deg: float = 4.0     # montaj dönüş düzeltmesi önsel sapması
    lever_m: float = 0.12   # kaldıraç kolları


def residuals(theta, S, conv, K, pri: Priors, w=None, fix_mount=None):
    if fix_mount is not None:
        theta = np.concatenate([fix_mount, theta])
    R_FC, C = predict(theta, S, conv, K)
    rot = log_so3(np.einsum("nji,njk->nik", R_FC, S.R_obs)) / S.sig_r[:, None]  # R_pred^T R_obs
    pos = (S.C_obs - C) / S.sig_p[:, None]
    r = np.concatenate([rot, pos], 1)  # (N,6)
    if w is not None:
        r = r * np.sqrt(w)[:, None]
    mount = theta[:N_MOUNT]
    prior = np.concatenate([mount[0:3] / math.radians(pri.rc_deg), mount[3:9] / pri.lever_m])
    return np.concatenate([r.ravel(), prior])


def _jac(fun, x, f0, eps=1e-6):
    J = np.empty((len(f0), len(x)))
    for i in range(len(x)):
        d = np.zeros_like(x)
        d[i] = eps
        J[:, i] = (fun(x + d) - f0) / eps
    return J


@dataclass
class Fit:
    theta: np.ndarray
    K: int
    conv: GimbalConv
    cost: float
    rms_rot_deg: float
    rms_pos_cm: float
    cov_diag: np.ndarray
    iters: int
    inlier_frac: float

    @property
    def mount(self):
        return self.theta[:N_MOUNT]

    @property
    def anchors(self):
        return self.theta[N_MOUNT:].reshape(self.K, 4)


def init_anchors(S: Samples, conv: GimbalConv, K: int):
    """Montaj = 0 varsayımıyla her segment için psi (tarama) ve t."""
    out = np.zeros((K, 4))
    R_BG = S.bg(conv)
    for k in range(K):
        idx = np.where(S.seg == k)[0]
        if len(idx) == 0:
            continue
        sub = idx[:: max(1, len(idx) // 60)]
        base = S.R_EB[sub] @ R_BG[sub] @ R_GC0
        best = (1e9, 0.0)
        for psi in np.radians(np.arange(0, 360, 5)):
            Rf = Rz(psi) @ base
            err = np.median(np.abs(log_so3(np.einsum("nji,njk->nik", Rf, S.R_obs[sub]))).sum(1))
            if err < best[0]:
                best = (err, psi)
        psi = best[1]
        t = np.median(S.C_obs[sub] - (Rz(psi) @ S.p_E[sub].T).T, axis=0)
        out[k] = [psi, *t]
    return out


def fit(S: Samples, conv: GimbalConv = GimbalConv(), pri: Priors = Priors(), mount0=None, fix_mount=None, max_iter=60, huber=2.5):
    """Sağlam (Huber IRLS) Levenberg-Marquardt. fix_mount verilirse yalnızca çapalar (psi,t) kestirilir."""
    K = int(S.seg.max()) + 1
    anchors0 = init_anchors(S, conv, K)
    free_mount = fix_mount is None
    m0 = np.zeros(N_MOUNT) if mount0 is None else np.asarray(mount0, float)
    x = np.concatenate([m0 if free_mount else [], anchors0.ravel()])
    w = np.ones(len(S))
    lam = 1e-2

    def f_of(x_, w_):
        return residuals(x_, S, conv, K, pri, w_, None if free_mount else fix_mount)

    f0 = f_of(x, w)
    cost = float(f0 @ f0)
    it = 0
    for it in range(1, max_iter + 1):
        J = _jac(lambda z: f_of(z, w), x, f0)
        A, g = J.T @ J, J.T @ f0
        step_ok = False
        for _ in range(8):
            try:
                dx = -np.linalg.solve(A + lam * np.diag(np.maximum(np.diag(A), 1e-9)), g)
            except np.linalg.LinAlgError:
                lam *= 10
                continue
            f1 = f_of(x + dx, w)
            c1 = float(f1 @ f1)
            if c1 < cost:
                x, f0, cost, lam, step_ok = x + dx, f1, c1, max(lam / 3, 1e-9), True
                break
            lam *= 4
        # IRLS ağırlıkları (Huber, 6'lı kare artığının normu)
        full = np.concatenate([x[:0], x]) if free_mount else np.concatenate([fix_mount, x])
        R_FC, C = predict(full, S, conv, K)
        r6 = np.concatenate([log_so3(np.einsum("nji,njk->nik", R_FC, S.R_obs)) / S.sig_r[:, None], (S.C_obs - C) / S.sig_p[:, None]], 1)
        nrm = np.linalg.norm(r6, axis=1) / math.sqrt(6)
        w_new = np.where(nrm <= huber, 1.0, huber / np.maximum(nrm, 1e-9))
        f0 = f_of(x, w_new)
        new_cost = float(f0 @ f0)
        done = (not step_ok and np.allclose(w, w_new, atol=1e-3)) or (abs(cost - new_cost) < 1e-9 * max(cost, 1.0) and np.allclose(w, w_new, atol=1e-3))
        w, cost = w_new, new_cost
        if done:
            break
    theta = x if free_mount else np.concatenate([fix_mount, x])
    R_FC, C = predict(theta, S, conv, K)
    rot = np.degrees(np.linalg.norm(log_so3(np.einsum("nji,njk->nik", R_FC, S.R_obs)), axis=1))
    pos = np.linalg.norm(S.C_obs - C, axis=1) * 100
    inl = w > 0.99
    J = _jac(lambda z: f_of(z, w), x, f0)
    try:
        dof = max(len(f0) - len(x), 1)
        cov = np.linalg.inv(J.T @ J + 1e-12 * np.eye(len(x))) * (cost / dof)
        cd = np.sqrt(np.maximum(np.diag(cov), 0))
    except np.linalg.LinAlgError:
        cd = np.full(len(x), np.nan)
    return Fit(theta, K, conv, cost, float(np.sqrt(np.mean(rot[inl] ** 2))) if inl.any() else float("nan"),
               float(np.sqrt(np.mean(pos[inl] ** 2))) if inl.any() else float("nan"), cd, it, float(inl.mean()))


def fit_conventions(S: Samples, conventions=None, pri: Priors = Priors()):
    """Gimbal işaret/sıra kuralını veriden seç. Gimbal hareket etmediyse kurallar ayırt edilemez (rapor bunu söyler)."""
    conventions = conventions or ALL_CONVENTIONS
    fits = sorted((fit(S, c, pri) for c in conventions), key=lambda f: f.cost)
    g_span = float(np.ptp(S.gimbal_deg, axis=0).max()) if len(S) else 0.0
    ambiguous = g_span < 3.0 or (len(fits) > 1 and fits[1].cost < fits[0].cost * 1.05)
    return fits, g_span, ambiguous


# --------------------------------------------------------------------------------------------- raporlama
def rotation_diversity(S: Samples, conv: GimbalConv):
    """Kamera duruşunun (odometriden) çeşitliliği: dönme vektörlerinin tekil değerleri (derece). İkincisi küçükse montaj belirsiz."""
    R = S.R_EB @ S.bg(conv)
    mean = R[0]
    v = np.degrees(log_so3(np.einsum("ji,njk->nik", mean, R)))
    sv = np.linalg.svd(v - v.mean(0), compute_uv=False) / math.sqrt(max(len(v), 1))
    return sv


def coast_eval(S: Samples, fit_: Fit, horizons=(2, 5, 10, 20), anchor_s=3.0, step_s=5.0, dist_m=5.0, f_px=370.0):
    """'Marker yok' benzetimi: her pencerenin ilk anchor_s saniyesinde çapayı kestir (montaj sabit), sonra yalnızca odometriyle tahmin et;
    gerçek (marker) poza göre hata. Dönüş: ufuk -> {n, rot_deg_p50/p95, pos_cm_p50/p95, car_px_p95 (araç kayması ≈ f·(dönme + konum/uzaklık))}."""
    out = {h: {"rot": [], "pos": []} for h in horizons}
    for k in range(fit_.K):
        idx = np.where(S.seg == k)[0]
        if len(idx) < 10:
            continue
        t0s = np.arange(S.t[idx[0]], S.t[idx[-1]] - min(horizons), step_s)
        for t0 in t0s:
            win = idx[(S.t[idx] >= t0) & (S.t[idx] < t0 + anchor_s)]
            if len(win) < 8:
                continue
            sub = S.subset(win)
            sub.seg = np.zeros(len(sub), int)
            fa = fit(sub, fit_.conv, fix_mount=fit_.mount, max_iter=25)
            fut = idx[(S.t[idx] >= t0 + anchor_s) & (S.t[idx] <= t0 + anchor_s + max(horizons))]
            if len(fut) == 0:
                continue
            Sf = S.subset(fut)
            Sf.seg = np.zeros(len(Sf), int)
            R_FC, C = predict(np.concatenate([fit_.mount, fa.anchors.ravel()]), Sf, fit_.conv, 1)
            rot = np.degrees(np.linalg.norm(log_so3(np.einsum("nji,njk->nik", R_FC, Sf.R_obs)), axis=1))
            pos = np.linalg.norm(Sf.C_obs - C, axis=1) * 100
            since = Sf.t - (t0 + anchor_s)
            for h in horizons:
                m = (since > h - 0.5) & (since <= h + 0.5)
                out[h]["rot"] += rot[m].tolist()
                out[h]["pos"] += pos[m].tolist()
    res = {}
    for h, d in out.items():
        if not d["rot"]:
            continue
        r, p = np.array(d["rot"]), np.array(d["pos"])
        car = f_px * (np.radians(r) + (p / 100) / dist_m)
        res[h] = {"n": len(r), "rot_deg_p50": float(np.percentile(r, 50)), "rot_deg_p95": float(np.percentile(r, 95)),
                  "pos_cm_p50": float(np.percentile(p, 50)), "pos_cm_p95": float(np.percentile(p, 95)), "car_px_p95": float(np.percentile(car, 95))}
    return res


def report(fit_: Fit, S: Samples, fits=None, g_span=None, ambiguous=None, coast=None):
    """İnsan okur rapor (Türkçe) + sözlük."""
    m = fit_.mount
    cd = fit_.cov_diag
    sv = rotation_diversity(S, fit_.conv)
    lines = []
    lines.append(f"örnek: {len(S)}  segment (EKF reset): {fit_.K}  süre: {S.t[-1] - S.t[0]:.1f} s  sağlam örnek oranı: {fit_.inlier_frac:.0%}")
    lines.append(f"gimbal kuralı: {fit_.conv.key()}" + (f"  (gimbal hareketi {g_span:.1f}°: kurallar AYIRT EDİLEMEZ olabilir)" if ambiguous else ""))
    lines.append(f"montaj dönüş düzeltmesi rc (derece): {np.degrees(m[:3]).round(2).tolist()}  ±{np.degrees(cd[:3]).round(2).tolist()}")
    lines.append(f"kaldıraç l_b (cm): {(m[3:6] * 100).round(1).tolist()}  l_g (cm): {(m[6:9] * 100).round(1).tolist()}")
    for k, a in enumerate(fit_.anchors):
        lines.append(f"çapa[{k}]: psi={math.degrees(a[0]):.1f}°  t=({a[1]:.2f}, {a[2]:.2f}, {a[3]:.2f}) m")
    lines.append(f"artık (sağlam örnekler): dönüş RMS {fit_.rms_rot_deg:.2f}°  konum RMS {fit_.rms_pos_cm:.1f} cm")
    lines.append(f"duruş çeşitliliği (tekil değerler, derece): {sv.round(1).tolist()}" + ("  <- YETERSİZ: drone'u her eksende ±20° çevir" if sv[1] < 6 else ""))
    if coast:
        lines.append("marker yokken (yalnızca odometri) hata, çapa sonrası:")
        for h, c in coast.items():
            lines.append(f"  {h:>3} sn: dönüş p50 {c['rot_deg_p50']:.2f}° p95 {c['rot_deg_p95']:.2f}°  konum p50 {c['pos_cm_p50']:.1f} cm p95 {c['pos_cm_p95']:.1f} cm  => araç kayması p95 ≈ {c['car_px_p95']:.0f} px (5 m)  [n={c['n']}]")
    verdict, why = verdict_of(fit_, sv, coast)
    lines.append(f"KARAR: {verdict} ({why})")
    return "\n".join(lines), {"verdict": verdict, "why": why, "rms_rot_deg": fit_.rms_rot_deg, "rms_pos_cm": fit_.rms_pos_cm, "svd": sv.tolist()}


def verdict_of(fit_, sv, coast):
    if sv[1] < 6:
        return "YETERSİZ_VERİ", "duruş çeşitliliği az; montaj güvenilir kestirilemez"
    if fit_.rms_rot_deg > 2.0 or fit_.rms_pos_cm > 15:
        return "ZAYIF", f"odometri ile marker pozu uyuşmuyor (dönüş {fit_.rms_rot_deg:.1f}°, konum {fit_.rms_pos_cm:.0f} cm): gimbal kuralı/montaj/EKF kalitesi"
    if coast and 10 in coast and coast[10]["car_px_p95"] > 40:
        return "SINIRLI", f"10 sn marker yokken araç kayması p95 {coast[10]['car_px_p95']:.0f} px: kısa süreli marker kaybı için uygun, uzun uçuşta marker ile düzeltme şart"
    return "KULLANILABİLİR", "çapalama canlı kaynaştırma için uygun görünüyor"


def theta_to_json(f_: Fit):
    return {"gimbal_conv": {"order": f_.conv.order, "sr": f_.conv.sr, "sp": f_.conv.sp, "sy": f_.conv.sy},
            "rc_rotvec_rad": f_.mount[:3].tolist(), "lever_body_m": f_.mount[3:6].tolist(), "lever_gimbal_m": f_.mount[6:9].tolist()}
