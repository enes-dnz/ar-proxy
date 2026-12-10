//go:build pion

package main

import (
	"log"
	"net"
	"time"

	"sky/tools/ar-proxy/internal/camws"
	"sky/tools/ar-proxy/internal/recorder"
	"sky/tools/ar-proxy/internal/rtcrelay"
	"sky/tools/ar-proxy/internal/sei"
)

// newCameraHandlers her RALPH oturumu için ayrı bir WebRTC rölesi üretir. Drone'dan gelen video
// (RTP aynen aktarılırken) ayrıca access unit olarak recorder'a yazılır: video.h264 (SPS/PPS/SEI görmek
// ve P0 için gerçek görüntü). Aynı anda birden çok RALPH oturumu varsa akışlar aynı dosyada karışır.
func newCameraHandlers(droneAddr string, rec *recorder.Recorder) func(*camws.Session) camws.Handler {
	host, _, err := net.SplitHostPort(droneAddr)
	if err != nil {
		host = droneAddr
	}
	return func(s *camws.Session) camws.Handler {
		r, err := rtcrelay.New(s, host)
		if err != nil {
			log.Printf("rtcrelay: %v (oturum saf aktarımla devam eder)", err)
			return nil
		}
		r.Stats = relayStats
		r.OnAU = func(au []byte) {
			videoAUs.Add(1)
			if st, ok := sei.Parse(au); ok {
				seiAUs.Add(1)
				relayStats.SEI(time.Now(), st.TsMonoNs)
			}
			rec.Video(au) // asla bloklanmaz; kuyruk taşarsa rec_video_dropped artar
		}
		r.OnEvent = rec.Event
		return r
	}
}
