// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math/bits"
	"strings"
	"testing"
)

// zgfxBitWriter is a test-only MSB-first bit writer for building ZGFX streams.
type zgfxBitWriter struct {
	buf   []byte
	cur   byte
	nbits uint
}

func (w *zgfxBitWriter) put(v uint32, n uint) {
	for i := n; i > 0; i-- {
		w.cur = w.cur<<1 | byte(v>>(i-1)&1)
		w.nbits++
		if w.nbits == 8 {
			w.buf = append(w.buf, w.cur)
			w.cur, w.nbits = 0, 0
		}
	}
}

func (w *zgfxBitWriter) putPrefix(prefix string) {
	for _, c := range prefix {
		w.put(uint32(c-'0'), 1)
	}
}

func (w *zgfxBitWriter) align() {
	if w.nbits > 0 {
		w.put(0, 8-w.nbits)
	}
}

// finish returns the bit stream followed by the unused-bits trailer byte.
func (w *zgfxBitWriter) finish() []byte {
	unused := (8 - w.nbits) % 8
	out := append([]byte(nil), w.buf...)
	if w.nbits > 0 {
		out = append(out, w.cur<<unused)
	}
	return append(out, byte(unused))
}

func (w *zgfxBitWriter) literal(b byte) {
	for _, s := range zgfxTokenSpecs {
		if s.kind == zgfxTokenLiteral && s.valueBits == 0 && s.base == uint32(b) {
			w.putPrefix(s.prefix)
			return
		}
	}
	w.putPrefix("0")
	w.put(uint32(b), 8)
}

func (w *zgfxBitWriter) match(distance, length int) {
	for _, s := range zgfxTokenSpecs {
		if s.kind != zgfxTokenMatch || distance < int(s.base) || distance >= int(s.base)+1<<s.valueBits {
			continue
		}
		w.putPrefix(s.prefix)
		w.put(uint32(distance)-s.base, uint(s.valueBits))
		w.length(length)
		return
	}
	panic("no ZGFX match token for distance")
}

func (w *zgfxBitWriter) length(n int) {
	if n == 3 {
		w.put(0, 1)
		return
	}
	k := uint(bits.Len(uint(n)) - 1) // value bits; base is 1<<k
	w.putPrefix(strings.Repeat("1", int(k)-1) + "0")
	w.put(uint32(n-1<<k), k)
}

func (w *zgfxBitWriter) unencoded(data []byte) {
	w.putPrefix("10001")
	w.put(0, 5)
	w.put(uint32(len(data)), 15)
	w.align()
	w.buf = append(w.buf, data...)
}

// bitString renders the written bits (spaces ignored by the caller).
func (w *zgfxBitWriter) bitString() string {
	var sb strings.Builder
	for _, b := range w.buf {
		for i := 7; i >= 0; i-- {
			sb.WriteByte('0' + b>>i&1)
		}
	}
	for i := int(w.nbits) - 1; i >= 0; i-- {
		sb.WriteByte('0' + w.cur>>i&1)
	}
	return sb.String()
}

func zgfxCompressedSeg(w *zgfxBitWriter) []byte { return append([]byte{0x24}, w.finish()...) }
func zgfxRawSeg(b []byte) []byte                { return append([]byte{0x04}, b...) }
func zgfxSingle(seg []byte) []byte              { return append([]byte{zgfxSegmentedSingle}, seg...) }

func zgfxMultipart(size int, segs ...[]byte) []byte {
	out := []byte{zgfxSegmentedMultipart}
	out = binary.LittleEndian.AppendUint16(out, uint16(len(segs)))
	out = binary.LittleEndian.AppendUint32(out, uint32(size))
	for _, s := range segs {
		out = binary.LittleEndian.AppendUint32(out, uint32(len(s)))
		out = append(out, s...)
	}
	return out
}

// zgfxRawMultipart wraps data as unencoded segments of at most 65535 bytes.
func zgfxRawMultipart(data []byte) []byte {
	var segs [][]byte
	for rest := data; len(rest) > 0; {
		n := min(len(rest), zgfxMaxSegmentOutput)
		segs = append(segs, zgfxRawSeg(rest[:n]))
		rest = rest[n:]
	}
	return zgfxMultipart(len(data), segs...)
}

// zgfxModel is a reference history: every byte ever output, in order.
type zgfxModel struct{ all []byte }

