// Package grpcproxy: tek porttaki h2c gRPC + HTTP/1.1 REST ters vekil. Hiçbir RPC'yi yeniden
// yazmaz (PLAN: "forwards every RPC and metadata byte for byte"); yalnızca izler (tap).
//
// Node sürümündeki elle yazılmış port80Mux/h2 köprüsünün yerini alır: Go net/http hem h2c hem HTTP/1.1'i
// aynı portta kendisi ayırır, trailer/akış yönetimi httputil.ReverseProxy'de hazırdır.
package grpcproxy

import (
	"bytes"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"

	"sky/tools/ar-proxy/internal/recorder"
)

type Proxy struct {
	rp  *httputil.ReverseProxy
	rec *recorder.Recorder

	// ResponseTaps path -> drone'dan gelen her gRPC mesajı için çağrılır (örn. telemetri/EKF pozu).
	ResponseTaps map[string]func(payload []byte)

	// RecordResponses: yolu bu alt dizgilerden birini içeren RPC'lerin drone yanıtları recorder'a yazılır
	// (örn. "GetStreamQuality", "GetStatus"). Yanıt istemciye AYNEN gider.
	RecordResponses []string

	Active   atomic.Int64
	Requests atomic.Uint64
}

type splitRT struct{ h2c, h1 http.RoundTripper }

func isGRPC(r *http.Request) bool {
	return r.ProtoMajor == 2 && strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc")
}

func (s splitRT) RoundTrip(r *http.Request) (*http.Response, error) {
	if isGRPC(r) {
		return s.h2c.RoundTrip(r)
	}
	return s.h1.RoundTrip(r)
}

func New(drone string, rec *recorder.Recorder) *Proxy {
	h2 := &http.Transport{Protocols: new(http.Protocols), DisableCompression: true}
	h2.Protocols.SetUnencryptedHTTP2(true)
	h1 := &http.Transport{DisableCompression: true}

	p := &Proxy{rec: rec, ResponseTaps: map[string]func([]byte){}}
	p.rp = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = &url.URL{Scheme: "http", Host: drone, Path: pr.In.URL.Path, RawPath: pr.In.URL.RawPath, RawQuery: pr.In.URL.RawQuery}
			pr.Out.Host = drone
			pr.Out.Header = pr.In.Header.Clone() // x-fm-session, mvc-caller ... aynen
		},
		Transport:     splitRT{h2c: h2, h1: h1},
		FlushInterval: -1, // akışlı gRPC: hemen ilet
		ModifyResponse: func(resp *http.Response) error {
			if !isGRPC(resp.Request) {
				return nil
			}
			path := resp.Request.URL.Path
			tap := p.ResponseTaps[path]
			rec := p.rec != nil && p.matchRecord(path)
			if tap == nil && !rec {
				return nil
			}
			sess := resp.Request.Header.Get("x-fm-session")
			resp.Body = &frameTap{rc: resp.Body, on: func(flag byte, b []byte) {
				if rec {
					p.rec.Response(path, sess, flag != 0, b)
				}
				if tap != nil && flag == 0 {
					tap(b)
				}
			}}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if isGRPC(r) { // trailers-only, UNAVAILABLE
				w.Header().Set("Content-Type", "application/grpc")
				w.Header().Set("Grpc-Status", "14")
				w.Header().Set("Grpc-Message", url.QueryEscape("Drone unavailable: "+err.Error()))
				w.WriteHeader(http.StatusOK)
				return
			}
			http.Error(w, "drone proxy error: "+err.Error(), http.StatusBadGateway)
		},
	}
	return p
}

func (p *Proxy) matchRecord(path string) bool {
	for _, sub := range p.RecordResponses {
		if sub != "" && strings.Contains(path, sub) {
			return true
		}
	}
	return false
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.Requests.Add(1)
	if isGRPC(r) {
		p.Active.Add(1)
		defer p.Active.Add(-1)
		// İstemciden drone'a giden her mesaj = komut (Send, StagePlan, RunPlan, OpenSession, KeepAlive...)
		path, sess := r.URL.Path, r.Header.Get("x-fm-session")
		r.Body = &frameTap{rc: r.Body, on: func(flag byte, b []byte) { p.rec.Command(path, sess, flag != 0, b) }}
	}
	p.rp.ServeHTTP(w, r)
}

// maxTapFrame bir mesaj bundan büyükse tap o akışta izlemeyi bırakır (bellek birikmesin); veri yine AYNEN geçer.
const maxTapFrame = 16 << 20

// frameTap akıştan gRPC mesajlarını ([1B flag][4B len][payload]) ayıklar; veriyi DEĞİŞTİRMEDEN geçirir.
type frameTap struct {
	rc   io.ReadCloser
	on   func(flag byte, payload []byte)
	buf  bytes.Buffer
	dead bool // aşırı büyük/bozuk çerçeve: izleme kapalı, geçiş sürer
}

func (f *frameTap) Read(p []byte) (int, error) {
	n, err := f.rc.Read(p)
	if n > 0 && !f.dead {
		f.buf.Write(p[:n])
		for f.buf.Len() >= 5 {
			b := f.buf.Bytes()
			l := binary.BigEndian.Uint32(b[1:5])
			if l > maxTapFrame {
				f.dead = true
				f.buf = bytes.Buffer{}
				break
			}
			if len(b) < 5+int(l) {
				break
			}
			f.on(b[0], append([]byte(nil), b[5:5+int(l)]...)) // flag!=0: sıkıştırılmış, çözülmeden verilir
			f.buf.Next(5 + int(l))
		}
	}
	return n, err
}

func (f *frameTap) Close() error { return f.rc.Close() }
