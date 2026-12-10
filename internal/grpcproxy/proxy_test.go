package grpcproxy

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func frame(b []byte) []byte {
	h := make([]byte, 5)
	binary.BigEndian.PutUint32(h[1:], uint32(len(b)))
	return append(h, b...)
}

// Sahte drone: h2c gRPC echo + trailer. Proxy üzerinden istemci h2c ile bağlanır.
func TestGrpcPassthroughWithTrailers(t *testing.T) {
	drone := http.NewServeMux()
	drone.HandleFunc("/svc.S/Echo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Fm-Session") != "abc" {
			t.Errorf("metadata taşınmadı: %v", r.Header)
		}
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status")
		w.Write(body)
		w.Header().Set("Grpc-Status", "0")
	})
	dh := &http.Server{Handler: drone, Protocols: new(http.Protocols)}
	dh.Protocols.SetUnencryptedHTTP2(true)
	dl, _ := net.Listen("tcp", "127.0.0.1:0")
	go dh.Serve(dl)
	defer dh.Close()

	var cmds [][]byte
	p := New(dl.Addr().String(), nil)
	p.rec = nil
	_ = cmds

	ph := &http.Server{Handler: p, Protocols: new(http.Protocols)}
	ph.Protocols.SetUnencryptedHTTP2(true)
	ph.Protocols.SetHTTP1(true)
	pl, _ := net.Listen("tcp", "127.0.0.1:0")
	go ph.Serve(pl)
	defer ph.Close()

	ct := &http.Transport{Protocols: new(http.Protocols)}
	ct.Protocols.SetUnencryptedHTTP2(true)
	req, _ := http.NewRequest("POST", "http://"+pl.Addr().String()+"/svc.S/Echo", bytes.NewReader(frame([]byte("hello"))))
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("Te", "trailers")
	req.Header.Set("X-Fm-Session", "abc")
	resp, err := (&http.Client{Transport: ct}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if !bytes.Equal(b, frame([]byte("hello"))) {
		t.Fatalf("gövde değişti: %q", b)
	}
	if resp.ProtoMajor != 2 || resp.Trailer.Get("Grpc-Status") != "0" {
		t.Fatalf("proto=%d trailer=%v", resp.ProtoMajor, resp.Trailer)
	}
}

func TestHTTP1RestPassthrough(t *testing.T) {
	ds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("rest:" + r.URL.Path)) }))
	defer ds.Close()
	p := New(ds.Listener.Addr().String(), nil)
	ps := httptest.NewServer(p)
	defer ps.Close()
	r, err := http.Get(ps.URL + "/api/x")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	if string(b) != "rest:/api/x" {
		t.Fatal(string(b))
	}
}

// Aşırı büyük çerçeve: tap izlemeyi bırakır ama veri AYNEN geçer, bellek birikmez.
func TestFrameTapOversizePassesThrough(t *testing.T) {
	hdr := []byte{0, 0xff, 0xff, 0xff, 0xff} // len = 4 GiB-1
	body := append(hdr, bytes.Repeat([]byte{7}, 1000)...)
	called := 0
	ft := &frameTap{rc: io.NopCloser(bytes.NewReader(body)), on: func(byte, []byte) { called++ }}
	got, err := io.ReadAll(ft)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("veri değişti: err=%v len=%d", err, len(got))
	}
	if called != 0 || !ft.dead || ft.buf.Len() != 0 {
		t.Fatalf("called=%d dead=%v buf=%d", called, ft.dead, ft.buf.Len())
	}
}

func TestFrameTapParsesNormalFrames(t *testing.T) {
	var got [][]byte
	in := append(frame([]byte("a")), frame([]byte("bcd"))...)
	ft := &frameTap{rc: io.NopCloser(bytes.NewReader(in)), on: func(_ byte, b []byte) { got = append(got, b) }}
	io.Copy(io.Discard, ft)
	if len(got) != 2 || string(got[0]) != "a" || string(got[1]) != "bcd" {
		t.Fatalf("%q", got)
	}
}

func TestMatchRecord(t *testing.T) {
	p := &Proxy{RecordResponses: []string{"GetStatus", ""}}
	if !p.matchRecord("/mvc.Camera/GetStatus") || p.matchRecord("/mvc.Camera/Other") {
		t.Fatal("eşleşme yanlış")
	}
}
