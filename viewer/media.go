// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"errors"
	"fmt"
	"image"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/native"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb/ard/media"
)

// ARD High Performance: the media stream's pictures, decoded with Media
// Foundation, as cmd/ardprobe's decoder.

// videoDecoder is what the pipeline needs of an mf.Decoder.
type videoDecoder interface {
	Decode(annexB []byte, t int64) ([]mf.Frame, error)
	DecodeHidden(annexB []byte, t int64) (int, error)
	Info() mf.Info
	Close()
}

// bufferVideoDecoder is an optional videoDecoder extension (macOS VideoToolbox)
// that returns a GPU-backed pixel buffer without copying planes to CPU memory.
type bufferVideoDecoder interface {
	DecodeBuffer(annexB []byte) (mf.PixelBuffer, bool, error)
}

// nv12VideoDecoder is an optional videoDecoder extension that writes decoded
// 4:2:0 NV12 planes directly into dst without converting to RGBA.
type nv12VideoDecoder interface {
	DecodeNV12(annexB []byte, dst *mf.NV12) (bool, error)
}

// ayuvVideoDecoder is an optional videoDecoder extension that writes decoded
// packed 4:4:4 AYUV pixels directly into dst without converting to RGBA.
type ayuvVideoDecoder interface {
	DecodeAYUV(annexB []byte, dst *mf.AYUV) (bool, error)
}

// sharedVideoDecoder is an optional videoDecoder extension (Windows DXVA)
// that exports a GPU-decoded picture as a DXGI NT shared handle.
// CommitShared must be called only when the caller accepts the returned frame
// for presentation so rejected frames do not overwrite an in-flight ring slot.
type sharedVideoDecoder interface {
	DecodeShared(annexB []byte) (mf.SharedFrame, bool, error)
	CommitShared()
}

// pixelBuffers, sharedTextures, releasePixelBuffer, and readPixelBuffer default
// to package mf / runtime.GOOS; tests replace them to exercise direct-presentation
// paths on any OS.
var (
	pixelBuffers       = mf.PixelBuffers
	sharedTextures     = runtime.GOOS == "windows"
	releasePixelBuffer = mf.ReleasePixelBuffer
	readPixelBuffer    = mf.ReadPixelBuffer
)

// newVideoDecoder opens a decoder for a codec; tests replace it.
var newVideoDecoder = func(c media.Codec, m mf.Mode) (videoDecoder, error) {
	mc := mf.HEVC
	if c == media.H264 {
		mc = mf.H264
	}
	mf.SetSharedAdapterLUID(native.GPUAdapterLUID())
	d, err := mf.NewDecoder(mc, m)
	if err != nil {
		return nil, err
	}
	return d, nil
}

// NoDecoderError is the fallback when nothing here decodes the codec the
// Mac sends.
type NoDecoderError struct {
	Codec media.Codec
	Err   error
}

func (e *NoDecoderError) Error() string { return fmt.Sprintf("no %v decoder: %v", e.Codec, e.Err) }
func (e *NoDecoderError) Unwrap() error { return e.Err }

// videoQueue is how many access units may wait for the decoder, about
// half a second at 60 Hz: a 1920x1080 4:4:4 keyframe takes the software
// HEVC decoder some 60 ms, and the pictures behind it wait.
const videoQueue = 32

// unseenBehind is how many newer units must wait for a picture to be
// decoded unseen: with one waiting, showing it costs a frame of latency
// and keeps the frame rate up while the decoder is near its limit.
const unseenBehind = 2

// hwFailures is how many key pictures in a row failing end a hardware
// decoder, as RustDesk counts; the first key picture failing ends it at
// once. Predicted pictures fail in any decoder while a lost one is
// awaited, so they count only when hwStuck of them fail in a row after a
// key picture decoded: about a second at 60 Hz, a keyframe request
// unanswered.
const (
	hwFailures = 3
	hwStuck    = 60
)

