package scene

import (
	"encoding/json"
	"math"
	"os"
)

type fileFmt struct {
	Tags []struct {
		ID    int     `json:"id"`
		Pos   Vec3    `json:"pos"`
		SizeM float64 `json:"size_m"`
	} `json:"tags"`
	Car struct {
		Pos    Vec3    `json:"pos"`
		YawDeg float64 `json:"yaw_deg"`
		Length float64 `json:"length_m"`
		Width  float64 `json:"width_m"`
		Height float64 `json:"height_m"`
	} `json:"car"`
	Anchors []struct {
		Name  string `json:"name"`
		Local Vec3   `json:"local"`
	} `json:"anchors"`
}

// Load scene.json'dan surveyed tag'leri, aracı ve anchor noktalarını okur.
func Load(path string) (*Scene, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f fileFmt
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	s := New()
	for _, t := range f.Tags {
		s.Tags = append(s.Tags, Tag{ID: t.ID, Pos: t.Pos, Size: t.SizeM})
	}
	s.Car = Car{Pos: f.Car.Pos, Yaw: f.Car.YawDeg * math.Pi / 180, Length: f.Car.Length, Width: f.Car.Width, Height: f.Car.Height}
	for _, a := range f.Anchors {
		s.Anchors = append(s.Anchors, AnchorPoint{Name: a.Name, Local: a.Local})
	}
	return s, nil
}
