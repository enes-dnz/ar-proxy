package dronepose

import (
	"context"
	"sync/atomic"

	"sky/tools/ar-proxy/internal/latency"
)

// Recorder her video karesi için (SEI ts_mono_ns) drone durumunu ister ve olay olarak yayınlar (kayıt: events.jsonl "telemetry").
// Submit ASLA bloklanmaz: işleyici yetişemezse eski kareler atılır. Çağrılar sıralı (tek bağlantı), LAN'da ~1-3 ms.
type Recorder struct {
	C    *Client
	Emit func(kind string, v map[string]any)
	Log  func(format string, args ...any)

	in      chan job
	Calls   atomic.Uint64
	Errors  atomic.Uint64
	Dropped atomic.Uint64
	Invalid atomic.Uint64 // valid=false dönen örnekler
	CallMs  *latency.Series
	SkewMs  *latency.Series // |pose_skew|, ms
}

type job struct {
	seq uint32
	ts  int64
}

func NewRecorder(c *Client, emit func(string, map[string]any), log func(string, ...any)) *Recorder {
	return &Recorder{C: c, Emit: emit, Log: log, in: make(chan job, 16), CallMs: latency.NewSeries(512), SkewMs: latency.NewSeries(512)}
}

func (r *Recorder) Submit(seq uint32, tsMonoNs int64) {
	select {
	case r.in <- job{seq, tsMonoNs}:
	default:
		r.Dropped.Add(1)
	}
}

// Event kayıt satırı: proto alan adlarıyla düz anahtarlar + seq/ts.
func Event(seq uint32, s Sample, rtt float64) map[string]any {
	p := s.Pose
	return map[string]any{
		"seq": seq, "ts_mono_ns": s.TsMonoNs, "pose_ts_mono_ns": s.PoseTsMonoNs, "pose_skew_ns": s.PoseSkewNs, "rtt_ms": rtt,
		"valid": p.Valid, "age_ms": p.AgeMs,
		"roll": p.Roll, "pitch": p.Pitch, "yaw": p.Yaw, "rollspeed": p.RollSpeed, "pitchspeed": p.PitchSpeed, "yawspeed": p.YawSpeed,
		"ned": [3]float32{p.NedX, p.NedY, p.NedZ}, "v": [3]float32{p.Vx, p.Vy, p.Vz},
		"q": [4]float32{p.QW, p.QX, p.QY, p.QZ}, "has_quat": p.HasQuat,
		"resets": [5]uint32{p.ResetXY, p.ResetZ, p.ResetVXY, p.ResetVZ, p.ResetHeading}, "has_resets": p.HasResets,
		"gimbal_deg": [3]float32{p.GimbalRoll, p.GimbalPitch, p.GimbalYaw}, "gimbal_age_ms": p.GimbalAgeMs, "has_gimbal": p.HasGimbal,
		"range_down_m": p.RangeDown, "range_age_ms": p.RangeAgeMs, "has_range": p.HasRange,
	}
}

func (r *Recorder) Run(ctx context.Context) {
	fails := 0
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-r.in:
			s, rtt, err := r.C.Get(ctx, j.ts)
			r.Calls.Add(1)
			if err != nil {
				r.Errors.Add(1)
				if fails++; r.Log != nil && (fails == 1 || fails%100 == 0) {
					r.Log("[telemetry] GetSyncData başarısız (%d): %v", fails, err)
				}
				continue
			}
			fails = 0
			ms := float64(rtt.Microseconds()) / 1000
			r.CallMs.Add(ms)
			if !s.Pose.Valid {
				r.Invalid.Add(1)
			}
			if sk := float64(s.PoseSkewNs) / 1e6; sk < 0 {
				r.SkewMs.Add(-sk)
			} else {
				r.SkewMs.Add(sk)
			}
			if r.Emit != nil {
				r.Emit("telemetry", Event(j.seq, s, ms))
			}
		}
	}
}

// Snapshot /status için.
func (r *Recorder) Snapshot() map[string]any {
	if r == nil {
		return nil
	}
	return map[string]any{"calls": r.Calls.Load(), "errors": r.Errors.Load(), "dropped": r.Dropped.Load(), "invalid": r.Invalid.Load(),
		"call_ms": r.CallMs.Summary(), "abs_skew_ms": r.SkewMs.Summary()}
}
