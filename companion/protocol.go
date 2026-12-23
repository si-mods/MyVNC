// SPDX-License-Identifier: GPL-2.0-or-later

// Package companion implements the MYC1 v1 Mac Companion wire protocol,
// TLS 1.3 TOFU transport with mutual HMAC-SHA256 authentication, Probe,
// Client, and a reference Server.
package companion

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"unicode/utf8"
)

const (
	// DefaultPort is the default TCP port for the Mac Companion listener.
	DefaultPort = 5910
	// ProtocolVersion is the current MYC1 wire protocol version.
	ProtocolVersion uint16 = 1
	// ServiceType is the DNS-SD / Bonjour service type advertised by companions.
	ServiceType = "_myvnc-host._tcp"

	// FrameHeaderSize is the fixed MYC1 frame header length in bytes.
	FrameHeaderSize = 12
	// MaxPayloadSize is the maximum allowed frame payload size (16 MiB).
	MaxPayloadSize = 16 << 20
	// MaxHandshakePayloadSize is the maximum allowed payload size for pre-auth
	// handshake frames (256 KiB).
	MaxHandshakePayloadSize = 256 << 10
	// MaxClipboardSize is the maximum allowed UTF-8 clipboard payload size (4 MiB).
	MaxClipboardSize = 4 << 20
	// MaxCursorSize is the maximum cursor shape width and height in pixels.
	MaxCursorSize = 256

	clientProofPrefix = "myvnc-companion-v1:"
	serverProofPrefix = "myvnc-server-v1:"

	helloFixedSize       = 16
	welcomeFixedSize     = 50
	authSize             = 64
	authResultFixedSize  = 36
	videoFrameHeaderSize = 16
	audioFrameHeaderSize = 16
	configureDisplaySize = 10
	displayChangedSize   = 10
	gatherWindowsSize    = 2
	gatherResultSize     = 6
	pointerEventSize     = 12
	scrollEventSize      = 12
	keyEventSize         = 12
	touchHeaderSize      = 4
	touchContactSize     = 16
	feedbackSize         = 12
	pingPongSize         = 8
	cursorHeaderSize     = 8
)

var frameMagic = [4]byte{0x4d, 0x59, 0x43, 0x31} // "MYC1"

// Caps is the capability bitmask exchanged during Hello/Welcome.
type Caps uint32

const (
	CapH264            Caps = 1 << 0
	CapHEVC            Caps = 1 << 1
	CapChroma444       Caps = 1 << 2
	Cap120Hz           Caps = 1 << 3
	CapVirtualDisplay  Caps = 1 << 4
	CapAudioPCM        Caps = 1 << 5
	CapWindowGather    Caps = 1 << 6
	CapCoreHIDTouch    Caps = 1 << 7
	CapClipboard       Caps = 1 << 8
	CapScreenLocked    Caps = 1 << 9
	CapCurtain         Caps = 1 << 10 // host supports physical-display privacy curtain
	CapSessionTakeover Caps = 1 << 11 // host supports seamless multi-device session takeover
	CapDirectUnlock    Caps = 1 << 12 // host serves its lock screen, so the user unlocks it within the session
	CapARDConflict     Caps = 1 << 13 // Apple Screen Sharing High Performance is currently holding host displays
	CapCursorShape     Caps = 1 << 14 // cursor shapes travel as MsgCursorShape instead of in the video
	CapHEVC444         Caps = 1 << 15 // viewer decodes HEVC 4:4:4 on its GPU; CapChroma444 does not say so, as viewers up to 0.10.6 always set it
	CapUDPMedia        Caps = 1 << 16 // pictures and sound can travel over encrypted UDP, see media.go
	CapLinkProbe       Caps = 1 << 17 // viewer measures the link from a train of datagrams, see media.go
	CapAudioAAC        Caps = 1 << 18 // viewer decodes AudioAAC, which the host sends over a slow link
	CapParity          Caps = 1 << 19 // viewer repairs losses from parity datagrams, see media.go
)

// LockBlocked reports a host that is locked and cannot serve its lock screen.
func (c Caps) LockBlocked() bool {
	return c&CapScreenLocked != 0 && c&CapDirectUnlock == 0
}

// Message types carried in the MYC1 frame header Type field.
const (
	MsgHello            uint8 = 0x01
	MsgWelcome          uint8 = 0x02
	MsgAuth             uint8 = 0x03
	MsgAuthResult       uint8 = 0x04
	MsgVideoFrame       uint8 = 0x10
	MsgAudioFrame       uint8 = 0x11
	MsgSessionTakenOver uint8 = 0x14 // Server -> Client: session was taken over by another authenticated device
	MsgConfigureDisplay uint8 = 0x20
	MsgDisplayChanged   uint8 = 0x21
	MsgGatherWindows    uint8 = 0x22
	MsgGatherResult     uint8 = 0x23
	MsgCursorShape      uint8 = 0x24 // Server -> Client: the host cursor changed shape
	MsgPointerEvent     uint8 = 0x30
	MsgScrollEvent      uint8 = 0x31
	MsgKeyEvent         uint8 = 0x32
	MsgTouchEvent       uint8 = 0x33
	MsgClipboard        uint8 = 0x34
	MsgRequestKeyframe  uint8 = 0x40
	MsgFeedback         uint8 = 0x41
	MsgPing             uint8 = 0x50
	MsgPong             uint8 = 0x51
	MsgMediaOffer       uint8 = 0x60 // Server -> Client: UDP port and keys for pictures and sound
	MsgMediaSwitch      uint8 = 0x61 // Server -> Client: pictures and sound change path here
)

// Video codec identifiers.
const (
	CodecH264 uint8 = 1
	CodecHEVC uint8 = 2
)

// Video chroma subsampling identifiers.
const (
	Chroma420 uint8 = 0
	Chroma444 uint8 = 1
)

