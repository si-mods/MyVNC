// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"encoding/binary"
	"math/bits"
)

// RemoteFX building blocks ([MS-RDPRFX] 3.1.8) used by the RemoteFX
// Progressive codec: RLGR entropy decoding, the sub-band layout of a tile,
// dequantization, the inverse 5/3 DWT and YCbCr to RGB conversion.
//
// Decoded samples use 11.5 fixed point, as RDP 8.0 does ([MS-RDPRFX] 4.2.4.3).

// rfxBits reads a bit stream most significant bit first ([MS-RDPRFX]
// 3.1.8.1.7.3.1). Reads past the end return zero bits: a short stream decodes
// as if padded with zeros, and every decode loop still ends because each one
// stops after a fixed number of output values.
type rfxBits struct {
	data []byte
	pos  int
	acc  uint64 // pending bits, left-aligned; the bits after the first n are zero
	n    uint
}

// refill loads whole bytes until at least 57 bits are pending.
func (b *rfxBits) refill() {
	if b.pos+8 <= len(b.data) {
		v := binary.BigEndian.Uint64(b.data[b.pos:])
		k := (64 - b.n) >> 3
		b.acc |= v >> b.n
		b.n += k * 8
		b.pos += int(k)
		b.acc &= ^uint64(0) << (64 - b.n)
		return
	}
	for b.n <= 56 {
		if b.pos < len(b.data) {
			b.acc |= uint64(b.data[b.pos]) << (56 - b.n)
		}
		b.pos++
		b.n += 8
	}
}

// bits reads n bits (n <= 32).
func (b *rfxBits) bits(n uint) uint32 {
	if n == 0 {
		return 0
	}
	if b.n < n {
		b.refill()
	}
	v := uint32(b.acc >> (64 - n))
	b.acc <<= n
	b.n -= n
	return v
}

func (b *rfxBits) bit() uint32 {
	if b.n == 0 {
		b.refill()
	}
	v := uint32(b.acc >> 63)
	b.acc <<= 1
	b.n--
	return v
}

// ones reads 1 bits up to and including the next 0 bit and returns their count.
func (b *rfxBits) ones() int {
	total := 0
	for {
		if b.n < 57 {
			b.refill()
		}
		k := uint(bits.LeadingZeros64(^b.acc))
		if k < b.n {
			b.acc <<= k + 1
			b.n -= k + 1
			return total + int(k)
		}
		total += int(b.n)
		b.acc, b.n = 0, 0
	}
}

// RLGR adaptation constants ([MS-RDPRFX] 3.1.8.1.7.3).
const (
	rlgrKPMax = 80
	rlgrLSGR  = 3
	rlgrUpGR  = 4
	rlgrDnGR  = 6
	rlgrUqGR  = 3
	rlgrDqGR  = 3
)

func rlgrUpdate(p *int, delta int) uint {
	*p = min(max(*p+delta, 0), rlgrKPMax)
	return uint(*p >> rlgrLSGR)
}

// rlgrGR reads one Golomb-Rice code and adapts kr ([MS-RDPRFX] GetGRCode).
func rlgrGR(b *rfxBits, krp *int, kr *uint) int {
	vk := b.ones()
	v := vk<<*kr | int(b.bits(*kr))
	if vk == 0 {
		*kr = rlgrUpdate(krp, -2)
	} else if vk != 1 {
		*kr = rlgrUpdate(krp, vk)
	}
	return v
}

// rlgrSigned maps a 2*magnitude-sign code back to the signed value.
func rlgrSigned(v int) int16 {
	if v&1 != 0 {
		return int16(-((v + 1) >> 1))
	}
	return int16(v >> 1)
}

// rlgrDecode decodes len(out) coefficients of an RLGR1 or RLGR3 stream
// ([MS-RDPRFX] 3.1.8.1.7.3.1).
func rlgrDecode(data []byte, out []int16, rlgr3 bool) {
	clear(out)
	b := rfxBits{data: data}
	kp, krp := 1<<rlgrLSGR, 1<<rlgrLSGR
	k, kr := uint(1), uint(1)
	i, n := 0, len(out)
	for i < n {
		if k != 0 {
			// Run-length mode: each 0 bit is a run of 1<<k zeros; a 1 bit
			// ends the run with k more bits of zeros, then a signed value.
			for b.bit() == 0 {
				i += 1 << k
				k = rlgrUpdate(&kp, rlgrUpGR)
				if i >= n {
					return
				}
			}
			i += int(b.bits(k))
			if i >= n {
				return
			}
			neg := b.bit() != 0
			mag := rlgrGR(&b, &krp, &kr) + 1
			if neg {
				mag = -mag
			}
			out[i] = int16(mag)
			i++
			k = rlgrUpdate(&kp, -rlgrDnGR)
			continue
		}
		// Golomb-Rice mode.
		v := rlgrGR(&b, &krp, &kr)
		if !rlgr3 {
			out[i] = rlgrSigned(v)
			i++
			if v == 0 {
				k = rlgrUpdate(&kp, rlgrUqGR)
			} else {
				k = rlgrUpdate(&kp, -rlgrDqGR)
			}
			continue
		}
		// RLGR3 codes the sum of two values, then the first in as many bits as the sum.
		v1 := int(b.bits(uint(min(bits.Len(uint(v)), 32))))
		v2 := v - v1
		switch {
		case v1 != 0 && v2 != 0:
			k = rlgrUpdate(&kp, -2*rlgrDqGR)
		case v1 == 0 && v2 == 0:
			k = rlgrUpdate(&kp, 2*rlgrUqGR)
		}
		out[i] = rlgrSigned(v1)
		i++
		if i < n {
			out[i] = rlgrSigned(v2)
			i++
		}
	}
}

