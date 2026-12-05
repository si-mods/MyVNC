// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

type asn1Class byte

const (
	asn1Universal   asn1Class = 0x00
	asn1Application asn1Class = 0x40
	asn1Context     asn1Class = 0x80
	asn1Private     asn1Class = 0xC0
)

type asn1Tag struct {
	class       asn1Class
	constructed bool
	number      uint32
}

var (
	tagBoolean          = asn1Tag{class: asn1Universal, number: 1}
	tagInteger          = asn1Tag{class: asn1Universal, number: 2}
	tagBitString        = asn1Tag{class: asn1Universal, number: 3}
	tagOctetString      = asn1Tag{class: asn1Universal, number: 4}
	tagNull             = asn1Tag{class: asn1Universal, number: 5}
	tagObjectIdentifier = asn1Tag{class: asn1Universal, number: 6}
	tagEnumerated       = asn1Tag{class: asn1Universal, number: 10}
	tagSequence         = asn1Tag{class: asn1Universal, constructed: true, number: 16}
	tagSet              = asn1Tag{class: asn1Universal, constructed: true, number: 17}
)

func tagContext(n uint32) asn1Tag {
	return asn1Tag{class: asn1Context, constructed: true, number: n}
}

func tagApplication(n uint32) asn1Tag {
	return asn1Tag{class: asn1Application, constructed: true, number: n}
}

func (t asn1Tag) encode() []byte {
	first := byte(t.class)
	if t.constructed {
		first |= 0x20
	}
	if t.number < 31 {
		return []byte{first | byte(t.number)}
	}
	var digits []byte
	rest := t.number
	for {
		digits = append(digits, byte(rest&0x7F))
		rest >>= 7
		if rest == 0 {
			break
		}
	}
	// Reverse digits to big-endian base-128.
	for i, j := 0, len(digits)-1; i < j; i, j = i+1, j-1 {
		digits[i], digits[j] = digits[j], digits[i]
	}
	for i := 0; i < len(digits)-1; i++ {
		digits[i] |= 0x80
	}
	out := make([]byte, 0, 1+len(digits))
	out = append(out, first|0x1F)
	out = append(out, digits...)
	return out
}

func asn1Length(n int) []byte {
	if n < 0x80 {
		return []byte{byte(n)}
	}
	var digits []byte
	rest := n
	for rest > 0 {
		digits = append(digits, byte(rest&0xFF))
		rest >>= 8
	}
	for i, j := 0, len(digits)-1; i < j; i, j = i+1, j-1 {
		digits[i], digits[j] = digits[j], digits[i]
	}
	out := make([]byte, 0, 1+len(digits))
	out = append(out, 0x80|byte(len(digits)))
	out = append(out, digits...)
	return out
}

func asn1Element(tag asn1Tag, contents []byte) []byte {
	tb := tag.encode()
	lb := asn1Length(len(contents))
	out := make([]byte, 0, len(tb)+len(lb)+len(contents))
	out = append(out, tb...)
	out = append(out, lb...)
	out = append(out, contents...)
	return out
}

func asn1Sequence(children ...[]byte) []byte {
	total := 0
	for _, c := range children {
		total += len(c)
	}
	body := make([]byte, 0, total)
	for _, c := range children {
		body = append(body, c...)
	}
	return asn1Element(tagSequence, body)
}

func asn1Explicit(number uint32, inner []byte) []byte {
	return asn1Element(tagContext(number), inner)
}

func asn1IntegerContents(value int) []byte {
	var buf []byte
	rest := value
	for {
		buf = append(buf, byte(rest))
		rest >>= 8
		if rest == 0 || rest == -1 {
			break
		}
	}
	for i, j := 0, len(buf)-1; i < j; i, j = i+1, j-1 {
		buf[i], buf[j] = buf[j], buf[i]
	}
	if value >= 0 && buf[0]&0x80 != 0 {
		buf = append([]byte{0x00}, buf...)
	}
	if value < 0 && buf[0]&0x80 == 0 {
		buf = append([]byte{0xFF}, buf...)
	}
	return buf
}

func asn1Integer(value int) []byte {
	return asn1Element(tagInteger, asn1IntegerContents(value))
}

func asn1Enumerated(value int) []byte {
	return asn1Element(tagEnumerated, asn1IntegerContents(value))
}

func asn1OctetString(b []byte) []byte {
	return asn1Element(tagOctetString, b)
}