// Video frame flags.
const (
	VideoFlagKeyframe uint8 = 1 << 0
)

// Audio sample format identifiers.
const (
	AudioPCM16LE uint8 = 1
	AudioAAC     uint8 = 2 // one AAC-LC access unit, without a header
)

// Window gather result status codes.
const (
	GatherOK               uint8 = 0
	GatherNoPermission     uint8 = 1
	GatherNoVirtualDisplay uint8 = 2
)

// Pointer event kinds.
const (
	PointerMove uint8 = 0
	PointerDown uint8 = 1
	PointerUp   uint8 = 2
)

// Touch contact lifecycle phases.
const (
	TouchBegan      uint8 = 0
	TouchMoved      uint8 = 1
	TouchStationary uint8 = 2
	TouchEnded      uint8 = 3
	TouchCancelled  uint8 = 4
)

// Sentinel errors returned by the companion package.
var (
	ErrInvalidMagic        = errors.New("companion: invalid frame magic")
	ErrFrameTooLarge       = errors.New("companion: frame payload exceeds limit")
	ErrMalformed           = errors.New("companion: malformed message")
	ErrTruncated           = errors.New("companion: truncated frame")
	ErrUnsupportedVersion  = errors.New("companion: unsupported protocol version")
	ErrUnexpectedMessage   = errors.New("companion: unexpected message type")
	ErrAuthFailed          = errors.New("companion: authentication failed")
	ErrScreenLocked        = errors.New("companion: host screen is locked")
	ErrServerAuthFailed    = errors.New("companion: server proof verification failed")
	ErrCertificateRejected = errors.New("companion: server certificate rejected")
	ErrClosed              = errors.New("companion: connection closed")
)

// AuthError reports that the server rejected client authentication.
type AuthError struct {
	Reason string
}

func (e *AuthError) Error() string {
	if e.Reason == "" {
		return ErrAuthFailed.Error()
	}
	return fmt.Sprintf("%s: %s", ErrAuthFailed, e.Reason)
}

func (e *AuthError) Unwrap() error { return ErrAuthFailed }

// Frame represents a decoded MYC1 frame header and payload.
type Frame struct {
	Type    uint8
	Flags   uint8
	Payload []byte
}

// Hello is sent by the client to initiate a MYC1 session or probe.
type Hello struct {
	Version    uint16
	Caps       Caps
	LogicalW   uint16
	LogicalH   uint16
	ScaleMilli uint16
	MaxFPS     uint16
	ClientName string
}

// Welcome is sent by the server in response to Hello.
type Welcome struct {
	Version     uint16
	Caps        Caps
	PixelW      uint16
	PixelH      uint16
	ScaleMilli  uint16
	RefreshHz   uint16
	ServerNonce [32]byte
	HostName    string
	OSVersion   string
}

// Auth is sent by the client to prove knowledge of the shared token.
type Auth struct {
	ClientNonce [32]byte
	ClientProof [32]byte
}

// AuthResult is sent by the server in response to Auth.
type AuthResult struct {
	OK          bool
	ServerProof [32]byte
	Reason      string
}

// VideoFrame carries an Annex-B H.264 or HEVC frame from server to client.
// Data aliases the input slice returned by UnmarshalVideoFrame.
type VideoFrame struct {
	PTSUs  uint64
	Codec  uint8
	Chroma uint8
	Flags  uint8
	Width  uint16
	Height uint16
	Data   []byte
}

// Keyframe reports whether the video frame is marked as a keyframe.
func (f VideoFrame) Keyframe() bool {
	return f.Flags&VideoFlagKeyframe != 0
}

// AudioFrame carries interleaved signed 16-bit little-endian PCM samples.
// Data aliases the input slice returned by UnmarshalAudioFrame.
type AudioFrame struct {
	PTSUs      uint64
	SampleRate uint32
	Channels   uint8
	Format     uint8
	Data       []byte
}

// ConfigureDisplay requests a virtual/physical display configuration change.
type ConfigureDisplay struct {
	LogicalW   uint16
	LogicalH   uint16
	ScaleMilli uint16
	RefreshHz  uint16
	Flags      uint16
}

// DisplayChanged reports the active display geometry after a change.
type DisplayChanged struct {
	PixelW     uint16
	PixelH     uint16
	ScaleMilli uint16
	RefreshHz  uint16
	Virtual    bool
}

// GatherWindows asks the server to gather windows onto the virtual display or restore them.
type GatherWindows struct {
	Restore bool
}

// GatherResult reports the outcome of a GatherWindows request.
type GatherResult struct {
	Moved    uint16
	Restored uint16
	Status   uint8
}

// PointerEvent carries a pointer motion or button transition.
type PointerEvent struct {
	X       float32
	Y       float32
	Buttons uint8
	Kind    uint8
}

// ScrollEvent carries relative scroll deltas and phase.
type ScrollEvent struct {
	DX    float32
	DY    float32
	Phase uint8
}

// KeyEvent carries a keyboard key press or release.
type KeyEvent struct {
	KeySym   uint32
	ScanCode uint32
	Down     bool
	Mods     uint8
}

// TouchContact describes a single touch contact in a MsgTouchEvent message.
type TouchContact struct {
	ContactID uint16
	Phase     uint8
	X         float32
	Y         float32
	Pressure  float32
}

// Feedback reports client network and decode metrics for adaptive encoding.
type Feedback struct {
	RTTMs             uint16
	TargetBitrateKbps uint32
	MaxFPS            uint16
	QueueDepth        uint16
	LossPermille      uint16
}

// SessionTakenOver is sent by the server when another authenticated device
// takes over the active session.
type SessionTakenOver struct {
	By string
}

