package arworker

import (
	"bufio"
	"encoding/json"
	"net"
	"time"

	"sky/tools/ar-proxy/internal/sei"
)

// FakeOptions: testler ve piksel işi olmadan uçtan uca hat denemesi için sahte worker.
// AU'yu decode/encode ETMEZ: SEI'yi söker (gerçek encoder çıkışı SEI içermez) ve geri yollar.
type FakeOptions struct {
	Delay time.Duration // her AU için yapay işlem süresi
	Log   func(format string, args ...any)
	OnTel func(tel []byte) // AU_IN telemetri taşıyorsa çağrılır (testler)
}

// ServeFake l üzerinde bağlantıları kabul eder; her bağlantı bağımsız bir oturumdur. l kapanınca döner.
func ServeFake(l net.Listener, opt FakeOptions) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go serveFakeConn(c, opt)
	}
}

func serveFakeConn(c net.Conn, opt FakeOptions) {
	defer c.Close()
	br := bufio.NewReader(c)
	typ, body, err := ReadFrame(br)
	if err != nil || typ != TypeHello {
		return
	}
	var h Hello
	_ = json.Unmarshal(body, &h)
	rb, _ := json.Marshal(Ready{Proto: ProtoVersion, Decoder: "fake", Encoder: "fake", Render: "fake"})
	if WriteFrame(c, TypeReady, rb) != nil {
		return
	}
	waitKey := true
	forceKey := false
	for {
		typ, body, err := ReadFrame(br)
		if err != nil {
			return
		}
		switch typ {
		case TypeForceKey:
			forceKey = true
		case TypeAUIn:
			a, err := DecodeAUIn(body)
			if err != nil {
				return
			}
			if a.Telemetry != nil && opt.OnTel != nil {
				opt.OnTel(append([]byte(nil), a.Telemetry...))
			}
			if a.Flags&FlagDiscont != 0 {
				waitKey = true
			}
			if a.Flags&FlagKey != 0 {
				waitKey = false
			}
			if opt.Delay > 0 {
				time.Sleep(opt.Delay)
			}
			o := AUOut{ID: a.ID, RTPTS: a.RTPTS, Pose: Pose{OK: true, Tags: 6}}
			if waitKey {
				o.Flags |= FlagDropped
				if WriteFrame(c, TypeNeedKey) != nil {
					return
				}
			} else {
				o.AU = sei.Strip(a.AU)
				if a.Flags&FlagKey != 0 || forceKey {
					o.Flags |= FlagKey
				}
				forceKey = false
			}
			ob, _ := EncodeAUOut(o)
			if WriteFrame(c, TypeAUOut, ob) != nil {
				return
			}
		}
	}
}