// hwHealth counts one decoder's failures; run's goroutine.
type hwHealth struct {
	keyOK    bool // a key picture decoded
	keyFails int  // key pictures failing in a row
	stuck    int  // predicted pictures failing in a row
}

func (h *hwHealth) ok(key bool) {
	h.keyOK = h.keyOK || key
	h.keyFails, h.stuck = 0, 0
}

// failed notes an error and says whether it ends the decoder.
func (h *hwHealth) failed(key bool) bool {
	if key {
		h.keyFails++
		return !h.keyOK || h.keyFails >= hwFailures
	}
	if h.keyOK {
		h.stuck++
	}
	return h.stuck >= hwStuck
}

// videoPipe decodes access units on a goroutine of its own: the media
// receiver must not block, so a full queue drops the unit and asks for a
// keyframe, as every later picture predicts from it; so does a decoding
// error. A picture with unseenBehind newer ones queued is decoded but not
// converted or shown, which lets a decoder that is a little slow catch up.
type videoPipe struct {
	units    chan *media.Unit
	done     chan struct{}
	initMode mf.Mode
	mode     mf.Mode
	maxFPS   int       // display cap, 0 for the stream's rate
	lastShow time.Time // when the last picture was shown
	keyframe func()    // asks the Mac for a keyframe
	// show has a decoded picture, how it came and the decoder, returning
	// whether it was accepted for display.
	show          func(img *image.RGBA, how string, dec mf.Info) bool
	showBuffer    func(buf mf.PixelBuffer, how string, dec mf.Info)
	showShared    func(f mf.SharedFrame, how string, dec mf.Info) bool
	showNV12      func(img *mf.NV12, how string, dec mf.Info) bool
	showAYUV      func(img *mf.AYUV, how string, dec mf.Info) bool
	rotated       func() bool
	nv12Ring      [3]mf.NV12
	nv12Idx       int
	ayuvRing      [3]mf.AYUV
	ayuvIdx       int
	noCodec       func(error) // nothing decodes the codec: give up
	preferH264    func()      // switch Auto HEVC stream to H.264 4:2:0
	h264Requested bool        // run's goroutine: preferH264 fired once
	n             *counters   // the session's, for the statistics overlay

	winBytes int64  // mediaBytes at the window's start
	fellBack string // why the GPU was given up mid-stream; run's goroutine
	// win is the limiter's second: recv and drops from push's goroutine,
	// the rest from run's.
	recv, drops atomic.Int64
	win         decodeWindow
	lim         decodeLimiter
	// background is a hidden session: showCap and capNow follow it. capMu
	// guards limCap, the limiter's cap, and sentCap, what setCap last got.
	background atomic.Bool
	setCap     func(kbps int)
	capMu      sync.Mutex
	limCap     int
	sentCap    int
	capChecked bool // run's goroutine: the stream's cap was sent once
	// bands decodes compound pictures (tilesPerFrame > 1), one decoder
	// per band; nil until the first compound unit.
	bands bandComposer
	// decode-stall recovery: the escalator's ladder, run's goroutine;
	// lastPic is the unix ns of the last decoded picture. tick asks run
	// to reopen the decoder via rebuildReq.
	esc        media.Escalator
	lastPic    atomic.Int64
	escSaved   int // cap to restore after a stall cut, 0 for none
	rebuildReq atomic.Bool
	// heartbeatTick, when streamStats is set, logs the stream's health
	// once every thirty ticks; nil in a Standard session. p.log is the
	// session's logger; streamStats is replaced by tests.
	heartbeats  int
	log         *slog.Logger
	streamStats func() *media.Stats // the session's MediaStream().Stats(); replaced by tests
}

type videoHooks struct {
	showRGBA   func(img *image.RGBA, how string, dec mf.Info) bool
	showBuffer func(buf mf.PixelBuffer, how string, dec mf.Info)
	showShared func(f mf.SharedFrame, how string, dec mf.Info) bool
	showNV12   func(img *mf.NV12, how string, dec mf.Info) bool
	showAYUV   func(img *mf.AYUV, how string, dec mf.Info) bool
	rotated    func() bool
	preferH264 func()
}

