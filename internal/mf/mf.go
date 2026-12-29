// SPDX-License-Identifier: GPL-2.0-or-later

// Package mf decodes H.264, HEVC and AV1 video into *image.RGBA, with Media
// Foundation on Windows and VideoToolbox on macOS (H.264 and HEVC only), both
// called without cgo. Other systems have no decoder.
//
// On Windows the decoder is a synchronous MFT, called through COM vtables
// (Microsoft's H.264 decoder ships with Windows; HEVC needs the HEVC Video
// Extensions). In software it decodes on the CPU into system memory, mostly
// NV12. In hardware it is given a D3D11 device and decodes with DXVA on the
// GPU into textures, which are copied back: the pictures are drawn by the CPU
// either way.
package mf

import (
	"errors"
	"fmt"
	"image"
	"slices"
	"strings"
	"sync"
)

// Codec is the compressed input format.
type Codec int

const (
	H264 Codec = iota
	HEVC
	AV1
)

func (c Codec) String() string {
	switch c {
	case HEVC:
		return "HEVC"
	case AV1:
		return "AV1"
	}
	return "H.264"
}

// Mode chooses where a Decoder decodes.
type Mode int

const (
	// Auto decodes on the GPU when one has a decoder profile for the
	// stream, its chroma format and bit depth included, else on the CPU.
	Auto Mode = iota
	// Hardware decodes on the GPU when one decodes the codec at all,
	// whatever the stream, and on the CPU once the GPU fails.
	Hardware
	// Software decodes on the CPU.
	Software
)

var modeNames = [...]string{"auto", "hardware", "software"}

func (m Mode) String() string {
	if m >= 0 && int(m) < len(modeNames) {
		return modeNames[m]
	}
	return fmt.Sprintf("Mode(%d)", int(m))
}

// ParseMode reads "auto", "hardware" or "hw", "software" or "sw", in any
// case.
func ParseMode(s string) (Mode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "auto", "":
		return Auto, nil
	case "hardware", "hw":
		return Hardware, nil
	case "software", "sw":
		return Software, nil
	}
	return Auto, fmt.Errorf("mf: decoder %q is not auto, hardware or software", s)
}

// ErrNoDecoder means no MFT decodes the codec here.
var ErrNoDecoder = errors.New("mf: no Media Foundation decoder for this codec")

// The DXVA decoder profiles a stream may need, as GPU.Profiles names them.
const (
	ProfileH264          = "H.264 VLD"
	ProfileH264Ext       = "H.264 High 10/4:2:2/4:4:4" // no DXVA profile: software
	ProfileHEVCMain      = "HEVC Main"
	ProfileHEVCMain10    = "HEVC Main10"
	ProfileHEVCMain444   = "HEVC Main 4:4:4"
	ProfileHEVCMain10444 = "HEVC Main10 4:4:4"
	ProfileHEVCSCC       = "HEVC SCC"
	ProfileAV1           = "AV1 Profile0"
)

// GPU is a graphics adapter with a hardware video decoder.
type GPU struct {
	Name     string
	Profiles []string // its DXVA decoder profiles, as "HEVC Main"
}

func (g *GPU) has(p string) bool { return slices.Contains(g.Profiles, p) }

// GPUs lists the adapters that decode video, the one used first first.
// MYVNC_GPU, part of an adapter's name, puts that adapter first.
func GPUs() []GPU {
	var out []GPU
	for _, g := range listGPUs() {
		out = append(out, GPU{g.Name, slices.Clone(g.Profiles)})
	}
	return out
}

// Info describes an open decoder.
type Info struct {
	Name string // the MFT's friendly name
	// Output is the negotiated output subtype FourCC, "NV12" mostly;
	// empty before the first frame.
	Output string
	// Outputs are the subtypes the MFT offered for the current stream.
	Outputs []string
	// GPU is the adapter decoding, empty in software.
	GPU string
	// Fallback says why the decoder is in software when Auto or Hardware
	// was asked for.
	Fallback string
}

// Decoding says where the pictures are decoded: "hardware (GPU name)"
// or "software".
func (i Info) Decoding() string {
	if i.GPU != "" {
		return "hardware (" + i.GPU + ")"
	}
	return "software"
}

// Frame is a decoded picture.
type Frame struct {
	*image.RGBA
	Time int64 // the input's time, 100 ns units
}

