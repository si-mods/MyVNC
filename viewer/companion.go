// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"context"
	"image"
	"slices"
	"time"

	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb/ard/media"
)

const defaultCompanionCaps = companion.CapH264 |
	companion.CapHEVC |
	companion.CapChroma444 |
	companion.Cap120Hz |
	companion.CapVirtualDisplay |
	companion.CapAudioPCM |
	companion.CapWindowGather |
	companion.CapCoreHIDTouch |
	companion.CapClipboard |
	companion.CapCursorShape |
	companion.CapUDPMedia |
	companion.CapLinkProbe |
	companion.CapParity

// decodes444 reports whether a GPU decodes HEVC 4:4:4 in mode m. In software it
// is too slow for a desktop's size and frame rate.
func decodes444(m mf.Mode, gpus []mf.GPU) bool {
	return m != mf.Software && slices.ContainsFunc(gpus, func(g mf.GPU) bool {
		return slices.Contains(g.Profiles, mf.ProfileHEVCMain444)
	})
}

// ConnectCompanion dials a Mac Companion host over MYC1 v1 TLS 1.3 with mutual
// HMAC-SHA256 authentication and returns a Session backed by it.
// post runs UI-thread callbacks.
func ConnectCompanion(ctx context.Context, addr string, opt companion.Options, dec mf.Mode, post func(func())) (*Session, error) {
	return connectCompanion(ctx, addr, opt, dec, post, nil)
}

// ConnectCompanionHeadless is ConnectCompanion without a window or sound:
// onFrame is the Session's OnFrame and gets each picture, on the decoding
// goroutine. post must run its function at once.
func ConnectCompanionHeadless(ctx context.Context, addr string, opt companion.Options, dec mf.Mode, post func(func()), onFrame func(*image.RGBA, []image.Rectangle)) (*Session, error) {
	return connectCompanion(ctx, addr, opt, dec, post, onFrame)
}

func connectCompanion(ctx context.Context, addr string, opt companion.Options, dec mf.Mode, post func(func()), onFrame func(*image.RGBA, []image.Rectangle)) (*Session, error) {
	if opt.Caps == 0 {
		opt.Caps = defaultCompanionCaps
		if decodes444(dec, mf.GPUs()) {
			opt.Caps |= companion.CapHEVC444
		}
		if onFrame == nil && decodesAAC() {
			opt.Caps |= companion.CapAudioAAC
		}
	}
	targetFPS := int(opt.MaxFPS)
	if targetFPS <= 0 {
		targetFPS = 120
	} else {
		targetFPS = min(max(targetFPS, 30), 120)
	}
	opt.MaxFPS = uint16(targetFPS)

	// Keep the video pipe uncapped at 120 Hz so minor network jitter does not
	// cause fpsThrottled/allowShow to drop alternate frames.
	pipeMaxFPS := 0
	// Without a window every picture counts: the last one before the screen
	// stops must not fall to the cap.
	if targetFPS < 120 && onFrame == nil {
		pipeMaxFPS = targetFPS
	}

	s := &Session{
		post:    post,
		free:    make(chan struct{}, 1),
		wake:    make(chan struct{}, 1),
		done:    make(chan struct{}),
		OnFrame: onFrame,
	}
	s.free <- struct{}{}
	s.n.encoding.Store(-1)
	s.compFPS.Store(int32(targetFPS))
	s.compRate = newCompanionRate(opt.MaxKbps)
	s.compLog = opt.Logger

	s.video = newVideoPipeWithHooks(dec, pipeMaxFPS, func() {
		if cc := s.compClient.Load(); cc != nil {
			_ = cc.RequestKeyframe()
		}
	}, s.ShowMedia, videoHooks{
		showRGBA:   s.showMedia,
		showBuffer: s.ShowMediaBuffer,
		showShared: s.ShowMediaShared,
		showNV12:   s.ShowMediaYUV,
		showAYUV:   s.ShowMediaAYUV,
		rotated:    func() bool { return onFrame != nil || s.rotation.Load() != 0 }, // as RGBA
	}, func(err error) {
		if s.post != nil {
			s.post(func() {
				if s.OnMediaFallback != nil {
					s.OnMediaFallback(err)
				}
			})
		}
	}, nil, nil, &s.n, opt.Logger, nil)

	opt.OnLinkRate = func(kbps int) {
		if s.compRate != nil {
			s.compRate.measured(kbps)
			s.sendCompanionTarget()
		}
	}
	cc, err := companion.Dial(ctx, addr, opt, companionHandler{s: s})
	if err != nil {
		s.video.close()
		return nil, err
	}
	w := cc.Welcome()
	s.compClient.Store(cc)
	s.compHostName = w.HostName
	s.encrypted.Store(cc.Encrypted())
	s.compCaps.Store(uint32(w.Caps))
	s.compRefresh.Store(int32(w.RefreshHz))
	s.compVirtual.Store(w.Caps&companion.CapVirtualDisplay != 0)
	if w.PixelW > 0 && w.PixelH > 0 {
		s.fbSize.Store(int64(w.PixelW)<<32 | int64(w.PixelH))
	}
	go s.writer()
	return s, nil
}

