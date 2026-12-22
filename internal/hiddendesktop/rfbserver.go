// SPDX-License-Identifier: GPL-2.0-or-later

// Package hiddendesktop serves a Windows CreateDesktop hidden desktop over the
// RFB 3.8 (VNC) protocol so MyVNC viewers and "MyVNC --mcp" can inspect and
// control background Windows applications without disturbing the active
// Default desktop's windows, focus, or mouse pointer.
package hiddendesktop

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/si-mods/MyVNC/rfb/auth"
)

const (
	rfbVersion   = "RFB 003.008\n"
	secTypeNone  = 1
	secTypeVnc   = 2
	encRaw       = 0
	encTight     = 7
	tileSize     = 128
	maxCutText   = 16 << 20
	maxEncodings = 256
)

// Backend supplies screen frames and receives pointer/keyboard input for a
// hidden desktop (or a fake desktop in tests).
type Backend interface {
	Size() (w, h int)
	Capture() (*image.RGBA, error)
	PointerEvent(x, y int, buttonMask uint8)
	KeyEvent(keysym uint32, down bool)
	Close() error
}

// ServerConfig configures the RFB 3.8 server.
type ServerConfig struct {
	DesktopName string
	Password    string
	AllowNoAuth bool
	FPS         int
	JPEGQuality int
	Log         *slog.Logger
}

// Server speaks RFB 3.8 to one or more VNC clients backed by a Backend.
type Server struct {
	backend Backend
	cfg     ServerConfig
	log     *slog.Logger

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}
}

// NewServer constructs an RFB 3.8 server over backend.
func NewServer(backend Backend, cfg ServerConfig) (*Server, error) {
	if backend == nil {
		return nil, errors.New("hiddendesktop: nil backend")
	}
	if cfg.Password == "" && !cfg.AllowNoAuth {
		return nil, errors.New("hiddendesktop: password required unless AllowNoAuth is set")
	}
	if cfg.DesktopName == "" {
		cfg.DesktopName = "MyVNC-Hidden"
	}
	if cfg.FPS <= 0 {
		cfg.FPS = 20
	} else if cfg.FPS > 60 {
		cfg.FPS = 60
	}
	if cfg.JPEGQuality <= 0 {
		cfg.JPEGQuality = 75
	} else if cfg.JPEGQuality < 10 {
		cfg.JPEGQuality = 10
	} else if cfg.JPEGQuality > 95 {
		cfg.JPEGQuality = 95
	}
	lg := cfg.Log
	if lg == nil {
		lg = slog.Default()
	}
	return &Server{
		backend: backend,
		cfg:     cfg,
		log:     lg,
		conns:   make(map[net.Conn]struct{}),
	}, nil
}

// Serve accepts VNC clients on ln until ctx is cancelled or ln is closed.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	s.mu.Lock()
	s.closed = false
	s.mu.Unlock()
	stopDone := make(chan struct{})
	defer close(stopDone)
	go func() {
		select {
		case <-ctx.Done():
			_ = ln.Close()
			s.closeAllConns()
		case <-stopDone:
		}
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		if !s.trackConn(conn, true) {
			_ = conn.Close()
			return nil
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer s.trackConn(conn, false)
			if err := s.ServeConn(ctx, conn); err != nil && ctx.Err() == nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				s.log.Debug("client disconnected", "remote", conn.RemoteAddr(), "err", err)
			}
		}()
	}
}

func (s *Server) trackConn(c net.Conn, add bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if add {
		if s.closed {
			return false
		}
		s.conns[c] = struct{}{}
		return true
	}
	delete(s.conns, c)
	return true
}

func (s *Server) closeAllConns() {
	s.mu.Lock()
	s.closed = true
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
}

type pixelFormat struct {
	bpp        byte
	depth      byte
	bigEndian  bool
	trueColor  bool
	redMax     uint16
	greenMax   uint16
	blueMax    uint16
	redShift   byte
	greenShift byte
	blueShift  byte
}

func defaultPixelFormat() pixelFormat {
	return pixelFormat{
		bpp:        32,
		depth:      24,
		bigEndian:  false,
		trueColor:  true,
		redMax:     255,
		greenMax:   255,
		blueMax:    255,
		redShift:   0,
		greenShift: 8,
		blueShift:  16,
	}
}

