// SPDX-License-Identifier: GPL-2.0-or-later

// Command rdpprobe connects to an RDP server with the pure-Go client and
// reports how fast it decodes. It shows no picture. To make the workload
// repeatable it asks for a full-screen repaint (Refresh Rect PDU) at a fixed
// interval.
//
//	rdpprobe -addr host[:port] [-user NAME] [-size WxH] [-seconds N] [-refresh 500ms] [-json]
//	         [-gfx null|mf] [-png FILE] [-settle 1s] [-autodetect-conn]
//
// The password comes from RDPPROBE_PASSWORD, else from the credential store
// the app uses (key "password host:port"). It is never printed.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/png"
	"log/slog"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rdp"
	"github.com/si-mods/MyVNC/viewer"
)

// probe is the rdp.Handler; it only counts.
type probe struct {
	mu     sync.Mutex
	w, h   int
	dirty  int64 // pixels reported by Updated
	done   int
	stamps []time.Time
	resize int
}

func (p *probe) Resize(w, h int) {
	p.mu.Lock()
	p.w, p.h = w, h
	p.resize++
	p.mu.Unlock()
}
func (p *probe) Updated(r image.Rectangle) {
	p.mu.Lock()
	p.dirty += int64(r.Dx()) * int64(r.Dy())
	p.mu.Unlock()
}
func (p *probe) UpdateDone() {
	now := time.Now()
	p.mu.Lock()
	p.done++
	p.stamps = append(p.stamps, now)
	p.mu.Unlock()
}
func (*probe) Cursor(*image.RGBA, image.Point) {}
func (*probe) Bell()                           {}
func (*probe) Clipboard(string)                {}
func (*probe) Name(string)                     {}

type credential struct {
	User string `json:"user"`
	Pass string `json:"pass"`
}

// storedCredential tries the keys the app could have used for addr.
func storedCredential(addr string) (credential, string, bool) {
	host, _, _ := net.SplitHostPort(addr)
	for _, a := range []string{addr, "rdp://" + addr, "rdp://" + host, host} {
		// The probe is not the app: name the app's store (mygo.json identifier).
		b, err := mygo.Secrets.Service("simods.myvnc").Get("password " + a)
		if err != nil || len(b) == 0 {
			continue
		}
		var c credential
		if b[0] == '{' && json.Unmarshal(b, &c) == nil {
			return c, a, true
		}
		return credential{Pass: string(b)}, a, true
	}
	return credential{}, "", false
}

func pct(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	return d[min(len(d)-1, int(p*float64(len(d))))]
}

func fatal(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "rdpprobe: "+f+"\n", a...)
	os.Exit(1)
}

