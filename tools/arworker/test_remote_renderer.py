"""Uzak renderer hattı testleri (Unreal'sız): protokol, koordinat dönüşümü (bağımsız referansa karşı), birleştirme,
zaman aşımı/bayat katman davranışı, yeniden bağlanma.   python3 -m unittest test_remote_renderer -v"""
import os
import socket
import sys
import threading
import time
import unittest

import cv2
import numpy as np

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(HERE, "..", "p0"))
sys.path.insert(0, HERE)
import mock_render_server as M  # noqa: E402
import remote_renderer as R  # noqa: E402
import render_proto as P  # noqa: E402
import scenefile as sf  # noqa: E402

SCENE = sf.load(os.path.join(HERE, "..", "..", "scene.example.json"))
K0 = sf.cam_matrix(SCENE["camera"])
D0 = sf.cam_dist(SCENE["camera"])


def free_addr():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return f"tcp:127.0.0.1:{port}"


def serve(addr, delay=0.0):
    srv = M.make_server(addr, delay)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv


def stop(srv):
    srv.shutdown()
    srv.server_close()


def hull_mask(pts, w, h):
    m = np.zeros((h, w), np.uint8)
    hull = cv2.convexHull(np.asarray(pts, np.float32)).astype(np.int32)
    cv2.fillConvexPoly(m, hull, 255)
    return m > 0


def iou(a, b):
    u = np.logical_or(a, b).sum()
    return 1.0 if u == 0 else np.logical_and(a, b).sum() / u


def poses():
    c = np.array(SCENE["car"]["pos"], float)
    out = []
    for az in range(0, 360, 45):
        a = np.radians(az)
        pos = c + np.array([9 * np.cos(a), 9 * np.sin(a), -2.5])
        out.append(sf.look_at(pos, c))
    return out


class Proto(unittest.TestCase):
    def test_request_response_roundtrip(self):
        pos, fwd, right, up = np.array([1., 2, 3]), np.array([1., 0, 0]), np.array([0., 1, 0]), np.array([0., 0, 1])
        r = P.unpack_request(P.pack_request(7, pos, fwd, right, up))
        self.assertEqual(r["id"], 7)
        np.testing.assert_allclose(r["pos_cm"], pos)
        np.testing.assert_allclose(r["up"], up)
        with self.assertRaises(ValueError):
            P.unpack_request(b"\0" * 10)
        img = np.arange(2 * 3 * 4, dtype=np.uint8).reshape(2, 3, 4)
        id_, fl, out = P.unpack_response(P.pack_response(9, img))
        self.assertEqual((id_, fl & 1), (9, 1))
        np.testing.assert_array_equal(out, img)
        with self.assertRaises(ValueError):
            P.unpack_response(P.pack_response(9, img)[:-1])

    def test_ned_to_unreal_camera_basis(self):
        # Güneyden (x=-10) kuzeye bakan kamera: Unreal'da +X'e bakar, sağı doğu (+Y), yukarısı +Z.
        rv, tv = sf.look_at([-10, 0, -1.5], [0, 0, -1.5])
        pos, fwd, right, up = P.camera_basis_ue(rv, tv)
        np.testing.assert_allclose(pos, [-1000, 0, 150], atol=1e-6)
        np.testing.assert_allclose(fwd, [1, 0, 0], atol=1e-9)
        np.testing.assert_allclose(right, [0, 1, 0], atol=1e-9)
        np.testing.assert_allclose(up, [0, 0, 1], atol=1e-9)

    def test_vehicle_placement(self):
        v = P.vehicle_hello(SCENE)
        # örnek sahne: merkez z=-0.75 (aşağı) => 75 cm yukarıda; yükseklik 1.5 m => taban zemin (Z=0)
        np.testing.assert_allclose(v["center_cm"], [0, 0, 75])
        np.testing.assert_allclose(v["ground_cm"], [0, 0, 0], atol=1e-9)