func newVideoPipe(m mf.Mode, maxFPS int, keyframe func(), show func(*image.RGBA, string, mf.Info), noCodec func(error), setCap func(kbps int), limitFPS func(), n *counters) *videoPipe {
	return newVideoPipeWithHeartbeat(m, maxFPS, keyframe, show, noCodec, setCap, limitFPS, n, nil, nil)
}

func newVideoPipeWithHeartbeat(m mf.Mode, maxFPS int, keyframe func(), show func(*image.RGBA, string, mf.Info), noCodec func(error), setCap func(kbps int), limitFPS func(), n *counters, log *slog.Logger, streamStats func() *media.Stats) *videoPipe {
	return newVideoPipeWithHooks(m, maxFPS, keyframe, show, videoHooks{}, noCodec, setCap, limitFPS, n, log, streamStats)
}

func newVideoPipeWithHooks(m mf.Mode, maxFPS int, keyframe func(), show func(*image.RGBA, string, mf.Info), hooks videoHooks, noCodec func(error), setCap func(kbps int), limitFPS func(), n *counters, log *slog.Logger, streamStats func() *media.Stats) *videoPipe {
	showRGBA := hooks.showRGBA
	if showRGBA == nil && show != nil {
		showRGBA = func(img *image.RGBA, how string, dec mf.Info) bool {
			show(img, how, dec)
			return true
		}
	}
	p := &videoPipe{units: make(chan *media.Unit, videoQueue), done: make(chan struct{}), initMode: m, mode: m,
		maxFPS: maxFPS, keyframe: keyframe, show: showRGBA,
		showBuffer: hooks.showBuffer, showShared: hooks.showShared, showNV12: hooks.showNV12, showAYUV: hooks.showAYUV, rotated: hooks.rotated,
		noCodec: noCodec, preferH264: hooks.preferH264, n: n, log: log, streamStats: streamStats}
	p.setCap = setCap
	p.lim.set = func(kbps int) {
		n.mediaCapKbps.Store(int64(kbps))
		p.capMu.Lock()
		p.limCap = kbps
		p.sendCap(false)
		p.capMu.Unlock()
	}
	p.lim.limitFPS = limitFPS
	go p.run()
	return p
}

// push is media.StreamConfig.OnUnit.
func (p *videoPipe) push(u *media.Unit) {
	for _, n := range u.NALs {
		p.n.mediaBytes.Add(int64(len(n)))
	}
	p.recv.Add(1)
	select {
	case p.units <- u:
	case <-p.done:
	default:
		p.drops.Add(1)
		p.keyframe()
	}
}

func (p *videoPipe) close() { close(p.done) }

// Background limits for a session whose tab is not shown.
const (
	backgroundFPS  = 2    // pictures shown a second
	backgroundKbps = 2000 // decode cap, kbit/s
)

// showCap is the display cap now, 0 for the stream's rate. The background
// cap never raises a lower one the user set.
func (p *videoPipe) showCap() int {
	if p.background.Load() {
		if p.maxFPS > 0 {
			return min(backgroundFPS, p.maxFPS)
		}
		return backgroundFPS
	}
	return p.maxFPS
}

// capNow is the decode cap the stream gets: the smaller of the limiter's
// and the background cap, ignoring zeros. capMu is held.
func (p *videoPipe) capNow() int {
	c := p.limCap
	if p.background.Load() && (c == 0 || c > backgroundKbps) {
		c = backgroundKbps
	}
	return c
}

// sendCap tells setCap the cap when it changed, or always with force.
// capMu is held.
func (p *videoPipe) sendCap(force bool) {
	c := p.capNow()
	if (c != p.sentCap || force) && p.setCap != nil {
		p.setCap(c)
	}
	p.sentCap = c
}