// IsCompanion reports whether this Session is backed by a Mac Companion client.
func (s *Session) IsCompanion() bool {
	return s.compClient.Load() != nil
}

// CompanionUDP reports whether the Mac's pictures and sound arrive over UDP now.
func (s *Session) CompanionUDP() bool {
	cc := s.compClient.Load()
	return cc != nil && cc.MediaUDP()
}

// CompanionHostName returns the host name reported in the Mac Companion Welcome message.
func (s *Session) CompanionHostName() string {
	return s.compHostName
}

// CompanionCaps returns the capability bitmask advertised by the companion host.
func (s *Session) CompanionCaps() companion.Caps {
	return companion.Caps(s.compCaps.Load())
}

// CompanionRefreshHz returns the active display refresh rate reported by the host.
func (s *Session) CompanionRefreshHz() int {
	return int(s.compRefresh.Load())
}

// CompanionVirtual reports whether the active host display is virtual.
func (s *Session) CompanionVirtual() bool {
	return s.compVirtual.Load()
}

// CompanionGathered reports whether windows are currently gathered onto the virtual display.
func (s *Session) CompanionGathered() bool {
	return s.compGathered.Load()
}

// GatherWindows asks the Mac Companion host to gather windows onto the virtual
// display, or restore them when restore is true.
func (s *Session) GatherWindows(restore bool) error {
	cc := s.compClient.Load()
	if cc == nil {
		return companion.ErrClosed
	}
	return cc.GatherWindows(restore)
}

// SendTouch forwards multi-touch contacts to a Mac Companion host supporting CoreHID touch.
// It clones and unrotates contacts for the session's display rotation, then queues the
// write asynchronously on the session writer goroutine so the UI thread never blocks.
func (s *Session) SendTouch(contacts []companion.TouchContact) error {
	if s.compClient.Load() == nil {
		return companion.ErrClosed
	}
	cp := slices.Clone(contacts)
	if deg := int(s.rotation.Load()); deg != 0 {
		for i := range cp {
			cp[i].X, cp[i].Y = unrotateNorm(cp[i].X, cp[i].Y, deg)
		}
	}
	s.send(input{cf: func(c *companion.Client) error { return c.TouchEvent(cp) }})
	return nil
}

func unrotateNorm(x, y float32, deg int) (float32, float32) {
	switch deg {
	case 90:
		return y, 1 - x
	case 180:
		return 1 - x, 1 - y
	case 270:
		return 1 - y, x
	}
	return x, y
}

// Scroll queues a smooth pixel scroll event on a Mac Companion session.
func (s *Session) Scroll(dx, dy float32, phase uint8) {
	if s.compClient.Load() == nil {
		return
	}
	s.send(input{cf: func(c *companion.Client) error {
		return c.ScrollEvent(companion.ScrollEvent{DX: dx, DY: dy, Phase: phase})
	}})
}

// RequestKeyframe asks the server/encoder for an immediate IDR/keyframe.
func (s *Session) RequestKeyframe() {
	if s.compClient.Load() != nil {
		s.send(input{cf: func(c *companion.Client) error { return c.RequestKeyframe() }})
		return
	}
	s.requestMediaKeyframe()
}

// SetClipboard sends local clipboard text to the remote host.
func (s *Session) SetClipboard(text string) {
	s.SendClipboard(text)
}

type companionHandler struct{ s *Session }

func (h companionHandler) OnVideoFrame(f companion.VideoFrame) { h.s.onCompanionVideo(f) }
func (h companionHandler) OnAudioFrame(f companion.AudioFrame) { h.s.onCompanionAudio(f) }
func (h companionHandler) OnDisplayChanged(d companion.DisplayChanged) {
	h.s.onCompanionDisplayChanged(d)
}
func (h companionHandler) OnGatherResult(r companion.GatherResult) { h.s.onCompanionGatherResult(r) }
func (h companionHandler) OnClipboard(text string)                 { h.s.Clipboard(text) }

