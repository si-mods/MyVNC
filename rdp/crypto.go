// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"math/bits"
)

func md5Sum(parts ...[]byte) []byte {
	h := md5.New()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

func hmacMD5(key []byte, parts ...[]byte) []byte {
	m := hmac.New(md5.New, key)
	for _, p := range parts {
		m.Write(p)
	}
	return m.Sum(nil)
}

func sha256Sum(parts ...[]byte) []byte {
	h := sha256.New()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

func sha384Sum(parts ...[]byte) []byte {
	h := sha512.New384()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

func sha512Sum(parts ...[]byte) []byte {
	h := sha512.New()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

func randomBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	_, err := rand.Read(b)
	return b, err
}

// rc4Cipher implements RC4 (ARC4) for NTLM session key exchange and sealing.
type rc4Cipher struct {
	s    [256]byte
	i, j byte
}

func newRC4(key []byte) *rc4Cipher {
	c := &rc4Cipher{}
	for i := range 256 {
		c.s[i] = byte(i)
	}
	if len(key) == 0 {
		return c
	}
	var j byte
	for i := range 256 {
		j += c.s[i] + key[i%len(key)]
		c.s[i], c.s[j] = c.s[j], c.s[i]
	}
	return c
}

func (c *rc4Cipher) process(src []byte) []byte {
	dst := make([]byte, len(src))
	i, j := c.i, c.j
	for k, v := range src {
		i++
		j += c.s[i]
		c.s[i], c.s[j] = c.s[j], c.s[i]
		dst[k] = v ^ c.s[byte(c.s[i]+c.s[j])]
	}
	c.i, c.j = i, j
	return dst
}

// md4Sum computes the RFC 1320 MD4 digest of data, used by NTLMv2 (NTOWFv2).
func md4Sum(data []byte) []byte {
	bitLen := uint64(len(data)) * 8
	padded := make([]byte, len(data)+1, ((len(data)+9+63)/64)*64)
	copy(padded, data)
	padded[len(data)] = 0x80
	for len(padded)%64 != 56 {
		padded = append(padded, 0)
	}
	padded = binary.LittleEndian.AppendUint64(padded, bitLen)

	var a, b, c, d uint32 = 0x67452301, 0xEFCDAB89, 0x98BADCFE, 0x10325476
	var x [16]uint32
	for off := 0; off < len(padded); off += 64 {
		for i := range 16 {
			x[i] = binary.LittleEndian.Uint32(padded[off+i*4:])
		}
		aa, bb, cc, dd := a, b, c, d

		// Round 1
		r1 := func(a, b, c, d, xk uint32, s int) uint32 {
			return bits.RotateLeft32(a+((b&c)|((^b)&d))+xk, s)
		}
		a = r1(a, b, c, d, x[0], 3)
		d = r1(d, a, b, c, x[1], 7)
		c = r1(c, d, a, b, x[2], 11)
		b = r1(b, c, d, a, x[3], 19)
		a = r1(a, b, c, d, x[4], 3)
		d = r1(d, a, b, c, x[5], 7)
		c = r1(c, d, a, b, x[6], 11)
		b = r1(b, c, d, a, x[7], 19)
		a = r1(a, b, c, d, x[8], 3)
		d = r1(d, a, b, c, x[9], 7)
		c = r1(c, d, a, b, x[10], 11)
		b = r1(b, c, d, a, x[11], 19)
		a = r1(a, b, c, d, x[12], 3)
		d = r1(d, a, b, c, x[13], 7)
		c = r1(c, d, a, b, x[14], 11)
		b = r1(b, c, d, a, x[15], 19)

		// Round 2
		r2 := func(a, b, c, d, xk uint32, s int) uint32 {
			return bits.RotateLeft32(a+((b&c)|(b&d)|(c&d))+xk+0x5A827999, s)
		}
		a = r2(a, b, c, d, x[0], 3)
		d = r2(d, a, b, c, x[4], 5)
		c = r2(c, d, a, b, x[8], 9)
		b = r2(b, c, d, a, x[12], 13)
		a = r2(a, b, c, d, x[1], 3)
		d = r2(d, a, b, c, x[5], 5)
		c = r2(c, d, a, b, x[9], 9)
		b = r2(b, c, d, a, x[13], 13)
		a = r2(a, b, c, d, x[2], 3)
		d = r2(d, a, b, c, x[6], 5)
		c = r2(c, d, a, b, x[10], 9)
		b = r2(b, c, d, a, x[14], 13)
		a = r2(a, b, c, d, x[3], 3)
		d = r2(d, a, b, c, x[7], 5)
		c = r2(c, d, a, b, x[11], 9)
		b = r2(b, c, d, a, x[15], 13)

		// Round 3
		r3 := func(a, b, c, d, xk uint32, s int) uint32 {
			return bits.RotateLeft32(a+(b^c^d)+xk+0x6ED9EBA1, s)
		}
		a = r3(a, b, c, d, x[0], 3)
		d = r3(d, a, b, c, x[8], 9)
		c = r3(c, d, a, b, x[4], 11)
		b = r3(b, c, d, a, x[12], 15)
		a = r3(a, b, c, d, x[2], 3)
		d = r3(d, a, b, c, x[10], 9)
		c = r3(c, d, a, b, x[6], 11)
		b = r3(b, c, d, a, x[14], 15)
		a = r3(a, b, c, d, x[1], 3)
		d = r3(d, a, b, c, x[9], 9)
		c = r3(c, d, a, b, x[5], 11)
		b = r3(b, c, d, a, x[13], 15)
		a = r3(a, b, c, d, x[3], 3)
		d = r3(d, a, b, c, x[11], 9)
		c = r3(c, d, a, b, x[7], 11)
		b = r3(b, c, d, a, x[15], 15)

		a += aa
		b += bb
		c += cc
		d += dd
	}

	out := make([]byte, 16)
	binary.LittleEndian.PutUint32(out[0:], a)
	binary.LittleEndian.PutUint32(out[4:], b)
	binary.LittleEndian.PutUint32(out[8:], c)
	binary.LittleEndian.PutUint32(out[12:], d)
	return out
}