// setBackground turns the background limits on or off, any goroutine, and
// says if it changed. Off asks for a keyframe so the picture is sharp.
func (p *videoPipe) setBackground(on bool) bool {
	if !p.background.CompareAndSwap(!on, on) {
		return false
	}
	p.capMu.Lock()
	p.sendCap(false)
	p.capMu.Unlock()
	if !on {
		p.keyframe()
	}
	return true
}

// resendCap sends a cap that is not the limiter's own once the stream is
// up, as setCap does nothing before; run's goroutine, at the first unit.
func (p *videoPipe) resendCap() {
	if p.capChecked {
		return
	}
	p.capChecked = true
	p.capMu.Lock()
	if p.capNow() != 0 {
		p.sendCap(true)
	}
	p.capMu.Unlock()
}

// heartbeatTick logs the High Performance stream's health once every
// thirty seconds; the reference implementation's 30 s heartbeat, at
// VNCPaneView.swift:718. The videoPipe's own tick goroutine.
func (p *videoPipe) heartbeatTick() {
	if p.streamStats == nil {
		return
	}
	if st := p.streamStats(); st != nil {
		p.heartbeat(st)
	}
}

// heartbeat logs one line that explains a media stream: the video leg's
// datagram and SRTP tallies, the pictures since the last key, the RCTL
// bandwidth estimate and the losses, so a teardown explains itself.
func (p *videoPipe) heartbeat(st *media.Stats) {
	if p.log == nil {
		return
	}
	p.log.Info("viewer: high performance heartbeat",
		"highPerformance", true,
		"videoDgrams", st.Video.Datagrams,
		"videoSrtpOK", st.Video.SRTPOK,
		"videoSrtpForged", st.Video.SRTPForged,
		"videoRtcpOK", st.Video.RTCPOK,
		"videoReadErrors", st.Video.ReadErrors,
		"sinceKey", st.SinceKey,
		"targetKbps", st.TargetKbps,
		"lost", st.Lost,
		"late", st.Late,
		"missing", st.Missing,
		"recoveries", st.Recoveries,
		"rr", st.RR,
		"rctl", st.RCTL,
		"units", st.Units,
		"decodeCapKbps", p.n.mediaCapKbps.Load(),
	)
}

