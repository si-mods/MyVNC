// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"math"
	"sync"
)

const displayControlChannelName = "Microsoft::Windows::RDS::DisplayControl"

type displayLayout struct {
	width       int
	height      int
	scale       int
	deviceScale int
}

type dynVCFragment struct {
	total int
	data  []byte
}

// dynamicChannels implements [MS-RDPEDYC] on drdynvc and [MS-RDPEDISP] display control.
type dynamicChannels struct {
	mu                  sync.Mutex
	channel             uint16
	displayControlID    uint32
	hasDisplayControl   bool
	displayCapsReceived bool
	maxArea             int
	fragments           map[uint32]*dynVCFragment

	// Graphics pipeline channel ([MS-RDPEGFX]); its messages are queued for
	// the client to process outside the write lock.
	graphicsID    uint32
	hasGraphics   bool
	graphicsReset bool
	graphicsInbox [][]byte

	wanted    displayLayout
	hasWanted bool
	sent      displayLayout
	hasSent   bool
}

func newDynamicChannels(channel uint16) *dynamicChannels {
	return &dynamicChannels{
		channel:   channel,
		maxArea:   8192 * 8192,
		fragments: map[uint32]*dynVCFragment{},
	}
}

func (d *dynamicChannels) displayControlOpen() bool {
	return d.hasDisplayControl && d.displayCapsReceived
}

func (d *dynamicChannels) receive(msg []byte) ([][]byte, error) {
	r := newWireReader(msg)
	hdr, err := r.u8("drdynvc header")
	if err != nil {
		return nil, err
	}
	cmd := hdr >> 4
	idSize := int(hdr & 0x03)
	lenSize := int((hdr >> 2) & 0x03)

	switch cmd {
	case 0x05: // capabilities
		if _, err := r.u8("drdynvc caps pad"); err != nil {
			return nil, err
		}
		ver, err := r.u16le("drdynvc version")
		if err != nil {
			return nil, err
		}
		w := newWireWriter(4)
		w.u8(0x50)
		w.u8(0)
		w.u16le(min(ver, 2))
		return [][]byte{w.data}, nil

	case 0x01: // create
		id, err := readDynVCID(&r, idSize)
		if err != nil {
			return nil, err
		}
		rest := r.rest()
		if nul := bytes.IndexByte(rest, 0); nul >= 0 {
			rest = rest[:nul]
		}
		name := string(rest)
		var accepted, graphics bool
		switch {
		case name == displayControlChannelName:
			accepted = true
			d.displayControlID = id
			d.hasDisplayControl = true
		// The graphics pipeline replaces the bitmap updates, and Windows
		// sends most of its frames in H.264 there: without a video decoder
		// the channel is refused and the bitmap path stays.
		case name == graphicsChannelName && newGFXDecompressor != nil && newGFXVideoDecoder != nil:
			accepted, graphics = true, true
			d.graphicsID = id
			d.hasGraphics = true
			d.graphicsReset = true
			d.graphicsInbox = nil
		}
		w := newWireWriter(12)
		w.u8(0x10 | byte(dynVCIDSizeCode(id)))
		writeDynVCID(&w, id)
		if accepted {
			w.i32le(0)
		} else {
			w.u32le(0xC0000001)
		}
		replies := [][]byte{w.data}
		if graphics {
			replies = append(replies, dynVCDataPDUs(id, gfxCapsAdvertisePDU())...)
		}
		return replies, nil

	case 0x02: // data first
		id, err := readDynVCID(&r, idSize)
		if err != nil {
			return nil, err
		}
		var total int
		switch lenSize {
		case 0:
			v, err := r.u8("drdynvc totalLen8")
			if err != nil {
				return nil, err
			}
			total = int(v)
		case 1:
			v, err := r.u16le("drdynvc totalLen16")
			if err != nil {
				return nil, err
			}
			total = int(v)
		default:
			v, err := r.u32le("drdynvc totalLen32")
			if err != nil {
				return nil, err
			}
			total = int(v)
		}
		rest := r.rest()
		data := make([]byte, len(rest), max(len(rest), min(max(total, 0), 1<<20)))
		copy(data, rest)
		d.fragments[id] = &dynVCFragment{total: total, data: data}
		return d.complete(id)

	case 0x03: // data
		id, err := readDynVCID(&r, idSize)
		if err != nil {
			return nil, err
		}
		chunk := r.rest()
		if frag, ok := d.fragments[id]; ok {
			frag.data = append(frag.data, chunk...)
			return d.complete(id)
		}
		return d.deliver(id, chunk)

	case 0x04: // close
		id, err := readDynVCID(&r, idSize)
		if err != nil {
			return nil, err
		}
		if d.hasDisplayControl && id == d.displayControlID {
			d.hasDisplayControl = false
			d.displayCapsReceived = false
		}
		if d.hasGraphics && id == d.graphicsID {
			d.hasGraphics = false
			d.graphicsReset = true
			d.graphicsInbox = nil
		}
		delete(d.fragments, id)
		w := newWireWriter(5)
		w.u8(0x40 | byte(dynVCIDSizeCode(id)))
		writeDynVCID(&w, id)
		return [][]byte{w.data}, nil

	default:
		return nil, nil
	}
}

func (d *dynamicChannels) complete(id uint32) ([][]byte, error) {
	frag, ok := d.fragments[id]
	if !ok || len(frag.data) < frag.total {
		return nil, nil
	}
	delete(d.fragments, id)
	return d.deliver(id, frag.data[:frag.total])
}

