//go:build pion

// ar-probe: gecikme kapısı ölçümü (docs/PLAN.md: "eklenen gecikme ≤ 80 ms").
//
//	ar-probe pair    -direct ws://DRONE/ws/ext -proxy ws://PROXY:PORT/ws/ext [-drone DRONE:PORT] [-dur 60s]
//	ar-probe run     -url ws://.../ws/ext -drone DRONE:PORT [-dur 60s] -out run.json
//	ar-probe compare direct.json proxied.json [-budget 80]
//
// pair (önerilen): iki izleyici AYNI makinede aynı anda; aynı kare iki yolda aynı SEI ts_mono_ns'i taşır, varış farkı
// proxy'nin eklediği gecikmedir (saat ofseti gerekmez). Ek yük: drone aynı anda iki izleyiciye yayın yapar; drone tek
// izleyiciye sınırlıysa ya da Wi-Fi doyuyorsa run + compare kullan. Başlıklar RALPH'ınkilerle aynı olmalı (-H ad=değer).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"sky/tools/ar-proxy/internal/clocksync"
	"sky/tools/ar-proxy/internal/gate"
	"sky/tools/ar-proxy/internal/viewer"
)

type hdrs []string

func (h *hdrs) String() string     { return strings.Join(*h, ",") }
func (h *hdrs) Set(v string) error { *h = append(*h, v); return nil }
func (h hdrs) header() http.Header {
	out := http.Header{}
	for _, kv := range h {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out.Set(strings.TrimSpace(k), strings.TrimSpace(v))
		}
	}
	return out
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "kullanım: ar-probe run|pair|compare ... (-h ile ayrıntı)")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "run":
		cmdRun(os.Args[2:])
	case "pair":
		cmdPair(os.Args[2:])
	case "compare":
		cmdCompare(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "bilinmeyen komut %q\n", os.Args[1])
		os.Exit(2)
	}
}

// collector bir izleyicinin varışlarını biriktirir.
type collector struct {
	mu                 sync.Mutex
	arr                []gate.Arrival
	at                 []time.Time
	aus, seiAUs, keyAU int
}

func (c *collector) on(a viewer.AU) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.aus++
	c.at = append(c.at, a.Arrival)
	if a.Key {
		c.keyAU++
	}
	if a.HasSEI {
		c.seiAUs++
		c.arr = append(c.arr, gate.Arrival{TsMonoNs: a.Stamp.TsMonoNs, At: a.Arrival})
	}
}

func (c *collector) run(url string, est *clocksync.Estimator, dur time.Duration) gate.Run {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := gate.Run{URL: url, DurationS: dur.Seconds(), AUs: c.aus, SEIAUs: c.seiAUs, KeyAUs: c.keyAU}
	r.AUIntervalMs, r.GapsOver100ms = gate.Intervals(c.at)
	if est != nil {
		var v []float64
		var unc int64
		for _, a := range c.arr {
			at := clocksync.Local(a.At)
			if loc, u, ok := est.CaptureLocal(a.TsMonoNs, at); ok {
				v = append(v, float64(at-loc)/1e6)
				unc = u
			}
		}
		r.CapToArrivalMs, r.ClockUncertMs = gate.Summarize(v), float64(unc)/1e6
	}
	return r
}

func startViewer(ctx context.Context, url string, h hdrs, c *collector, name string) {
	go func() {
		err := viewer.Run(ctx, viewer.Config{URL: url, Header: h.header(), OnAU: c.on,
			Log: func(f string, a ...any) { log.Printf("["+name+"] "+f, a...) }})
		if err != nil && ctx.Err() == nil {
			log.Printf("[%s] izleyici durdu: %v", name, err)
		}
	}()
}

func startClock(ctx context.Context, drone string, h hdrs) *clocksync.Estimator {
	if drone == "" {
		return nil
	}
	est := &clocksync.Estimator{}
	go (&clocksync.Prober{Drone: drone, Header: h.header(), Est: est, Log: log.Printf}).Run(ctx)
	return est
}

func write(out string, v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(b))
	if out != "" {
		if err := os.WriteFile(out, b, 0o644); err != nil {
			log.Fatal(err)
		}
	}
}

