// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"math"
	"math/bits"
	"slices"
)

// RDP 8.0 bulk compression ("ZGFX") as used by the graphics pipeline
// ([MS-RDPEGFX] 2.2.5 data packaging and 3.1.9.1 RDP 8.0 compression).

const (
	zgfxSegmentedSingle    = 0xE0
	zgfxSegmentedMultipart = 0xE1

	zgfxPacketCompressed    = 0x20
	zgfxCompressionTypeMask = 0x0F
	zgfxCompressionTypeRDP8 = 0x04

	// zgfxHistorySize is the maximum match distance and minimum history size.
	zgfxHistorySize = 2500000
	// zgfxMaxSegmentOutput is the maximum decoded size of one compressed segment.
	zgfxMaxSegmentOutput = 65535
)

type zgfxTokenKind uint8

const (
	zgfxTokenReserved zgfxTokenKind = iota
	zgfxTokenLiteral
	zgfxTokenMatch
)

// zgfxTokenSpec is one row of the token table in [MS-RDPEGFX] 3.1.9.1.4.
// For a literal with no value bits, base is the literal byte; for a match,
// base is the base distance added to the value bits.
type zgfxTokenSpec struct {
	prefix    string
	kind      zgfxTokenKind
	valueBits uint8
	base      uint32
}

var zgfxTokenSpecs = [...]zgfxTokenSpec{
	{"0", zgfxTokenLiteral, 8, 0},
	{"10001", zgfxTokenMatch, 5, 0}, // distance 0 introduces an unencoded run
	{"10010", zgfxTokenMatch, 7, 32},
	{"10011", zgfxTokenMatch, 9, 160},
	{"10100", zgfxTokenMatch, 10, 672},
	{"10101", zgfxTokenMatch, 12, 1696},
	{"101100", zgfxTokenMatch, 14, 5792},
	{"101101", zgfxTokenMatch, 15, 22176},
	{"1011100", zgfxTokenMatch, 18, 54944},
	{"1011101", zgfxTokenMatch, 20, 317088},
	{"10111100", zgfxTokenMatch, 20, 1365664},
	{"10111101", zgfxTokenMatch, 21, 2414240},
	{"11000", zgfxTokenLiteral, 0, 0x00},
	{"11001", zgfxTokenLiteral, 0, 0x01},
	{"110100", zgfxTokenLiteral, 0, 0x02},
	{"110101", zgfxTokenLiteral, 0, 0x03},
	{"110110", zgfxTokenLiteral, 0, 0xFF},
	{"1101110", zgfxTokenLiteral, 0, 0x04},
	{"1101111", zgfxTokenLiteral, 0, 0x05},
	{"1110000", zgfxTokenLiteral, 0, 0x06},
	{"1110001", zgfxTokenLiteral, 0, 0x07},
	{"1110010", zgfxTokenLiteral, 0, 0x08},
	{"1110011", zgfxTokenLiteral, 0, 0x09},
	{"1110100", zgfxTokenLiteral, 0, 0x0A},
	{"1110101", zgfxTokenLiteral, 0, 0x0B},
	{"1110110", zgfxTokenLiteral, 0, 0x3A},
	{"1110111", zgfxTokenLiteral, 0, 0x3B},
	{"1111000", zgfxTokenLiteral, 0, 0x3C},
	{"1111001", zgfxTokenLiteral, 0, 0x3D},
	{"1111010", zgfxTokenLiteral, 0, 0x3E},
	{"1111011", zgfxTokenLiteral, 0, 0x3F},
	{"1111100", zgfxTokenLiteral, 0, 0x40},
	{"1111101", zgfxTokenLiteral, 0, 0x80},
	{"11111100", zgfxTokenLiteral, 0, 0x0C},
	{"11111101", zgfxTokenLiteral, 0, 0x38},
	{"11111110", zgfxTokenLiteral, 0, 0x39},
	{"11111111", zgfxTokenLiteral, 0, 0x66},
}

// zgfxToken is a decoded token-table entry, indexed by the next 8 stream bits.
type zgfxToken struct {
	kind      zgfxTokenKind
	prefixLen uint8
	valueBits uint8
	base      uint32
}

// zgfxTokenLUT maps every 8-bit look-ahead to the token whose prefix it starts
// with. Prefixes the table does not define (10000, 1011111x) stay reserved.
var zgfxTokenLUT = buildZGFXTokenLUT()

func buildZGFXTokenLUT() (lut [256]zgfxToken) {
	for _, spec := range zgfxTokenSpecs {
		code := 0
		for _, c := range spec.prefix {
			code = code<<1 | int(c-'0')
		}
		n := len(spec.prefix)
		first := code << (8 - n)
		for i := first; i < first+1<<(8-n); i++ {
			if lut[i].kind != zgfxTokenReserved {
				panic("rdp: overlapping ZGFX token prefixes")
			}
			lut[i] = zgfxToken{kind: spec.kind, prefixLen: uint8(n), valueBits: spec.valueBits, base: spec.base}
		}
	}
	return lut
}

