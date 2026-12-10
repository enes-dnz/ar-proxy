// Package scene: sahadaki sabit dünya — surveyed AprilTag'ler, (var olmayan) araç ve anchor noktaları.
// Her şey SAHA çerçevesinde tanımlıdır (yerçekimine hizalı, sağ-elli, Z aşağı, metre). Drone telemetrisi /
// EKF bu aşamada KULLANILMAZ: kamera pozu yalnızca tag'lerden (PnP) gelir.
package scene

import (
	"errors"
	"fmt"
	"math"
)

type Vec3 [3]float64

func (a Vec3) Add(b Vec3) Vec3      { return Vec3{a[0] + b[0], a[1] + b[1], a[2] + b[2]} }
func (a Vec3) Scale(k float64) Vec3 { return Vec3{a[0] * k, a[1] * k, a[2] * k} }
func (a Vec3) Cross(b Vec3) Vec3 {
	return Vec3{a[1]*b[2] - a[2]*b[1], a[2]*b[0] - a[0]*b[2], a[0]*b[1] - a[1]*b[0]}
}

// DefaultTagFamily PnP ve baskı araçlarının varsayılan ailesi (OpenCV: DICT_APRILTAG_36h11).
const DefaultTagFamily = "tag36h11"

// Camera drone kamerasının bir kez kalibre edilen iç parametreleri (piksel, OpenCV modeli).
// Dist = k1,k2,p1,p2[,k3]. EIS kapalıyken geçerlidir.
type Camera struct {
	Width, Height  int
	Fx, Fy, Cx, Cy float64
	Dist           []float64
}

// Tag sahada cm doğrulukla ölçülmüş AprilTag; Pos tag'in (siyah karenin) merkezi.
type Tag struct {
	ID   int
	Pos  Vec3
	Size float64 // siyah karenin kenarı, m (beyaz çerçeve hariç)
	// FacingYaw tag yüzeyinin DIŞA bakan normalinin saha çerçevesindeki yönü (rad, +x'ten +y'ye).
	// Duvar tag'leri dikeydir: normal yataydır. Örn. y=-4'teki duvarın araca bakan yüzü: +90°.
	FacingYaw float64
}

// Corners tag köşelerinin saha çerçevesindeki konumu. Sıra, OpenCV aruco/AprilTag algılayıcısının
// tag'e önden bakan gözlemciye göre verdiği sıradır: sol-üst, sağ-üst, sağ-alt, sol-alt.
// Tag yerel eksenleri: sağ r = up × n, yukarı up = (0,0,-1) (NED), n = dışa bakan normal.
func (t Tag) Corners() [4]Vec3 {
	n := Vec3{math.Cos(t.FacingYaw), math.Sin(t.FacingYaw), 0}
	up := Vec3{0, 0, -1}
	r := up.Cross(n)
	h := t.Size / 2
	at := func(sr, su float64) Vec3 { return t.Pos.Add(r.Scale(sr * h)).Add(up.Scale(su * h)) }
	return [4]Vec3{at(-1, 1), at(1, 1), at(1, -1), at(-1, -1)}
}

// Car aracın kutusu; Pos kutu MERKEZİ.
type Car struct {
	Pos    Vec3
	Yaw    float64 // rad
	Length float64
	Width  float64
	Height float64
	Model  string // glTF/GLB yolu (renderer için); boş olabilir
}

// Light sahne aydınlatması (renderer için). HDRI boşsa Sun parametreleriyle düz ışık kullanılır.
type Light struct {
	HDRI       string
	SunAzimuth float64 // rad, +x'ten +y'ye
	SunElev    float64 // rad, ufuktan yukarı
	Intensity  float64
}

// AnchorPoint istemcinin YOLO ile arayacağı araç noktası (araç yerel çerçevesi: x ileri, y sağ, z aşağı).
type AnchorPoint struct {
	Name  string
	Local Vec3
}

type Scene struct {
	TagFamily string
	Camera    Camera
	Tags      []Tag
	Car       Car
	Light     Light
	Anchors   []AnchorPoint
}

func New() *Scene { return &Scene{TagFamily: DefaultTagFamily} }

// Validate PnP ve render için gereken asgari tutarlılığı denetler (boş sahne geçerlidir: araç yok).
func (s *Scene) Validate() error {
	seen := map[int]bool{}
	for _, t := range s.Tags {
		if seen[t.ID] {
			return fmt.Errorf("tag id %d tekrarlı", t.ID)
		}
		seen[t.ID] = true
		if t.Size <= 0 {
			return fmt.Errorf("tag %d: size_m > 0 olmalı", t.ID)
		}
	}
	c := s.Camera
	if c.Width != 0 || c.Fx != 0 {
		if c.Width <= 0 || c.Height <= 0 || c.Fx <= 0 || c.Fy <= 0 {
			return errors.New("camera: width/height/fx/fy > 0 olmalı")
		}
		if n := len(c.Dist); n != 0 && n != 4 && n != 5 {
			return errors.New("camera: dist 4 veya 5 elemanlı olmalı")
		}
	}
	return nil
}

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