type updateReq struct {
	incremental bool
	rect        image.Rectangle
}

// ServeConn handles a single RFB 3.8 client connection until it closes.
func (s *Server) ServeConn(ctx context.Context, conn net.Conn) error {
	defer conn.Close()
	r := bufio.NewReaderSize(conn, 32<<10)

	if err := s.handshake(conn, r); err != nil {
		return err
	}

	var (
		stateMu   sync.Mutex
		pf        = defaultPixelFormat()
		useTight  = false
		lastFrame *image.RGBA
	)

	reqCh := make(chan updateReq, 1)
	stopWriter := make(chan struct{})
	writerDone := make(chan struct{})
	var writeErr error

	// Dedicated frame-sending goroutine so incoming pointer/key messages are
	// never stalled by JPEG encoding or network writes.
	go func() {
		defer close(writerDone)
		interval := time.Second / time.Duration(s.cfg.FPS)
		for {
			var req updateReq
			select {
			case req = <-reqCh:
			case <-stopWriter:
				return
			case <-ctx.Done():
				return
			}

			var (
				frame *image.RGBA
				rects []image.Rectangle
				err   error
			)
			if !req.incremental || lastFrame == nil {
				frame, err = s.backend.Capture()
				if err != nil {
					writeErr = err
					_ = conn.Close()
					return
				}
				rects = []image.Rectangle{frame.Bounds().Intersect(req.rect)}
			} else {
				// Poll at FPS until at least one tile changes, or a non-incremental
				// request arrives.
				ticker := time.NewTicker(interval)
				for {
					frame, err = s.backend.Capture()
					if err != nil {
						ticker.Stop()
						writeErr = err
						_ = conn.Close()
						return
					}
					rects = diffTiles(lastFrame, frame, req.rect)
					if len(rects) > 0 {
						ticker.Stop()
						break
					}
					select {
					case next := <-reqCh:
						req = next
						if !req.incremental {
							rects = []image.Rectangle{frame.Bounds().Intersect(req.rect)}
							ticker.Stop()
							goto send
						}
					case <-ticker.C:
					case <-stopWriter:
						ticker.Stop()
						return
					case <-ctx.Done():
						ticker.Stop()
						return
					}
				}
			}

		send:
			stateMu.Lock()
			curPF := pf
			tight := useTight
			stateMu.Unlock()

			msg, err := encodeUpdate(frame, rects, curPF, tight, s.cfg.JPEGQuality)
			if err != nil {
				writeErr = err
				_ = conn.Close()
				return
			}
			if _, err := conn.Write(msg); err != nil {
				writeErr = err
				_ = conn.Close()
				return
			}
			lastFrame = cloneRGBA(frame)
		}
	}()

	defer func() {
		close(stopWriter)
		<-writerDone
	}()

	var buf [32]byte
	for {
		typ, err := r.ReadByte()
		if err != nil {
			if writeErr != nil {
				return writeErr
			}
			return err
		}
		switch typ {
		case 0: // SetPixelFormat (19 bytes)
			if _, err := io.ReadFull(r, buf[:19]); err != nil {
				return err
			}
			nextPF := parsePixelFormat(buf[3:19])
			stateMu.Lock()
			pf = nextPF
			stateMu.Unlock()

		case 2: // SetEncodings (3 bytes + 4*n)
			if _, err := io.ReadFull(r, buf[:3]); err != nil {
				return err
			}
			n := int(binary.BigEndian.Uint16(buf[1:3]))
			if n > maxEncodings {
				return fmt.Errorf("hiddendesktop: too many encodings (%d)", n)
			}
			encBuf := make([]byte, 4*n)
			if _, err := io.ReadFull(r, encBuf); err != nil {
				return err
			}
			hasTight := false
			for i := 0; i < n; i++ {
				enc := int32(binary.BigEndian.Uint32(encBuf[i*4:]))
				if enc == encTight {
					hasTight = true
				}
			}
			stateMu.Lock()
			useTight = hasTight
			stateMu.Unlock()

		case 3: // FramebufferUpdateRequest (9 bytes)
			if _, err := io.ReadFull(r, buf[:9]); err != nil {
				return err
			}
			inc := buf[0] != 0
			x := int(binary.BigEndian.Uint16(buf[1:3]))
			y := int(binary.BigEndian.Uint16(buf[3:5]))
			w := int(binary.BigEndian.Uint16(buf[5:7]))
			h := int(binary.BigEndian.Uint16(buf[7:9]))
			req := updateReq{
				incremental: inc,
				rect:        image.Rect(x, y, x+w, y+h),
			}
			select {
			case reqCh <- req:
			default:
				// Replace pending request if the newer one is non-incremental.
				if !req.incremental {
					select {
					case <-reqCh:
					default:
					}
					select {
					case reqCh <- req:
					default:
					}
				}
			}

		case 4: // KeyEvent (7 bytes)
			if _, err := io.ReadFull(r, buf[:7]); err != nil {
				return err
			}
			down := buf[0] != 0
			keysym := binary.BigEndian.Uint32(buf[3:7])
			s.backend.KeyEvent(keysym, down)

		case 5: // PointerEvent (5 bytes)
			if _, err := io.ReadFull(r, buf[:5]); err != nil {
				return err
			}
			mask := buf[0]
			x := int(binary.BigEndian.Uint16(buf[1:3]))
			y := int(binary.BigEndian.Uint16(buf[3:5]))
			s.backend.PointerEvent(x, y, mask)

		case 6: // ClientCutText (7 bytes + payload; discarded for clipboard isolation)
			if _, err := io.ReadFull(r, buf[:7]); err != nil {
				return err
			}
			rawLen := int32(binary.BigEndian.Uint32(buf[3:7]))
			n := int64(rawLen)
			if n < 0 {
				n = -n
			}
			if n > maxCutText {
				return fmt.Errorf("hiddendesktop: cut text too large (%d)", n)
			}
			if _, err := io.CopyN(io.Discard, r, n); err != nil {
				return err
			}

		default:
			return fmt.Errorf("hiddendesktop: unsupported client message type %d", typ)
		}
	}
}

