// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
)

const (
	shareCtrlDemandActive   uint16 = 0x1
	shareCtrlConfirmActive  uint16 = 0x3
	shareCtrlDeactivateAll  uint16 = 0x6
	shareCtrlData           uint16 = 0x7
	shareCtrlServerRedirect uint16 = 0xA

	shareDataUpdate         byte = 0x02
	shareDataControl        byte = 0x14
	shareDataPointer        byte = 0x1B
	shareDataInput          byte = 0x1C
	shareDataSynchronize    byte = 0x1F
	shareDataRefreshRect    byte = 0x21
	shareDataPlaySound      byte = 0x22
	shareDataSuppressOutput byte = 0x23
	shareDataShutdownReq    byte = 0x24
	shareDataFontList       byte = 0x27
	shareDataFontMap        byte = 0x28
	shareDataSetErrorInfo   byte = 0x2F
	shareDataFrameAck       byte = 0x38

	shareServerChannel   uint16 = 0x03EA
	shareCtrlCooperate   uint16 = 0x0004
	shareCtrlRequestCtrl uint16 = 0x0001
)

func shareControlPDU(ctrlType, source uint16, body []byte) []byte {
	w := newWireWriter(len(body) + 6)
	w.u16le(uint16(len(body) + 6))
	w.u16le(ctrlType | 0x10)
	w.u16le(source)
	w.bytes(body)
	return w.data
}

func shareDataPDU(dataType byte, shareID uint32, source uint16, body []byte) []byte {
	w := newWireWriter(len(body) + 12)
	w.u32le(shareID)
	w.u8(0)
	w.u8(0x01) // STREAM_LOW
	w.u16le(uint16(len(body) + 4))
	w.u8(dataType)
	w.u8(0) // uncompressed
	w.u16le(0)
	w.bytes(body)
	return shareControlPDU(shareCtrlData, source, w.data)
}

func shareConfirmActivePDU(shareID uint32, source uint16, capCount int, capBytes []byte) []byte {
	desc := []byte("MSTSC\x00")
	w := newWireWriter(len(capBytes) + 32)
	w.u32le(shareID)
	w.u16le(shareServerChannel)
	w.u16le(uint16(len(desc)))
	w.u16le(uint16(len(capBytes) + 4))
	w.bytes(desc)
	w.u16le(uint16(capCount))
	w.u16le(0)
	w.bytes(capBytes)
	return shareControlPDU(shareCtrlConfirmActive, source, w.data)
}

func shareSynchronizePDU(shareID uint32, source uint16) []byte {
	w := newWireWriter(4)
	w.u16le(1)
	w.u16le(shareServerChannel)
	return shareDataPDU(shareDataSynchronize, shareID, source, w.data)
}

func shareControlActionPDU(action uint16, shareID uint32, source uint16) []byte {
	w := newWireWriter(8)
	w.u16le(action)
	w.u16le(0)
	w.u32le(0)
	return shareDataPDU(shareDataControl, shareID, source, w.data)
}

func shareFontListPDU(shareID uint32, source uint16) []byte {
	w := newWireWriter(8)
	w.u16le(0)
	w.u16le(0)
	w.u16le(0x0003) // FONTLIST_FIRST | FONTLIST_LAST
	w.u16le(0x0032)
	return shareDataPDU(shareDataFontList, shareID, source, w.data)
}

func shareSuppressOutputPDU(shareID uint32, source uint16, allow bool, width, height int) []byte {
	w := newWireWriter(12)
	if allow {
		w.u8(1)
	} else {
		w.u8(0)
	}
	w.zeros(3)
	if allow && width > 0 && height > 0 {
		w.u16le(0)
		w.u16le(0)
		w.u16le(uint16(width - 1))
		w.u16le(uint16(height - 1))
	}
	return shareDataPDU(shareDataSuppressOutput, shareID, source, w.data)
}

// refreshRectBody is the body of a TS_REFRESH_RECT_PDU (MS-RDPBCGR 2.2.11.2)
// for one area; the rectangle is TS_RECTANGLE16, whose right and bottom are
// inclusive.
func refreshRectBody(r image.Rectangle) []byte {
	w := newWireWriter(12)
	w.u8(1) // numberOfAreas
	w.u8(0)
	w.u16le(0) // pad3Octets
	w.u16le(uint16(r.Min.X))
	w.u16le(uint16(r.Min.Y))
	w.u16le(uint16(r.Max.X - 1))
	w.u16le(uint16(r.Max.Y - 1))
	return w.data
}

