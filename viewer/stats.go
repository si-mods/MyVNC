// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"context"
	"image"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/rfb/pixel"
)

// Stats are a session's running totals, for the statistics overlay.
type Stats struct {
	Updates  int64 // framebuffer updates finished
	DecodeNs int64 // spent in decoders, summed over the decoding goroutines
	Bytes    int64 // read from the network
	Encoding int32 // of the last rectangle decoded

	// High Performance's media stream, which the counters above do not see.
	MediaDecoded    int64 // pictures decoded, shown or not
	MediaDecodeNs   int64 // spent decoding them
	MediaShown      int64 // pictures handed to the UI
	MediaBytes      int64 // video access units received
	MediaKeys       int64 // key pictures among them
	MediaKeyBytes   int64 // wire bytes in key pictures
	MediaSinceKey   int   // pictures since the last key picture
	MediaRecoveries int64 // loss episodes ended by a key picture
	MediaRecoveryMs int64 // the last recovery, in milliseconds
	// MediaDecodeLimited says the decoder cannot keep up and the bitrate
	// is capped for it, at MediaDecodeCapKbps.
	MediaDecodeLimited bool
	MediaDecodeCapKbps int
	// MediaFrameRate30 says the next offers ask the Mac for 30 pictures a
	// second, as the decoder cannot take 60.
	MediaFrameRate30 bool
}

type counters struct {
	updates, decodeNs, bytes atomic.Int64
	encoding                 atomic.Int32

	mediaDecoded, mediaDecodeNs, mediaShown, mediaBytes atomic.Int64
	mediaCapKbps                                        atomic.Int64 // the decode cap, 0 for none
	mediaLimited, mediaFPS30                            atomic.Bool
}

// Stats returns the totals so far; any goroutine.
func (s *Session) Stats() Stats {
	st := Stats{Updates: s.n.updates.Load(), DecodeNs: s.n.decodeNs.Load(),
		Bytes: s.n.bytes.Load(), Encoding: s.n.encoding.Load(),
		MediaDecoded: s.n.mediaDecoded.Load(), MediaDecodeNs: s.n.mediaDecodeNs.Load(),
		MediaShown: s.n.mediaShown.Load(), MediaBytes: s.n.mediaBytes.Load(),
		MediaDecodeLimited: s.n.mediaLimited.Load(), MediaDecodeCapKbps: int(s.n.mediaCapKbps.Load()), MediaFrameRate30: s.n.mediaFPS30.Load()}
	if m := s.mediaStream(); m != nil {
		ms := m.Stats()
		st.MediaKeys, st.MediaKeyBytes, st.MediaSinceKey = int64(ms.Keys), int64(ms.KeyBytes), ms.SinceKey
		st.MediaRecoveries, st.MediaRecoveryMs = int64(ms.Recoveries), ms.RecoveryMs
	}
	return st
}

// Link is what rfb measured of the line and asks the server for; any
// goroutine.
func (s *Session) Link() rfb.LinkStats {
	if c := s.client.Load(); c != nil {
		return c.LinkStats()
	}
	if cc := s.compClient.Load(); cc != nil {
		return rfb.LinkStats{RTT: cc.RTT()}
	}
	return rfb.LinkStats{}
}

// timed measures a decoder.
type timed struct {
	enc int32
	d   pixel.Decoder
	n   *counters
}

func (t timed) Decode(r io.Reader, rect image.Rectangle, pf *pixel.Format, fb *image.RGBA) error {
	start := time.Now()
	err := t.d.Decode(r, rect, pf, fb)
	t.n.decodeNs.Add(int64(time.Since(start)))
	t.n.encoding.Store(t.enc)
	return err
}

// Close closes the decoder if it holds resources (H.264).
func (t timed) Close() error {
	if c, ok := t.d.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// timedParallel is timed for a ParallelDecoder, which rfb then decodes
// on worker goroutines.
type timedParallel struct {
	pixel.ParallelDecoder
	t timed
}

func (t timedParallel) Decode(r io.Reader, rect image.Rectangle, pf *pixel.Format, fb *image.RGBA) error {
	return t.t.Decode(r, rect, pf, fb)
}

func (t timedParallel) DecodeRect(data []byte, rect image.Rectangle, pf *pixel.Format, fb *image.RGBA) error {
	start := time.Now()
	err := t.ParallelDecoder.DecodeRect(data, rect, pf, fb)
	t.t.n.decodeNs.Add(int64(time.Since(start)))
	t.t.n.encoding.Store(t.t.enc)
	return err
}

func timeDecoders(m map[int32]pixel.Decoder, n *counters) map[int32]pixel.Decoder {
	out := make(map[int32]pixel.Decoder, len(m))
	for e, d := range m {
		out[e] = timed{e, d, n}
		if pd, ok := d.(pixel.ParallelDecoder); ok {
			out[e] = timedParallel{pd, timed{e, d, n}}
		}
	}
	return out
}

// countConn counts the bytes read.
type countConn struct {
	net.Conn
	n *atomic.Int64
}

func (c countConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// dial is rfb.Dial with the bytes counted.
func dial(ctx context.Context, addr string, opt rfb.Options, s *Session) (*rfb.Client, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	return rfb.NewClient(ctx, countConn{conn, &s.n.bytes}, host, opt, s)
}

// EncodingName names an encoding for people.
func EncodingName(e int32) string {
	switch e {
	case rfb.EncodingRaw:
		return "Raw"
	case rfb.EncodingCopyRect:
		return "CopyRect"
	case rfb.EncodingRRE:
		return "RRE"
	case rfb.EncodingHextile:
		return "Hextile"
	case rfb.EncodingTight:
		return "Tight"
	case rfb.EncodingZRLE:
		return "ZRLE"
	case rfb.EncodingH264:
		return "H.264"
	case rfb.EncodingAV1:
		return "AV1"
	case rfb.EncodingARDHalftone, rfb.EncodingARDGray16, rfb.EncodingARDThousands:
		return "ARD zlib"
	case rfb.EncodingARDMVS:
		return "MVS"
	}
	return "—"
}