// CursorShape is the host's current cursor in display pixels: top-down RGBA
// with premultiplied alpha, Width*4 bytes per row.
// Pix aliases the input slice returned by UnmarshalCursorShape.
type CursorShape struct {
	Width  uint16
	Height uint16
	HotX   uint16
	HotY   uint16
	Pix    []byte
}

// ComputeClientProof computes HMAC-SHA256(token, "myvnc-companion-v1:" || serverNonce || clientNonce).
func ComputeClientProof(token string, serverNonce, clientNonce [32]byte) [32]byte {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(clientProofPrefix))
	mac.Write(serverNonce[:])
	mac.Write(clientNonce[:])
	var out [32]byte
	mac.Sum(out[:0])
	return out
}

// ComputeServerProof computes HMAC-SHA256(token, "myvnc-server-v1:" || clientNonce || serverNonce).
func ComputeServerProof(token string, clientNonce, serverNonce [32]byte) [32]byte {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(serverProofPrefix))
	mac.Write(clientNonce[:])
	mac.Write(serverNonce[:])
	var out [32]byte
	mac.Sum(out[:0])
	return out
}

// VerifyProof compares two HMAC proofs in constant time.
func VerifyProof(expected, got [32]byte) bool {
	return hmac.Equal(expected[:], got[:])
}

// WriteFrame encodes and writes a single MYC1 frame to w.
func WriteFrame(w io.Writer, msgType, flags uint8, payload []byte) error {
	if len(payload) > MaxPayloadSize {
		return fmt.Errorf("%w: %d bytes", ErrFrameTooLarge, len(payload))
	}
	var hdr [FrameHeaderSize]byte
	copy(hdr[0:4], frameMagic[:])
	hdr[4] = msgType
	hdr[5] = flags
	hdr[6] = 0
	hdr[7] = 0
	binary.BigEndian.PutUint32(hdr[8:12], uint32(len(payload)))

	if len(payload) == 0 {
		return writeAll(w, hdr[:])
	}
	if len(payload) <= 64<<10 {
		buf := make([]byte, FrameHeaderSize+len(payload))
		copy(buf, hdr[:])
		copy(buf[FrameHeaderSize:], payload)
		return writeAll(w, buf)
	}
	if err := writeAll(w, hdr[:]); err != nil {
		return err
	}
	return writeAll(w, payload)
}

func writeAll(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

// ReadFrame reads and validates a single MYC1 frame from r.
// A clean EOF on the frame boundary returns io.EOF.
func ReadFrame(r io.Reader) (Frame, error) {
	return readFrameLimit(r, MaxPayloadSize)
}

func readFrameLimit(r io.Reader, maxLen uint32) (Frame, error) {
	var hdr [FrameHeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return Frame{}, fmt.Errorf("%w: header: %v", ErrTruncated, err)
		}
		return Frame{}, err
	}
	if [4]byte(hdr[0:4]) != frameMagic {
		return Frame{}, fmt.Errorf("%w: %x", ErrInvalidMagic, hdr[0:4])
	}
	length := binary.BigEndian.Uint32(hdr[8:12])
	if length > maxLen {
		return Frame{}, fmt.Errorf("%w: %d bytes", ErrFrameTooLarge, length)
	}
	var payload []byte
	if length > 0 {
		if length <= 64<<10 {
			payload = make([]byte, length)
			if _, err := io.ReadFull(r, payload); err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
					return Frame{}, fmt.Errorf("%w: payload (%d bytes): %v", ErrTruncated, length, err)
				}
				return Frame{}, err
			}
		} else {
			// Grow dynamically as bytes arrive so a truncated large-length header
			// cannot trigger an upfront 16 MiB allocation.
			var err error
			payload, err = io.ReadAll(io.LimitReader(r, int64(length)))
			if err != nil {
				return Frame{}, err
			}
			if len(payload) != int(length) {
				return Frame{}, fmt.Errorf("%w: payload (%d bytes): %v", ErrTruncated, length, io.ErrUnexpectedEOF)
			}
		}
	}
	return Frame{
		Type:    hdr[4],
		Flags:   hdr[5],
		Payload: payload,
	}, nil
}

func checkUTF8String(field, s string) error {
	if len(s) > math.MaxUint16 {
		return fmt.Errorf("%w: %s exceeds uint16 length (%d)", ErrMalformed, field, len(s))
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("%w: %s is not valid UTF-8", ErrMalformed, field)
	}
	return nil
}

func readLenString(b []byte, off int, field string) (string, int, error) {
	if len(b)-off < 2 {
		return "", 0, fmt.Errorf("%w: %s length truncated", ErrMalformed, field)
	}
	n := int(binary.BigEndian.Uint16(b[off : off+2]))
	off += 2
	if len(b)-off < n {
		return "", 0, fmt.Errorf("%w: %s truncated (need %d, have %d)", ErrMalformed, field, n, len(b)-off)
	}
	raw := b[off : off+n]
	if !utf8.Valid(raw) {
		return "", 0, fmt.Errorf("%w: %s is not valid UTF-8", ErrMalformed, field)
	}
	return string(raw), off + n, nil
}

func checkBoolByte(field string, v uint8) (bool, error) {
	switch v {
	case 0:
		return false, nil
	case 1:
		return true, nil
	default:
		return false, fmt.Errorf("%w: invalid %s value %d", ErrMalformed, field, v)
	}
}

func boolByte(v bool) uint8 {
	if v {
		return 1
	}
	return 0
}