// Sub-bands in the order of the linearized coefficients ([MS-RDPRFX] 3.1.8.1.6).
const (
	rfxHL1 = iota
	rfxLH1
	rfxHH1
	rfxHL2
	rfxLH2
	rfxHH2
	rfxHL3
	rfxLH3
	rfxHH3
	rfxLL3
	rfxBands
)

// rfxBand places one sub-band: w x h coefficients at off in the linear
// buffer, and pw x ph at poff in the zero-padded buffer the inverse DWT reads.
type rfxBand struct {
	off, w, h    int
	poff, pw, ph int
}

// rfxLayout is the sub-band structure of a 64x64 tile. Level 0 is the
// first decomposition level (the largest bands).
type rfxLayout struct {
	bands  [rfxBands]rfxBand
	nL, nH [3]int // low and (padded) high band sizes per level
	side   int    // size of the last inverse DWT output: 64, or 65 for Reduce-Extrapolate
}

// rfxLayouts holds the original layout and the Reduce-Extrapolate layout
// ([MS-RDPEGFX] 3.2.8.1.2.2, figure 3).
var rfxLayouts = [2]rfxLayout{newRFXLayout(false), newRFXLayout(true)}

func newRFXLayout(extrapolate bool) rfxLayout {
	var l rfxLayout
	nL, nH := [3]int{32, 16, 8}, [3]int{32, 16, 8}
	if extrapolate {
		nL, nH = [3]int{33, 17, 9}, [3]int{31, 16, 8}
	}
	off, poff := 0, 0
	for lv := range 3 {
		ph := nH[lv]
		if extrapolate && lv == 0 {
			// The 32nd high-frequency element is zero ([MS-RDPEGFX] 3.3.8.2.2).
			ph = 32
		}
		l.nL[lv], l.nH[lv] = nL[lv], ph
		dims := [3][4]int{{nH[lv], nL[lv], ph, nL[lv]}, {nL[lv], nH[lv], nL[lv], ph}, {nH[lv], nH[lv], ph, ph}}
		for j, d := range dims { // HL, LH, HH
			l.bands[lv*3+j] = rfxBand{off: off, w: d[0], h: d[1], poff: poff, pw: d[2], ph: d[3]}
			off += d[0] * d[1]
			poff += d[2] * d[3]
		}
	}
	l.bands[rfxLL3] = rfxBand{off: off, w: nL[2], h: nL[2], poff: poff, pw: nL[2], ph: nL[2]}
	l.side = l.nL[0] + l.nH[0]
	return l
}

// rfxScratch is the per-worker working memory of a tile decode.
type rfxScratch struct {
	coef  [4096]int16
	dq    [65 * 65]int32
	tmp   [65 * 65]int32
	lv3   [17 * 17]int32
	lv2   [33 * 33]int32
	plane [3][65 * 65]int32
	rgba  [64 * 64 * 4]byte
}

// rfxDequantIDWT dequantizes the linear coefficients of one tile component
// ([MS-RDPRFX] 3.1.8.2.3) and runs the three-level inverse DWT
// ([MS-RDPRFX] 3.1.8.2.4, [MS-RDPEGFX] 3.3.8.2.2), leaving l.side x l.side
// samples in out.
func rfxDequantIDWT(out []int32, coef []int16, quant *[rfxBands]uint8, l *rfxLayout, sc *rfxScratch) {
	for i := range l.bands {
		bd := &l.bands[i]
		// Scale 1 << (q-6) in 11.5 fixed point is a shift by q-1.
		shift := int(quant[i]) - 1
		for y := range bd.h {
			row := sc.dq[bd.poff+y*bd.pw : bd.poff+(y+1)*bd.pw]
			src := coef[bd.off+y*bd.w : bd.off+(y+1)*bd.w]
			dst := row[:len(src)]
			if shift >= 0 {
				for x, v := range src {
					dst[x] = int32(v) << shift
				}
			} else {
				for x, v := range src {
					dst[x] = int32(v) >> 1
				}
			}
			clear(row[len(src):])
		}
		clear(sc.dq[bd.poff+bd.h*bd.pw : bd.poff+bd.ph*bd.pw])
	}
	band := func(i int) []int32 { bd := &l.bands[i]; return sc.dq[bd.poff : bd.poff+bd.pw*bd.ph] }
	n3 := l.nL[2] + l.nH[2]
	n2 := l.nL[1] + l.nH[1]
	rfxIDWTLevel(sc.lv3[:n3*n3], band(rfxLL3), l.nL[2], band(rfxHL3), band(rfxLH3), band(rfxHH3), l.nL[2], l.nH[2], sc.tmp[:])
	rfxIDWTLevel(sc.lv2[:n2*n2], sc.lv3[:n3*n3], n3, band(rfxHL2), band(rfxLH2), band(rfxHH2), l.nL[1], l.nH[1], sc.tmp[:])
	rfxIDWTLevel(out[:l.side*l.side], sc.lv2[:n2*n2], n2, band(rfxHL1), band(rfxLH1), band(rfxHH1), l.nL[0], l.nH[0], sc.tmp[:])
}

