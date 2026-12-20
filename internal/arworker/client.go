package arworker

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"sky/tools/ar-proxy/internal/latency"
)

// Handlers worker'dan gelenler. Out okuyucu goroutine'inden çağrılır: yavaş olmamalı.
type Handlers struct {
	Out     func(AUOut)
	NeedKey func()
	Down    func(error) // bağlantı koptu (Close ile kapatılınca ÇAĞRILMAZ)
}

// Client tek bir worker oturumu: bir RALPH oturumuna karşılık gelen decoder/encoder/poz durumu.
type Client struct {
	Ready Ready

	conn   net.Conn
	h      Handlers
	q      chan []byte // yazılacak hazır çerçeveler; tek yazıcı goroutine
	done   chan struct{}
	once   sync.Once
	closed atomic.Bool
	active atomic.Bool

	Sent, Dropped, Recv atomic.Uint64

	rttMu sync.Mutex
	rtt   *latency.Series // Submit -> AU_OUT, ms
	sent  [256]atomic.Int64
}

const queueCap = 16

// Dial worker'a bağlanır, Hello gönderir, Ready bekler.
func Dial(network, addr string, hello Hello, h Handlers, timeout time.Duration) (*Client, error) {
	conn, err := net.DialTimeout(network, addr, timeout)
	if err != nil {
		return nil, err
	}
	hello.Proto = ProtoVersion
	hb, _ := json.Marshal(hello)
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if err := WriteFrame(conn, TypeHello, hb); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReaderSize(conn, 1<<20)
	typ, body, err := ReadFrame(br)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("arworker: ready bekleniyordu: %w", err)
	}
	var rd Ready
	if typ != TypeReady || json.Unmarshal(body, &rd) != nil || rd.Proto != ProtoVersion {
		conn.Close()
		return nil, fmt.Errorf("arworker: beklenmeyen el sıkışma (tür %d, %q)", typ, body)
	}
	_ = conn.SetDeadline(time.Time{})
	c := &Client{Ready: rd, conn: conn, h: h, q: make(chan []byte, queueCap), done: make(chan struct{}), rtt: latency.NewSeries(512)}
	c.active.Store(true)
	go c.writeLoop()
	go c.readLoop(br)
	return c, nil
}

func (c *Client) Active() bool { return c.active.Load() }

func (c *Client) fail(err error) {
	c.once.Do(func() {
		c.active.Store(false)
		close(c.done)
		c.conn.Close()
		if !c.closed.Load() && c.h.Down != nil {
			c.h.Down(err)
		}
	})
}

// Close oturumu kapatır (Down çağrılmaz).
func (c *Client) Close() {
	c.closed.Store(true)
	c.fail(nil)
}

func (c *Client) writeLoop() {
	for {
		select {
		case <-c.done:
			return
		case f := <-c.q:
			_ = c.conn.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
			if _, err := c.conn.Write(f); err != nil {
				c.fail(fmt.Errorf("arworker yazma: %w", err))
				return
			}
		}
	}
}

func frame(typ byte, body []byte) []byte {
	var sb sliceWriter
	_ = WriteFrame(&sb, typ, body)
	return sb.b
}

type sliceWriter struct{ b []byte }

func (s *sliceWriter) Write(p []byte) (int, error) { s.b = append(s.b, p...); return len(p), nil }

// Submit bir access unit'i worker'a kuyruklar. ASLA bloklanmaz: kuyruk doluysa false döner
// (çağıran bunu referans kaybı sayıp IDR bekler).
func (c *Client) Submit(id, rtpTS uint32, key, discont bool, au []byte) bool {
	return c.SubmitTel(id, rtpTS, key, discont, au, nil)
}

// SubmitTel Submit + o kareye eşlenmiş drone durumu JSON'u (worker'da dünyaya çapalama için; nil olabilir).
func (c *Client) SubmitTel(id, rtpTS uint32, key, discont bool, au, tel []byte) bool {
	if !c.active.Load() {
		return false
	}
	if len(c.q) > queueCap-4 { // son 4 yer kontrol mesajlarına ayrılı
		c.Dropped.Add(1)
		return false
	}
	var fl byte
	if key {
		fl |= FlagKey
	}
	if discont {
		fl |= FlagDiscont
	}
	f := frame(TypeAUIn, EncodeAUIn(AUIn{ID: id, RTPTS: rtpTS, Flags: fl, AU: au, Telemetry: tel}))
	c.sent[id&255].Store(time.Now().UnixNano())
	select {
	case c.q <- f:
		c.Sent.Add(1)
		return true
	default:
		c.Dropped.Add(1)
		return false
	}
}

func (c *Client) control(typ byte, body []byte) {
	if !c.active.Load() {
		return
	}
	select {
	case c.q <- frame(typ, body):
	default:
	}
}

// ForceKeyframe worker encoder'ından sıradaki çıkışı IDR yapmasını ister (RALPH PLI).
func (c *Client) ForceKeyframe() { c.control(TypeForceKey, nil) }

// SetScene canlı sahne güncellemesi (scene.json içeriği).
func (c *Client) SetScene(sceneJSON []byte) { c.control(TypeScene, sceneJSON) }

func (c *Client) readLoop(br *bufio.Reader) {
	for {
		typ, body, err := ReadFrame(br)
		if err != nil {
			c.fail(err)
			return
		}
		switch typ {
		case TypeAUOut:
			o, err := DecodeAUOut(body)
			if err != nil {
				c.fail(err)
				return
			}
			c.Recv.Add(1)
			if t0 := c.sent[o.ID&255].Load(); t0 != 0 {
				c.rttMu.Lock()
				c.rtt.Add(float64(time.Now().UnixNano()-t0) / 1e6)
				c.rttMu.Unlock()
			}
			if c.h.Out != nil {
				c.h.Out(o)
			}
		case TypeNeedKey:
			if c.h.NeedKey != nil {
				c.h.NeedKey()
			}
		}
	}
}

// RTT Submit -> AU_OUT süresi özeti (ms): worker'ın decode+poz+render+encode + soket payı.
func (c *Client) RTT() latency.Summary {
	c.rttMu.Lock()
	defer c.rttMu.Unlock()
	return c.rtt.Summary()
}

var ErrInactive = errors.New("arworker: oturum aktif değil")