func (p *videoPipe) run() {
	var dec videoDecoder
	var codec media.Codec
	var nonNV12, nonAYUV, noShared bool
	var t int64
	var hw hwHealth // of dec
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	last := time.Now()
	defer func() {
		if dec != nil {
			dec.Close()
		}
		p.bands.close()
	}()
	for {
		var u *media.Unit
		select {
		case u = <-p.units:
		case now := <-tick.C:
			p.tick(now.Sub(last))
			last = now
			continue
		case <-p.done:
			return
		}
		p.resendCap()
		if p.rebuildReq.CompareAndSwap(true, false) && dec != nil {
			// The stall ladder gave up on this decoder: reopen it and
			// start over from a keyframe.
			dec.Close()
			dec = nil
			nonNV12, nonAYUV, noShared = false, false, false
			p.keyframe()
			continue
		}
		if dec == nil || u.Codec != codec {
			if dec != nil {
				dec.Close()
				dec = nil
			}
			// If HEVC fell back to software before requesting H.264, let the
			// switched H.264 stream open in the configured mode (e.g. Auto GPU).
			if u.Codec != codec && u.Codec == media.H264 && p.h264Requested && p.mode != p.initMode {
				p.mode = p.initMode
				p.fellBack = ""
			}
			d, err := newVideoDecoder(u.Codec, p.mode)
			if err != nil {
				if errors.Is(err, mf.ErrNoDecoder) {
					if u.Codec == media.HEVC && p.preferH264 != nil && !p.h264Requested {
						p.h264Requested = true
						p.preferH264()
						continue
					}
					// Again after a retry, which then falls back again.
					p.noCodec(&NoDecoderError{u.Codec, err})
					continue
				}
				p.keyframe()
				continue
			}
			dec, codec, nonNV12, nonAYUV, noShared = d, u.Codec, false, false, false
			hw = hwHealth{}
		}
		depth := len(p.units)
		p.win.sample(depth)
		var frames []mf.Frame
		var err error
		start := time.Now()
		if u.BandSizes != nil { // a compound picture: one bitstream per band
			var (
				img  *image.RGBA
				info mf.Info
				derr error
			)
			if depth >= unseenBehind {
				var n int
				n, derr = p.bands.decodeHidden(u, t, p.mode)
				p.n.mediaDecoded.Add(int64(n))
				if derr == nil && n > 0 && len(p.bands.bands) > 0 {
					p.maybePreferH264(codec, p.bands.bands[0].Info())
				}
			} else {
				img, info, derr = p.bands.decode(u, t, p.mode)
				if img != nil {
					p.n.mediaDecoded.Add(1)
					p.maybePreferH264(codec, info)
				}
			}
			took := time.Since(start)
			p.n.mediaDecodeNs.Add(int64(took))
			p.win.decoded++
			p.win.decodeNs += int64(took)
			t += 166666 // 100 ns units at 60 Hz
			if derr != nil {
				if errors.Is(derr, mf.ErrNoDecoder) {
					if u.Codec == media.HEVC && p.preferH264 != nil && !p.h264Requested {
						p.h264Requested = true
						p.preferH264()
						continue
					}
					p.noCodec(&NoDecoderError{u.Codec, derr})
					continue
				}
				p.keyframe()
				if hw.failed(u.Key) && p.mode != mf.Software {
					p.fellBack = fmt.Sprintf("hardware decode failed, using software: %v", derr)
					p.mode = mf.Software
					p.bands.close()
					p.maybePreferH264(codec, mf.Info{})
				}
				continue
			}
			hw.ok(u.Key)
			if img != nil && p.showFrame(img, codec, info) {
				p.bands.advance()
			}
			continue
		}
		var shownDirect bool
		if depth >= unseenBehind {
			var n int
			n, err = dec.DecodeHidden(u.AnnexB(), t)
			p.n.mediaDecoded.Add(int64(n))
			if err == nil && n > 0 {
				p.maybePreferH264(codec, dec.Info())
			}
		} else {
			au := u.AnnexB()
			isRotated := p.rotated != nil && p.rotated()
			if !isRotated {
				if pixelBuffers && !nonNV12 && p.showBuffer != nil {
					if bd, ok := dec.(bufferVideoDecoder); ok {
						buf, got, berr := bd.DecodeBuffer(au)
						if errors.Is(berr, mf.ErrNotNV12) || errors.Is(berr, mf.ErrNoPixelBuffer) || errors.Is(berr, mf.ErrNoYUV) {
							nonNV12 = true
							if errors.Is(berr, mf.ErrNotNV12) && buf.Fallback != nil {
								if buf.Ref != 0 {
									releasePixelBuffer(buf.Ref)
								}
								shownDirect = true
								p.n.mediaDecoded.Add(1)
								frames = []mf.Frame{{RGBA: buf.Fallback, Time: t}}
							} else if buf.Ref != 0 {
								releasePixelBuffer(buf.Ref)
							}
						} else {
							shownDirect = true
							err = berr
							if err == nil && got {
								p.n.mediaDecoded.Add(1)
								p.maybePreferH264(codec, dec.Info())
								info, allow := p.allowShow(dec.Info())
								if !allow {
									releasePixelBuffer(buf.Ref)
								} else {
									p.showBuffer(buf, mediaMode(codec, info.Output, image.Rect(0, 0, buf.Width, buf.Height)), info)
								}
							} else if buf.Ref != 0 {
								releasePixelBuffer(buf.Ref)
							}
						}
					}
				} else if !pixelBuffers {
					if sharedTextures && !noShared && p.showShared != nil {
						if sd, ok := dec.(sharedVideoDecoder); ok {
							if p.fpsThrottled() {
								var n int
								n, err = dec.DecodeHidden(au, t)
								p.n.mediaDecoded.Add(int64(n))
								shownDirect = true
								if err == nil && n > 0 {
									p.lastPic.Store(time.Now().UnixNano())
									p.maybePreferH264(codec, dec.Info())
								}
							} else {
								sf, got, serr := sd.DecodeShared(au)
								if errors.Is(serr, mf.ErrNoSharedTexture) {
									noShared = true
									if sf.Fallback != nil {
										fb := sf.Fallback
										sf.Fallback = nil
										shownDirect = true
										p.n.mediaDecoded.Add(1)
										frames = []mf.Frame{{RGBA: fb, Time: t}}
									}
								} else if errors.Is(serr, mf.ErrSharedBusy) {
									shownDirect = true
									if sf.Fallback != nil {
										fb := sf.Fallback
										sf.Fallback = nil
										p.n.mediaDecoded.Add(1)
										frames = []mf.Frame{{RGBA: fb, Time: t}}
									}
								} else {
									shownDirect = true
									err = serr
									if err == nil && got {
										p.n.mediaDecoded.Add(1)
										p.maybePreferH264(codec, dec.Info())
										p.lastPic.Store(time.Now().UnixNano())
										info := dec.Info()
										if p.fellBack != "" && info.Fallback == "" {
											info.Fallback = p.fellBack
										}
										if !p.fpsThrottled() && p.showShared(sf, mediaMode(codec, sf.Format, image.Rect(0, 0, sf.Width, sf.Height)), info) {
											if p.showCap() > 0 {
												p.lastShow = time.Now()
											}
											sd.CommitShared()
										}
									}
								}
							}
						}
					}
					if !shownDirect && !nonNV12 && p.showNV12 != nil {
						if nd, ok := dec.(nv12VideoDecoder); ok {
							dst := &p.nv12Ring[p.nv12Idx]
							got, nerr := nd.DecodeNV12(au, dst)
							if errors.Is(nerr, mf.ErrNotNV12) || errors.Is(nerr, mf.ErrNoYUV) || errors.Is(nerr, mf.ErrNoPixelBuffer) {
								nonNV12 = true
								if errors.Is(nerr, mf.ErrNotNV12) && dst.Fallback != nil {
									fb := dst.Fallback
									dst.Fallback = nil
									shownDirect = true
									p.n.mediaDecoded.Add(1)
									frames = []mf.Frame{{RGBA: fb, Time: t}}
								} else {
									dst.Fallback = nil
								}
							} else {
								dst.Fallback = nil
								shownDirect = true
								err = nerr
								if err == nil && got {
									p.n.mediaDecoded.Add(1)
									p.maybePreferH264(codec, dec.Info())
									info, allow := p.allowShow(dec.Info())
									if allow && p.showNV12(dst, mediaMode(codec, info.Output, image.Rect(0, 0, dst.Width, dst.Height)), info) {
										p.nv12Idx = (p.nv12Idx + 1) % len(p.nv12Ring)
									}
								}
							}
						}
					}
					if !shownDirect && !nonAYUV && p.showAYUV != nil {
						if ad, ok := dec.(ayuvVideoDecoder); ok {
							dst := &p.ayuvRing[p.ayuvIdx]
							got, aerr := ad.DecodeAYUV(au, dst)
							if errors.Is(aerr, mf.ErrNotAYUV) || errors.Is(aerr, mf.ErrNoYUV) {
								nonAYUV = true
								if errors.Is(aerr, mf.ErrNotAYUV) && dst.Fallback != nil {
									fb := dst.Fallback
									dst.Fallback = nil
									shownDirect = true
									p.n.mediaDecoded.Add(1)
									frames = []mf.Frame{{RGBA: fb, Time: t}}
								} else {
									dst.Fallback = nil
								}
							} else {
								dst.Fallback = nil
								shownDirect = true
								err = aerr
								if err == nil && got {
									p.n.mediaDecoded.Add(1)
									p.maybePreferH264(codec, dec.Info())
									info, allow := p.allowShow(dec.Info())
									if allow && p.showAYUV(dst, mediaMode(codec, info.Output, image.Rect(0, 0, dst.Width, dst.Height)), info) {
										p.ayuvIdx = (p.ayuvIdx + 1) % len(p.ayuvRing)
									}
								}
							}
						}
					}
				}
			}
			if !shownDirect {
				frames, err = dec.Decode(au, t)
				p.n.mediaDecoded.Add(int64(len(frames)))
			}
		}
		took := time.Since(start)
		p.n.mediaDecodeNs.Add(int64(took))
		p.win.decoded++
		p.win.decodeNs += int64(took)
		t += 166666 // 100 ns units at 60 Hz
		if err != nil {
			p.keyframe()
			if dec.Info().GPU != "" && hw.failed(u.Key) {
				// The GPU does not decode this stream: its picture
				// would freeze. Software for the rest of the pipe.
				p.fellBack = fmt.Sprintf("hardware decode failed, using software: %v", err)
				p.mode = mf.Software
				dec.Close()
				dec = nil
				nonNV12, nonAYUV, noShared = false, false, false
				p.maybePreferH264(codec, mf.Info{})
				continue
			}
		} else {
			hw.ok(u.Key)
		}
		if len(frames) > 0 {
			f := frames[len(frames)-1]
			info := dec.Info()
			p.maybePreferH264(codec, info)
			p.showFrame(f.RGBA, codec, info)
		}
	}
}

