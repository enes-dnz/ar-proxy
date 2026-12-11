"""Backend seçimi/geri düşüş testleri. GPU olmayan makinede nvenc/cuvid libx264/h264'e düşer; GPU'lu makinede NVENC seçilir.
  python3 -m unittest test_backends -v"""
import unittest

import worker as W


class Backends(unittest.TestCase):
    def test_cpu_backends_always_work(self):
        self.assertTrue(W.probe_encoder("libx264")[0])
        self.assertEqual(W.choose_encoder("libx264"), "libx264")
        self.assertEqual(W.choose_decoder("h264"), "h264")
        self.assertEqual(W.choose_decoder("auto"), "h264")

    def test_auto_and_explicit_nvenc_fall_back_or_work(self):
        msgs = []
        for pref in ("auto", "h264_nvenc"):
            got = W.choose_encoder(pref, log=msgs.append)
            self.assertIn(got, ("libx264", "h264_nvenc"))
            self.assertEqual(got == "h264_nvenc", W.probe_encoder("h264_nvenc")[0])
        if not W.probe_encoder("h264_nvenc")[0]:
            self.assertTrue(any("h264_nvenc" in m for m in msgs), "düşüş loglanmalı")

    def test_cuvid_fallback(self):
        got = W.choose_decoder("h264_cuvid", log=lambda m: None)
        self.assertIn(got, ("h264", "h264_cuvid"))
        self.assertEqual(got == "h264_cuvid", W.probe_decoder("h264_cuvid")[0])

    def test_unknown_encoder_falls_back(self):
        self.assertEqual(W.choose_encoder("yok_boyle_codec", log=lambda m: None), "libx264")

    def test_encoder_forces_idr(self):
        import av
        import numpy as np
        enc = W.open_encoder("libx264", 256, 144, 25, 500, 100)
        keys = []
        for i in range(6):
            f = av.VideoFrame.from_ndarray(np.full((144, 256, 3), 10 * i, np.uint8), format="bgr24")
            f.pts = i
            if i == 4:
                f.pict_type = av.video.frame.PictureType.I
            keys.append(any(p.is_keyframe for p in enc.encode(f)))
        self.assertTrue(keys[0] and keys[4] and not keys[2], keys)


if __name__ == "__main__":
    unittest.main()
