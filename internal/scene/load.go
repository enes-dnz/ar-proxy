package scene

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
)

type fileFmt struct {
	TagFamily string `json:"tag_family"`
	Camera    *struct {
		Width  int       `json:"width"`
		Height int       `json:"height"`
		Fx     float64   `json:"fx"`
		Fy     float64   `json:"fy"`
		Cx     float64   `json:"cx"`
		Cy     float64   `json:"cy"`
		Dist   []float64 `json:"dist"`
	} `json:"camera"`
	Tags []struct {
		ID        int      `json:"id"`
		Pos       Vec3     `json:"pos"`
		SizeM     float64  `json:"size_m"`
		FacingYaw *float64 `json:"facing_yaw_deg"`
	} `json:"tags"`
	Car struct {
		Pos    Vec3    `json:"pos"`
		YawDeg float64 `json:"yaw_deg"`
		Length float64 `json:"length_m"`
		Width  float64 `json:"width_m"`
		Height float64 `json:"height_m"`
		Model  string  `json:"model"`
	} `json:"car"`
	Light *struct {
		HDRI       string  `json:"hdri"`
		SunAzDeg   float64 `json:"sun_az_deg"`
		SunElevDeg float64 `json:"sun_elev_deg"`
		Intensity  float64 `json:"intensity"`
	} `json:"light"`
	Anchors []struct {
		Name  string `json:"name"`
		Local Vec3   `json:"local"`
	} `json:"anchors"`
}

func rad(d float64) float64 { return d * math.Pi / 180 }

// Load scene.json'dan kamera, surveyed tag'leri, aracı, ışığı ve anchor noktalarını okur.
// Her tag için facing_yaw_deg ZORUNLUDUR (PnP köşeleri bu yönden türetir).
func Load(path string) (*Scene, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

func Parse(b []byte) (*Scene, error) {
	var f fileFmt
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	s := New()
	if f.TagFamily != "" {
		s.TagFamily = f.TagFamily
	}
	if c := f.Camera; c != nil {
		s.Camera = Camera{Width: c.Width, Height: c.Height, Fx: c.Fx, Fy: c.Fy, Cx: c.Cx, Cy: c.Cy, Dist: c.Dist}
	}
	for _, t := range f.Tags {
		if t.FacingYaw == nil {
			return nil, fmt.Errorf("tag %d: facing_yaw_deg eksik", t.ID)
		}
		s.Tags = append(s.Tags, Tag{ID: t.ID, Pos: t.Pos, Size: t.SizeM, FacingYaw: rad(*t.FacingYaw)})
	}
	s.Car = Car{Pos: f.Car.Pos, Yaw: rad(f.Car.YawDeg), Length: f.Car.Length, Width: f.Car.Width, Height: f.Car.Height, Model: f.Car.Model}
	if l := f.Light; l != nil {
		s.Light = Light{HDRI: l.HDRI, SunAzimuth: rad(l.SunAzDeg), SunElev: rad(l.SunElevDeg), Intensity: l.Intensity}
	}
	for _, a := range f.Anchors {
		s.Anchors = append(s.Anchors, AnchorPoint{Name: a.Name, Local: a.Local})
	}
	return s, s.Validate()
}