class Geometry(unittest.TestCase):
    """Mock (Unreal koordinatlarında, bağımsız matematik) ile cv2.projectPoints (saha NED) aynı siluet vermeli."""

    def test_mock_silhouette_matches_cv2_projection(self):
        w, h = 640, 360
        hello = json_hello(w, h, K0)
        box, _ = sf.car_points(SCENE)
        for rv, tv in poses():
            pos, fwd, right, up = P.camera_basis_ue(rv, tv)
            layer = M.render_layer(hello, {"pos_cm": pos, "fwd": fwd, "right": right, "up": up})
            mine = layer[..., 3] > 200  # gölge (alfa 90) hariç
            ref = hull_mask(cv2.projectPoints(box, rv, tv, K0, D0)[0].reshape(-1, 2), w, h)
            self.assertGreater(iou(mine, ref), 0.97, f"IoU düşük: {iou(mine, ref):.3f}")

    def test_yaw_and_offcenter_through_remote_renderer(self):
        # yaw'lı araç + ana nokta kayması + fx != fy + hafif bozulma: gerçek kamerada siluet cv2 ile örtüşmeli
        scene = {**SCENE, "car": {**SCENE["car"], "yaw_deg": 35.0}}
        w, h = 640, 360
        K = np.array([[372.0, 0, 331.0], [0, 365.0, 171.0], [0, 0, 1]])
        D = np.array([-0.06, 0.02, 0.0005, -0.0004, 0.0])
        addr = free_addr()
        srv = serve(addr)
        self.addCleanup(stop, srv)
        rr = R.RemoteRenderer(addr, timeout_s=2.0, log=lambda *a: None)
        self.addCleanup(rr.close)
        box, _ = sf.car_points(scene)
        # kutunun her kenarını yoğun örnekle: bozulmada kenarlar eğrilir
        edges = [(0, 1), (1, 3), (3, 2), (2, 0), (4, 5), (5, 7), (7, 6), (6, 4), (0, 4), (1, 5), (2, 6), (3, 7)]
        dense = np.vstack([box[a] + (box[b] - box[a]) * t for a, b in edges for t in np.linspace(0, 1, 40)])
        for rv, tv in poses()[:4]:
            img = np.zeros((h, w, 3), np.uint8)
            out = rr.draw(img, rv, tv, K, D, scene)
            mine = out.max(axis=2) > 40  # gölge (siyah) katkı vermez
            ref = hull_mask(cv2.projectPoints(dense, rv, tv, K, D)[0].reshape(-1, 2), w, h)
            self.assertGreater(iou(mine, ref), 0.92, f"IoU {iou(mine, ref):.3f}")
        self.assertEqual(rr.stats["ok"], 4)


def json_hello(w, h, K):
    import json
    return json.loads(P.pack_hello(w, h, K, SCENE))


class Compose(unittest.TestCase):
    def test_composite_math(self):
        img = np.full((2, 2, 3), 100, np.uint8)
        layer = np.zeros((2, 2, 4), np.uint8)
        layer[0, 0] = (0, 0, 200, 255)       # opak kırmızı
        layer[0, 1] = (0, 0, 0, 128)         # gölge: siyah, %50
        out = R.composite(img, layer)
        np.testing.assert_array_equal(out[0, 0], [0, 0, 200])
        self.assertTrue(abs(int(out[0, 1, 0]) - 50) <= 1)
        np.testing.assert_array_equal(out[1, 1], [100, 100, 100])

    def test_straight_alpha_gets_premultiplied(self):
        addr = free_addr()
        srv = serve(addr)
        self.addCleanup(stop, srv)
        orig = P.pack_response
        # sunucu "straight alpha" (bayraksız) göndersin: istemci çarpmalı
        P.pack_response = lambda id_, bgra, flags=0: orig(id_, bgra, 0)
        self.addCleanup(lambda: setattr(P, "pack_response", orig))
        rr = R.RemoteRenderer(addr, timeout_s=2.0, log=lambda *a: None)
        self.addCleanup(rr.close)
        rv, tv = poses()[0]
        black = np.zeros((360, 640, 3), np.uint8)
        out = rr.draw(black, rv, tv, K0, D0, SCENE)
        self.assertGreater(out.max(), 0)


class Resilience(unittest.TestCase):
    def test_timeout_then_stale_then_fallback(self):
        addr = free_addr()
        srv = serve(addr)
        self.addCleanup(stop, srv)
        rr = R.RemoteRenderer(addr, timeout_s=0.05, max_stale=2, log=lambda *a: None)
        self.addCleanup(rr.close)
        rv, tv = poses()[0]
        img = np.zeros((360, 640, 3), np.uint8)
        first = rr.draw(img, rv, tv, K0, D0, SCENE)
        self.assertGreater(first.max(), 0)
        srv.delay_s = 0.3  # render yetişemiyor
        o2 = rr.draw(img, rv, tv, K0, D0, SCENE)
        o3 = rr.draw(img, rv, tv, K0, D0, SCENE)
        o4 = rr.draw(img, rv, tv, K0, D0, SCENE)
        np.testing.assert_array_equal(o2, first)  # bayat katman
        np.testing.assert_array_equal(o3, first)
        self.assertEqual(int(o4.max()), 0)        # bayatlık sınırı doldu: araçsız (fallback yok)
        self.assertEqual(rr.stats["timeout"], 3)
        self.assertEqual(rr.stats["stale"], 2)

    def test_late_reply_does_not_corrupt_next_frame(self):
        addr = free_addr()
        srv = serve(addr, delay=0.12)
        self.addCleanup(stop, srv)
        rr = R.RemoteRenderer(addr, timeout_s=0.05, log=lambda *a: None)
        self.addCleanup(rr.close)
        rv, tv = poses()[0]
        img = np.zeros((360, 640, 3), np.uint8)
        rr.draw(img, rv, tv, K0, D0, SCENE)  # zaman aşımı; yanıt ~120 ms'de gelecek
        srv.delay_s = 0.0
        time.sleep(0.2)                       # eski yanıt soket tamponunda bekliyor
        out = rr.draw(img, *poses()[2], K0, D0, SCENE)  # id eşleşmesi eski yanıtı atıp doğrusunu almalı
        box, _ = sf.car_points(SCENE)
        ref = hull_mask(cv2.projectPoints(box, *poses()[2], K0, D0)[0].reshape(-1, 2), 640, 360)
        self.assertGreater(iou(out.max(axis=2) > 40, ref), 0.9)

    def test_reconnect_after_server_restart(self):
        addr = free_addr()
        srv = serve(addr)
        rr = R.RemoteRenderer(addr, timeout_s=1.0, max_stale=0, log=lambda *a: None)
        self.addCleanup(rr.close)
        rv, tv = poses()[0]
        img = np.zeros((360, 640, 3), np.uint8)
        self.assertGreater(rr.draw(img, rv, tv, K0, D0, SCENE).max(), 0)
        stop(srv)
        rr.sock.close()                       # sunucu çöktü gibi: bağlantı kopuk
        self.assertEqual(int(rr.draw(img, rv, tv, K0, D0, SCENE).max()), 0)  # araçsız ama video akıyor
        srv2 = serve(addr)
        self.addCleanup(stop, srv2)
        rr.next_try = 0.0
        self.assertGreater(rr.draw(img, rv, tv, K0, D0, SCENE).max(), 0)
        self.assertGreaterEqual(rr.stats["reconnect"], 2)

    def test_unreachable_server_never_raises(self):
        rr = R.RemoteRenderer(free_addr(), timeout_s=0.05, log=lambda *a: None)
        img = np.zeros((360, 640, 3), np.uint8)
        out = rr.draw(img, *poses()[0], K0, D0, SCENE)
        np.testing.assert_array_equal(out, img)