func asn1Boolean(v bool) []byte {
	if v {
		return asn1Element(tagBoolean, []byte{0xFF})
	}
	return asn1Element(tagBoolean, []byte{0x00})
}

type asn1Node struct {
	tag      asn1Tag
	contents []byte
}

func (n asn1Node) children() ([]asn1Node, error) {
	r := asn1Reader{data: n.contents}
	var out []asn1Node
	for !r.isAtEnd() {
		el, err := r.next()
		if err != nil {
			return nil, err
		}
		out = append(out, el)
	}
	return out, nil
}

func (n asn1Node) unwrapped() (asn1Node, error) {
	ch, err := n.children()
	if err != nil {
		return asn1Node{}, err
	}
	if len(ch) != 1 {
		return asn1Node{}, errMalformed("explicit ASN.1 tag must contain exactly 1 value")
	}
	return ch[0], nil
}

func (n asn1Node) integerValue() (int, error) {
	if (n.tag != tagInteger && n.tag != tagEnumerated) || len(n.contents) == 0 || len(n.contents) > 8 {
		return 0, errMalformed("expected ASN.1 integer")
	}
	val := int(int8(n.contents[0]))
	for _, b := range n.contents[1:] {
		val = (val << 8) | int(b)
	}
	return val, nil
}

func (n asn1Node) octets() ([]byte, error) {
	if n.tag != tagOctetString {
		return nil, errMalformed("expected ASN.1 octet string")
	}
	return n.contents, nil
}

type asn1Reader struct {
	data   []byte
	offset int
}

func (r *asn1Reader) isAtEnd() bool { return r.offset >= len(r.data) }

func (r *asn1Reader) nextByte() (byte, error) {
	if r.offset >= len(r.data) {
		return 0, errTruncated("ASN.1 value")
	}
	b := r.data[r.offset]
	r.offset++
	return b, nil
}

func (r *asn1Reader) next() (asn1Node, error) {
	first, err := r.nextByte()
	if err != nil {
		return asn1Node{}, err
	}
	cls := asn1Class(first & 0xC0)
	constructed := first&0x20 != 0
	num := uint32(first & 0x1F)
	if num == 0x1F {
		num = 0
		digits := 0
		for {
			b, err := r.nextByte()
			if err != nil {
				return asn1Node{}, err
			}
			num = (num << 7) | uint32(b&0x7F)
			digits++
			if digits > 4 {
				return asn1Node{}, errMalformed("ASN.1 tag number too long")
			}
			if b&0x80 == 0 {
				break
			}
		}
	}
	lb, err := r.nextByte()
	if err != nil {
		return asn1Node{}, err
	}
	length := 0
	if lb&0x80 == 0 {
		length = int(lb)
	} else {
		digits := int(lb & 0x7F)
		if digits <= 0 || digits > 4 {
			return asn1Node{}, errMalformed("ASN.1 length indefinite or too long")
		}
		for range digits {
			b, err := r.nextByte()
			if err != nil {
				return asn1Node{}, err
			}
			length = (length << 8) | int(b)
		}
	}
	if length > len(r.data)-r.offset {
		return asn1Node{}, errTruncated("ASN.1 value")
	}
	start := r.offset
	r.offset += length
	return asn1Node{
		tag:      asn1Tag{class: cls, constructed: constructed, number: num},
		contents: r.data[start : start+length],
	}, nil
}

func asn1Parse(data []byte) (asn1Node, error) {
	r := asn1Reader{data: data}
	return r.next()
}

// asn1EncodedLength inspects prefix and returns the total encoded byte length
// of the leading DER element, (0, false) if more bytes are needed, or (-1, true)
// if malformed.
func asn1EncodedLength(prefix []byte) (int, bool) {
	if len(prefix) == 0 {
		return 0, false
	}
	idx := 0
	hdr := 1
	if prefix[idx]&0x1F == 0x1F {
		for {
			idx++
			hdr++
			if idx >= len(prefix) {
				return 0, false
			}
			if prefix[idx]&0x80 == 0 {
				break
			}
		}
	}
	idx++
	if idx >= len(prefix) {
		return 0, false
	}
	lb := prefix[idx]
	hdr++
	if lb&0x80 == 0 {
		return hdr + int(lb), true
	}
	digits := int(lb & 0x7F)
	if digits <= 0 || digits > 4 {
		return -1, true
	}
	if len(prefix)-idx <= digits {
		return 0, false
	}
	length := 0
	for i := 1; i <= digits; i++ {
		length = (length << 8) | int(prefix[idx+i])
	}
	return hdr + digits + length, true
}
