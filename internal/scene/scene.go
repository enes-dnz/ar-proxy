// Package scene: sahadaki sabit dünya — surveyed AprilTag'ler, (var olmayan) araç ve anchor noktaları.
// Her şey SAHA çerçevesinde tanımlıdır (yerçekimine hizalı, sağ-elli, Z aşağı, metre). Drone telemetrisi /
// EKF bu aşamada KULLANILMAZ: kamera pozu yalnızca tag'lerden (PnP) gelir.
package scene

import "math"

type Vec3 [3]float64

// Tag sahada cm doğrulukla ölçülmüş AprilTag; Pos merkez konumu.
type Tag struct {
	ID   int
	Pos  Vec3
	Size float64 // kenar, m
}

// Car aracın kutusu; Pos kutu MERKEZİ.
type Car struct {
	Pos    Vec3
	Yaw    float64 // rad
	Length float64
	Width  float64
	Height float64
}

// AnchorPoint istemcinin YOLO ile arayacağı araç noktası (araç yerel çerçevesi: x ileri, y sağ, z aşağı).
type AnchorPoint struct {
	Name  string
	Local Vec3
}

type Scene struct {
	Tags    []Tag
	Car     Car
	Anchors []AnchorPoint
}

func New() *Scene { return &Scene{} }

// AnchorsField anchor noktalarının saha çerçevesindeki konumu (truth kaydı için).
func (s *Scene) AnchorsField() map[string]Vec3 {
	c, sn := math.Cos(s.Car.Yaw), math.Sin(s.Car.Yaw)
	out := make(map[string]Vec3, len(s.Anchors))
	for _, a := range s.Anchors {
		out[a.Name] = Vec3{
			s.Car.Pos[0] + c*a.Local[0] - sn*a.Local[1],
			s.Car.Pos[1] + sn*a.Local[0] + c*a.Local[1],
			s.Car.Pos[2] + a.Local[2],
		}
	}
	return out
}
