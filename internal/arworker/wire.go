// Package arworker: ar-proxy (Go) ile AR worker (decode -> tag poz -> render -> encode) arasındaki
// unix soket protokolü. Worker piksel işini yapar (tools/arworker/worker.py; Unreal renderer buraya
// bağlanır), Go tarafı RTP <-> access unit çevirir, SEI damgasını geri yazar ve worker düşerse
// pass-through'a döner. Ayrıntı: docs/WORKER.md.
//
// Çerçeve: u32 BE uzunluk (tür baytı dahil, sonraki bayt sayısı) | u8 tür | gövde.
package arworker

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const ProtoVersion = 1

// MaxFrame bir çerçevenin üst sınırı (1080p IDR bile bunun çok altında).
const MaxFrame = 16 << 20

const (
	TypeHello    byte = 1 // Go -> W  JSON Hello
	TypeReady    byte = 2 // W -> Go  JSON Ready
	TypeAUIn     byte = 3 // Go -> W  id u32 | rtp_ts u32 | flags u8 | Annex-B AU
	TypeAUOut    byte = 4 // W -> Go  id u32 | rtp_ts u32 | flags u8 | meta_len u16 | meta JSON | Annex-B AU
	TypeForceKey byte = 5 // Go -> W  boş: sıradaki çıkış IDR olsun (RALPH PLI)
	TypeNeedKey  byte = 6 // W -> Go  boş: decoder senkronu kaybetti, drone'dan IDR iste
	TypeScene    byte = 7 // Go -> W  JSON sahne (scene.json içeriği), canlı yenileme
)

const (
	FlagKey       byte = 1 << 0 // AU_IN: AU IDR içeriyor. AU_OUT: çıkış IDR.
	FlagDiscont   byte = 1 << 1 // AU_IN: öncesinde kayıp var, decoder'ı sıfırla ve IDR bekle.
	FlagDropped   byte = 1 << 2 // AU_OUT: bu id için çıkış yok (AU boş): decode/poz hatası veya IDR bekleniyor.
	FlagTelemetry byte = 1 << 3 // AU_IN: AU'dan önce u16 uzunluk + drone durumu JSON'u (dronepose.Sample) var.
)

// Hello oturumun başında Go -> worker gider.
type Hello struct {
	Proto       int             `json:"proto"`
	Width       int             `json:"width"`
	Height      int             `json:"height"`
	FPS         int             `json:"fps"`
	BitrateKbps int             `json:"bitrate_kbps"`
	GOP         int             `json:"gop"` // encoder IDR aralığı (kare)
	Scene       json.RawMessage `json:"scene,omitempty"`
}

type Ready struct {
	Proto   int    `json:"proto"`
	Decoder string `json:"decoder"`
	Encoder string `json:"encoder"`
	Render  string `json:"renderer"`
}

// Pose worker'ın kare başına bildirdiği filtrelenmiş kamera pozu (saha çerçevesi, NED).
type Pose struct {
	OK            bool       `json:"ok"`   // araç çizildi mi (poz geçerli/tutuluyor)
	Held          bool       `json:"held"` // bu karede tespit yok, filtre son pozu tutuyor
	Tags          int        `json:"tags"` // kullanılan tag sayısı
	ReprojPx      float64    `json:"reproj_px"`
	Anchor        string     `json:"anchor,omitempty"`           // çapa durumu: locking | anchored_vis | anchored_odo | reset | no_tel | lost
	AnchorAgeVisS float64    `json:"anchor_age_vis_s,omitempty"` // son marker görüşünden beri saniye
	Pos           [3]float64 `json:"pos"`                        // kamera merkezi
	Rvec          [3]float64 `json:"rvec"`                       // saha -> kamera Rodrigues
	DecodeMs      float64    `json:"decode_ms"`
	PoseMs        float64    `json:"pose_ms"`
	RenderMs      float64    `json:"render_ms"`
	EncodeMs      float64    `json:"encode_ms"`
	TotalMs       float64    `json:"total_ms"`
}