func (s *Server) handshake(conn net.Conn, r *bufio.Reader) error {
	if _, err := conn.Write([]byte(rfbVersion)); err != nil {
		return err
	}
	var clientVer [12]byte
	if _, err := io.ReadFull(r, clientVer[:]); err != nil {
		return fmt.Errorf("read client version: %w", err)
	}
	if !bytes.HasPrefix(clientVer[:], []byte("RFB ")) {
		return fmt.Errorf("invalid RFB banner %q", string(clientVer[:]))
	}

	var offered []byte
	if s.cfg.Password != "" {
		offered = append(offered, secTypeVnc)
	}
	if s.cfg.AllowNoAuth {
		offered = append(offered, secTypeNone)
	}
	secList := append([]byte{byte(len(offered))}, offered...)
	if _, err := conn.Write(secList); err != nil {
		return err
	}
	chosen, err := r.ReadByte()
	if err != nil {
		return fmt.Errorf("read security type: %w", err)
	}
	allowed := false
	for _, t := range offered {
		if t == chosen {
			allowed = true
			break
		}
	}
	if !allowed {
		_ = writeSecResult(conn, false, "security type not allowed")
		return fmt.Errorf("client selected disallowed security type %d", chosen)
	}

	switch chosen {
	case secTypeNone:
		if err := writeSecResult(conn, true, ""); err != nil {
			return err
		}
	case secTypeVnc:
		var challenge [16]byte
		if _, err := io.ReadFull(rand.Reader, challenge[:]); err != nil {
			return err
		}
		if _, err := conn.Write(challenge[:]); err != nil {
			return err
		}
		var got [16]byte
		if _, err := io.ReadFull(r, got[:]); err != nil {
			return fmt.Errorf("read VncAuth response: %w", err)
		}
		want := auth.VncAuthResponse(challenge, s.cfg.Password)
		if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			_ = writeSecResult(conn, false, "authentication failed")
			return errors.New("VncAuth failed")
		}
		if err := writeSecResult(conn, true, ""); err != nil {
			return err
		}
	}

	// ClientInit (shared flag, 1 byte).
	if _, err := r.ReadByte(); err != nil {
		return fmt.Errorf("read ClientInit: %w", err)
	}

	// ServerInit.
	w, h := s.backend.Size()
	var initBuf bytes.Buffer
	_ = binary.Write(&initBuf, binary.BigEndian, uint16(w))
	_ = binary.Write(&initBuf, binary.BigEndian, uint16(h))
	// 32-bit RGBA pixel format (matches MyVNC default pixel.RGBA).
	initBuf.Write([]byte{32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 0, 8, 16, 0, 0, 0})
	_ = binary.Write(&initBuf, binary.BigEndian, uint32(len(s.cfg.DesktopName)))
	initBuf.WriteString(s.cfg.DesktopName)
	_, err = conn.Write(initBuf.Bytes())
	return err
}