// zgfx is an RDP 8.0 bulk decompressor. Its history persists across calls, so
// one instance must decode every segment of a channel in order.
type zgfx struct {
	hist   []byte // ring buffer of the most recent zgfxHistorySize output bytes
	pos    int    // ring index of the next history byte
	filled int    // valid bytes in hist

	out       []byte // output of the current Decompress call, reused
	committed int    // bytes of out already copied into hist
}

func newZGFX() *zgfx {
	return &zgfx{hist: make([]byte, zgfxHistorySize)}
}

// Decompress takes one full RDP_SEGMENTED_DATA (descriptor 0xE0 SINGLE with one
// RDP8_BULK_ENCODED_DATA, or 0xE1 MULTIPART with segmentCount + uncompressedSize +
// segments) and returns the decompressed bytes. History persists across calls.
//
// The returned slice aliases an internal buffer and is valid only until the next
// call. After an error the history no longer matches the sender's, so the caller
// must treat the stream as broken.
func (z *zgfx) Decompress(segmented []byte) ([]byte, error) {
	z.out = z.out[:0]
	z.committed = 0

	r := newWireReader(segmented)
	descriptor, err := r.u8("ZGFX descriptor")
	if err != nil {
		return nil, err
	}
	switch descriptor {
	case zgfxSegmentedSingle:
		if err := z.decodeSegment(r.rest(), math.MaxInt); err != nil {
			return nil, err
		}
	case zgfxSegmentedMultipart:
		count, err := r.u16le("ZGFX segmentCount")
		if err != nil {
			return nil, err
		}
		size, err := r.u32le("ZGFX uncompressedSize")
		if err != nil {
			return nil, err
		}
		limit := int(min(uint64(size), math.MaxInt))
		for range count {
			n, err := r.u32le("ZGFX segment size")
			if err != nil {
				return nil, err
			}
			if uint64(n) > uint64(r.remaining()) {
				return nil, errTruncated("ZGFX segment")
			}
			seg, _ := r.bytes(int(n), "ZGFX segment")
			if err := z.decodeSegment(seg, limit); err != nil {
				return nil, err
			}
		}
		if !r.isAtEnd() {
			return nil, errMalformed("ZGFX trailing bytes after segments")
		}
		if uint64(len(z.out)) != uint64(size) {
			return nil, errMalformed("ZGFX uncompressedSize mismatch")
		}
	default:
		return nil, errMalformed("ZGFX descriptor")
	}
	z.commit()
	return z.out, nil
}

// decodeSegment appends one RDP8_BULK_ENCODED_DATA to z.out. limit caps the
// total length of z.out.
func (z *zgfx) decodeSegment(seg []byte, limit int) error {
	if len(seg) == 0 {
		return errTruncated("ZGFX segment header")
	}
	header := seg[0]
	if header&zgfxCompressionTypeMask != zgfxCompressionTypeRDP8 {
		return errMalformed("ZGFX compression type")
	}
	data := seg[1:]
	if header&zgfxPacketCompressed == 0 {
		// Unencoded bytes cannot expand, so only uncompressedSize bounds them.
		if len(data) > limit-len(z.out) {
			return errMalformed("ZGFX output exceeds uncompressedSize")
		}
		z.out = append(z.out, data...)
		return nil
	}
	return z.decodeCompressed(data, min(limit, len(z.out)+zgfxMaxSegmentOutput))
}

// zgfxBitReader reads a bit stream most-significant bit first.
type zgfxBitReader struct {
	data []byte // stream bytes, trailer excluded
	next int    // next byte of data to load into acc
	acc  uint64 // unread bits, MSB-aligned, zero-padded
	nacc uint   // valid bits in acc
	left int    // stream bits not yet consumed
	bits int    // total stream bits
}

func (b *zgfxBitReader) fill() {
	for b.nacc <= 56 && b.next < len(b.data) {
		b.acc |= uint64(b.data[b.next]) << (56 - b.nacc)
		b.next++
		b.nacc += 8
	}
}

func (b *zgfxBitReader) skip(n uint) {
	b.acc <<= n
	b.nacc -= n
	b.left -= int(n)
}

// read consumes n (at most 32) bits.
func (b *zgfxBitReader) read(n uint) (uint32, error) {
	if int(n) > b.left {
		return 0, errTruncated("ZGFX bit stream")
	}
	if b.nacc < n {
		b.fill()
	}
	v := uint32(b.acc >> (64 - n))
	b.skip(n)
	return v, nil
}

