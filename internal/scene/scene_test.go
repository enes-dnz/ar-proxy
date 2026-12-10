package scene

import (
	"math"
	"testing"
)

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