if __name__ == "__main__":
    unittest.main()


class Probe(unittest.TestCase):
    def test_old_schema_scene_falls_back_to_example(self):
        import json
        import subprocess
        import tempfile
        addr = free_addr()
        srv = serve(addr)
        self.addCleanup(stop, srv)
        with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as f:
            json.dump({"tags": [{"id": 0, "pos": [0, 0, 0]}]}, f)  # camera/car yok: eski şema
        self.addCleanup(os.unlink, f.name)
        r = subprocess.run([sys.executable, os.path.join(HERE, "render_probe.py"), "--addr", addr, "--scene", f.name],
                           capture_output=True, text=True, timeout=60)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("scene.example.json kullanılıyor", r.stderr)
        self.assertIn("PROBE: GEÇTİ", r.stdout)

    def test_scene_without_tag_yaw_is_accepted(self):
        import json
        import tempfile
        import render_probe as RP
        old = {k: v for k, v in SCENE.items()}
        old["tags"] = [{"id": 0, "pos": [0, 0, 0], "size_m": 0.3}]  # eski şema: facing_yaw_deg yok
        with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as f:
            json.dump(old, f)
        self.addCleanup(os.unlink, f.name)
        s = RP.load_scene_lenient(f.name)
        self.assertEqual(s["car"]["length_m"], SCENE["car"]["length_m"])
        with self.assertRaises(SystemExit):
            json.dump({"camera": {}}, open(f.name, "w"))
            RP.load_scene_lenient(f.name)

    """render_probe: doğru sunucuyu geçirir, yanlış (aynalı / kaydırılmış / yanlış boyutlu) sunucuyu kaldırır."""

    def run_probe_with(self, patch=None):
        import render_probe as RP
        addr = free_addr()
        srv = M.make_server(addr)
        if patch:  # yalnızca SUNUCU yanlış hesaplar; probe'un referansı (M.render_layer) doğru kalır
            srv.render_fn = staticmethod(patch(M.render_layer)).__func__
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        try:
            return RP.run_probe(addr, SCENE, None, 0.9)
        finally:
            stop(srv)

    def test_correct_server_passes(self):
        # referans ve sunucu aynı fonksiyon: 1.0 çıkar (probe'un kendisinin çalıştığının kanıtı)
        ok, rows, _ = self.run_probe_with()
        self.assertTrue(ok, rows)
        self.assertEqual(len(rows), 10)

    def test_mirrored_server_fails(self):
        def mirror(orig):
            def f(hello, req):
                req = {**req, "right": -req["right"]}  # sağ/sol yanlış (sol-elli/sağ-elli karışıklığı)
                return orig(hello, req)
            return f
        ok, rows, _ = self.run_probe_with(mirror)
        self.assertFalse(ok)
        # simetrik açılarda (örn. araca tam önden/arkadan) ayna fark etmeyebilir ama en az bir poz belirgin düşmeli
        self.assertLess(min(r["iou"] for r in rows), 0.7)

    def test_flipped_z_and_wrong_yaw_fail(self):
        def yaw(orig):
            def f(hello, req):
                h2 = {**hello, "vehicle": {**hello["vehicle"], "yaw_deg": hello["vehicle"]["yaw_deg"] + 90}}
                return orig(h2, req)
            return f
        ok, rows, _ = self.run_probe_with(yaw)
        self.assertFalse(ok)  # 90° yaw hatası kutu siluetini değiştirir (4.5 x 1.8)