// decodeCompressed Huffman-decodes one segment's bit stream into z.out,
// which must not grow past limit.
func (z *zgfx) decodeCompressed(data []byte, limit int) error {
	if len(data) == 0 {
		return errTruncated("ZGFX segment trailer")
	}
	// The last byte counts the unused low bits of the byte before it; its five
	// high-order bits are reserved.
	unused := int(data[len(data)-1] & 0x07)
	data = data[:len(data)-1]
	total := len(data)*8 - unused
	if total < 0 {
		return errMalformed("ZGFX segment trailer")
	}
	z.out = slices.Grow(z.out, limit-len(z.out))
	br := zgfxBitReader{data: data, left: total, bits: total}
	for br.left > 0 {
		if br.nacc < 8 {
			br.fill()
		}
		tok := zgfxTokenLUT[br.acc>>56]
		if tok.kind == zgfxTokenReserved {
			return errMalformed("ZGFX reserved token")
		}
		if int(tok.prefixLen) > br.left {
			return errTruncated("ZGFX token")
		}
		br.skip(uint(tok.prefixLen))
		v, err := br.read(uint(tok.valueBits))
		if err != nil {
			return err
		}
		if tok.kind == zgfxTokenLiteral {
			if len(z.out) >= limit {
				return errMalformed("ZGFX output exceeds limit")
			}
			z.out = append(z.out, byte(tok.base+v))
			continue
		}
		distance := int(tok.base + v)
		if distance == 0 {
			if err := z.copyUnencoded(&br, limit); err != nil {
				return err
			}
			continue
		}
		length, err := readZGFXMatchLength(&br)
		if err != nil {
			return err
		}
		if err := z.copyMatch(distance, length, limit); err != nil {
			return err
		}
	}
	return nil
}

// readZGFXMatchLength decodes the length token that follows a match distance:
// "0" is 3; otherwise k one bits and a zero bit precede k+1 value bits added
// to 1<<(k+1).
func readZGFXMatchLength(br *zgfxBitReader) (int, error) {
	if br.nacc < 16 {
		br.fill()
	}
	ones := uint(bits.LeadingZeros64(^br.acc))
	if ones == 0 {
		if br.left < 1 {
			return 0, errTruncated("ZGFX match length")
		}
		br.skip(1)
		return 3, nil
	}
	if ones > 14 {
		return 0, errMalformed("ZGFX match length prefix")
	}
	if int(ones+1) > br.left {
		return 0, errTruncated("ZGFX match length")
	}
	br.skip(ones + 1)
	v, err := br.read(ones + 1)
	if err != nil {
		return 0, err
	}
	return 1<<(ones+1) + int(v), nil
}

// copyUnencoded handles a distance-0 match: a 15-bit byte count, then that many
// raw bytes starting at the next byte boundary.
func (z *zgfx) copyUnencoded(br *zgfxBitReader, limit int) error {
	v, err := br.read(15)
	if err != nil {
		return err
	}
	count := int(v)
	pad := (8 - (br.bits-br.left)%8) % 8
	if pad > br.left {
		return errTruncated("ZGFX unencoded run")
	}
	br.left -= pad
	start := (br.bits - br.left) / 8
	if count*8 > br.left {
		return errTruncated("ZGFX unencoded run")
	}
	if count > limit-len(z.out) {
		return errMalformed("ZGFX output exceeds limit")
	}
	z.out = append(z.out, br.data[start:start+count]...)
	br.left -= count * 8
	br.next = start + count
	br.acc, br.nacc = 0, 0
	return nil
}

// copyMatch appends length bytes copied from distance bytes back in the output
// history. A distance shorter than length replicates the copied bytes.
func (z *zgfx) copyMatch(distance, length, limit int) error {
	if length > limit-len(z.out) {
		return errMalformed("ZGFX output exceeds limit")
	}
	start := len(z.out)
	pending := start - z.committed
	if distance > zgfxHistorySize || distance > z.filled+pending {
		return errMalformed("ZGFX match distance beyond history")
	}
	if distance > pending {
		// The source starts before this call's uncommitted output, so read it
		// from the ring after moving that output into it.
		z.commit()
	}
	z.out = slices.Grow(z.out, length)[:start+length]
	dst := z.out[start:]
	first := min(distance, length)
	if distance <= pending {
		copy(dst[:first], z.out[start-distance:])
	} else {
		src := z.pos - distance
		if src < 0 {
			src += zgfxHistorySize
		}
		n := copy(dst[:first], z.hist[src:])
		copy(dst[n:first], z.hist)
	}
	// dst[:done] repeats with period distance and done stays a multiple of
	// distance, so doubling copies extend the pattern without overlap.
	for done := first; done < length; {
		done += copy(dst[done:], dst[:done])
	}
	return nil
}

// commit appends the output not yet in the history ring to it.
func (z *zgfx) commit() {
	p := z.out[z.committed:]
	z.committed = len(z.out)
	z.filled = min(z.filled+len(p), zgfxHistorySize)
	if skip := len(p) - zgfxHistorySize; skip > 0 {
		p = p[skip:]
		z.pos = (z.pos + skip) % zgfxHistorySize
	}
	for len(p) > 0 {
		n := copy(z.hist[z.pos:], p)
		p = p[n:]
		z.pos += n
		if z.pos == zgfxHistorySize {
			z.pos = 0
		}
	}
}