// MarshalHello encodes a MsgHello payload.
func MarshalHello(h Hello) ([]byte, error) {
	if err := checkUTF8String("client name", h.ClientName); err != nil {
		return nil, err
	}
	b := make([]byte, helloFixedSize+len(h.ClientName))
	binary.BigEndian.PutUint16(b[0:2], h.Version)
	binary.BigEndian.PutUint32(b[2:6], uint32(h.Caps))
	binary.BigEndian.PutUint16(b[6:8], h.LogicalW)
	binary.BigEndian.PutUint16(b[8:10], h.LogicalH)
	binary.BigEndian.PutUint16(b[10:12], h.ScaleMilli)
	binary.BigEndian.PutUint16(b[12:14], h.MaxFPS)
	binary.BigEndian.PutUint16(b[14:16], uint16(len(h.ClientName)))
	copy(b[16:], h.ClientName)
	return b, nil
}

// UnmarshalHello decodes a MsgHello payload.
func UnmarshalHello(b []byte) (Hello, error) {
	if len(b) < helloFixedSize {
		return Hello{}, fmt.Errorf("%w: hello too short (%d)", ErrMalformed, len(b))
	}
	name, off, err := readLenString(b, 14, "client name")
	if err != nil {
		return Hello{}, err
	}
	if off != len(b) {
		return Hello{}, fmt.Errorf("%w: hello has %d trailing bytes", ErrMalformed, len(b)-off)
	}
	return Hello{
		Version:    binary.BigEndian.Uint16(b[0:2]),
		Caps:       Caps(binary.BigEndian.Uint32(b[2:6])),
		LogicalW:   binary.BigEndian.Uint16(b[6:8]),
		LogicalH:   binary.BigEndian.Uint16(b[8:10]),
		ScaleMilli: binary.BigEndian.Uint16(b[10:12]),
		MaxFPS:     binary.BigEndian.Uint16(b[12:14]),
		ClientName: name,
	}, nil
}

// MarshalWelcome encodes a MsgWelcome payload.
func MarshalWelcome(w Welcome) ([]byte, error) {
	if err := checkUTF8String("host name", w.HostName); err != nil {
		return nil, err
	}
	if err := checkUTF8String("OS version", w.OSVersion); err != nil {
		return nil, err
	}
	b := make([]byte, welcomeFixedSize+len(w.HostName)+len(w.OSVersion))
	binary.BigEndian.PutUint16(b[0:2], w.Version)
	binary.BigEndian.PutUint32(b[2:6], uint32(w.Caps))
	binary.BigEndian.PutUint16(b[6:8], w.PixelW)
	binary.BigEndian.PutUint16(b[8:10], w.PixelH)
	binary.BigEndian.PutUint16(b[10:12], w.ScaleMilli)
	binary.BigEndian.PutUint16(b[12:14], w.RefreshHz)
	copy(b[14:46], w.ServerNonce[:])
	off := 46
	binary.BigEndian.PutUint16(b[off:off+2], uint16(len(w.HostName)))
	off += 2
	off += copy(b[off:], w.HostName)
	binary.BigEndian.PutUint16(b[off:off+2], uint16(len(w.OSVersion)))
	off += 2
	copy(b[off:], w.OSVersion)
	return b, nil
}

// UnmarshalWelcome decodes a MsgWelcome payload.
func UnmarshalWelcome(b []byte) (Welcome, error) {
	if len(b) < welcomeFixedSize {
		return Welcome{}, fmt.Errorf("%w: welcome too short (%d)", ErrMalformed, len(b))
	}
	var w Welcome
	w.Version = binary.BigEndian.Uint16(b[0:2])
	w.Caps = Caps(binary.BigEndian.Uint32(b[2:6]))
	w.PixelW = binary.BigEndian.Uint16(b[6:8])
	w.PixelH = binary.BigEndian.Uint16(b[8:10])
	w.ScaleMilli = binary.BigEndian.Uint16(b[10:12])
	w.RefreshHz = binary.BigEndian.Uint16(b[12:14])
	copy(w.ServerNonce[:], b[14:46])
	hostName, off, err := readLenString(b, 46, "host name")
	if err != nil {
		return Welcome{}, err
	}
	osVersion, off, err := readLenString(b, off, "OS version")
	if err != nil {
		return Welcome{}, err
	}
	if off != len(b) {
		return Welcome{}, fmt.Errorf("%w: welcome has %d trailing bytes", ErrMalformed, len(b)-off)
	}
	w.HostName = hostName
	w.OSVersion = osVersion
	return w, nil
}

// MarshalAuth encodes a MsgAuth payload.
func MarshalAuth(a Auth) []byte {
	b := make([]byte, authSize)
	copy(b[0:32], a.ClientNonce[:])
	copy(b[32:64], a.ClientProof[:])
	return b
}

// UnmarshalAuth decodes a MsgAuth payload.
func UnmarshalAuth(b []byte) (Auth, error) {
	if len(b) != authSize {
		return Auth{}, fmt.Errorf("%w: auth length %d (want %d)", ErrMalformed, len(b), authSize)
	}
	var a Auth
	copy(a.ClientNonce[:], b[0:32])
	copy(a.ClientProof[:], b[32:64])
	return a, nil
}

// MarshalAuthResult encodes a MsgAuthResult payload.
func MarshalAuthResult(r AuthResult) ([]byte, error) {
	if err := checkUTF8String("auth reason", r.Reason); err != nil {
		return nil, err
	}
	b := make([]byte, authResultFixedSize+len(r.Reason))
	b[0] = boolByte(r.OK)
	b[1] = 0
	copy(b[2:34], r.ServerProof[:])
	binary.BigEndian.PutUint16(b[34:36], uint16(len(r.Reason)))
	copy(b[36:], r.Reason)
	return b, nil
}

