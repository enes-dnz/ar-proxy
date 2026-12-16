package dronepose

import (
	"context"
	"encoding/binary"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// --- test için protobuf kodlayıcı (üretim kodunda yalnızca okuma var) ---
func varint(b []byte, field int, v uint64) []byte {
	b = binary.AppendUvarint(b, uint64(field)<<3)
	return binary.AppendUvarint(b, v)
}
func fixed32(b []byte, field int, f float32) []byte {
	b = binary.AppendUvarint(b, uint64(field)<<3|5)
	return binary.LittleEndian.AppendUint32(b, math.Float32bits(f))
}
func fixed64(b []byte, field int, f float64) []byte {
	b = binary.AppendUvarint(b, uint64(field)<<3|1)
	return binary.LittleEndian.AppendUint64(b, math.Float64bits(f))
}
func lenDelim(b []byte, field int, m []byte) []byte {
	b = binary.AppendUvarint(b, uint64(field)<<3|2)
	b = binary.AppendUvarint(b, uint64(len(m)))
	return append(b, m...)
}

func encodePose(p Pose) []byte {
	var b []byte
	b = varint(b, 1, uint64(p.TimestampUs))
	b = fixed32(b, 2, p.Roll)
	b = fixed32(b, 3, p.Pitch)
	b = fixed32(b, 4, p.Yaw)
	b = fixed32(b, 5, p.RollSpeed)
	b = fixed32(b, 8, p.NedX)
	b = fixed32(b, 9, p.NedY)
	b = fixed32(b, 10, p.NedZ)
	b = fixed32(b, 11, p.Vx)
	b = fixed64(b, 14, 41.0) // lat: bilinen ama kullanılmayan alanlar atlanmalı
	b = varint(b, 18, 1)
	b = varint(b, 19, uint64(p.AgeMs))
	b = fixed32(b, 21, p.QW)
	b = fixed32(b, 22, p.QX)
	b = fixed32(b, 23, p.QY)
	b = fixed32(b, 24, p.QZ)
	b = varint(b, 25, 1)
	b = varint(b, 26, uint64(p.ResetXY))
	b = varint(b, 30, uint64(p.ResetHeading))
	b = varint(b, 31, 1)
	b = fixed32(b, 32, p.GimbalRoll)
	b = fixed32(b, 33, p.GimbalPitch)
	b = fixed32(b, 34, p.GimbalYaw)
	b = varint(b, 36, 1)
	b = fixed32(b, 37, p.RangeDown)
	b = varint(b, 40, 1)
	return b
}

func frame(m []byte) []byte {
	f := make([]byte, 5, 5+len(m))
	binary.BigEndian.PutUint32(f[1:], uint32(len(m)))
	return append(f, m...)
}

func samplePose() Pose {
	return Pose{TimestampUs: 1234567, Roll: 0.1, Pitch: -0.2, Yaw: 1.5, RollSpeed: 0.01, NedX: 1.25, NedY: -2.5, NedZ: -0.75, Vx: 0.3,
		AgeMs: 7, QW: 0.9, QX: 0.1, QY: -0.2, QZ: 0.3, ResetXY: 2, ResetHeading: 5, GimbalRoll: 1, GimbalPitch: -45, GimbalYaw: 3, RangeDown: 0.62}
}

func body(p Pose, ts, poseTs, skew int64) []byte {
	var m []byte
	m = lenDelim(m, 3, []byte{1, 2, 3})
	m = lenDelim(m, 7, encodePose(p))
	m = varint(m, 8, uint64(poseTs))
	m = varint(m, 9, uint64(skew))
	m = varint(m, 10, uint64(ts))
	return frame(m)
}

func TestParseSyncResponse(t *testing.T) {
	p := samplePose()
	s, err := ParseSyncResponse(body(p, 5000, 4900, 100))
	if err != nil {
		t.Fatal(err)
	}
	q := s.Pose
	if !q.Valid || !q.HasQuat || !q.HasGimbal || !q.HasResets || !q.HasRange {
		t.Fatalf("bayraklar: %+v", q)
	}
	if q.NedX != 1.25 || q.NedY != -2.5 || q.NedZ != -0.75 || q.QW != 0.9 || q.QZ != 0.3 || q.GimbalPitch != -45 ||
		q.ResetXY != 2 || q.ResetHeading != 5 || q.RangeDown != 0.62 || q.AgeMs != 7 || q.TimestampUs != 1234567 {
		t.Fatalf("alanlar: %+v", q)
	}
	if s.TsMonoNs != 5000 || s.PoseTsMonoNs != 4900 || s.PoseSkewNs != 100 {
		t.Fatalf("zaman: %+v", s)
	}
}

func TestParseSyncResponseErrors(t *testing.T) {
	good := body(samplePose(), 1, 1, 0)
	if _, err := ParseSyncResponse(good[:7]); err == nil {
		t.Fatal("kısa gövde kabul edildi")
	}
	if _, err := ParseSyncResponse(frame(varint(nil, 10, 1))); err == nil {
		t.Fatal("drone_pose yokken hata beklenirdi")
	}
	if _, err := ParseSyncResponse([]byte{1, 0, 0, 0, 0}); err == nil {
		t.Fatal("sıkıştırılmış çerçeve kabul edildi")
	}
}

func fakeDrone(t *testing.T, handle func(ts int64) []byte) (*httptest.Server, *int) {
	calls := new(int)
	var mu sync.Mutex
	hs := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := make([]byte, 64)
		n, _ := r.Body.Read(b)
		if r.URL.Path != syncPath || n < 8 || b[5] != 0x08 {
			t.Errorf("beklenmeyen istek %s %v", r.URL.Path, b[:n])
		}
		ts, k := binary.Uvarint(b[6:n])
		if b[6+k] != 0x18 || b[7+k] != 1 {
			t.Errorf("without_depth yok: %v", b[:n])
		}
		mu.Lock()
		*calls++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status")
		w.Write(handle(int64(ts)))
		w.Header().Set("Grpc-Status", "0")
	}))
	hs.Config.Protocols = new(http.Protocols)
	hs.Config.Protocols.SetUnencryptedHTTP2(true)
	hs.Config.Protocols.SetHTTP1(true)
	hs.Start()
	t.Cleanup(hs.Close)
	return hs, calls
}