func writeSecResult(w io.Writer, ok bool, reason string) error {
	var b bytes.Buffer
	if ok {
		b.Write([]byte{0, 0, 0, 0})
	} else {
		b.Write([]byte{0, 0, 0, 1})
		_ = binary.Write(&b, binary.BigEndian, uint32(len(reason)))
		b.WriteString(reason)
	}
	_, err := w.Write(b.Bytes())
	return err
}

func parsePixelFormat(b []byte) pixelFormat {
	return pixelFormat{
		bpp:        b[0],
		depth:      b[1],
		bigEndian:  b[2] != 0,
		trueColor:  b[3] != 0,
		redMax:     binary.BigEndian.Uint16(b[4:6]),
		greenMax:   binary.BigEndian.Uint16(b[6:8]),
		blueMax:    binary.BigEndian.Uint16(b[8:10]),
		redShift:   b[10],
		greenShift: b[11],
		blueShift:  b[12],
	}
}

func diffTiles(prev, cur *image.RGBA, clip image.Rectangle) []image.Rectangle {
	bounds := cur.Bounds().Intersect(clip)
	if bounds.Empty() {
		return nil
	}
	if prev == nil || prev.Bounds() != cur.Bounds() {
		return []image.Rectangle{bounds}
	}
	var dirty []image.Rectangle
	for y := bounds.Min.Y; y < bounds.Max.Y; y += tileSize {
		y2 := min(y+tileSize, bounds.Max.Y)
		var rowRun image.Rectangle
		for x := bounds.Min.X; x < bounds.Max.X; x += tileSize {
			x2 := min(x+tileSize, bounds.Max.X)
			tile := image.Rect(x, y, x2, y2)
			if tileChanged(prev, cur, tile) {
				if rowRun.Empty() {
					rowRun = tile
				} else {
					rowRun.Max.X = tile.Max.X
				}
			} else if !rowRun.Empty() {
				dirty = append(dirty, rowRun)
				rowRun = image.Rectangle{}
			}
		}
		if !rowRun.Empty() {
			dirty = append(dirty, rowRun)
		}
	}
	return dirty
}

func tileChanged(a, b *image.RGBA, r image.Rectangle) bool {
	rowBytes := r.Dx() * 4
	for y := r.Min.Y; y < r.Max.Y; y++ {
		ao := a.PixOffset(r.Min.X, y)
		bo := b.PixOffset(r.Min.X, y)
		if !bytes.Equal(a.Pix[ao:ao+rowBytes], b.Pix[bo:bo+rowBytes]) {
			return true
		}
	}
	return false
}

func cloneRGBA(src *image.RGBA) *image.RGBA {
	dst := image.NewRGBA(src.Bounds())
	copy(dst.Pix, src.Pix)
	return dst
}