// OnCursorShape shows the host's cursor at the local pointer, as RFB cursors.
func (h companionHandler) OnCursorShape(c companion.CursorShape) {
	w, ht := int(c.Width), int(c.Height)
	h.s.Cursor(&image.RGBA{Pix: c.Pix, Stride: 4 * w, Rect: image.Rect(0, 0, w, ht)},
		image.Pt(int(c.HotX), int(c.HotY)))
}

func (s *Session) onCompanionVideo(f companion.VideoFrame) {
	if s.video == nil || len(f.Data) == 0 {
		return
	}
	var codec media.Codec
	switch f.Codec {
	case companion.CodecH264:
		codec = media.H264
	case companion.CodecHEVC:
		codec = media.HEVC
	default:
		return
	}
	if f.Width > 0 && f.Height > 0 {
		s.fbSize.Store(int64(f.Width)<<32 | int64(f.Height))
	}
	if s.onVideoForTest != nil {
		s.onVideoForTest(f)
	}
	s.companionFeedback(time.Now(), f)
	// Clone f.Data because UnmarshalVideoFrame may alias the frame buffer and
	// videoPipe decodes asynchronously on another goroutine.
	nals := splitAnnexB(slices.Clone(f.Data))
	if len(nals) == 0 {
		return
	}
	s.video.push(&media.Unit{
		Codec:     codec,
		Timestamp: uint32(f.PTSUs),
		NALs:      nals,
		Key:       f.Keyframe(),
	})
}

// companionFeedback tells the host the bitrate the link and the decoder can
// take. The target already accounts for the delay, so the report's own network
// fields stay zero: a host would cut the bitrate for a long round trip, which a
// distant Mac has without any congestion.
func (s *Session) companionFeedback(now time.Time, f companion.VideoFrame) {
	r := s.compRate
	if r == nil || f.PTSUs == 0 {
		return
	}
	before := r.target
	if cc := s.compClient.Load(); cc != nil && r.due(now) {
		r.loss = cc.MediaLoss()
	}
	if !r.observe(now, time.Duration(f.PTSUs)*time.Microsecond, len(f.Data)) {
		return
	}
	if r.target < before && s.compLog != nil {
		s.compLog.Info("companion: link congested, bitrate lowered", "kbps", r.target, "from", before, "delayMs", r.lastStanding.Milliseconds(), "lossPermille", r.loss)
	}
	s.sendCompanionTarget()
}

func (s *Session) sendCompanionTarget() {
	target := s.compRate.target
	if c := int(s.n.mediaCapKbps.Load()); c > 0 {
		target = min(target, c)
	}
	fb := companion.Feedback{TargetBitrateKbps: uint32(target), MaxFPS: uint16(s.compFPS.Load())}
	s.send(input{cf: func(c *companion.Client) error { return c.SendFeedback(fb) }})
}

func (s *Session) onCompanionAudio(f companion.AudioFrame) {
	if s.OnFrame != nil {
		return
	}
	switch f.Format {
	case 0, companion.AudioPCM16LE:
	case companion.AudioAAC:
		pcm, err := s.compAAC.decode(f)
		if err != nil && s.compLog != nil {
			s.compLog.Warn("companion: decoding sound", "err", err)
		}
		f.Data = pcm
	default:
		return
	}
	rate := int(f.SampleRate)
	ch := int(f.Channels)
	if rate < 8000 || rate > 192000 || ch < 1 || ch > 8 || len(f.Data) == 0 {
		return
	}
	frameBytes := 2 * ch
	n := len(f.Data) - len(f.Data)%frameBytes
	if n == 0 {
		return
	}
	s.compMu.Lock()
	select {
	case <-s.done:
		s.compMu.Unlock()
		return
	default:
	}
	if s.compAudio == nil || s.compAudioRate != rate || s.compAudioCh != ch {
		if s.compAudio != nil {
			s.compAudio.close()
		}
		if s.disableAudioDevice {
			s.compAudio = newPCMBuffer(rate, ch, &s.muted)
		} else {
			s.compAudio = newPCMPlayer(rate, ch, &s.muted)
		}
		s.compAudioRate = rate
		s.compAudioCh = ch
	}
	p := s.compAudio
	s.compMu.Unlock()
	p.write(f.Data[:n])
}

