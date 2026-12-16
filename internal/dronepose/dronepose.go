// Package dronepose: drone'un her video karesine zaman damgasıyla eşlenmiş uçuş durumu (camera.proto DronePose):
// duruş (quaternion), EKF yerel konumu (NED), hız, gimbal açıları, EKF reset sayaçları, aşağı mesafe.
// İstek: CameraService.GetSyncData(ts_mono_ns = karenin SEI damgası, without_depth). Sunucu o ana en yakın örneği
// (max_skew içinde) döndürür; pose_skew_ns hizalama hatasıdır (pozitif = örnek kareden eski).
// Amaç: marker yokken kamera hareketini drone'un kendi odometrisinden almak (dünyaya çapalama, docs/ANCHOR.md).
package dronepose

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"time"
)

const syncPath = "/camera.v1.CameraService/GetSyncData"

// Pose camera.proto DronePose (alan adları proto ile aynı; açılar rad, gimbal derece, konum m).
type Pose struct {
	TimestampUs int64   `json:"timestamp_us"`
	Roll        float32 `json:"roll"`
	Pitch       float32 `json:"pitch"`
	Yaw         float32 `json:"yaw"`
	RollSpeed   float32 `json:"rollspeed"`
	PitchSpeed  float32 `json:"pitchspeed"`
	YawSpeed    float32 `json:"yawspeed"`
	NedX        float32 `json:"ned_x"`
	NedY        float32 `json:"ned_y"`
	NedZ        float32 `json:"ned_z"`
	Vx          float32 `json:"vx"`
	Vy          float32 `json:"vy"`
	Vz          float32 `json:"vz"`
	HeadingDeg  float32 `json:"heading_deg"`
	Valid       bool    `json:"valid"`
	AgeMs       int32   `json:"age_ms"`
	// ATTITUDE_QUATERNION: gövde FRD -> NED
	QW      float32 `json:"q_w"`
	QX      float32 `json:"q_x"`
	QY      float32 `json:"q_y"`
	QZ      float32 `json:"q_z"`
	HasQuat bool    `json:"has_quat"`
	// EKF reset sayaçları (çapa bunlar değişince geçersiz olur)
	ResetXY      uint32 `json:"reset_xy"`
	ResetZ       uint32 `json:"reset_z"`
	ResetVXY     uint32 `json:"reset_vxy"`
	ResetVZ      uint32 `json:"reset_vz"`
	ResetHeading uint32 `json:"reset_heading"`
	HasResets    bool   `json:"has_resets"`
	// Gimbal ölçülen mil açıları, gövdeye göre, derece
	GimbalRoll  float32 `json:"gimbal_roll_deg"`
	GimbalPitch float32 `json:"gimbal_pitch_deg"`
	GimbalYaw   float32 `json:"gimbal_yaw_deg"`
	GimbalAgeMs int32   `json:"gimbal_age_ms"`
	HasGimbal   bool    `json:"has_gimbal"`
	// DISTANCE_SENSOR aşağı
	RangeDown    float32 `json:"range_down_m"`
	RangeQuality uint32  `json:"range_quality"`
	RangeAgeMs   int32   `json:"range_age_ms"`
	HasRange     bool    `json:"has_range"`
}

// Sample bir GetSyncData yanıtının telemetri kısmı.
type Sample struct {
	Pose         Pose  `json:"pose"`
	TsMonoNs     int64 `json:"ts_mono_ns"`      // kullanılan an (istek 0 ise sunucu "şimdi"si)
	PoseTsMonoNs int64 `json:"pose_ts_mono_ns"` // eşleşen örneğin kendi damgası
	PoseSkewNs   int64 `json:"pose_skew_ns"`    // örnek - kare; pozitif = örnek kareden eski
}

// ---------------------------------------------------------------------------------------------- protobuf okuma
type field struct {
	num  uint64
	wire uint64
	v    uint64 // varint / fixed32 / fixed64 ham değeri
	b    []byte // wire 2
}

func walk(b []byte) ([]field, error) {
	var out []field
	for len(b) > 0 {
		key, n := binary.Uvarint(b)
		if n <= 0 {
			return nil, errors.New("dronepose: bozuk anahtar")
		}
		b = b[n:]
		f := field{num: key >> 3, wire: key & 7}
		switch f.wire {
		case 0:
			v, n := binary.Uvarint(b)
			if n <= 0 {
				return nil, errors.New("dronepose: bozuk varint")
			}
			f.v, b = v, b[n:]
		case 1:
			if len(b) < 8 {
				return nil, errors.New("dronepose: kısa fixed64")
			}
			f.v, b = binary.LittleEndian.Uint64(b), b[8:]
		case 5:
			if len(b) < 4 {
				return nil, errors.New("dronepose: kısa fixed32")
			}
			f.v, b = uint64(binary.LittleEndian.Uint32(b)), b[4:]
		case 2:
			l, n := binary.Uvarint(b)
			if n <= 0 || uint64(len(b)-n) < l {
				return nil, errors.New("dronepose: bozuk uzunluk")
			}
			f.b, b = b[n:n+int(l)], b[n+int(l):]
		default:
			return nil, fmt.Errorf("dronepose: wire tipi %d", f.wire)
		}
		out = append(out, f)
	}
	return out, nil
}

func f32(v uint64) float32 { return math.Float32frombits(uint32(v)) }