// UnmarshalAuthResult decodes a MsgAuthResult payload.
func UnmarshalAuthResult(b []byte) (AuthResult, error) {
	if len(b) < authResultFixedSize {
		return AuthResult{}, fmt.Errorf("%w: auth result too short (%d)", ErrMalformed, len(b))
	}
	ok, err := checkBoolByte("auth result OK", b[0])
	if err != nil {
		return AuthResult{}, err
	}
	var r AuthResult
	r.OK = ok
	copy(r.ServerProof[:], b[2:34])
	reason, off, err := readLenString(b, 34, "auth reason")
	if err != nil {
		return AuthResult{}, err
	}
	if off != len(b) {
		return AuthResult{}, fmt.Errorf("%w: auth result has %d trailing bytes", ErrMalformed, len(b)-off)
	}
	r.Reason = reason
	return r, nil
}

func validateVideoParams(codec, chroma uint8, dataLen int) error {
	if codec != CodecH264 && codec != CodecHEVC {
		return fmt.Errorf("%w: invalid video codec %d", ErrMalformed, codec)
	}
	if chroma != Chroma420 && chroma != Chroma444 {
		return fmt.Errorf("%w: invalid chroma format %d", ErrMalformed, chroma)
	}
	if dataLen > MaxPayloadSize-videoFrameHeaderSize {
		return fmt.Errorf("%w: video frame payload %d bytes", ErrFrameTooLarge, videoFrameHeaderSize+dataLen)
	}
	return nil
}

// MarshalVideoFrame encodes a MsgVideoFrame payload.
func MarshalVideoFrame(f VideoFrame) ([]byte, error) {
	if err := validateVideoParams(f.Codec, f.Chroma, len(f.Data)); err != nil {
		return nil, err
	}
	b := make([]byte, videoFrameHeaderSize+len(f.Data))
	binary.BigEndian.PutUint64(b[0:8], f.PTSUs)
	b[8] = f.Codec
	b[9] = f.Chroma
	b[10] = f.Flags
	b[11] = 0
	binary.BigEndian.PutUint16(b[12:14], f.Width)
	binary.BigEndian.PutUint16(b[14:16], f.Height)
	copy(b[16:], f.Data)
	return b, nil
}

// UnmarshalVideoFrame decodes a MsgVideoFrame payload.
// The returned Data slice aliases b.
func UnmarshalVideoFrame(b []byte) (VideoFrame, error) {
	if len(b) < videoFrameHeaderSize {
		return VideoFrame{}, fmt.Errorf("%w: video frame too short (%d)", ErrMalformed, len(b))
	}
	if len(b) > MaxPayloadSize {
		return VideoFrame{}, fmt.Errorf("%w: video frame %d bytes", ErrFrameTooLarge, len(b))
	}
	codec := b[8]
	chroma := b[9]
	if err := validateVideoParams(codec, chroma, len(b)-videoFrameHeaderSize); err != nil {
		return VideoFrame{}, err
	}
	return VideoFrame{
		PTSUs:  binary.BigEndian.Uint64(b[0:8]),
		Codec:  codec,
		Chroma: chroma,
		Flags:  b[10],
		Width:  binary.BigEndian.Uint16(b[12:14]),
		Height: binary.BigEndian.Uint16(b[14:16]),
		Data:   b[16:],
	}, nil
}

func validateAudioParams(format uint8, dataLen int) error {
	if format != AudioPCM16LE && format != AudioAAC {
		return fmt.Errorf("%w: invalid audio format %d", ErrMalformed, format)
	}
	if dataLen > MaxPayloadSize-audioFrameHeaderSize {
		return fmt.Errorf("%w: audio frame payload %d bytes", ErrFrameTooLarge, audioFrameHeaderSize+dataLen)
	}
	return nil
}

// MarshalAudioFrame encodes a MsgAudioFrame payload.
func MarshalAudioFrame(f AudioFrame) ([]byte, error) {
	format := f.Format
	if format == 0 {
		format = AudioPCM16LE
	}
	if err := validateAudioParams(format, len(f.Data)); err != nil {
		return nil, err
	}
	b := make([]byte, audioFrameHeaderSize+len(f.Data))
	binary.BigEndian.PutUint64(b[0:8], f.PTSUs)
	binary.BigEndian.PutUint32(b[8:12], f.SampleRate)
	b[12] = f.Channels
	b[13] = format
	binary.BigEndian.PutUint16(b[14:16], 0)
	copy(b[16:], f.Data)
	return b, nil
}

// UnmarshalAudioFrame decodes a MsgAudioFrame payload.
// The returned Data slice aliases b.
func UnmarshalAudioFrame(b []byte) (AudioFrame, error) {
	if len(b) < audioFrameHeaderSize {
		return AudioFrame{}, fmt.Errorf("%w: audio frame too short (%d)", ErrMalformed, len(b))
	}
	if len(b) > MaxPayloadSize {
		return AudioFrame{}, fmt.Errorf("%w: audio frame %d bytes", ErrFrameTooLarge, len(b))
	}
	format := b[13]
	if err := validateAudioParams(format, len(b)-audioFrameHeaderSize); err != nil {
		return AudioFrame{}, err
	}
	return AudioFrame{
		PTSUs:      binary.BigEndian.Uint64(b[0:8]),
		SampleRate: binary.BigEndian.Uint32(b[8:12]),
		Channels:   b[12],
		Format:     format,
		Data:       b[16:],
	}, nil
}

// MarshalConfigureDisplay encodes a MsgConfigureDisplay payload.
func MarshalConfigureDisplay(c ConfigureDisplay) []byte {
	b := make([]byte, configureDisplaySize)
	binary.BigEndian.PutUint16(b[0:2], c.LogicalW)
	binary.BigEndian.PutUint16(b[2:4], c.LogicalH)
	binary.BigEndian.PutUint16(b[4:6], c.ScaleMilli)
	binary.BigEndian.PutUint16(b[6:8], c.RefreshHz)
	binary.BigEndian.PutUint16(b[8:10], c.Flags)
	return b
}

