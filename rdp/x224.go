// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"fmt"
	"time"
)

// SecurityProtocol is a bitmask of RDP security protocols ([MS-RDPBCGR] 2.2.1.1.1).
type SecurityProtocol uint32

const (
	ProtoRDP      SecurityProtocol = 0x00
	ProtoSSL      SecurityProtocol = 0x01
	ProtoHybrid   SecurityProtocol = 0x02
	ProtoRDSTLS   SecurityProtocol = 0x04
	ProtoHybridEx SecurityProtocol = 0x08
)

func (p SecurityProtocol) String() string {
	switch {
	case p&ProtoHybridEx != 0:
		return "CredSSP (NLA+)"
	case p&ProtoHybrid != 0:
		return "CredSSP (NLA)"
	case p&ProtoSSL != 0:
		return "TLS"
	case p&ProtoRDSTLS != 0:
		return "RDSTLS"
	default:
		return "Standard RDP"
	}
}

func tpktWrap(payload []byte) []byte {
	length := len(payload) + 4
	out := make([]byte, length)
	out[0] = 0x03
	out[1] = 0x00
	out[2] = byte(length >> 8)
	out[3] = byte(length & 0xFF)
	copy(out[4:], payload)
	return out
}

func x224Data(payload []byte) []byte {
	buf := make([]byte, 3+len(payload))
	buf[0] = 0x02
	buf[1] = 0xF0
	buf[2] = 0x80
	copy(buf[3:], payload)
	return tpktWrap(buf)
}

func x224ConnectionRequest(cookie string, protocols SecurityProtocol) []byte {
	var body []byte
	if cookie != "" {
		body = append(body, []byte("Cookie: mstshash="+cookie+"\r\n")...)
	}
	// RDP_NEG_REQ
	neg := newWireWriter(8)
	neg.u8(0x01)
	neg.u8(0x00)
	neg.u16le(8)
	neg.u32le(uint32(protocols))
	body = append(body, neg.data...)

	hdr := []byte{byte(6 + len(body)), 0xE0, 0x00, 0x00, 0x00, 0x00, 0x00}
	return tpktWrap(append(hdr, body...))
}

// negExtendedClientData is EXTENDED_CLIENT_DATA_SUPPORTED in the flags of
// RDP_NEG_RSP ([MS-RDPBCGR] 2.2.1.2.1).
const negExtendedClientData byte = 0x01

type x224ConfirmKind uint8

const (
	x224ConfirmSelected x224ConfirmKind = iota
	x224ConfirmFailed
	x224ConfirmNoNegotiation
)

type x224Confirm struct {
	kind     x224ConfirmKind
	selected SecurityProtocol
	flags    byte
	failCode NegotiationFailure
}

func parseX224ConnectionConfirm(packet []byte) (x224Confirm, error) {
	r := newWireReader(packet)
	li, err := r.u8("X.224 length indicator")
	if err != nil {
		return x224Confirm{}, err
	}
	code, err := r.u8("X.224 TPDU code")
	if err != nil {
		return x224Confirm{}, err
	}
	if code&0xF0 != 0xD0 {
		return x224Confirm{}, errMalformed("server did not confirm X.224 connection")
	}
	if err := r.skip(5, "X.224 confirm header"); err != nil {
		return x224Confirm{}, err
	}
	if int(li) < 6+8 || r.remaining() < 8 {
		return x224Confirm{kind: x224ConfirmNoNegotiation}, nil
	}
	negType, err := r.u8("RDP_NEG type")
	if err != nil {
		return x224Confirm{}, err
	}
	flags, err := r.u8("RDP_NEG flags")
	if err != nil {
		return x224Confirm{}, err
	}
	if _, err := r.u16le("RDP_NEG length"); err != nil {
		return x224Confirm{}, err
	}
	val, err := r.u32le("RDP_NEG value")
	if err != nil {
		return x224Confirm{}, err
	}
	switch negType {
	case 0x02:
		return x224Confirm{kind: x224ConfirmSelected, selected: SecurityProtocol(val), flags: flags}, nil
	case 0x03:
		return x224Confirm{kind: x224ConfirmFailed, failCode: NegotiationFailure(val)}, nil
	default:
		return x224Confirm{}, errMalformed(fmt.Sprintf("unexpected RDP_NEG response type 0x%02x", negType))
	}
}