type AUIn struct {
	ID        uint32
	RTPTS     uint32
	Flags     byte
	AU        []byte
	Telemetry []byte // opsiyonel JSON; doluysa FlagTelemetry yazılır
}

type AUOut struct {
	ID    uint32
	RTPTS uint32
	Flags byte
	Pose  Pose
	AU    []byte
}

func (o AUOut) Key() bool     { return o.Flags&FlagKey != 0 }
func (o AUOut) Dropped() bool { return o.Flags&FlagDropped != 0 }

// WriteFrame tek write ile yazar (soket üzerinde çerçeveler iç içe geçmesin diye çağıran kilitler).
func WriteFrame(w io.Writer, typ byte, body ...[]byte) error {
	n := 1
	for _, b := range body {
		n += len(b)
	}
	if n > MaxFrame {
		return fmt.Errorf("arworker: çerçeve çok büyük (%d)", n)
	}
	buf := make([]byte, 4, 4+n)
	binary.BigEndian.PutUint32(buf, uint32(n))
	buf = append(buf, typ)
	for _, b := range body {
		buf = append(buf, b...)
	}
	_, err := w.Write(buf)
	return err
}

func ReadFrame(r *bufio.Reader) (byte, []byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[:])
	if n < 1 || n > MaxFrame {
		return 0, nil, fmt.Errorf("arworker: geçersiz çerçeve uzunluğu %d", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return 0, nil, err
	}
	return b[0], b[1:], nil
}

var errShort = errors.New("arworker: kısa gövde")

func EncodeAUIn(a AUIn) []byte {
	b := make([]byte, 9, 11+len(a.Telemetry)+len(a.AU))
	binary.BigEndian.PutUint32(b[0:], a.ID)
	binary.BigEndian.PutUint32(b[4:], a.RTPTS)
	b[8] = a.Flags &^ FlagTelemetry
	if n := len(a.Telemetry); n > 0 && n <= 0xFFFF {
		b[8] |= FlagTelemetry
		b = binary.BigEndian.AppendUint16(b, uint16(n))
		b = append(b, a.Telemetry...)
	}
	return append(b, a.AU...)
}

func DecodeAUIn(b []byte) (AUIn, error) {
	if len(b) < 9 {
		return AUIn{}, errShort
	}
	a := AUIn{ID: binary.BigEndian.Uint32(b[0:]), RTPTS: binary.BigEndian.Uint32(b[4:]), Flags: b[8], AU: b[9:]}
	if a.Flags&FlagTelemetry != 0 {
		if len(b) < 11 {
			return AUIn{}, errShort
		}
		n := int(binary.BigEndian.Uint16(b[9:]))
		if len(b) < 11+n {
			return AUIn{}, errShort
		}
		a.Telemetry, a.AU = b[11:11+n], b[11+n:]
	}
	return a, nil
}

func EncodeAUOut(o AUOut) ([]byte, error) {
	meta, err := json.Marshal(o.Pose)
	if err != nil {
		return nil, err
	}
	b := make([]byte, 11, 11+len(meta)+len(o.AU))
	binary.BigEndian.PutUint32(b[0:], o.ID)
	binary.BigEndian.PutUint32(b[4:], o.RTPTS)
	b[8] = o.Flags
	binary.BigEndian.PutUint16(b[9:], uint16(len(meta)))
	b = append(b, meta...)
	return append(b, o.AU...), nil
}

func DecodeAUOut(b []byte) (AUOut, error) {
	if len(b) < 11 {
		return AUOut{}, errShort
	}
	o := AUOut{ID: binary.BigEndian.Uint32(b[0:]), RTPTS: binary.BigEndian.Uint32(b[4:]), Flags: b[8]}
	ml := int(binary.BigEndian.Uint16(b[9:]))
	if len(b) < 11+ml {
		return AUOut{}, errShort
	}
	if ml > 0 {
		if err := json.Unmarshal(b[11:11+ml], &o.Pose); err != nil {
			return AUOut{}, fmt.Errorf("arworker: poz meta: %w", err)
		}
	}
	o.AU = b[11+ml:]
	return o, nil
}