// UnmarshalConfigureDisplay decodes a MsgConfigureDisplay payload.
func UnmarshalConfigureDisplay(b []byte) (ConfigureDisplay, error) {
	if len(b) != configureDisplaySize {
		return ConfigureDisplay{}, fmt.Errorf("%w: configure display length %d (want %d)", ErrMalformed, len(b), configureDisplaySize)
	}
	return ConfigureDisplay{
		LogicalW:   binary.BigEndian.Uint16(b[0:2]),
		LogicalH:   binary.BigEndian.Uint16(b[2:4]),
		ScaleMilli: binary.BigEndian.Uint16(b[4:6]),
		RefreshHz:  binary.BigEndian.Uint16(b[6:8]),
		Flags:      binary.BigEndian.Uint16(b[8:10]),
	}, nil
}

// MarshalDisplayChanged encodes a MsgDisplayChanged payload.
func MarshalDisplayChanged(d DisplayChanged) []byte {
	b := make([]byte, displayChangedSize)
	binary.BigEndian.PutUint16(b[0:2], d.PixelW)
	binary.BigEndian.PutUint16(b[2:4], d.PixelH)
	binary.BigEndian.PutUint16(b[4:6], d.ScaleMilli)
	binary.BigEndian.PutUint16(b[6:8], d.RefreshHz)
	b[8] = boolByte(d.Virtual)
	b[9] = 0
	return b
}

// UnmarshalDisplayChanged decodes a MsgDisplayChanged payload.
func UnmarshalDisplayChanged(b []byte) (DisplayChanged, error) {
	if len(b) != displayChangedSize {
		return DisplayChanged{}, fmt.Errorf("%w: display changed length %d (want %d)", ErrMalformed, len(b), displayChangedSize)
	}
	virt, err := checkBoolByte("display virtual flag", b[8])
	if err != nil {
		return DisplayChanged{}, err
	}
	return DisplayChanged{
		PixelW:     binary.BigEndian.Uint16(b[0:2]),
		PixelH:     binary.BigEndian.Uint16(b[2:4]),
		ScaleMilli: binary.BigEndian.Uint16(b[4:6]),
		RefreshHz:  binary.BigEndian.Uint16(b[6:8]),
		Virtual:    virt,
	}, nil
}

// MarshalGatherWindows encodes a MsgGatherWindows payload.
func MarshalGatherWindows(g GatherWindows) []byte {
	return []byte{boolByte(g.Restore), 0}
}

// UnmarshalGatherWindows decodes a MsgGatherWindows payload.
func UnmarshalGatherWindows(b []byte) (GatherWindows, error) {
	if len(b) != gatherWindowsSize {
		return GatherWindows{}, fmt.Errorf("%w: gather windows length %d (want %d)", ErrMalformed, len(b), gatherWindowsSize)
	}
	restore, err := checkBoolByte("gather restore flag", b[0])
	if err != nil {
		return GatherWindows{}, err
	}
	return GatherWindows{Restore: restore}, nil
}

// MarshalGatherResult encodes a MsgGatherResult payload.
func MarshalGatherResult(r GatherResult) ([]byte, error) {
	if r.Status > GatherNoVirtualDisplay {
		return nil, fmt.Errorf("%w: invalid gather status %d", ErrMalformed, r.Status)
	}
	b := make([]byte, gatherResultSize)
	binary.BigEndian.PutUint16(b[0:2], r.Moved)
	binary.BigEndian.PutUint16(b[2:4], r.Restored)
	b[4] = r.Status
	b[5] = 0
	return b, nil
}

// UnmarshalGatherResult decodes a MsgGatherResult payload.
func UnmarshalGatherResult(b []byte) (GatherResult, error) {
	if len(b) != gatherResultSize {
		return GatherResult{}, fmt.Errorf("%w: gather result length %d (want %d)", ErrMalformed, len(b), gatherResultSize)
	}
	if b[4] > GatherNoVirtualDisplay {
		return GatherResult{}, fmt.Errorf("%w: invalid gather status %d", ErrMalformed, b[4])
	}
	return GatherResult{
		Moved:    binary.BigEndian.Uint16(b[0:2]),
		Restored: binary.BigEndian.Uint16(b[2:4]),
		Status:   b[4],
	}, nil
}

// MarshalPointerEvent encodes a MsgPointerEvent payload.
func MarshalPointerEvent(e PointerEvent) ([]byte, error) {
	if e.Kind > PointerUp {
		return nil, fmt.Errorf("%w: invalid pointer kind %d", ErrMalformed, e.Kind)
	}
	b := make([]byte, pointerEventSize)
	binary.BigEndian.PutUint32(b[0:4], math.Float32bits(e.X))
	binary.BigEndian.PutUint32(b[4:8], math.Float32bits(e.Y))
	b[8] = e.Buttons
	b[9] = e.Kind
	binary.BigEndian.PutUint16(b[10:12], 0)
	return b, nil
}

// UnmarshalPointerEvent decodes a MsgPointerEvent payload.
func UnmarshalPointerEvent(b []byte) (PointerEvent, error) {
	if len(b) != pointerEventSize {
		return PointerEvent{}, fmt.Errorf("%w: pointer event length %d (want %d)", ErrMalformed, len(b), pointerEventSize)
	}
	if b[9] > PointerUp {
		return PointerEvent{}, fmt.Errorf("%w: invalid pointer kind %d", ErrMalformed, b[9])
	}
	return PointerEvent{
		X:       math.Float32frombits(binary.BigEndian.Uint32(b[0:4])),
		Y:       math.Float32frombits(binary.BigEndian.Uint32(b[4:8])),
		Buttons: b[8],
		Kind:    b[9],
	}, nil
}