func parseX224Data(packet []byte) ([]byte, error) {
	r := newWireReader(packet)
	li, err := r.u8("X.224 data length indicator")
	if err != nil {
		return nil, err
	}
	code, err := r.u8("X.224 data code")
	if err != nil {
		return nil, err
	}
	if code != 0xF0 {
		if code&0xF0 == 0x80 {
			return nil, ErrConnectionClosed
		}
		return nil, errMalformed(fmt.Sprintf("unexpected X.224 TPDU code 0x%02x", code))
	}
	if err := r.skip(int(li)-1, "X.224 data header"); err != nil {
		return nil, err
	}
	return r.rest(), nil
}

type pduFrameKind uint8

const (
	frameTPKT pduFrameKind = iota
	frameFastPath
)

type pduFrame struct {
	kind   pduFrameKind
	header byte
	body   []byte
	size   int       // bytes of the whole PDU, headers included
	at     time.Time // when the read that completed it returned
}

// consumeFrameBytes advances *buf by n bytes, resetting to the start of the
// slice when empty or compacting when over half the capacity has been consumed.
func consumeFrameBytes(buf *[]byte, n int) {
	b := *buf
	rem := b[n:]
	if len(rem) == 0 {
		*buf = b[:0]
		return
	}
	if n > cap(b)/2 {
		copy(b[:len(rem)], rem)
		*buf = b[:len(rem)]
		return
	}
	*buf = rem
}

// nextPDUFrame extracts one complete TPKT or Fast-Path PDU from *buf.
// Returns (frame, true, nil) when a full frame was extracted, or (zero, false, nil)
// when more bytes are needed.
func nextPDUFrame(buf *[]byte) (pduFrame, bool, error) {
	b := *buf
	if len(b) < 2 {
		return pduFrame{}, false, nil
	}
	first := b[0]
	if first == 0x03 {
		if len(b) < 4 {
			return pduFrame{}, false, nil
		}
		length := int(b[2])<<8 | int(b[3])
		if length < 4 {
			return pduFrame{}, false, errMalformed(fmt.Sprintf("invalid TPKT length %d", length))
		}
		if len(b) < length {
			return pduFrame{}, false, nil
		}
		payload := bytes.Clone(b[4:length])
		consumeFrameBytes(buf, length)
		return pduFrame{kind: frameTPKT, body: payload, size: length}, true, nil
	}
	if first&0x03 != 0 {
		return pduFrame{}, false, errMalformed(fmt.Sprintf("PDU starts with unexpected byte 0x%02x", first))
	}
	len1 := b[1]
	hdrLen := 2
	length := int(len1)
	if len1&0x80 != 0 {
		if len(b) < 3 {
			return pduFrame{}, false, nil
		}
		length = int(len1&0x7F)<<8 | int(b[2])
		hdrLen = 3
	}
	if length < hdrLen {
		return pduFrame{}, false, errMalformed(fmt.Sprintf("invalid fast-path PDU length %d", length))
	}
	if len(b) < length {
		return pduFrame{}, false, nil
	}
	body := bytes.Clone(b[hdrLen:length])
	consumeFrameBytes(buf, length)
	return pduFrame{kind: frameFastPath, header: first, body: body, size: length}, true, nil
}

func nextDERFrame(buf *[]byte) ([]byte, bool, error) {
	b := *buf
	total, ok := asn1EncodedLength(b)
	if !ok {
		return nil, false, nil
	}
	if total <= 0 || total >= 1<<20 {
		return nil, false, errMalformed(fmt.Sprintf("invalid CredSSP DER length %d", total))
	}
	if len(b) < total {
		return nil, false, nil
	}
	msg := bytes.Clone(b[:total])
	consumeFrameBytes(buf, total)
	return msg, true, nil
}