func main() {
	addr := flag.String("addr", "", "server host[:port] (port 3389 by default)")
	user := flag.String("user", "", "account name (default: the stored one)")
	size := flag.String("size", "1920x1080", "desktop size WxH")
	seconds := flag.Int("seconds", 20, "seconds to measure")
	refresh := flag.Duration("refresh", 500*time.Millisecond, "interval of full-screen Refresh Rect requests (0: none)")
	asJSON := flag.Bool("json", false, "print the result as JSON")
	startMenu := flag.Duration("startmenu", 0, "press the Windows key at this interval to open and close the Start menu, a changing workload (0: off)")
	gfx := flag.String("gfx", "", `offer the graphics pipeline: "null" with a null H.264 decoder (measures the server's H.264 stream, not decoding), "mf" with the platform's decoder (Media Foundation, VideoToolbox); "" off`)
	pngPath := flag.String("png", "", "write the final framebuffer to this PNG file")
	settle := flag.Duration("settle", time.Second, "with -png: after the measurement, send no input for this long before the capture, so the screen is stable")
	autoDetectConn := flag.Bool("autodetect-conn", false, "advertise CONNECTION_TYPE_AUTODETECT (0x07) instead of LAN (0x06) for live auto-detect probing")
	flag.Parse()
	if *addr == "" {
		flag.Usage()
		os.Exit(2)
	}
	var w, h int
	if _, err := fmt.Sscanf(*size, "%dx%d", &w, &h); err != nil || w <= 0 || h <= 0 {
		fatal("bad -size %q", *size)
	}
	a := *addr
	if _, _, err := net.SplitHostPort(a); err != nil {
		a = net.JoinHostPort(strings.Trim(a, "[]"), "3389")
	}

	pass, source := os.Getenv("RDPPROBE_PASSWORD"), "env RDPPROBE_PASSWORD"
	if pass == "" {
		if c, key, ok := storedCredential(a); ok && c.Pass != "" {
			pass, source = c.Pass, "credential store (key for "+key+")"
			if *user == "" {
				*user = c.User
			}
		} else {
			source = "none"
		}
	}
	fmt.Fprintf(os.Stderr, "rdpprobe: password source: %s\n", source)

	switch *gfx {
	case "":
		rdp.SetH264Decoder(nil) // the viewer registers its decoder on macOS
	case "null":
		rdp.SetH264Decoder(func() (rdp.H264Decoder, error) { return &nullH264{}, nil })
	case "mf":
		mf.SetLogger(debugLogger())
		d, err := viewer.OpenMFH264()
		if err != nil {
			fatal("-gfx mf: %v", err)
		}
		d.Close()
		rdp.SetH264Decoder(viewer.OpenMFH264)
	default:
		fatal("bad -gfx %q: want null or mf", *gfx)
	}
	p := &probe{w: w, h: h}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	c, err := rdp.Dial(ctx, a, rdp.Options{
		Username:           *user,
		Password:           pass,
		DesktopWidth:       w,
		DesktopHeight:      h,
		AutoDetectConnType: *autoDetectConn,
		Logger:             debugLogger(),
	}, p)
	cancel()
	if err != nil {
		fatal("connect: %v", err)
	}
	defer c.Close()
	runErr := make(chan error, 1)
	go func() { runErr <- c.Run() }()

	// The session is up: measure from here.
	cpu0, bytes0, dec0, t0 := cpuTime(), c.BytesReceived(), c.DecodeNs(), time.Now()
	p.mu.Lock()
	p.dirty, p.done, p.stamps = 0, 0, nil
	p.mu.Unlock()
	end := time.After(time.Duration(*seconds) * time.Second)
	var tick <-chan time.Time
	if *refresh > 0 {
		tk := time.NewTicker(*refresh)
		defer tk.Stop()
		tick = tk.C
	}
	var menuTick <-chan time.Time
	if *startMenu > 0 {
		tk := time.NewTicker(*startMenu)
		defer tk.Stop()
		menuTick = tk.C
	}
	refreshes, ended := 0, false
loop:
	for {
		select {
		case <-tick:
			if err := c.RefreshRect(image.Rect(0, 0, w, h)); err != nil {
				fatal("refresh: %v", err)
			}
			refreshes++
		case <-menuTick:
			const superL, superCode = 0xFFEB, 0xDB // Windows key: X keysym, QEMU code
			_ = c.KeyEventCode(superCode, superL, true)
			_ = c.KeyEventCode(superCode, superL, false)
		case err := <-runErr:
			fmt.Fprintf(os.Stderr, "rdpprobe: session ended early: %v\n", err)
			ended = true
			break loop
		case <-end:
			break loop
		}
	}
	wall := time.Since(t0)
	cpu := cpuTime() - cpu0
	recv, decNs := c.BytesReceived()-bytes0, c.DecodeNs()-dec0

	p.mu.Lock()
	done, dirty, fw, fh := p.done, p.dirty, p.w, p.h
	var gaps []time.Duration
	for i := 1; i < len(p.stamps); i++ {
		gaps = append(gaps, p.stamps[i].Sub(p.stamps[i-1]))
	}
	p.mu.Unlock()
	sort.Slice(gaps, func(i, j int) bool { return gaps[i] < gaps[j] })

	secs := wall.Seconds()
	fse := float64(dirty) / float64(fw*fh) // full-screen equivalents
	res := map[string]any{
		"addr": a, "size": fmt.Sprintf("%dx%d", fw, fh), "password_source": source,
		"duration_s": secs, "refresh_requests": refreshes,
		"bytes": recv, "mbit_per_s": float64(recv) * 8 / 1e6 / secs,
		"decode_ms_total": float64(decNs) / 1e6,
		"updates":         done, "updates_per_s": float64(done) / secs,
		"dirty_pixels": dirty, "fullscreen_equivalents": fse, "fullscreen_equivalents_per_s": fse / secs,
		"update_interval_p50_ms": float64(pct(gaps, 0.50)) / 1e6,
		"update_interval_p95_ms": float64(pct(gaps, 0.95)) / 1e6,
		"cpu_s":                  cpu.Seconds(), "cpu_percent_of_one_core": cpu.Seconds() / secs * 100,
	}
	var gs rdp.GFXStats
	if *gfx != "" {
		gs = c.GFXStats()
		res["gfx"] = gs
		// queueDepth of the Frame Acknowledge PDUs: bytes of graphics PDUs
		// received and not yet decoded; frames: End Frames among them.
		q := map[string]any{"acks": gs.Acks, "max_bytes": gs.QueueDepthMax, "max_frames": gs.QueuedFramesMax}
		if gs.Acks > 0 {
			q["avg_bytes"] = float64(gs.QueueDepthSum) / float64(gs.Acks)
			q["avg_frames"] = float64(gs.QueuedFramesSum) / float64(gs.Acks)
		}
		res["queue_depth"] = q
	}
	ad := c.AutoDetectStats()
	res["autodetect"] = ad
	if *pngPath != "" {
		if err := capture(c, runErr, ended, *settle, *pngPath); err != nil {
			fatal("png: %v", err)
		}
		res["png"] = *pngPath
	}
	if fse > 0 {
		res["decode_ms_per_fullscreen"] = float64(decNs) / 1e6 / fse
	}
	if *asJSON {
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(b))
		return
	}
	fmt.Printf("server            %s (%s)\n", a, res["size"])
	fmt.Printf("duration          %.1f s, %d refresh requests\n", secs, refreshes)
	fmt.Printf("received          %d bytes, %.2f Mbit/s\n", recv, res["mbit_per_s"])
	fmt.Printf("decode time       %.0f ms total", res["decode_ms_total"])
	if fse > 0 {
		fmt.Printf(", %.2f ms per full-screen equivalent", res["decode_ms_per_fullscreen"])
	}
	fmt.Println()
	fmt.Printf("updates           %d, %.1f/s; interval p50 %.1f ms, p95 %.1f ms\n", done, res["updates_per_s"],
		res["update_interval_p50_ms"], res["update_interval_p95_ms"])
	fmt.Printf("dirty pixels      %d = %.1f full-screen equivalents, %.2f/s\n", dirty, fse, fse/secs)
	fmt.Printf("process CPU       %.2f s = %.0f%% of one core\n", cpu.Seconds(), res["cpu_percent_of_one_core"])
	if gs.Acks > 0 {
		fmt.Printf("queue depth       %d acks; max %d B, %d frames; avg %.0f B, %.2f frames\n", gs.Acks,
			gs.QueueDepthMax, gs.QueuedFramesMax, float64(gs.QueueDepthSum)/float64(gs.Acks), float64(gs.QueuedFramesSum)/float64(gs.Acks))
	}
	fmt.Printf("auto-detect       %d RTT, %d bandwidth (last %d B in %d ms), %d results (avg RTT %d ms, %d kbit/s), %d heartbeats\n",
		ad.RTTResponses, ad.BandwidthResults, ad.LastByteCount, ad.LastTimeDeltaMs,
		ad.NetCharResults, ad.AverageRTTMs, ad.BandwidthKbps, ad.Heartbeats)
	if *pngPath != "" {
		fmt.Printf("framebuffer       %s\n", *pngPath)
	}
}