func ctxWith(dur time.Duration) (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	ctx, cancel := context.WithTimeout(ctx, dur)
	return ctx, func() { cancel(); stop() }
}

func cmdRun(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	url := fs.String("url", "", "ws://host/ws/ext (drone ya da proxy)")
	drone := fs.String("drone", "", "saat ofseti için drone host:port (GetSyncData); boşsa mutlak gecikme yok")
	dur := fs.Duration("dur", 60*time.Second, "ölçüm süresi")
	out := fs.String("out", "", "JSON çıktı dosyası")
	var h hdrs
	fs.Var(&h, "H", "başlık ad=değer (tekrarlanabilir)")
	fs.Parse(args)
	if *url == "" {
		log.Fatal("-url gerekli")
	}
	ctx, done := ctxWith(*dur + 5*time.Second)
	defer done()
	est := startClock(ctx, *drone, h)
	c := &collector{}
	vctx, vcancel := context.WithTimeout(ctx, *dur+5*time.Second)
	defer vcancel()
	startViewer(vctx, *url, h, c, "run")
	time.Sleep(5 * time.Second) // ofset örnekleri ve akış otursun; ölçüm bundan sonra
	c.mu.Lock()
	c.arr, c.at, c.aus, c.seiAUs, c.keyAU = nil, nil, 0, 0, 0
	c.mu.Unlock()
	select {
	case <-time.After(*dur):
	case <-ctx.Done():
	}
	write(*out, c.run(*url, est, *dur))
}

func cmdPair(args []string) {
	fs := flag.NewFlagSet("pair", flag.ExitOnError)
	direct := fs.String("direct", "", "drone'a doğrudan ws://DRONE/ws/ext")
	proxy := fs.String("proxy", "", "proxy'ye ws://PROXY:PORT/ws/ext")
	dur := fs.Duration("dur", 60*time.Second, "ölçüm süresi")
	budget := fs.Float64("budget", 80, "bütçe, ms (eklenen gecikme P95)")
	out := fs.String("out", "", "JSON çıktı dosyası")
	var h hdrs
	fs.Var(&h, "H", "başlık ad=değer (tekrarlanabilir)")
	fs.Parse(args)
	if *direct == "" || *proxy == "" {
		log.Fatal("-direct ve -proxy gerekli")
	}
	ctx, done := ctxWith(*dur + 10*time.Second)
	defer done()
	cd, cp := &collector{}, &collector{}
	startViewer(ctx, *direct, h, cd, "direct")
	startViewer(ctx, *proxy, h, cp, "proxy")
	time.Sleep(5 * time.Second)
	for _, c := range []*collector{cd, cp} {
		c.mu.Lock()
		c.arr, c.at, c.aus, c.seiAUs, c.keyAU = nil, nil, 0, 0, 0
		c.mu.Unlock()
	}
	select {
	case <-time.After(*dur):
	case <-ctx.Done():
	}
	cd.mu.Lock()
	cp.mu.Lock()
	// İki izleyici aynı makinede/aynı saatte: ofset yok; ağ yığını farkı için 2 ms belirsizlik payı.
	v := gate.Pair(cd.arr, cp.arr, *budget, 2)
	cp.mu.Unlock()
	cd.mu.Unlock()
	write(*out, map[string]any{"verdict": v, "direct": cd.run(*direct, nil, *dur), "proxied": cp.run(*proxy, nil, *dur)})
	if v.Result == "FAIL" {
		os.Exit(1)
	}
}

func cmdCompare(args []string) {
	fs := flag.NewFlagSet("compare", flag.ExitOnError)
	budget := fs.Float64("budget", 80, "bütçe, ms")
	fs.Parse(args)
	if fs.NArg() != 2 {
		log.Fatal("kullanım: ar-probe compare [-budget 80] direct.json proxied.json")
	}
	var d, p gate.Run
	for i, dst := range []*gate.Run{&d, &p} {
		b, err := os.ReadFile(fs.Arg(i))
		if err != nil {
			log.Fatal(err)
		}
		if err := json.Unmarshal(b, dst); err != nil {
			log.Fatal(err)
		}
	}
	v := gate.Compare(d, p, *budget)
	write("", v)
	if v.Result == "FAIL" {
		os.Exit(1)
	}
}