// YUV420 is a decoded 4:2:0 picture in three planes, as the decoder gave
// its samples: Y has Width x Height, Cb and Cr (Width+1)/2 x (Height+1)/2.
type YUV420 struct {
	Width, Height    int
	Y, Cb, Cr        []byte
	YStride, CStride int
}

// NV12 is a decoded 4:2:0 picture in two planes, as the decoder gave
// its samples: Y has Width x Height bytes (rows YStride apart), and UV
// has ((Width+1)&^1) x ((Height+1)/2) interleaved CbCr bytes (rows
// UVStride apart).
//
// Fallback is populated when DecodeNV12 decoded a non-NV12 picture and
// returned ErrNotNV12, so the caller can display Fallback without
// re-feeding the access unit into Decode.
type NV12 struct {
	Width, Height     int
	YStride, UVStride int
	Y, UV             []byte
	BT709, FullRange  bool
	Fallback          *image.RGBA
}

// ErrNoYUV means the decoder hands its pictures over only as RGBA.
var ErrNoYUV = errors.New("mf: this decoder gives no YUV pictures")

// ErrNotNV12 means the picture is not 4:2:0 NV12, such as a 4:4:4 frame.
var ErrNotNV12 = errors.New("mf: picture is not NV12")

// AYUV is a decoded packed 4:4:4 picture (V, U, Y, A byte order, 4 bytes
// per pixel), as Media Foundation outputs for HEVC 4:4:4.
//
// Fallback is populated when DecodeAYUV decoded a non-AYUV picture and
// returned ErrNotAYUV, so the caller can display Fallback without
// re-feeding the access unit into Decode.
type AYUV struct {
	Width, Height    int
	Stride           int
	Pix              []byte
	BT709, FullRange bool
	Fallback         *image.RGBA
}

// ErrNotAYUV means the picture is not packed 4:4:4 AYUV, such as a 4:2:0 NV12 frame.
var ErrNotAYUV = errors.New("mf: picture is not AYUV")

// SharedFrame is a GPU-resident decoded picture exported via a Windows DXGI
// NT shared handle with an IDXGIKeyedMutex (key 0). Format is "NV12" or
// "AYUV". TexWidth and TexHeight give the shared texture's dimensions, which
// may exceed the visible Width and Height when NV12 requires even alignment.
// Handle remains valid while the decoder owns the texture slot; the decoder
// reuses slots in a 3-slot ring.
//
// Fallback is populated when DecodeShared decoded a frame on a backend that
// could not export a shared texture for it and returned ErrNoSharedTexture,
// so the caller can display Fallback without re-feeding the access unit.
type SharedFrame struct {
	Handle              uintptr
	ID                  uint64
	Width, Height       int
	TexWidth, TexHeight int
	Format              string // "NV12" or "AYUV"
	BT709, FullRange    bool
	Fallback            *image.RGBA
}

// ErrNoSharedTexture means the decoder cannot export a DXGI shared texture
// for the current frame.
var ErrNoSharedTexture = errors.New("mf: this decoder gives no shared textures")

// ErrSharedBusy means the next shared texture slot is still held by the
// consumer (IDXGIKeyedMutex AcquireSync timed out). The failure is transient:
// callers should not latch shared texture export off.
var ErrSharedBusy = errors.New("mf: shared texture busy")

type adapterLUID struct {
	low  uint32
	high int32
	ok   bool
}

var (
	sharedAdapterMu sync.RWMutex
	sharedAdapter   adapterLUID
)

// SetSharedAdapterLUID records the DXGI adapter LUID of the UI's D3D11
// renderer so hardware decoders prefer that adapter when MYVNC_GPU is unset
// and only export shared textures on a matching adapter. Passing ok == false
// disables shared texture export. Safe for concurrent use; no effect outside
// Windows.
func SetSharedAdapterLUID(low uint32, high int32, ok bool) {
	sharedAdapterMu.Lock()
	sharedAdapter = adapterLUID{low: low, high: high, ok: ok}
	sharedAdapterMu.Unlock()
}

func getSharedAdapterLUID() adapterLUID {
	sharedAdapterMu.RLock()
	luid := sharedAdapter
	sharedAdapterMu.RUnlock()
	return luid
}