// ParsePose DronePose mesajını (gövde, çerçevesiz) ayrıştırır.
func ParsePose(b []byte) (Pose, error) {
	fs, err := walk(b)
	if err != nil {
		return Pose{}, err
	}
	var p Pose
	for _, f := range fs {
		switch f.num {
		case 1:
			p.TimestampUs = int64(f.v)
		case 2:
			p.Roll = f32(f.v)
		case 3:
			p.Pitch = f32(f.v)
		case 4:
			p.Yaw = f32(f.v)
		case 5:
			p.RollSpeed = f32(f.v)
		case 6:
			p.PitchSpeed = f32(f.v)
		case 7:
			p.YawSpeed = f32(f.v)
		case 8:
			p.NedX = f32(f.v)
		case 9:
			p.NedY = f32(f.v)
		case 10:
			p.NedZ = f32(f.v)
		case 11:
			p.Vx = f32(f.v)
		case 12:
			p.Vy = f32(f.v)
		case 13:
			p.Vz = f32(f.v)
		case 17:
			p.HeadingDeg = f32(f.v)
		case 18:
			p.Valid = f.v != 0
		case 19:
			p.AgeMs = int32(f.v)
		case 21:
			p.QW = f32(f.v)
		case 22:
			p.QX = f32(f.v)
		case 23:
			p.QY = f32(f.v)
		case 24:
			p.QZ = f32(f.v)
		case 25:
			p.HasQuat = f.v != 0
		case 26:
			p.ResetXY = uint32(f.v)
		case 27:
			p.ResetZ = uint32(f.v)
		case 28:
			p.ResetVXY = uint32(f.v)
		case 29:
			p.ResetVZ = uint32(f.v)
		case 30:
			p.ResetHeading = uint32(f.v)
		case 31:
			p.HasResets = f.v != 0
		case 32:
			p.GimbalRoll = f32(f.v)
		case 33:
			p.GimbalPitch = f32(f.v)
		case 34:
			p.GimbalYaw = f32(f.v)
		case 35:
			p.GimbalAgeMs = int32(f.v)
		case 36:
			p.HasGimbal = f.v != 0
		case 37:
			p.RangeDown = f32(f.v)
		case 38:
			p.RangeQuality = uint32(f.v)
		case 39:
			p.RangeAgeMs = int32(f.v)
		case 40:
			p.HasRange = f.v != 0
		}
	}
	return p, nil
}

// ParseSyncResponse gRPC çerçevesinden (5 bayt başlık) GetSyncDataResponse'un telemetri alanlarını okur
// (alan 7 drone_pose, 8 pose_ts_mono_ns, 9 pose_skew_ns, 10 ts_mono_ns). Derinlik alanları atlanır.
func ParseSyncResponse(frame []byte) (Sample, error) {
	if len(frame) < 5 || frame[0] != 0 {
		return Sample{}, fmt.Errorf("dronepose: gRPC çerçevesi yok/sıkıştırılmış (%d bayt)", len(frame))
	}
	n := int(binary.BigEndian.Uint32(frame[1:5]))
	if len(frame) < 5+n {
		return Sample{}, errors.New("dronepose: kısa gRPC gövdesi")
	}
	fs, err := walk(frame[5 : 5+n])
	if err != nil {
		return Sample{}, err
	}
	var s Sample
	have := false
	for _, f := range fs {
		switch f.num {
		case 7:
			if s.Pose, err = ParsePose(f.b); err != nil {
				return Sample{}, err
			}
			have = true
		case 8:
			s.PoseTsMonoNs = int64(f.v)
		case 9:
			s.PoseSkewNs = int64(f.v)
		case 10:
			s.TsMonoNs = int64(f.v)
		}
	}
	if !have {
		return Sample{}, errors.New("dronepose: yanıtta drone_pose yok")
	}
	return s, nil
}

// ---------------------------------------------------------------------------------------------- istemci
// Client drone'un gRPC portuna (h2c) GetSyncData(ts, without_depth=true) çağrıları yapar. Eş zamanlı kullanıma güvenlidir.
type Client struct {
	Drone  string      // host:port
	Header http.Header // kimlik başlıkları gerekiyorsa (x-fm-session, mvc-caller, Authorization...)
	hc     *http.Client
}

func NewClient(drone string, header http.Header) *Client {
	tr := &http.Transport{Protocols: new(http.Protocols), DisableCompression: true, MaxIdleConnsPerHost: 2}
	tr.Protocols.SetUnencryptedHTTP2(true)
	return &Client{Drone: drone, Header: header, hc: &http.Client{Transport: tr, Timeout: 500 * time.Millisecond}}
}

// Get ts (SEI ts_mono_ns; 0 = şimdi) anına eşlenmiş drone durumunu ister. rtt çağrının süresidir.
func (c *Client) Get(ctx context.Context, ts int64) (s Sample, rtt time.Duration, err error) {
	msg := binary.AppendUvarint([]byte{0x08}, uint64(ts)) // ts_mono_ns = 1
	msg = append(msg, 0x18, 0x01)                         // without_depth = 3
	body := append([]byte{0, 0, 0, 0, byte(len(msg))}, msg...)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+c.Drone+syncPath, bytes.NewReader(body))
	if err != nil {
		return s, 0, err
	}
	for k, v := range c.Header {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("TE", "trailers")
	t0 := time.Now()
	resp, err := c.hc.Do(req)
	if err != nil {
		return s, 0, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	rtt = time.Since(t0)
	if err != nil {
		return s, rtt, err
	}
	for _, st := range []string{resp.Trailer.Get("Grpc-Status"), resp.Header.Get("Grpc-Status")} {
		if st != "" && st != "0" {
			return s, rtt, fmt.Errorf("grpc-status %s", st)
		}
	}
	s, err = ParseSyncResponse(b)
	return s, rtt, err
}
