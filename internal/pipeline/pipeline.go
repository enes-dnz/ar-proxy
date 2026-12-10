// Package pipeline: P2 (canlı render) hattının aşama sözleşmeleri.
// PLAN: Ingest(NVDEC) -> Camera pose(yalnızca AprilTag PnP, telemetri YOK) -> Renderer(GPU) -> NVENC + SEI copy.
// P1'de bu aşamaların hiçbiri yoktur: video RTP seviyesinde aynen aktarılır (rtcrelay), SEI akışın
// içinde olduğu için uçtan uca özdeş kalır. P2'de rtcrelay'in RTP yazma noktası bu hatla değiştirilir.
package pipeline

import "sky/tools/ar-proxy/internal/sei"

// Frame çözülmüş bir kare: GPU belleğinde (NVDEC) kalır, CPU'ya kopyalanmaz.
type Frame struct {
	W, H  int
	Stamp sei.Stamp // yakalama anındaki SEI (seq, ts_mono_ns)
	GPU   any       // uygulamaya özgü tutamaç (CUdeviceptr / texture)
}

type Decoder interface { // NVDEC
	Decode(au []byte) (*Frame, error)
	Close() error
}

// CameraPose karenin tag tabanlı kamera pozu (saha çerçevesinde) + kalitesi.
type CameraPose struct {
	Pos      [3]float64
	Yaw      float64
	Tags     int
	ReprojPx float64
}

type PoseEstimator interface { // AprilTag + PnP
	Estimate(f *Frame) (CameraPose, bool)
}

type Renderer interface { // glTF araç, gölge, HDRI; Frame'i yerinde boyar
	Draw(f *Frame, p CameraPose) error
}

type Encoder interface { // NVENC; Encode çıktısına damga ÇAĞIRAN tarafından sei.Inject ile yazılır
	Encode(f *Frame) (au []byte, err error)
	Close() error
}

// Stage bir kareyi uçtan uca işler ve damgayı BİREBİR korur (seq, ts_mono_ns değişmez).
type Stage struct {
	Dec Decoder
	Pos PoseEstimator
	Rnd Renderer
	Enc Encoder
}

func (s *Stage) Process(au []byte) ([]byte, CameraPose, error) {
	f, err := s.Dec.Decode(au)
	if err != nil {
		return nil, CameraPose{}, err
	}
	pose, ok := s.Pos.Estimate(f)
	if ok {
		if err := s.Rnd.Draw(f, pose); err != nil {
			return nil, pose, err
		}
	} // poz yoksa araç çizilmez; kare yine de aynen geçer
	out, err := s.Enc.Encode(f)
	if err != nil {
		return nil, pose, err
	}
	return sei.Inject(out, f.Stamp), pose, nil
}