// MarshalScrollEvent encodes a MsgScrollEvent payload.
func MarshalScrollEvent(e ScrollEvent) []byte {
	b := make([]byte, scrollEventSize)
	binary.BigEndian.PutUint32(b[0:4], math.Float32bits(e.DX))
	binary.BigEndian.PutUint32(b[4:8], math.Float32bits(e.DY))
	b[8] = e.Phase
	return b
}

// UnmarshalScrollEvent decodes a MsgScrollEvent payload.
func UnmarshalScrollEvent(b []byte) (ScrollEvent, error) {
	if len(b) != scrollEventSize {
		return ScrollEvent{}, fmt.Errorf("%w: scroll event length %d (want %d)", ErrMalformed, len(b), scrollEventSize)
	}
	return ScrollEvent{
		DX:    math.Float32frombits(binary.BigEndian.Uint32(b[0:4])),
		DY:    math.Float32frombits(binary.BigEndian.Uint32(b[4:8])),
		Phase: b[8],
	}, nil
}

// MarshalKeyEvent encodes a MsgKeyEvent payload.
func MarshalKeyEvent(e KeyEvent) []byte {
	b := make([]byte, keyEventSize)
	binary.BigEndian.PutUint32(b[0:4], e.KeySym)
	binary.BigEndian.PutUint32(b[4:8], e.ScanCode)
	b[8] = boolByte(e.Down)
	b[9] = e.Mods
	binary.BigEndian.PutUint16(b[10:12], 0)
	return b
}

// UnmarshalKeyEvent decodes a MsgKeyEvent payload.
func UnmarshalKeyEvent(b []byte) (KeyEvent, error) {
	if len(b) != keyEventSize {
		return KeyEvent{}, fmt.Errorf("%w: key event length %d (want %d)", ErrMalformed, len(b), keyEventSize)
	}
	down, err := checkBoolByte("key down flag", b[8])
	if err != nil {
		return KeyEvent{}, err
	}
	return KeyEvent{
		KeySym:   binary.BigEndian.Uint32(b[0:4]),
		ScanCode: binary.BigEndian.Uint32(b[4:8]),
		Down:     down,
		Mods:     b[9],
	}, nil
}

// MarshalTouchEvent encodes a MsgTouchEvent payload.
func MarshalTouchEvent(contacts []TouchContact) ([]byte, error) {
	if len(contacts) > math.MaxUint8 {
		return nil, fmt.Errorf("%w: too many touch contacts (%d)", ErrMalformed, len(contacts))
	}
	b := make([]byte, touchHeaderSize+len(contacts)*touchContactSize)
	b[0] = uint8(len(contacts))
	for i, c := range contacts {
		if c.Phase > TouchCancelled {
			return nil, fmt.Errorf("%w: invalid touch phase %d", ErrMalformed, c.Phase)
		}
		off := touchHeaderSize + i*touchContactSize
		binary.BigEndian.PutUint16(b[off:off+2], c.ContactID)
		b[off+2] = c.Phase
		b[off+3] = 0
		binary.BigEndian.PutUint32(b[off+4:off+8], math.Float32bits(c.X))
		binary.BigEndian.PutUint32(b[off+8:off+12], math.Float32bits(c.Y))
		binary.BigEndian.PutUint32(b[off+12:off+16], math.Float32bits(c.Pressure))
	}
	return b, nil
}

// UnmarshalTouchEvent decodes a MsgTouchEvent payload.
func UnmarshalTouchEvent(b []byte) ([]TouchContact, error) {
	if len(b) < touchHeaderSize {
		return nil, fmt.Errorf("%w: touch event too short (%d)", ErrMalformed, len(b))
	}
	count := int(b[0])
	want := touchHeaderSize + count*touchContactSize
	if len(b) != want {
		return nil, fmt.Errorf("%w: touch event length %d (want %d)", ErrMalformed, len(b), want)
	}
	contacts := make([]TouchContact, count)
	for i := range contacts {
		off := touchHeaderSize + i*touchContactSize
		phase := b[off+2]
		if phase > TouchCancelled {
			return nil, fmt.Errorf("%w: invalid touch phase %d", ErrMalformed, phase)
		}
		contacts[i] = TouchContact{
			ContactID: binary.BigEndian.Uint16(b[off : off+2]),
			Phase:     phase,
			X:         math.Float32frombits(binary.BigEndian.Uint32(b[off+4 : off+8])),
			Y:         math.Float32frombits(binary.BigEndian.Uint32(b[off+8 : off+12])),
			Pressure:  math.Float32frombits(binary.BigEndian.Uint32(b[off+12 : off+16])),
		}
	}
	return contacts, nil
}

// MarshalClipboard encodes a MsgClipboard UTF-8 text payload.
func MarshalClipboard(text string) ([]byte, error) {
	if len(text) > MaxClipboardSize {
		return nil, fmt.Errorf("%w: clipboard exceeds %d bytes (%d)", ErrFrameTooLarge, MaxClipboardSize, len(text))
	}
	if !utf8.ValidString(text) {
		return nil, fmt.Errorf("%w: clipboard is not valid UTF-8", ErrMalformed)
	}
	return []byte(text), nil
}

// UnmarshalClipboard decodes a MsgClipboard UTF-8 text payload.
func UnmarshalClipboard(b []byte) (string, error) {
	if len(b) > MaxClipboardSize {
		return "", fmt.Errorf("%w: clipboard exceeds %d bytes (%d)", ErrFrameTooLarge, MaxClipboardSize, len(b))
	}
	if !utf8.Valid(b) {
		return "", fmt.Errorf("%w: clipboard is not valid UTF-8", ErrMalformed)
	}
	return string(b), nil
}

// MarshalRequestKeyframe encodes an empty MsgRequestKeyframe payload.
func MarshalRequestKeyframe() []byte {
	return nil
}

