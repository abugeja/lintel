// Command lintel-lab exercises pieces of Lintel against a real camera.
//
//	lintel-lab capture -host 192.168.1.151 -user ... -pass ... -out clip.mp4
//
// captures a tier for a few seconds and writes it with Lintel's fMP4 writer,
// so ffprobe/ffmpeg can check the output decodes.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/abugeja/lintel/pkg/axis"
	"github.com/abugeja/lintel/pkg/fmp4"
)

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "events" {
		events()
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "hub" {
		hub()
		return
	}
	if len(os.Args) < 2 || os.Args[1] != "capture" {
		fmt.Fprintln(os.Stderr, "usage: lintel-lab capture|events|hub [flags]")
		os.Exit(2)
	}
	fs := flag.NewFlagSet("capture", flag.ExitOnError)
	host := fs.String("host", "192.168.1.151", "camera address")
	ws := fs.Bool("ws", false, "tunnel RTSP over the camera's WebSocket endpoint")
	user := fs.String("user", os.Getenv("CAM_USER"), "VAPIX user")
	pass := fs.String("pass", os.Getenv("CAM_PASS"), "VAPIX password")
	w := fs.Int("w", 3840, "width")
	h := fs.Int("h", 2160, "height")
	fps := fs.Int("fps", 25, "frame rate")
	dur := fs.Duration("t", 10*time.Second, "capture time")
	out := fs.String("out", "clip.mp4", "output file")
	_ = fs.Parse(os.Args[2:])

	cam := &axis.Camera{Host: *host, User: *user, Password: *pass}
	if *ws {
		cam.RTSPHosts = []string{"ws://" + *host}
	}
	tier := axis.Tier{Width: *w, Height: *h, FPS: *fps, MaxKbps: 5000, GOP: *fps * 2}

	var vps, sps, pps []byte
	type fr struct {
		avcc []byte
		pts  uint32
		key  bool
		wall time.Time
	}
	var gops [][]fr
	ctx, cancel := context.WithTimeout(context.Background(), *dur)
	defer cancel()
	axis.Debug = log.Printf
	dumped := 0
	err := cam.Stream(ctx, tier, func(au axis.AccessUnit) {
		if dumped < 3 {
			nals, _ := fmp4.SplitAVCC(au.AVCC)
			var types []byte
			for _, n := range nals {
				types = append(types, fmp4.NALType(n))
			}
			log.Printf("au %d: %d bytes, nal types %v", dumped, len(au.AVCC), types)
			dumped++
		}
		if vps == nil && au.VPS != nil {
			vps, sps, pps = au.VPS, au.SPS, au.PPS
		}
		avcc, key, v, s, p, err := fmp4.CleanSample(au.AVCC)
		if err != nil || len(avcc) == 0 {
			return
		}
		if v != nil {
			vps = v
		}
		if s != nil {
			sps = s
		}
		if p != nil {
			pps = p
		}
		f := fr{avcc, au.PTS, key, au.Received}
		if key {
			gops = append(gops, []fr{f})
		} else if len(gops) > 0 {
			gops[len(gops)-1] = append(gops[len(gops)-1], f)
		}
	})
	if err != nil && err != context.DeadlineExceeded {
		log.Fatal(err)
	}
	if sps == nil || len(gops) < 2 {
		log.Fatalf("not enough video: sps=%v gops=%d", sps != nil, len(gops))
	}
	gops = gops[:len(gops)-1] // drop the incomplete last GOP

	init, err := fmp4.Init(fmp4.Track{Width: uint16(*w), Height: uint16(*h), VPS: vps, SPS: sps, PPS: pps})
	if err != nil {
		log.Fatal(err)
	}
	file := append([]byte(nil), init...)
	var t uint64
	frames := 0
	for i, g := range gops {
		samples := make([]fmp4.Sample, len(g))
		for j, f := range g {
			d := uint32(90000 / *fps)
			if j+1 < len(g) {
				d = g[j+1].pts - f.pts
			} else if i+1 < len(gops) {
				d = gops[i+1][0].pts - f.pts
			}
			samples[j] = fmp4.Sample{AVCC: f.avcc, Duration: d, Key: f.key}
		}
		frag, err := fmp4.Fragment(uint32(i+1), t, g[0].wall, samples)
		if err != nil {
			log.Fatal(err)
		}
		for _, s := range samples {
			t += uint64(s.Duration)
		}
		frames += len(g)
		file = append(file, frag...)
	}
	if err := os.WriteFile(*out, file, 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("wrote %s: %d GOPs, %d frames, %.1f s, %d bytes\n", *out, len(gops), frames, float64(t)/90000, len(file))
}

// events lists AOA scenarios and prints matching events for a while.
func events() {
	fs := flag.NewFlagSet("events", flag.ExitOnError)
	host := fs.String("host", "192.168.1.151", "camera address")
	dur := fs.Duration("t", 20*time.Second, "how long to listen")
	_ = fs.Parse(os.Args[2:])
	cam := &axis.Camera{Host: *host, User: os.Getenv("CAM_USER"), Password: os.Getenv("CAM_PASS")}
	axis.Debug = log.Printf
	ctx, cancel := context.WithTimeout(context.Background(), *dur)
	defer cancel()
	sc, err := cam.Scenarios(ctx)
	if err != nil {
		log.Printf("scenarios: %v", err)
	}
	for _, s := range sc {
		fmt.Printf("scenario %d %q (%s) topic %s\n", s.ID, s.Name, s.Type, s.Topic())
	}
	topics := []string{"tns1:VideoSource/MotionAlarm"}
	for _, s := range sc {
		topics = append(topics, s.Topic())
	}
	cam.Events(ctx, topics, func(e axis.Event) {
		fmt.Printf("%s %s active=%v known=%v %v\n", time.Now().Format("15:04:05"), e.Topic, e.Active, e.Known, e.Data)
	})
}
