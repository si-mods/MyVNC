// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

// Stub graphics pipeline decompressor: replaced when zgfx.go lands.
//
// It unwraps RDP_SEGMENTED_DATA ([MS-RDPEGFX] 2.2.5.1) whose segments are not
// compressed (PACKET_COMPRESSED clear) and rejects compressed segments. Delete
// this file and point newGFXDecompressor at newZGFX once the RDP 8.0 bulk
// decompressor is in the package.

func init() {
	newGFXDecompressor = func() gfxDecompressor { return gfxStubDecompressor{} }
}

type gfxStubDecompressor struct{}

func (gfxStubDecompressor) Decompress(segmented []byte) ([]byte, error) {
	r := newWireReader(segmented)
	desc, err := r.u8("segmented descriptor")
	if err != nil {
		return nil, err
	}
	switch desc {
	case 0xE0: // SEGMENTED_SINGLE
		return gfxStubBulk(r.rest())
	case 0xE1: // SEGMENTED_MULTIPART
		count, err := r.u16le("segmented segmentCount")
		if err != nil {
			return nil, err
		}
		size, err := r.u32le("segmented uncompressedSize")
		if err != nil {
			return nil, err
		}
		out := make([]byte, 0, min(int(size), 1<<22))
		for range count {
			n, err := r.u32le("segment size")
			if err != nil {
				return nil, err
			}
			seg, err := r.bytes(int(n), "segment bulkData")
			if err != nil {
				return nil, err
			}
			data, err := gfxStubBulk(seg)
			if err != nil {
				return nil, err
			}
			out = append(out, data...)
		}
		if len(out) != int(size) {
			return nil, errMalformed("segmented uncompressedSize mismatch")
		}
		return out, nil
	default:
		return nil, errMalformed("segmented descriptor")
	}
}

// gfxStubBulk reads RDP8_BULK_ENCODED_DATA ([MS-RDPEGFX] 2.2.5.3).
func gfxStubBulk(b []byte) ([]byte, error) {
	if len(b) == 0 {
		return nil, errTruncated("bulk header")
	}
	if b[0]&0x20 != 0 { // PACKET_COMPRESSED
		return nil, errUnsupported("ZGFX-compressed graphics data")
	}
	return b[1:], nil
}
