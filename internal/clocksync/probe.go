package clocksync

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const syncPath = "/camera.v1.CameraService/GetSyncData"

// Prober drone'un gRPC portuna (h2c) GetSyncData(ts_mono_ns=0, without_depth=true) sondası atar.
type Prober struct {
	Drone    string      // host:port (REST ile aynı port)
	Header   http.Header // RALPH'ın kimlik başlıkları (x-fm-session, mvc-caller, Authorization...) gerekiyorsa
	Est      *Estimator
	Interval time.Duration // 0 -> 2 sn
	Log      func(format string, args ...any)

	client *http.Client
}

func (p *Prober) http() *http.Client {
	if p.client == nil {
		tr := &http.Transport{Protocols: new(http.Protocols), DisableCompression: true}
		tr.Protocols.SetUnencryptedHTTP2(true)
		p.client = &http.Client{Transport: tr, Timeout: 2 * time.Second}
	}
	return p.client
}

// Once tek sonda atar ve tahmin ediciye ekler.
func (p *Prober) Once(ctx context.Context) error {
	// GetSyncDataRequest{without_depth=true}: alan 3, varint -> 0x18 0x01
	body := []byte{0, 0, 0, 0, 2, 0x18, 0x01}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+p.Drone+syncPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for k, v := range p.Header {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("TE", "trailers")
	t0 := LocalNow()
	resp, err := p.http().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	t1 := LocalNow()
	if err != nil {
		return err
	}
	if st := resp.Trailer.Get("Grpc-Status"); st != "" && st != "0" {
		return fmt.Errorf("grpc-status %s: %s", st, resp.Trailer.Get("Grpc-Message"))
	}
	if st := resp.Header.Get("Grpc-Status"); st != "" && st != "0" { // trailers-only
		return fmt.Errorf("grpc-status %s: %s", st, resp.Header.Get("Grpc-Message"))
	}
	server, err := parseSyncResponse(b)
	if err != nil {
		return err
	}
	p.Est.Add(t0, t1, server)
	return nil
}

// Run: açılışta 8 hızlı sonda (en küçük RTT'yi yakalamak için), sonra Interval aralıkla. ctx bitince döner.
func (p *Prober) Run(ctx context.Context) {
	iv := p.Interval
	if iv <= 0 {
		iv = 2 * time.Second
	}
	fails := 0
	for i := 0; ; i++ {
		if err := p.Once(ctx); err != nil {
			fails++
			if p.Log != nil && (fails == 1 || fails%30 == 0) {
				p.Log("[clock] sonda başarısız (%d): %v", fails, err)
			}
		} else {
			fails = 0
		}
		d := iv
		if i < 8 {
			d = 100 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(d):
		}
	}
}

var errNoTs = errors.New("clocksync: yanıtta ts_mono_ns (alan 10) yok")

// parseSyncResponse gRPC çerçevesinden (5 bayt başlık) GetSyncDataResponse.ts_mono_ns (alan 10, varint) okur.
func parseSyncResponse(b []byte) (int64, error) {
	if len(b) < 5 || b[0] != 0 {
		return 0, fmt.Errorf("clocksync: gRPC çerçevesi yok/sıkıştırılmış (%d bayt)", len(b))
	}
	n := int(binary.BigEndian.Uint32(b[1:5]))
	if len(b) < 5+n {
		return 0, errors.New("clocksync: kısa gRPC gövdesi")
	}
	m := b[5 : 5+n]
	for len(m) > 0 {
		key, k := binary.Uvarint(m)
		if k <= 0 {
			return 0, errors.New("clocksync: bozuk protobuf")
		}
		m = m[k:]
		field, wire := key>>3, key&7
		switch wire {
		case 0:
			v, k := binary.Uvarint(m)
			if k <= 0 {
				return 0, errors.New("clocksync: bozuk varint")
			}
			m = m[k:]
			if field == 10 {
				return int64(v), nil
			}
		case 1:
			if len(m) < 8 {
				return 0, errors.New("clocksync: kısa fixed64")
			}
			m = m[8:]
		case 5:
			if len(m) < 4 {
				return 0, errors.New("clocksync: kısa fixed32")
			}
			m = m[4:]
		case 2:
			l, k := binary.Uvarint(m)
			if k <= 0 || uint64(len(m)-k) < l {
				return 0, errors.New("clocksync: bozuk uzunluk")
			}
			m = m[k+int(l):]
		default:
			return 0, fmt.Errorf("clocksync: bilinmeyen wire tipi %d", wire)
		}
	}
	return 0, errNoTs
}
