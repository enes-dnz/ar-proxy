"""Renderer arayüzü + sahte (kutu çizen) renderer. Gerçek renderer (Unreal) aynı arayüzü uygular:
draw(img_bgr, rvec, tvec, K, dist, scene) -> img_bgr (yerinde boyar ya da yeni dizi döndürür)."""
import cv2
import numpy as np

import scenefile as sf


class BoxRenderer:
    name = "box"
    # sf.car_points kutu köşeleri: z in (H,-H), x in (-L,L), y in (-W,W) sırasıyla -> indeks = 4*zi + 2*xi + yi
    FACES = [(0, 1, 3, 2), (4, 5, 7, 6), (0, 1, 5, 4), (2, 3, 7, 6), (0, 2, 6, 4), (1, 3, 7, 5)]
    EDGES = [(0, 1), (1, 3), (3, 2), (2, 0), (4, 5), (5, 7), (7, 6), (6, 4), (0, 4), (1, 5), (2, 6), (3, 7)]

    def draw(self, img, rvec, tvec, K, dist, scene):
        box, anc = sf.car_points(scene)
        pr = cv2.projectPoints(box, np.asarray(rvec, float).reshape(3, 1), np.asarray(tvec, float).reshape(3, 1), K, dist)[0].reshape(-1, 2)
        # kameranın arkasındaki köşeler çizimi bozar: hepsi önde değilse çizme
        R = cv2.Rodrigues(np.asarray(rvec, float).reshape(3, 1))[0]
        z = (R @ box.T + np.asarray(tvec, float).reshape(3, 1))[2]
        if (z <= 0.1).any() or not np.isfinite(pr).all() or np.abs(pr).max() > 1e5:
            return img
        ov = img.copy()
        for f in self.FACES:
            cv2.fillConvexPoly(ov, pr[list(f)].astype(np.int32), (60, 60, 230), cv2.LINE_AA)
        img = cv2.addWeighted(ov, 0.45, img, 0.55, 0)
        for a, b in self.EDGES:
            cv2.line(img, tuple(pr[a].astype(int)), tuple(pr[b].astype(int)), (0, 255, 255), 1, cv2.LINE_AA)
        if len(anc):
            pa = cv2.projectPoints(anc, np.asarray(rvec, float).reshape(3, 1), np.asarray(tvec, float).reshape(3, 1), K, dist)[0].reshape(-1, 2)
            for p in pa:
                cv2.circle(img, tuple(p.astype(int)), 3, (0, 255, 0), -1, cv2.LINE_AA)
        return img
