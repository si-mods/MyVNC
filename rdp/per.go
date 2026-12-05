// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import "bytes"

// perT124Identifier is ITU-T T.124 (02/98), the OID GCC connect data begins with.
var perT124Identifier = []byte{0x00, 0x14, 0x7C, 0x00, 0x01}

func perLength(value int) []byte {
	if value < 0x80 {
		return []byte{byte(value)}
	}
	return []byte{0x80 | byte((value>>8)&0x7F), byte(value & 0xFF)}
}

func perObjectIdentifier(oid []byte) []byte {
	out := make([]byte, 1+len(oid))
	out[0] = byte(len(oid))
	copy(out[1:], oid)
	return out
}

func perNumericString(digits string, minimum int) []byte {
	vals := make([]byte, 0, len(digits))
	for i := 0; i < len(digits); i++ {
		c := digits[i]
		if c >= '0' && c <= '9' {
			vals = append(vals, c-'0')
		}
	}
	out := perLength(len(vals) - minimum)
	for i := 0; i < len(vals); i += 2 {
		hi := vals[i]
		var lo byte
		if i+1 < len(vals) {
			lo = vals[i+1]
		}
		out = append(out, (hi<<4)|lo)
	}
	return out
}

func perOctetString(b []byte, minimum int) []byte {
	l := perLength(len(b) - minimum)
	out := make([]byte, 0, len(l)+len(b))
	out = append(out, l...)
	out = append(out, b...)
	return out
}

func perInteger16(value, minimum int) []byte {
	off := value - minimum
	if off < 0 {
		off = 0
	}
	if off > 0xFFFF {
		off = 0xFFFF
	}
	return []byte{byte(off >> 8), byte(off & 0xFF)}
}

type perReader struct {
	wire wireReader
}

func newPERReader(data []byte) perReader {
	return perReader{wire: newWireReader(data)}
}

func (p *perReader) choice() (byte, error) {
	return p.wire.u8("PER choice")
}

func (p *perReader) length() (int, error) {
	first, err := p.wire.u8("PER length")
	if err != nil {
		return 0, err
	}
	if first&0x80 == 0 {
		return int(first), nil
	}
	second, err := p.wire.u8("PER length")
	if err != nil {
		return 0, err
	}
	return int(first&0x7F)<<8 | int(second), nil
}

func (p *perReader) objectIdentifier(expected []byte) error {
	n, err := p.wire.u8("object identifier length")
	if err != nil {
		return err
	}
	oid, err := p.wire.bytes(int(n), "object identifier")
	if err != nil {
		return err
	}
	if !bytes.Equal(oid, expected) {
		return errMalformed("unexpected GCC object identifier")
	}
	return nil
}

func (p *perReader) integer16(minimum int) (int, error) {
	v, err := p.wire.u16be("PER integer16")
	if err != nil {
		return 0, err
	}
	return int(v) + minimum, nil
}

func (p *perReader) integer() (int, error) {
	n, err := p.length()
	if err != nil {
		return 0, err
	}
	if n < 1 || n > 4 {
		return 0, errMalformed("PER integer out of range")
	}
	v := 0
	for range n {
		b, err := p.wire.u8("PER integer")
		if err != nil {
			return 0, err
		}
		v = (v << 8) | int(b)
	}
	return v, nil
}

func (p *perReader) enumerated() (int, error) {
	b, err := p.wire.u8("PER enumerated")
	return int(b), err
}

func (p *perReader) numberOfSets() (int, error) {
	b, err := p.wire.u8("PER number of sets")
	return int(b), err
}

func (p *perReader) octetString(minimum int) ([]byte, error) {
	n, err := p.length()
	if err != nil {
		return nil, err
	}
	return p.wire.bytes(n+minimum, "PER octet string")
}

func (p *perReader) rest() []byte {
	return p.wire.rest()
}