func (m *zgfxModel) match(distance, length int) {
	src := len(m.all) - distance
	for i := range length {
		m.all = append(m.all, m.all[src+i])
	}
}

// zgfxTestEncoder is a test-only greedy LZ77 compressor that emits spec tokens.
type zgfxTestEncoder struct {
	all  []byte
	last map[uint32]int
}

func newZGFXTestEncoder() *zgfxTestEncoder { return &zgfxTestEncoder{last: map[uint32]int{}} }

func (e *zgfxTestEncoder) key(p int) uint32 {
	return uint32(e.all[p]) | uint32(e.all[p+1])<<8 | uint32(e.all[p+2])<<16
}

func (e *zgfxTestEncoder) index(from, to int) {
	for q := from; q < to && q+3 <= len(e.all); q++ {
		e.last[e.key(q)] = q
	}
}

// raw returns data as an unencoded segment and adds it to the history.
func (e *zgfxTestEncoder) raw(data []byte) []byte {
	base := len(e.all)
	e.all = append(e.all, data...)
	e.index(max(0, base-2), len(e.all))
	return zgfxRawSeg(data)
}

// compressed returns data (at most 65535 bytes) as a compressed segment.
func (e *zgfxTestEncoder) compressed(data []byte) []byte {
	var w zgfxBitWriter
	base := len(e.all)
	e.all = append(e.all, data...)
	end := len(e.all)
	e.index(max(0, base-2), base)
	for p := base; p < end; {
		n, dist := 0, 0
		if p+3 <= end {
			if c, ok := e.last[e.key(p)]; ok && p-c <= zgfxHistorySize {
				for p+n < end && n < zgfxMaxSegmentOutput && e.all[c+n] == e.all[p+n] {
					n++
				}
				dist = p - c
			}
		}
		if n >= 3 {
			w.match(dist, n)
		} else {
			n = 1
			w.literal(e.all[p])
		}
		e.index(p, p+n)
		p += n
	}
	return zgfxCompressedSeg(&w)
}

func pseudoRandom(n int, seed uint32) []byte {
	out := make([]byte, n)
	x := seed | 1
	for i := range out {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		out[i] = byte(x >> 7)
	}
	return out
}

// screenLike returns n bytes resembling 32-bit desktop pixels: flat runs,
// gradients, repeated rows and some noise.
func screenLike(n int) []byte {
	out := make([]byte, 0, n)
	noise := pseudoRandom(n, 11)
	for row := 0; len(out) < n; row++ {
		for x := 0; x < 1024 && len(out) < n; x++ {
			var px [4]byte
			switch {
			case x < 300:
				px = [4]byte{0xF0, 0xF0, 0xF0, 0xFF}
			case x < 600:
				px = [4]byte{byte(x), byte(row), byte(x + row), 0xFF}
			case x < 900 && row%8 != 0:
				px = [4]byte{0x20, 0x40, byte(row / 8), 0xFF}
			default:
				px = [4]byte{noise[len(out)], noise[len(out)] ^ 0x55, 0, 0xFF}
			}
			out = append(out, px[:min(4, n-len(out))]...)
		}
	}
	return out
}

func mustDecompress(t *testing.T, z *zgfx, in []byte) []byte {
	t.Helper()
	out, err := z.Decompress(in)
	if err != nil {
		t.Fatalf("Decompress: %v", err)
	}
	return append([]byte(nil), out...)
}

func hexBytes(t testing.TB, s string) []byte {
	t.Helper()
	var out []byte
	for _, f := range strings.Fields(s) {
		var b byte
		for _, c := range f {
			switch {
			case c >= '0' && c <= '9':
				b = b<<4 | byte(c-'0')
			case c >= 'A' && c <= 'F':
				b = b<<4 | byte(c-'A'+10)
			default:
				t.Fatalf("bad hex %q", f)
			}
		}
		out = append(out, b)
	}
	return out
}

const zgfxQuickFox = "The quick brown fox jumps over the lazy dog"