func (s *Session) closeCompanionAudio() {
	s.compMu.Lock()
	p := s.compAudio
	s.compAudio = nil
	s.compAudioRate = 0
	s.compAudioCh = 0
	s.compMu.Unlock()
	if p != nil {
		p.close()
	}
	s.compAAC.close()
}

func (s *Session) onCompanionDisplayChanged(d companion.DisplayChanged) {
	if d.RefreshHz > 0 {
		s.compRefresh.Store(int32(d.RefreshHz))
	}
	s.compVirtual.Store(d.Virtual)
	if d.PixelW > 0 && d.PixelH > 0 {
		s.fbSize.Store(int64(d.PixelW)<<32 | int64(d.PixelH))
	}
	if s.OnFrame != nil {
		s.DisplayLaid(int(d.PixelW), int(d.PixelH))
	}
	if s.post != nil {
		s.post(func() {})
	}
}

func (s *Session) onCompanionGatherResult(r companion.GatherResult) {
	if r.Status == companion.GatherOK {
		if r.Moved > 0 {
			s.compGathered.Store(true)
		} else if r.Restored > 0 {
			s.compGathered.Store(false)
		}
	}
	if s.post != nil {
		s.post(func() {
			if s.OnGatherResult != nil {
				s.OnGatherResult(r)
			}
		})
	}
}

func (s *Session) sendCompanionPointer(cc *companion.Client, mask uint16, x, y int) error {
	// Translate legacy RFB wheel bits (8=up, 16=down, 32=left, 64=right) to MDP ScrollEvent.
	if mask&(8|16|32|64) != 0 {
		var dx, dy float32
		if mask&8 != 0 {
			dy += 36
		}
		if mask&16 != 0 {
			dy -= 36
		}
		if mask&32 != 0 {
			dx += 36
		}
		if mask&64 != 0 {
			dx -= 36
		}
		if dx != 0 || dy != 0 {
			if err := cc.ScrollEvent(companion.ScrollEvent{DX: dx, DY: dy}); err != nil {
				return err
			}
		}
	}
	w, h := s.companionSize()
	nx := normalizeCoord(x, w)
	ny := normalizeCoord(y, h)
	cur := rfbMaskToCompanionButtons(mask)
	prev := s.compBtn
	s.compBtn = cur
	kind := companion.PointerMove
	if cur&^prev != 0 {
		kind = companion.PointerDown
	} else if prev&^cur != 0 {
		kind = companion.PointerUp
	}
	return cc.PointerEvent(companion.PointerEvent{
		X:       nx,
		Y:       ny,
		Buttons: cur,
		Kind:    kind,
	})
}

func (s *Session) companionSize() (int, int) {
	sz := s.fbSize.Load()
	return int(sz >> 32), int(uint32(sz))
}

func normalizeCoord(v, size int) float32 {
	if size <= 1 {
		return 0
	}
	return min(max(float32(v)/float32(size-1), 0), 1)
}

// rfbMaskToCompanionButtons translates RFB button bits (1=left, 2=middle, 4=right)
// to MYC1 Companion button bits (0x01=left, 0x02=right, 0x04=middle).
func rfbMaskToCompanionButtons(mask uint16) uint8 {
	var b uint8
	if mask&1 != 0 {
		b |= 0x01
	}
	if mask&4 != 0 {
		b |= 0x02
	}
	if mask&2 != 0 {
		b |= 0x04
	}
	return b
}

// splitAnnexB splits an Annex-B bitstream into individual NAL units without
// start codes so media.Unit.AnnexB does not double-prepend start codes. If data
// contains no start codes, it is returned as a single NAL slice.
func splitAnnexB(data []byte) [][]byte {
	if len(data) == 0 {
		return nil
	}
	var nals [][]byte
	start := -1
	for i := 0; i+2 < len(data); {
		scLen := 0
		if data[i] == 0 && data[i+1] == 0 {
			if data[i+2] == 1 {
				scLen = 3
			} else if i+3 < len(data) && data[i+2] == 0 && data[i+3] == 1 {
				scLen = 4
			}
		}
		if scLen > 0 {
			if start >= 0 && i > start {
				nals = append(nals, data[start:i])
			}
			i += scLen
			start = i
			continue
		}
		i++
	}
	if start >= 0 {
		if start < len(data) {
			nals = append(nals, data[start:])
		}
		return nals
	}
	return [][]byte{data}
}
