// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

// Pointer flags ([MS-RDPBCGR] 2.2.8.1.1.3.1.1.3).
const (
	ptrFlagHWheel        uint16 = 0x0400
	ptrFlagWheel         uint16 = 0x0200
	ptrFlagWheelNegative uint16 = 0x0100
	ptrFlagMove          uint16 = 0x0800
	ptrFlagDown          uint16 = 0x8000
	ptrFlagButton1       uint16 = 0x1000
	ptrFlagButton2       uint16 = 0x2000
	ptrFlagButton3       uint16 = 0x4000

	ptrXFlagDown    uint16 = 0x8000
	ptrXFlagButton1 uint16 = 0x0001
	ptrXFlagButton2 uint16 = 0x0002
)

type inputEventKind uint8

const (
	inputScancode inputEventKind = iota
	inputScancodeE1
	inputUnicode
	inputMouse
	inputExtMouse
	inputSynchronize
)

type inputEvent struct {
	kind     inputEventKind
	code     byte
	extended bool
	released bool
	unit     uint16
	flags    uint16
	x, y     int
	toggles  uint32
}

func clampU16(v int) uint16 {
	if v < 0 {
		return 0
	}
	if v > 0xFFFF {
		return 0xFFFF
	}
	return uint16(v)
}

func encodeFastPathInput(events []inputEvent) []byte {
	body := newWireWriter(len(events) * 7)
	for _, ev := range events {
		switch ev.kind {
		case inputScancode:
			var hdr byte
			if ev.released {
				hdr |= 0x01
			}
			if ev.extended {
				hdr |= 0x02
			}
			body.u8(hdr)
			body.u8(ev.code)
		case inputScancodeE1:
			var hdr byte = 0x04
			if ev.released {
				hdr |= 0x01
			}
			body.u8(hdr)
			body.u8(ev.code)
		case inputUnicode:
			var hdr byte = 4 << 5
			if ev.released {
				hdr |= 0x01
			}
			body.u8(hdr)
			body.u16le(ev.unit)
		case inputMouse:
			body.u8(1 << 5)
			body.u16le(ev.flags)
			body.u16le(clampU16(ev.x))
			body.u16le(clampU16(ev.y))
		case inputExtMouse:
			body.u8(2 << 5)
			body.u16le(ev.flags)
			body.u16le(clampU16(ev.x))
			body.u16le(clampU16(ev.y))
		case inputSynchronize:
			body.u8((3 << 5) | byte(ev.toggles&0x1F))
		}
	}

	cnt := len(events)
	countInHdr := 0
	countByte := 1
	if cnt <= 15 {
		countInHdr = cnt
		countByte = 0
	}
	length := 1 + 1 + countByte + body.len()
	if length > 0x7F {
		length++
	}
	w := newWireWriter(length)
	w.u8(byte(countInHdr << 2))
	if length > 0x7F {
		w.u8(0x80 | byte(length>>8))
		w.u8(byte(length & 0xFF))
	} else {
		w.u8(byte(length))
	}
	if countByte == 1 {
		w.u8(byte(cnt))
	}
	w.bytes(body.data)
	return w.data
}

func encodeSlowPathInputBody(events []inputEvent) []byte {
	w := newWireWriter(4 + len(events)*12)
	w.u16le(uint16(len(events)))
	w.u16le(0)
	for _, ev := range events {
		w.u32le(0) // eventTime
		switch ev.kind {
		case inputScancode:
			w.u16le(0x0004)
			var flags uint16
			if ev.extended {
				flags |= 0x0100
			}
			if ev.released {
				flags |= 0x8000
			}
			w.u16le(flags)
			w.u16le(uint16(ev.code))
			w.u16le(0)
		case inputScancodeE1:
			w.u16le(0x0004)
			var flags uint16 = 0x0200
			if ev.released {
				flags |= 0x8000
			}
			w.u16le(flags)
			w.u16le(uint16(ev.code))
			w.u16le(0)
		case inputUnicode:
			w.u16le(0x0005)
			var flags uint16
			if ev.released {
				flags |= 0x8000
			}
			w.u16le(flags)
			w.u16le(ev.unit)
			w.u16le(0)
		case inputMouse:
			w.u16le(0x8001)
			w.u16le(ev.flags)
			w.u16le(clampU16(ev.x))
			w.u16le(clampU16(ev.y))
		case inputExtMouse:
			w.u16le(0x8002)
			w.u16le(ev.flags)
			w.u16le(clampU16(ev.x))
			w.u16le(clampU16(ev.y))
		case inputSynchronize:
			w.u16le(0x0000)
			w.u16le(0)
			w.u32le(ev.toggles)
		}
	}
	return w.data
}