func (d *dynamicChannels) deliver(id uint32, data []byte) ([][]byte, error) {
	if d.hasGraphics && id == d.graphicsID {
		d.graphicsInbox = append(d.graphicsInbox, data)
		return nil, nil
	}
	if !d.hasDisplayControl || id != d.displayControlID {
		return nil, nil
	}
	r := newWireReader(data)
	msgType, err := r.u32le("disp msgType")
	if err != nil {
		return nil, err
	}
	if _, err := r.u32le("disp msgLen"); err != nil {
		return nil, err
	}
	if msgType == 0x00000005 { // DISPLAYCONTROL_PDU_TYPE_CAPS
		monitors, err := r.u32le("disp maxMonitors")
		if err != nil {
			return nil, err
		}
		factorA, err := r.u32le("disp maxMonitorAreaFactorA")
		if err != nil {
			return nil, err
		}
		factorB, err := r.u32le("disp maxMonitorAreaFactorB")
		if err != nil {
			return nil, err
		}
		d.maxArea = max(200*200, int(factorA)*int(factorB)*max(1, int(monitors)))
		d.displayCapsReceived = true
	}
	return nil, nil
}

// takeGraphics returns the queued graphics channel messages and whether the
// channel was opened or closed since the last call (pipeline state must reset).
func (d *dynamicChannels) takeGraphics() (reset bool, msgs [][]byte) {
	reset, msgs = d.graphicsReset, d.graphicsInbox
	d.graphicsReset, d.graphicsInbox = false, nil
	return reset, msgs
}

// dynVCDataPDUs wraps payload for channel id in DVC Data PDUs, splitting it
// with a Data First PDU when it exceeds the 1600-byte PDU limit ([MS-RDPEDYC] 2.2.3).
func dynVCDataPDUs(id uint32, payload []byte) [][]byte {
	const maxPDU = 1600
	idLen := 1 << dynVCIDSizeCode(id)
	if 1+idLen+len(payload) <= maxPDU {
		w := newWireWriter(1 + idLen + len(payload))
		w.u8(0x30 | byte(dynVCIDSizeCode(id)))
		writeDynVCID(&w, id)
		w.bytes(payload)
		return [][]byte{w.data}
	}
	var out [][]byte
	first := newWireWriter(maxPDU)
	first.u8(0x20 | 0x08 | byte(dynVCIDSizeCode(id))) // Len = 4-byte totalLength
	writeDynVCID(&first, id)
	first.u32le(uint32(len(payload)))
	n := maxPDU - first.len()
	first.bytes(payload[:n])
	out = append(out, first.data)
	for off := n; off < len(payload); {
		end := min(len(payload), off+maxPDU-1-idLen)
		w := newWireWriter(1 + idLen + end - off)
		w.u8(0x30 | byte(dynVCIDSizeCode(id)))
		writeDynVCID(&w, id)
		w.bytes(payload[off:end])
		out = append(out, w.data)
		off = end
	}
	return out
}

func (d *dynamicChannels) wantLayout(width, height, scalePercent, deviceScale int) {
	if width*height > d.maxArea && width > 0 && height > 0 {
		factor := math.Sqrt(float64(d.maxArea) / float64(width*height))
		width = int(float64(width)*factor) &^ 1
		height = int(float64(height) * factor)
	}
	w, h := UsableSize(width, height)
	scale := min(500, max(100, scalePercent))
	if deviceScale == 0 {
		deviceScale = DeviceScaleFactor(scale)
	}
	d.wanted = displayLayout{
		width:       w,
		height:      h,
		scale:       scale,
		deviceScale: deviceScale,
	}
	d.hasWanted = true
}

func (d *dynamicChannels) takeLayoutMessages() [][]byte {
	if !d.displayControlOpen() || !d.hasWanted || (d.hasSent && d.wanted == d.sent) {
		return nil
	}
	d.sent = d.wanted
	d.hasSent = true

	layout := newWireWriter(56)
	layout.u32le(0x00000002) // DISPLAYCONTROL_PDU_TYPE_MONITOR_LAYOUT
	layout.u32le(16 + 40)
	layout.u32le(40)
	layout.u32le(1)
	layout.u32le(0x00000001) // primary
	layout.i32le(0)
	layout.i32le(0)
	layout.u32le(uint32(d.wanted.width))
	layout.u32le(uint32(d.wanted.height))
	layout.u32le(uint32(math.Round(float64(d.wanted.width) * 25.4 / 96.0 * 100.0 / float64(d.wanted.scale))))
	layout.u32le(uint32(math.Round(float64(d.wanted.height) * 25.4 / 96.0 * 100.0 / float64(d.wanted.scale))))
	layout.u32le(0)
	layout.u32le(uint32(d.wanted.scale))
	layout.u32le(uint32(d.wanted.deviceScale))

	w := newWireWriter(64)
	w.u8(0x30 | byte(dynVCIDSizeCode(d.displayControlID)))
	writeDynVCID(&w, d.displayControlID)
	w.bytes(layout.data)
	return [][]byte{w.data}
}

func readDynVCID(r *wireReader, sizeCode int) (uint32, error) {
	switch sizeCode {
	case 0:
		v, err := r.u8("drdynvc channelId8")
		return uint32(v), err
	case 1:
		v, err := r.u16le("drdynvc channelId16")
		return uint32(v), err
	default:
		return r.u32le("drdynvc channelId32")
	}
}

func dynVCIDSizeCode(id uint32) int {
	if id <= 0xFF {
		return 0
	}
	if id <= 0xFFFF {
		return 1
	}
	return 2
}

func writeDynVCID(w *wireWriter, id uint32) {
	switch dynVCIDSizeCode(id) {
	case 0:
		w.u8(byte(id))
	case 1:
		w.u16le(uint16(id))
	default:
		w.u32le(id)
	}
}