func encodeUpdate(img *image.RGBA, rects []image.Rectangle, pf pixelFormat, useTight bool, quality int) ([]byte, error) {
	// Split any wide/tall rectangle to Tight's max 2048x256 tile bounds.
	var tiles []image.Rectangle
	for _, r := range rects {
		r = r.Intersect(img.Bounds())
		if r.Empty() {
			continue
		}
		if !useTight {
			tiles = append(tiles, r)
			continue
		}
		for y := r.Min.Y; y < r.Max.Y; y += 256 {
			for x := r.Min.X; x < r.Max.X; x += 2048 {
				tiles = append(tiles, image.Rect(x, y, min(x+2048, r.Max.X), min(y+256, r.Max.Y)))
			}
		}
	}

	var out bytes.Buffer
	out.Write([]byte{0, 0}) // FramebufferUpdate + padding
	_ = binary.Write(&out, binary.BigEndian, uint16(len(tiles)))

	var jpegBuf bytes.Buffer
	for _, t := range tiles {
		if useTight {
			jpegBuf.Reset()
			if err := jpeg.Encode(&jpegBuf, img.SubImage(t), &jpeg.Options{Quality: quality}); err != nil {
				return nil, err
			}
			writeRectHeader(&out, t, encTight)
			out.WriteByte(0x90) // Tight JPEG subencoding
			writeCompactLen(&out, jpegBuf.Len())
			out.Write(jpegBuf.Bytes())
		} else {
			writeRectHeader(&out, t, encRaw)
			writeRawRect(&out, img, t, pf)
		}
	}
	return out.Bytes(), nil
}

func writeRectHeader(b *bytes.Buffer, r image.Rectangle, enc int32) {
	_ = binary.Write(b, binary.BigEndian, uint16(r.Min.X))
	_ = binary.Write(b, binary.BigEndian, uint16(r.Min.Y))
	_ = binary.Write(b, binary.BigEndian, uint16(r.Dx()))
	_ = binary.Write(b, binary.BigEndian, uint16(r.Dy()))
	_ = binary.Write(b, binary.BigEndian, enc)
}

func writeCompactLen(b *bytes.Buffer, n int) {
	switch {
	case n < 1<<7:
		b.WriteByte(byte(n))
	case n < 1<<14:
		b.Write([]byte{byte(n) | 0x80, byte(n >> 7)})
	default:
		b.Write([]byte{byte(n) | 0x80, byte(n>>7) | 0x80, byte(n >> 14)})
	}
}

func writeRawRect(b *bytes.Buffer, img *image.RGBA, r image.Rectangle, pf pixelFormat) {
	// Fast path: 32bpp RGBA little-endian (matches image.RGBA directly).
	if pf.bpp == 32 && !pf.bigEndian && pf.redMax == 255 && pf.greenMax == 255 && pf.blueMax == 255 &&
		pf.redShift == 0 && pf.greenShift == 8 && pf.blueShift == 16 {
		rowBytes := r.Dx() * 4
		for y := r.Min.Y; y < r.Max.Y; y++ {
			off := img.PixOffset(r.Min.X, y)
			b.Write(img.Pix[off : off+rowBytes])
		}
		return
	}
	// General true-color path (supports 32bpp BGRA/ARGB/big-endian and 16bpp).
	bytesPerPx := int(pf.bpp) / 8
	if bytesPerPx <= 0 {
		bytesPerPx = 4
	}
	row := make([]byte, r.Dx()*bytesPerPx)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		srcOff := img.PixOffset(r.Min.X, y)
		dstOff := 0
		for x := 0; x < r.Dx(); x++ {
			rr := uint32(img.Pix[srcOff])
			gg := uint32(img.Pix[srcOff+1])
			bb := uint32(img.Pix[srcOff+2])
			srcOff += 4
			if pf.redMax > 0 && pf.redMax != 255 {
				rr = (rr * uint32(pf.redMax)) / 255
			}
			if pf.greenMax > 0 && pf.greenMax != 255 {
				gg = (gg * uint32(pf.greenMax)) / 255
			}
			if pf.blueMax > 0 && pf.blueMax != 255 {
				bb = (bb * uint32(pf.blueMax)) / 255
			}
			px := (rr << pf.redShift) | (gg << pf.greenShift) | (bb << pf.blueShift)
			switch bytesPerPx {
			case 4:
				if pf.bigEndian {
					binary.BigEndian.PutUint32(row[dstOff:], px)
				} else {
					binary.LittleEndian.PutUint32(row[dstOff:], px)
				}
			case 2:
				if pf.bigEndian {
					binary.BigEndian.PutUint16(row[dstOff:], uint16(px))
				} else {
					binary.LittleEndian.PutUint16(row[dstOff:], uint16(px))
				}
			default:
				row[dstOff] = byte(px)
			}
			dstOff += bytesPerPx
		}
		b.Write(row)
	}
}
