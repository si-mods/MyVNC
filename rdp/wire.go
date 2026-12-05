// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"encoding/binary"
	"unicode/utf16"
)

// wireReader reads PDU fields sequentially with bounds checking.
type wireReader struct {
	data   []byte
	offset int
}

func newWireReader(data []byte) wireReader {
	return wireReader{data: data}
}

func (r *wireReader) remaining() int { return len(r.data) - r.offset }
func (r *wireReader) isAtEnd() bool  { return r.offset >= len(r.data) }

func (r *wireReader) need(n int, what string) error {
	if n < 0 || r.remaining() < n {
		return errTruncated(what)
	}
	return nil
}

func (r *wireReader) u8(what string) (byte, error) {
	if err := r.need(1, what); err != nil {
		return 0, err
	}
	v := r.data[r.offset]
	r.offset++
	return v, nil
}

func (r *wireReader) u16le(what string) (uint16, error) {
	if err := r.need(2, what); err != nil {
		return 0, err
	}
	v := binary.LittleEndian.Uint16(r.data[r.offset:])
	r.offset += 2
	return v, nil
}

func (r *wireReader) u16be(what string) (uint16, error) {
	if err := r.need(2, what); err != nil {
		return 0, err
	}
	v := binary.BigEndian.Uint16(r.data[r.offset:])
	r.offset += 2
	return v, nil
}

func (r *wireReader) u32le(what string) (uint32, error) {
	if err := r.need(4, what); err != nil {
		return 0, err
	}
	v := binary.LittleEndian.Uint32(r.data[r.offset:])
	r.offset += 4
	return v, nil
}

func (r *wireReader) u32be(what string) (uint32, error) {
	if err := r.need(4, what); err != nil {
		return 0, err
	}
	v := binary.BigEndian.Uint32(r.data[r.offset:])
	r.offset += 4
	return v, nil
}

func (r *wireReader) u64le(what string) (uint64, error) {
	if err := r.need(8, what); err != nil {
		return 0, err
	}
	v := binary.LittleEndian.Uint64(r.data[r.offset:])
	r.offset += 8
	return v, nil
}

func (r *wireReader) i32le(what string) (int32, error) {
	v, err := r.u32le(what)
	return int32(v), err
}

func (r *wireReader) bytes(n int, what string) ([]byte, error) {
	if err := r.need(n, what); err != nil {
		return nil, err
	}
	b := r.data[r.offset : r.offset+n]
	r.offset += n
	return b, nil
}

func (r *wireReader) skip(n int, what string) error {
	if err := r.need(n, what); err != nil {
		return err
	}
	r.offset += n
	return nil
}

func (r *wireReader) rest() []byte {
	b := r.data[r.offset:]
	r.offset = len(r.data)
	return b
}

func (r *wireReader) sub(n int, what string) (wireReader, error) {
	b, err := r.bytes(n, what)
	if err != nil {
		return wireReader{}, err
	}
	return newWireReader(b), nil
}

// wireWriter builds a PDU field by field.
type wireWriter struct {
	data []byte
}

func newWireWriter(capHint int) wireWriter {
	return wireWriter{data: make([]byte, 0, capHint)}
}

func (w *wireWriter) len() int { return len(w.data) }

func (w *wireWriter) u8(v byte) { w.data = append(w.data, v) }

func (w *wireWriter) u16le(v uint16) {
	w.data = binary.LittleEndian.AppendUint16(w.data, v)
}

func (w *wireWriter) u16be(v uint16) {
	w.data = binary.BigEndian.AppendUint16(w.data, v)
}

func (w *wireWriter) u32le(v uint32) {
	w.data = binary.LittleEndian.AppendUint32(w.data, v)
}

func (w *wireWriter) u32be(v uint32) {
	w.data = binary.BigEndian.AppendUint32(w.data, v)
}

func (w *wireWriter) u64le(v uint64) {
	w.data = binary.LittleEndian.AppendUint64(w.data, v)
}

func (w *wireWriter) i32le(v int32) { w.u32le(uint32(v)) }

func (w *wireWriter) bytes(b []byte) { w.data = append(w.data, b...) }

func (w *wireWriter) zeros(n int) {
	if n <= 0 {
		return
	}
	start := len(w.data)
	w.data = append(w.data, make([]byte, n)...)
	_ = start
}

// fixedUTF16LE writes s as UTF-16LE, truncated or NUL-padded to exactly byteCount bytes,
// keeping the final two bytes NUL.
func (w *wireWriter) fixedUTF16LE(s string, byteCount int) {
	encoded := encodeUTF16LE(s)
	limit := max(0, byteCount-2)
	if len(encoded) > limit {
		encoded = encoded[:limit&^1]
	}
	w.bytes(encoded)
	w.zeros(byteCount - len(encoded))
}

func (w *wireWriter) patchU16le(offset int, v uint16) {
	binary.LittleEndian.PutUint16(w.data[offset:], v)
}

func (w *wireWriter) patchU16be(offset int, v uint16) {
	binary.BigEndian.PutUint16(w.data[offset:], v)
}

func (w *wireWriter) patchU32le(offset int, v uint32) {
	binary.LittleEndian.PutUint32(w.data[offset:], v)
}

func encodeUTF16LE(s string) []byte {
	units := utf16.Encode([]rune(s))
	out := make([]byte, len(units)*2)
	for i, u := range units {
		binary.LittleEndian.PutUint16(out[i*2:], u)
	}
	return out
}

func encodeUTF16LEWithNull(s string) []byte {
	b := encodeUTF16LE(s)
	return append(b, 0, 0)
}

func decodeUTF16LE(b []byte) string {
	n := len(b) / 2
	units := make([]uint16, 0, n)
	for i := 0; i+1 < len(b); i += 2 {
		u := binary.LittleEndian.Uint16(b[i:])
		if u == 0 {
			break
		}
		units = append(units, u)
	}
	return string(utf16.Decode(units))
}