// UnmarshalRequestKeyframe validates that a MsgRequestKeyframe payload is empty.
func UnmarshalRequestKeyframe(b []byte) error {
	if len(b) != 0 {
		return fmt.Errorf("%w: request keyframe payload length %d (want 0)", ErrMalformed, len(b))
	}
	return nil
}

// MarshalFeedback encodes a MsgFeedback payload.
func MarshalFeedback(f Feedback) []byte {
	b := make([]byte, feedbackSize)
	binary.BigEndian.PutUint16(b[0:2], f.RTTMs)
	binary.BigEndian.PutUint32(b[2:6], f.TargetBitrateKbps)
	binary.BigEndian.PutUint16(b[6:8], f.MaxFPS)
	binary.BigEndian.PutUint16(b[8:10], f.QueueDepth)
	binary.BigEndian.PutUint16(b[10:12], f.LossPermille)
	return b
}

// UnmarshalFeedback decodes a MsgFeedback payload.
func UnmarshalFeedback(b []byte) (Feedback, error) {
	if len(b) != feedbackSize {
		return Feedback{}, fmt.Errorf("%w: feedback length %d (want %d)", ErrMalformed, len(b), feedbackSize)
	}
	return Feedback{
		RTTMs:             binary.BigEndian.Uint16(b[0:2]),
		TargetBitrateKbps: binary.BigEndian.Uint32(b[2:6]),
		MaxFPS:            binary.BigEndian.Uint16(b[6:8]),
		QueueDepth:        binary.BigEndian.Uint16(b[8:10]),
		LossPermille:      binary.BigEndian.Uint16(b[10:12]),
	}, nil
}

// MarshalPing encodes a MsgPing payload.
func MarshalPing(timestampNs uint64) []byte {
	b := make([]byte, pingPongSize)
	binary.BigEndian.PutUint64(b[0:8], timestampNs)
	return b
}

// UnmarshalPing decodes a MsgPing payload.
func UnmarshalPing(b []byte) (uint64, error) {
	if len(b) != pingPongSize {
		return 0, fmt.Errorf("%w: ping length %d (want %d)", ErrMalformed, len(b), pingPongSize)
	}
	return binary.BigEndian.Uint64(b[0:8]), nil
}

// MarshalPong encodes a MsgPong payload.
func MarshalPong(timestampNs uint64) []byte {
	return MarshalPing(timestampNs)
}

// UnmarshalPong decodes a MsgPong payload.
func UnmarshalPong(b []byte) (uint64, error) {
	if len(b) != pingPongSize {
		return 0, fmt.Errorf("%w: pong length %d (want %d)", ErrMalformed, len(b), pingPongSize)
	}
	return binary.BigEndian.Uint64(b[0:8]), nil
}

// EncodeSessionTakenOver encodes a MsgSessionTakenOver payload.
func EncodeSessionTakenOver(m SessionTakenOver) ([]byte, error) {
	if err := checkUTF8String("client name", m.By); err != nil {
		return nil, err
	}
	b := make([]byte, 2+len(m.By))
	binary.BigEndian.PutUint16(b[0:2], uint16(len(m.By)))
	copy(b[2:], m.By)
	return b, nil
}

// DecodeSessionTakenOver decodes a MsgSessionTakenOver payload.
func DecodeSessionTakenOver(b []byte) (SessionTakenOver, error) {
	by, off, err := readLenString(b, 0, "client name")
	if err != nil {
		return SessionTakenOver{}, err
	}
	if off != len(b) {
		return SessionTakenOver{}, fmt.Errorf("%w: session taken over has %d trailing bytes", ErrMalformed, len(b)-off)
	}
	return SessionTakenOver{By: by}, nil
}

func validateCursorShape(c CursorShape) error {
	if c.Width == 0 || c.Height == 0 || c.Width > MaxCursorSize || c.Height > MaxCursorSize {
		return fmt.Errorf("%w: cursor size %dx%d", ErrMalformed, c.Width, c.Height)
	}
	if c.HotX >= c.Width || c.HotY >= c.Height {
		return fmt.Errorf("%w: cursor hotspot %d,%d outside %dx%d", ErrMalformed, c.HotX, c.HotY, c.Width, c.Height)
	}
	if want := int(c.Width) * int(c.Height) * 4; len(c.Pix) != want {
		return fmt.Errorf("%w: cursor pixels %d bytes (want %d)", ErrMalformed, len(c.Pix), want)
	}
	return nil
}

// MarshalCursorShape encodes a MsgCursorShape payload.
func MarshalCursorShape(c CursorShape) ([]byte, error) {
	if err := validateCursorShape(c); err != nil {
		return nil, err
	}
	b := make([]byte, cursorHeaderSize+len(c.Pix))
	binary.BigEndian.PutUint16(b[0:2], c.Width)
	binary.BigEndian.PutUint16(b[2:4], c.Height)
	binary.BigEndian.PutUint16(b[4:6], c.HotX)
	binary.BigEndian.PutUint16(b[6:8], c.HotY)
	copy(b[cursorHeaderSize:], c.Pix)
	return b, nil
}

// UnmarshalCursorShape decodes a MsgCursorShape payload.
// The returned Pix slice aliases b.
func UnmarshalCursorShape(b []byte) (CursorShape, error) {
	if len(b) < cursorHeaderSize {
		return CursorShape{}, fmt.Errorf("%w: cursor shape too short (%d)", ErrMalformed, len(b))
	}
	c := CursorShape{
		Width:  binary.BigEndian.Uint16(b[0:2]),
		Height: binary.BigEndian.Uint16(b[2:4]),
		HotX:   binary.BigEndian.Uint16(b[4:6]),
		HotY:   binary.BigEndian.Uint16(b[6:8]),
		Pix:    b[cursorHeaderSize:],
	}
	if err := validateCursorShape(c); err != nil {
		return CursorShape{}, err
	}
	return c, nil
}