func TestClientGet(t *testing.T) {
	hs, _ := fakeDrone(t, func(ts int64) []byte { return body(samplePose(), ts, ts-30_000_000, 30_000_000) })
	c := NewClient(hs.Listener.Addr().String(), nil)
	s, rtt, err := c.Get(context.Background(), 987654321)
	if err != nil {
		t.Fatal(err)
	}
	if s.TsMonoNs != 987654321 || s.PoseSkewNs != 30_000_000 || s.Pose.NedX != 1.25 || rtt <= 0 {
		t.Fatalf("%+v rtt=%v", s, rtt)
	}
}

func TestClientGetGRPCError(t *testing.T) {
	hs := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Grpc-Status", "14")
	}))
	hs.Config.Protocols = new(http.Protocols)
	hs.Config.Protocols.SetUnencryptedHTTP2(true)
	hs.Config.Protocols.SetHTTP1(true)
	hs.Start()
	defer hs.Close()
	if _, _, err := NewClient(hs.Listener.Addr().String(), nil).Get(context.Background(), 1); err == nil {
		t.Fatal("grpc-status 14 hata vermeli")
	}
}

func TestRecorderEmitsAndNeverBlocks(t *testing.T) {
	hs, calls := fakeDrone(t, func(ts int64) []byte { return body(samplePose(), ts, ts-5_000_000, 5_000_000) })
	var mu sync.Mutex
	var got []map[string]any
	r := NewRecorder(NewClient(hs.Listener.Addr().String(), nil), func(kind string, v map[string]any) {
		if kind != "telemetry" {
			t.Errorf("tür %q", kind)
		}
		mu.Lock()
		got = append(got, v)
		mu.Unlock()
	}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx)
	t0 := time.Now()
	for i := 0; i < 500; i++ { // 500 kare anında: bloklamamalı, fazlası atılmalı
		r.Submit(uint32(i), int64(i)*40_000_000)
	}
	if time.Since(t0) > 100*time.Millisecond {
		t.Fatalf("Submit bloklandı: %v", time.Since(t0))
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= 10 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) < 10 || r.Dropped.Load() == 0 || *calls == 0 {
		t.Fatalf("olay=%d dropped=%d calls=%d", len(got), r.Dropped.Load(), *calls)
	}
	e := got[0]
	if e["valid"] != true || e["has_quat"] != true || e["ned"].([3]float32)[0] != 1.25 || e["pose_skew_ns"].(int64) != 5_000_000 {
		t.Fatalf("olay içeriği: %+v", e)
	}
	if sk := r.SkewMs.Summary(); sk.N == 0 || sk.P50 < 4.9 || sk.P50 > 5.1 {
		t.Fatalf("skew özeti: %+v", sk)
	}
}

func TestRecorderCountsErrors(t *testing.T) {
	hs := httptest.NewServer(http.NotFoundHandler()) // h2c değil, yol yok
	hs.Close()
	r := NewRecorder(NewClient(hs.Listener.Addr().String(), nil), nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx)
	r.Submit(1, 1)
	for i := 0; i < 100 && r.Errors.Load() == 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if r.Errors.Load() == 0 {
		t.Fatal("hata sayılmadı")
	}
}