var zgfxSpecExamples = []struct {
	name string
	in   string
	want []byte
}{
	{"example1", "E0 24 CE 9B 19 62 18 00", []byte{0x01, 0x02, 0xFF, 0x65, 0x65, 0x65, 0x65, 0x65}},
	{"example2", "E0 04 54 68 65 20 71 75 69 63 6B 20 62 72 6F 77 6E 20 66 6F 78 20 6A 75 6D 70 73 20 6F 76 65 72 " +
		"20 74 68 65 20 6C 61 7A 79 20 64 6F 67", []byte(zgfxQuickFox)},
	{"example3", "E0 24 20 90 88 71 1F B2 01", bytes.Repeat([]byte("ABC"), 20)},
	{"example4", "E1 03 00 2B 00 00 00 11 00 00 00 04 54 68 65 20 71 75 69 63 6B 20 62 72 6F 77 6E 20 0E 00 00 00 " +
		"04 66 6F 78 20 6A 75 6D 70 73 20 6F 76 65 10 00 00 00 24 39 08 0E 91 F8 D8 61 3D 1E 44 06 43 79 9C 02", []byte(zgfxQuickFox)},
}

// TestZGFXSpecExamples decodes the compression samples of [MS-RDPEGFX] 4.2.1.1.
func TestZGFXSpecExamples(t *testing.T) {
	for _, tt := range zgfxSpecExamples {
		t.Run(tt.name, func(t *testing.T) {
			got := mustDecompress(t, newZGFX(), hexBytes(t, tt.in))
			if !bytes.Equal(got, tt.want) {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
	// Example 5 shows only the header of a 1,000-byte unencoded run; the body
	// is filled in here.
	body := pseudoRandom(1000, 5)
	in := append(hexBytes(t, "E0 24 88 01 F4 00"), body...)
	in = append(in, 0x00)
	if got := mustDecompress(t, newZGFX(), in); !bytes.Equal(got, body) {
		t.Fatalf("example5 mismatch")
	}
}

// TestZGFXSpecBitStrings checks the test encoder against the bit streams of
// [MS-RDPEGFX] 3.1.9.1.5, so the hand-built vectors follow the spec.
func TestZGFXSpecBitStrings(t *testing.T) {
	var w zgfxBitWriter
	w.literal(0x49)
	if got, want := w.bitString(), "001001001"; got != want {
		t.Fatalf("literal 0x49 = %s, want %s", got, want)
	}
	w = zgfxBitWriter{}
	w.match(44, 13)
	if got, want := w.bitString(), "10010"+"0001100"+"110"+"101"; got != want {
		t.Fatalf("match(44, 13) = %s, want %s", got, want)
	}
	w = zgfxBitWriter{}
	w.literal(0x49)
	w.match(1, 9)
	if got, want := w.bitString(), "001001001"+"10001"+"00001"+"110"+"001"; got != want {
		t.Fatalf("ten 0x49 = %s, want %s", got, want)
	}
	if got := mustDecompress(t, newZGFX(), zgfxSingle(zgfxCompressedSeg(&w))); !bytes.Equal(got, bytes.Repeat([]byte{0x49}, 10)) {
		t.Fatalf("ten 0x49 decoded to %x", got)
	}
}

func TestZGFXRawSegments(t *testing.T) {
	z := newZGFX()
	if got := mustDecompress(t, z, zgfxSingle(zgfxRawSeg(nil))); len(got) != 0 {
		t.Fatalf("empty raw segment decoded to %x", got)
	}
	if got := mustDecompress(t, z, zgfxSingle(zgfxRawSeg([]byte("abc")))); string(got) != "abc" {
		t.Fatalf("raw single = %q", got)
	}
	in := zgfxMultipart(9, zgfxRawSeg([]byte("def")), zgfxRawSeg(nil), zgfxRawSeg([]byte("ghijkl")))
	if got := mustDecompress(t, z, in); string(got) != "defghijkl" {
		t.Fatalf("raw multipart = %q", got)
	}
	if got := mustDecompress(t, z, zgfxMultipart(0)); len(got) != 0 {
		t.Fatalf("empty multipart decoded to %x", got)
	}
	// Raw bytes enter the history: one match copies them back.
	var w zgfxBitWriter
	w.match(12, 12)
	if got := mustDecompress(t, z, zgfxSingle(zgfxCompressedSeg(&w))); string(got) != "abcdefghijkl" {
		t.Fatalf("match over raw history = %q", got)
	}
}

func TestZGFXLiterals(t *testing.T) {
	var w zgfxBitWriter
	want := make([]byte, 256)
	for i := range want {
		want[i] = byte(i)
		w.literal(byte(i))
	}
	// The 9-bit form of a short-coded literal is reserved but still decodes.
	w.putPrefix("0")
	w.put(0x66, 8)
	want = append(want, 0x66)
	if got := mustDecompress(t, newZGFX(), zgfxSingle(zgfxCompressedSeg(&w))); !bytes.Equal(got, want) {
		t.Fatalf("literals mismatch:\n got %x\nwant %x", got, want)
	}
}

// TestZGFXMatchClasses fills the history past one full ring, then decodes a
// match at both ends of every distance class with every length class, one
// MULTIPART call per distance with one compressed segment per length.
func TestZGFXMatchClasses(t *testing.T) {
	z := newZGFX()
	m := zgfxModel{all: pseudoRandom(zgfxHistorySize+100003, 7)}
	if got := mustDecompress(t, z, zgfxRawMultipart(m.all)); !bytes.Equal(got, m.all) {
		t.Fatalf("prime mismatch")
	}
	distances := []int{1, 2, 3, 31, 32, 159, 160, 671, 672, 1695, 1696, 5791, 5792, 22175, 22176,
		54943, 54944, 317087, 317088, 1365663, 1365664, 2414239, 2414240, 2499999, zgfxHistorySize}
	lengths := []int{3, 4, 7, 8, 15, 16, 31, 32, 63, 64, 127, 128, 255, 256, 511, 512, 1023, 1024,
		2047, 2048, 4095, 4096, 8191, 8192, 16383, 16384, 32767, 32768, 65535}
	for _, d := range distances {
		start := len(m.all)
		var segs [][]byte
		for _, l := range lengths {
			var w zgfxBitWriter
			w.match(d, l)
			m.match(d, l)
			segs = append(segs, zgfxCompressedSeg(&w))
		}
		got := mustDecompress(t, z, zgfxMultipart(len(m.all)-start, segs...))
		if !bytes.Equal(got, m.all[start:]) {
			t.Fatalf("distance %d: output mismatch", d)
		}
	}
}

// TestZGFXRingWrap places the ring's wrap point inside literals and inside
// match sources.
func TestZGFXRingWrap(t *testing.T) {
	z := newZGFX()
	m := zgfxModel{all: pseudoRandom(zgfxHistorySize-4, 3)}
	mustDecompress(t, z, zgfxRawMultipart(m.all))

	step := func(build func(w *zgfxBitWriter)) {
		t.Helper()
		start := len(m.all)
		var w zgfxBitWriter
		build(&w)
		if got := mustDecompress(t, z, zgfxSingle(zgfxCompressedSeg(&w))); !bytes.Equal(got, m.all[start:]) {
			t.Fatalf("output mismatch:\n got %x\nwant %x", got, m.all[start:])
		}
	}
	step(func(w *zgfxBitWriter) {
		for _, c := range []byte("WRAPPED!") { // crosses the end of the ring
			w.literal(c)
			m.all = append(m.all, c)
		}
	})
	step(func(w *zgfxBitWriter) {
		w.match(8, 8) // source crosses the end of the ring
		m.match(8, 8)
		w.match(zgfxHistorySize, 10) // oldest byte in the history
		m.match(zgfxHistorySize, 10)
		w.match(3, 100) // overlapping copy from this call's output
		m.match(3, 100)
		w.match(130, 5) // source spans earlier calls and this one
		m.match(130, 5)
	})
}

// TestZGFXUnencodedRun covers the distance-0 token: byte alignment, raw bytes
// in history, and decoding that resumes after the run.
func TestZGFXUnencodedRun(t *testing.T) {
	var w zgfxBitWriter
	w.literal('A')
	w.unencoded([]byte("hello, world"))
	w.literal('B')
	w.match(14, 14)
	w.unencoded(nil)
	w.literal('C')
	want := "Ahello, worldB" + "Ahello, worldB" + "C"
	if got := mustDecompress(t, newZGFX(), zgfxSingle(zgfxCompressedSeg(&w))); string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestZGFXHistoryAcrossCalls(t *testing.T) {
	z := newZGFX()
	mustDecompress(t, z, zgfxSingle(zgfxRawSeg([]byte("hello world"))))
	var w zgfxBitWriter
	w.match(11, 11)
	w.literal('!')
	if got := mustDecompress(t, z, zgfxSingle(zgfxCompressedSeg(&w))); string(got) != "hello world!" {
		t.Fatalf("second call = %q", got)
	}
	w = zgfxBitWriter{}
	w.match(12, 12)
	in := zgfxMultipart(13, zgfxCompressedSeg(&w), zgfxRawSeg([]byte("x")))
	if got := mustDecompress(t, z, in); string(got) != "hello world!x" {
		t.Fatalf("third call = %q", got)
	}
}

func TestZGFXRoundTrip(t *testing.T) {
	enc := newZGFXTestEncoder()
	z := newZGFX()
	screen := screenLike(400000)
	text := bytes.Repeat([]byte(zgfxQuickFox+". "), 3000)
	random := pseudoRandom(70000, 9)
	inputs := [][]byte{text[:65535], screen[:65535], random[:30000], make([]byte, 65535), screen[100000:400000], random, text}
	for i, data := range inputs {
		var in []byte
		if len(data) <= zgfxMaxSegmentOutput && i%2 == 0 {
			in = zgfxSingle(enc.compressed(data))
		} else {
			var segs [][]byte
			for off := 0; off < len(data); off += zgfxMaxSegmentOutput {
				part := data[off:min(off+zgfxMaxSegmentOutput, len(data))]
				if (off/zgfxMaxSegmentOutput)%3 == 2 {
					segs = append(segs, enc.raw(part))
				} else {
					segs = append(segs, enc.compressed(part))
				}
			}
			in = zgfxMultipart(len(data), segs...)
		}
		if got := mustDecompress(t, z, in); !bytes.Equal(got, data) {
			t.Fatalf("input %d: round-trip mismatch", i)
		}
	}
}

func TestZGFXMalformed(t *testing.T) {
	bitsSeg := func(build func(w *zgfxBitWriter)) []byte {
		var w zgfxBitWriter
		build(&w)
		return zgfxCompressedSeg(&w)
	}
	tests := []struct {
		name string
		in   []byte
	}{
		{"empty", nil},
		{"bad descriptor", []byte{0xE2, 0x04, 'a'}},
		{"single without header", []byte{0xE0}},
		{"compression type 3", []byte{0xE0, 0x03, 'a'}},
		{"compressed type 1", []byte{0xE0, 0x21, 0x00}},
		{"compressed without trailer", []byte{0xE0, 0x24}},
		{"trailer exceeds bits", []byte{0xE0, 0x24, 0x01}},
		{"reserved prefix 10000", []byte{0xE0, 0x24, 0x80, 0x00}},
		{"reserved prefix 10111110", []byte{0xE0, 0x24, 0xBE, 0x00}},
		{"reserved prefix 10111111", []byte{0xE0, 0x24, 0xBF, 0x00}},
		{"truncated literal", []byte{0xE0, 0x24, 0x20, 0x03}},
		{"truncated match distance", zgfxSingle(bitsSeg(func(w *zgfxBitWriter) { w.literal('A'); w.putPrefix("10010"); w.put(1, 3) }))},
		{"truncated match length", zgfxSingle(bitsSeg(func(w *zgfxBitWriter) {
			w.literal('A')
			w.putPrefix("10001")
			w.put(1, 5)
			w.putPrefix("1110")
			w.put(1, 2)
		}))},
		{"match before any history", zgfxSingle(bitsSeg(func(w *zgfxBitWriter) { w.match(1, 3) }))},
		{"match beyond history", zgfxSingle(bitsSeg(func(w *zgfxBitWriter) { w.literal('A'); w.literal('B'); w.match(3, 3) }))},
		{"distance beyond 2500000", zgfxSingle(bitsSeg(func(w *zgfxBitWriter) { w.literal('A'); w.putPrefix("10111101"); w.put(1<<21-1, 21); w.put(0, 1) }))},
		{"length prefix of 15 ones", zgfxSingle(bitsSeg(func(w *zgfxBitWriter) {
			w.literal('A')
			w.match(1, 3)
			w.putPrefix("10001")
			w.put(1, 5)
			w.putPrefix(strings.Repeat("1", 15) + "0")
			w.put(0, 16)
		}))},
		{"unencoded run beyond data", zgfxSingle(bitsSeg(func(w *zgfxBitWriter) {
			w.putPrefix("10001")
			w.put(0, 5)
			w.put(100, 15)
			w.align()
			w.put(0x4142, 16)
		}))},
		{"truncated unencoded count", zgfxSingle(bitsSeg(func(w *zgfxBitWriter) { w.putPrefix("10001"); w.put(0, 5); w.put(1, 10) }))},
		{"segment output over 65535", zgfxSingle(bitsSeg(func(w *zgfxBitWriter) { w.literal('A'); w.match(1, 65535) }))},
		{"multipart truncated header", []byte{0xE1, 0x01, 0x00, 0x05, 0x00}},
		{"multipart truncated segment", zgfxMultipart(3, zgfxRawSeg([]byte("abc")))[:7+4+2]},
		{"multipart segment size beyond data", append(zgfxMultipart(3), 0xFF, 0x00, 0x00, 0x00, 0x04)},
		{"multipart empty segment", zgfxMultipart(0, nil)},
		{"multipart size too small", zgfxMultipart(2, zgfxRawSeg([]byte("abc")))},
		{"multipart size too large", zgfxMultipart(4, zgfxRawSeg([]byte("abc")))},
		{"multipart compressed over size", zgfxMultipart(2, bitsSeg(func(w *zgfxBitWriter) { w.literal('A'); w.match(1, 100) }))},
		{"multipart trailing bytes", append(zgfxMultipart(3, zgfxRawSeg([]byte("abc"))), 0x00)},
		{"multipart bad segment type", zgfxMultipart(3, []byte{0x05, 'a', 'b', 'c'})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := newZGFX().Decompress(tt.in)
			if err == nil {
				t.Fatalf("Decompress succeeded with %x", out)
			}
			if !errors.Is(err, ErrMalformed) && !errors.Is(err, ErrTruncated) {
				t.Fatalf("error %v is neither ErrMalformed nor ErrTruncated", err)
			}
		})
	}
	// The multipart segment count promises two segments but only one follows.
	in := zgfxMultipart(3, zgfxRawSeg([]byte("abc")))
	in[1] = 2
	if _, err := newZGFX().Decompress(in); !errors.Is(err, ErrTruncated) {
		t.Fatalf("short segment array: err = %v", err)
	}
}

func FuzzZGFXDecompress(f *testing.F) {
	for _, ex := range zgfxSpecExamples {
		f.Add(hexBytes(f, ex.in))
	}
	enc := newZGFXTestEncoder()
	f.Add(zgfxSingle(enc.compressed(screenLike(4000))))
	f.Add(zgfxMultipart(3000, enc.compressed(screenLike(2000)), enc.raw(pseudoRandom(1000, 1))))
	var w zgfxBitWriter
	w.literal('A')
	w.unencoded([]byte("xyz"))
	w.match(4, 40)
	f.Add(zgfxSingle(zgfxCompressedSeg(&w)))
	f.Add([]byte{0xE0, 0x24, 0xBE, 0x00})
	f.Add([]byte{0xE1, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF})

	f.Fuzz(func(t *testing.T, in []byte) {
		z := newZGFX()
		for range 2 { // the second pass decodes against a non-empty history
			out, err := z.Decompress(in)
			if err != nil {
				return
			}
			if in[0] == zgfxSegmentedMultipart && uint64(len(out)) != uint64(binary.LittleEndian.Uint32(in[3:])) {
				t.Fatalf("output length %d does not match uncompressedSize", len(out))
			}
			if in[0] == zgfxSegmentedSingle && len(in) > 1 && in[1]&zgfxPacketCompressed != 0 && len(out) > zgfxMaxSegmentOutput {
				t.Fatalf("compressed segment produced %d bytes", len(out))
			}
		}
	})
}

func BenchmarkZGFXDecompress(b *testing.B) {
	data := screenLike(1 << 20)
	enc := newZGFXTestEncoder()
	var packets [][]byte
	compressed := 0
	for off := 0; off < len(data); off += zgfxMaxSegmentOutput {
		p := zgfxSingle(enc.compressed(data[off:min(off+zgfxMaxSegmentOutput, len(data))]))
		packets = append(packets, p)
		compressed += len(p)
	}
	z := newZGFX()
	var got []byte
	for _, p := range packets {
		out, err := z.Decompress(p)
		if err != nil {
			b.Fatal(err)
		}
		got = append(got, out...)
	}
	if !bytes.Equal(got, data) {
		b.Fatal("round-trip mismatch")
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		for _, p := range packets {
			if _, err := z.Decompress(p); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.ReportMetric(float64(len(data))/float64(compressed), "ratio")
}
