package scene

import (
	"math"
	"testing"
)

func near(a, b Vec3) bool {
	for i := range a {
		if math.Abs(a[i]-b[i]) > 1e-9 {
			return false
		}
	}
	return true
}

func TestAnchorsField(t *testing.T) {
	s := New()
	s.Car = Car{Pos: Vec3{10, 20, -0.75}, Yaw: math.Pi / 2}
	s.Anchors = []AnchorPoint{{Name: "front", Local: Vec3{2, 0, 0.3}}}
	p := s.AnchorsField()["front"]
	// yaw 90°: araç ileri (+x) -> saha +y
	if math.Abs(p[0]-10) > 1e-9 || math.Abs(p[1]-22) > 1e-9 || math.Abs(p[2]+0.45) > 1e-9 {
		t.Fatalf("%v", p)
	}
}

// y=-4 duvarında araca (+y) bakan tag: sağ = +x (kuzey), yukarı = -z. Köşe sırası TL,TR,BR,BL.
func TestTagCornersWall(t *testing.T) {
	tg := Tag{ID: 1, Pos: Vec3{0, -4, -1.2}, Size: 0.4, FacingYaw: math.Pi / 2}
	want := [4]Vec3{{-0.2, -4, -1.4}, {0.2, -4, -1.4}, {0.2, -4, -1.0}, {-0.2, -4, -1.0}}
	got := tg.Corners()
	for i := range want {
		if !near(got[i], want[i]) {
			t.Fatalf("köşe %d: %v != %v", i, got[i], want[i])
		}
	}
}

func TestParseExample(t *testing.T) {
	s, err := Load("../../scene.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Tags) != 6 || s.TagFamily != "tag36h11" || s.Camera.Width != 640 || s.Camera.Fx < 300 {
		t.Fatalf("%+v", s)
	}
	if math.Abs(s.Tags[0].FacingYaw-math.Pi/2) > 1e-12 {
		t.Fatalf("yaw %v", s.Tags[0].FacingYaw)
	}
}

func TestParseErrors(t *testing.T) {
	for name, js := range map[string]string{
		"yaw eksik":    `{"tags":[{"id":0,"pos":[0,0,0],"size_m":0.3}]}`,
		"id tekrar":    `{"tags":[{"id":0,"pos":[0,0,0],"size_m":0.3,"facing_yaw_deg":0},{"id":0,"pos":[1,0,0],"size_m":0.3,"facing_yaw_deg":0}]}`,
		"size sıfır":   `{"tags":[{"id":0,"pos":[0,0,0],"size_m":0,"facing_yaw_deg":0}]}`,
		"kamera fx":    `{"camera":{"width":640,"height":360,"fx":0,"fy":1,"cx":1,"cy":1}}`,
		"dist uzunluk": `{"camera":{"width":640,"height":360,"fx":300,"fy":300,"cx":1,"cy":1,"dist":[1,2,3]}}`,
	} {
		if _, err := Parse([]byte(js)); err == nil {
			t.Errorf("%s: hata bekleniyordu", name)
		}
	}
	if _, err := Parse([]byte(`{}`)); err != nil {
		t.Errorf("boş sahne geçerli olmalı: %v", err)
	}
}