// capture waits settle with no input sent, ends the session and writes its
// framebuffer to path. Run draws into the framebuffer, so it is read only
// once Run has returned.
func capture(c *rdp.Client, runErr <-chan error, ended bool, settle time.Duration, path string) error {
	if !ended {
		select {
		case <-time.After(settle):
		case <-runErr:
			ended = true
		}
	}
	c.Close()
	if !ended {
		<-runErr
	}
	fb := c.Framebuffer()
	if fb == nil {
		return fmt.Errorf("no framebuffer")
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := png.Encode(f, fb); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// nullH264 stands in for a hardware decoder: it decodes nothing and gives a
// grey picture, so the probe measures what the server sends over the
// graphics pipeline without a platform decoder.
type nullH264 struct{ pic rdp.YUV420 }

func (n *nullH264) Decode(au []byte, pic *rdp.YUV420) (bool, error) {
	const w, h = 4096, 2304 // covers any surface the probe asks for
	if len(pic.Y) < w*h {
		pic.Y = bytes.Repeat([]byte{128}, w*h)
		pic.Cb = bytes.Repeat([]byte{128}, w*h/4)
		pic.Cr = bytes.Repeat([]byte{128}, w*h/4)
	}
	pic.Width, pic.Height, pic.YStride, pic.CStride = w, h, w, w/2
	return true, nil
}

func (n *nullH264) Close() {}

// debugLogger writes the client's debug log to stderr when RDPPROBE_DEBUG is set.
func debugLogger() *slog.Logger {
	if os.Getenv("RDPPROBE_DEBUG") == "" {
		return nil
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
}