// rfxIDWTLevel runs one level of the inverse 2-D DWT. ll is nL x nL with
// stride llStride; hl is nH wide and nL tall, lh nL wide and nH tall, hh
// nH x nH. dst receives n x n samples with n = nL+nH. Rows are transformed
// first, then columns, undoing the column-then-row forward transform.
func rfxIDWTLevel(dst, ll []int32, llStride int, hl, lh, hh []int32, nL, nH int, tmp []int32) {
	n := nL + nH
	for r := range nL {
		rfxIDWT1D(tmp[r*n:(r+1)*n], ll[r*llStride:r*llStride+nL], hl[r*nH:(r+1)*nH])
	}
	for r := range nH {
		rfxIDWT1D(tmp[(nL+r)*n:(nL+r+1)*n], lh[r*nL:(r+1)*nL], hh[r*nH:(r+1)*nH])
	}
	lo, hi := tmp[:nL*n], tmp[nL*n:(nL+nH)*n]
	for k := range nL {
		d := dst[2*k*n : (2*k+1)*n]
		kp, kc := max(k-1, 0), min(k, nH-1)
		l := lo[k*n:][:len(d)]
		hp := hi[kp*n:][:len(d)]
		hc := hi[kc*n:][:len(d)]
		for x := range d {
			d[x] = l[x] - (hp[x]+hc[x]+1)>>1
		}
	}
	for k := range nH {
		d := dst[(2*k+1)*n : (2*k+2)*n]
		h := hi[k*n:][:len(d)]
		e0 := dst[2*k*n:][:len(d)]
		e1 := e0
		if 2*k+2 < n {
			e1 = dst[(2*k+2)*n:][:len(d)]
		}
		for x := range d {
			d[x] = 2*h[x] + (e0[x]+e1[x])>>1
		}
	}
}

// rfxIDWT1D merges len(lo) low and len(hi) high coefficients into out, with
// len(lo) equal to len(hi) or one more. Missing neighbours are mirrored.
func rfxIDWT1D(out, lo, hi []int32) {
	nL, nH := len(lo), len(hi)
	out = out[:nL+nH]
	// Even samples, then odd samples from their even neighbours; the
	// first and last are the mirrored cases.
	prev := hi[0]
	for k := range nH {
		out[2*k] = lo[k] - (prev+hi[k]+1)>>1
		prev = hi[k]
	}
	if nL > nH {
		out[2*nH] = lo[nH] - (prev+prev+1)>>1
	}
	for k := range nH - 1 {
		out[2*k+1] = 2*hi[k] + (out[2*k]+out[2*k+2])>>1
	}
	k := nH - 1
	e1 := out[2*k]
	if nL > nH {
		e1 = out[2*k+2]
	}
	out[2*k+1] = 2*hi[k] + (out[2*k]+e1)>>1
}

// YCbCr to RGB coefficients of [MS-RDPRFX] 3.1.8.2.5 in 2.14 fixed point.
const (
	rfxCrR = 22979 // 1.402525
	rfxCbG = 5632  // 0.343730
	rfxCrG = 11705 // 0.714401
	rfxCbB = 28998 // 1.769905
)

// rfxYCbCrToRGBA converts the top-left 64x64 samples (11.5 fixed point,
// given stride) of the three planes into opaque RGBA pixels.
func rfxYCbCrToRGBA(dst []byte, y, cb, cr []int32, stride int) {
	const round = 1 << 18 // 5 + 14 fractional bits
	for row := range 64 {
		ys := y[row*stride:][:64]
		bs := cb[row*stride:][:64]
		rs := cr[row*stride:][:64]
		d := dst[row*256:][:256]
		for x, yv := range ys {
			yv = (min(max(yv, -32768), 32767) + 128<<5) << 14
			bv := min(max(bs[x], -32768), 32767)
			rv := min(max(rs[x], -32768), 32767)
			p := d[x*4:][:4]
			p[0] = rfxClamp((yv + rfxCrR*rv + round) >> 19)
			p[1] = rfxClamp((yv - rfxCbG*bv - rfxCrG*rv + round) >> 19)
			p[2] = rfxClamp((yv + rfxCbB*bv + round) >> 19)
			p[3] = 0xFF
		}
	}
}

func rfxClamp(v int32) byte { return byte(min(max(v, 0), 255)) }