// maybePreferH264 asks for H.264 4:2:0 once if an Auto HEVC stream ended up
// on software decoding (at open or after mid-stream GPU fallback).
func (p *videoPipe) maybePreferH264(codec media.Codec, info mf.Info) {
	if p.h264Requested || p.preferH264 == nil || codec != media.HEVC {
		return
	}
	if p.fellBack != "" || info.GPU == "" {
		p.h264Requested = true
		p.preferH264()
	}
}

// fpsThrottled reports whether the display FPS cap would suppress a picture
// shown right now, without advancing lastShow.
func (p *videoPipe) fpsThrottled() bool {
	if fps := p.showCap(); fps > 0 {
		return time.Since(p.lastShow) < time.Second/time.Duration(fps)
	}
	return false
}

// allowShow records a decoded picture, applies the display FPS cap, and
// attaches any mid-stream fallback reason to info.
func (p *videoPipe) allowShow(info mf.Info) (mf.Info, bool) {
	p.lastPic.Store(time.Now().UnixNano())
	if fps := p.showCap(); fps > 0 {
		if gap := time.Second / time.Duration(fps); time.Since(p.lastShow) < gap {
			return info, false // decoded for its references, not shown
		}
		p.lastShow = time.Now()
	}
	if p.fellBack != "" && info.Fallback == "" {
		info.Fallback = p.fellBack
	}
	return info, true
}

// showFrame records a decoded picture, applies the display FPS cap,
// attaches any mid-stream fallback reason, and hands it to show. It reports
// whether the frame was accepted for display.
func (p *videoPipe) showFrame(img *image.RGBA, codec media.Codec, info mf.Info) bool {
	info, ok := p.allowShow(info)
	if !ok || p.show == nil {
		return false
	}
	return p.show(img, mediaMode(codec, info.Output, img.Rect), info)
}

// mediaMode says how the pictures come, as "HEVC 4:4:4 1920×1080".
func mediaMode(c media.Codec, output string, r image.Rectangle) string {
	chroma := ""
	switch output {
	case "NV12", "420v", "420f":
		chroma = " 4:2:0"
	case "AYUV", "444v", "444f":
		chroma = " 4:4:4"
	}
	return fmt.Sprintf("%v%s %d×%d", c, chroma, r.Dx(), r.Dy())
}