func shareFrameAckPDU(shareID uint32, source uint16, frame uint32) []byte {
	w := newWireWriter(4)
	w.u32le(frame)
	return shareDataPDU(shareDataFrameAck, shareID, source, w.data)
}

type shareIncomingKind uint8

const (
	shareInDemandActive shareIncomingKind = iota
	shareInDeactivateAll
	shareInData
	shareInRedirect
	shareInOther
)

type shareIncoming struct {
	kind     shareIncomingKind
	shareID  uint32
	caps     serverCapabilities
	dataType byte
	body     []byte
}

func parseSharePDUs(packet []byte) ([]shareIncoming, error) {
	var out []shareIncoming
	r := newWireReader(packet)
	for r.remaining() >= 4 {
		totalLen, err := r.u16le("share control totalLength")
		if err != nil {
			return nil, err
		}
		if totalLen == 0x8000 {
			// Flow PDU: 8 bytes total.
			_ = r.skip(min(6, r.remaining()), "flow PDU")
			continue
		}
		if totalLen < 4 || int(totalLen)-2 > r.remaining() {
			return nil, errTruncated(fmt.Sprintf("share control PDU (%d bytes)", totalLen))
		}
		pdu, err := r.sub(int(totalLen)-2, "share control PDU")
		if err != nil {
			return nil, err
		}
		typRaw, err := pdu.u16le("share control type")
		if err != nil {
			return nil, err
		}
		typ := typRaw & 0x0F
		if pdu.remaining() >= 2 {
			_, _ = pdu.u16le("share control source")
		}
		switch typ {
		case shareCtrlDemandActive:
			sid, err := pdu.u32le("DemandActive shareID")
			if err != nil {
				return nil, err
			}
			descLen, err := pdu.u16le("DemandActive sourceDescLen")
			if err != nil {
				return nil, err
			}
			if _, err := pdu.u16le("DemandActive combinedCapsLen"); err != nil {
				return nil, err
			}
			if err := pdu.skip(int(descLen), "DemandActive sourceDesc"); err != nil {
				return nil, err
			}
			capCount, err := pdu.u16le("DemandActive numCaps")
			if err != nil {
				return nil, err
			}
			if _, err := pdu.u16le("DemandActive pad"); err != nil {
				return nil, err
			}
			caps, err := parseServerCapabilities(&pdu, int(capCount))
			if err != nil {
				return nil, err
			}
			out = append(out, shareIncoming{kind: shareInDemandActive, shareID: sid, caps: caps})
		case shareCtrlDeactivateAll:
			out = append(out, shareIncoming{kind: shareInDeactivateAll})
		case shareCtrlData:
			if _, err := pdu.u32le("ShareData shareID"); err != nil {
				return nil, err
			}
			if err := pdu.skip(4, "ShareData header"); err != nil {
				return nil, err
			}
			dt, err := pdu.u8("ShareData pduType2")
			if err != nil {
				return nil, err
			}
			comp, err := pdu.u8("ShareData compression")
			if err != nil {
				return nil, err
			}
			if _, err := pdu.u16le("ShareData compressedLen"); err != nil {
				return nil, err
			}
			if comp&0x20 != 0 {
				return nil, errUnsupported("compressed ShareData PDU")
			}
			out = append(out, shareIncoming{kind: shareInData, dataType: dt, body: bytes.Clone(pdu.rest())})
		case shareCtrlServerRedirect:
			out = append(out, shareIncoming{kind: shareInRedirect})
		default:
			out = append(out, shareIncoming{kind: shareInOther})
		}
	}
	return out, nil
}

func isLicensingPDU(packet []byte) bool {
	if len(packet) < 4 {
		return false
	}
	flags := binary.LittleEndian.Uint16(packet[0:])
	second := binary.LittleEndian.Uint16(packet[2:])
	if second == 0x0011 {
		return false // Demand Active
	}
	return flags&0x0080 != 0
}

func parseLicensingPDU(packet []byte) (done bool, err error) {
	r := newWireReader(packet)
	if err := r.skip(4, "licensing security header"); err != nil {
		return false, err
	}
	msgType, err := r.u8("licensing message type")
	if err != nil {
		return false, err
	}
	if err := r.skip(3, "licensing preamble"); err != nil {
		return false, err
	}
	switch msgType {
	case 0xFF: // ERROR_ALERT (including STATUS_VALID_CLIENT)
		_, _ = r.u32le("licensing error code")
		return true, nil
	case 0x03, 0x04: // NEW_LICENSE, UPGRADE_LICENSE
		return true, nil
	default:
		return false, nil
	}
}
