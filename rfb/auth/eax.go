// Derived from TigerVNC common/rdr/AESInStream.cxx and AESOutStream.cxx.
// SPDX-License-Identifier: GPL-2.0-or-later
//
// Copyright (C) 2022 Dinglan Peng
// Ported to Go by the MyVNC authors, 2026.

package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
)

// eax implements AES-EAX (Bellare, Rogaway, Wagner) with a 16-byte tag.
type eax struct {
	c      cipher.Block
	k1, k2 [16]byte
}

func newEAX(key []byte) (*eax, error) {
	c, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	e := &eax{c: c}
	var l [16]byte
	c.Encrypt(l[:], l[:])
	e.k1 = dbl(l)
	e.k2 = dbl(e.k1)
	return e, nil
}

func dbl(b [16]byte) (out [16]byte) {
	carry := b[0] >> 7
	for i := 0; i < 15; i++ {
		out[i] = b[i]<<1 | b[i+1]>>7
	}
	out[15] = b[15]<<1 ^ carry*0x87
	return out
}

// omac returns OMAC^t(msg) = CMAC([t]_16 | msg).
func (e *eax) omac(t byte, msg []byte) (x [16]byte) {
	x[15] = t
	if len(msg) == 0 {
		subtle.XORBytes(x[:], x[:], e.k1[:])
		e.c.Encrypt(x[:], x[:])
		return x
	}
	e.c.Encrypt(x[:], x[:])
	for len(msg) > 16 {
		subtle.XORBytes(x[:], x[:], msg[:16])
		e.c.Encrypt(x[:], x[:])
		msg = msg[16:]
	}
	var last [16]byte
	copy(last[:], msg)
	if len(msg) == 16 {
		subtle.XORBytes(last[:], last[:], e.k1[:])
	} else {
		last[len(msg)] = 0x80
		subtle.XORBytes(last[:], last[:], e.k2[:])
	}
	subtle.XORBytes(x[:], x[:], last[:])
	e.c.Encrypt(x[:], x[:])
	return x
}

func (e *eax) sealInto(dst, nonce, header, plain []byte) []byte {
	n := e.omac(0, nonce)
	h := e.omac(1, header)
	start := len(dst)
	need := start + len(plain) + 16
	if cap(dst) < need {
		grown := make([]byte, need)
		copy(grown, dst)
		dst = grown
	} else {
		dst = dst[:need]
	}
	ct := dst[start : start+len(plain)]
	cipher.NewCTR(e.c, n[:]).XORKeyStream(ct, plain)
	c := e.omac(2, ct)
	tag := dst[start+len(plain):]
	subtle.XORBytes(tag, n[:], h[:])
	subtle.XORBytes(tag, tag, c[:])
	return dst
}

func (e *eax) seal(dst, nonce, header, plain []byte) []byte {
	return e.sealInto(dst, nonce, header, plain)
}

func (e *eax) openInto(dst, nonce, header, sealed []byte) ([]byte, error) {
	if len(sealed) < 16 {
		return nil, errors.New("auth: EAX message too short")
	}
	ct, mac := sealed[:len(sealed)-16], sealed[len(sealed)-16:]
	n := e.omac(0, nonce)
	h := e.omac(1, header)
	c := e.omac(2, ct)
	var tag [16]byte
	subtle.XORBytes(tag[:], n[:], h[:])
	subtle.XORBytes(tag[:], tag[:], c[:])
	if subtle.ConstantTimeCompare(tag[:], mac) != 1 {
		return nil, errors.New("auth: corrupted message received")
	}
	if cap(dst) < len(ct) {
		dst = make([]byte, len(ct))
	} else {
		dst = dst[:len(ct)]
	}
	cipher.NewCTR(e.c, n[:]).XORKeyStream(dst, ct)
	return dst, nil
}

func (e *eax) open(nonce, header, sealed []byte) ([]byte, error) {
	return e.openInto(nil, nonce, header, sealed)
}

// incr increments the nonce as a 128-bit little-endian counter.
func incr(n *[16]byte) {
	for i := range n {
		n[i]++
		if n[i] != 0 {
			break
		}
	}
}

const maxMessageSize = 8192

// EAXReader decrypts the RA2 record stream: u16 length (authenticated as
// header), ciphertext, 16-byte tag; the nonce counts records.
type EAXReader struct {
	r      io.Reader
	e      *eax
	nonce  [16]byte
	buf    []byte
	sealed []byte // reusable wire record buffer
	plain  []byte // reusable decrypted record buffer
}

// NewEAXReader returns a reader decrypting records from r with key
// (16 or 32 bytes).
func NewEAXReader(r io.Reader, key []byte) (*EAXReader, error) {
	e, err := newEAX(key)
	if err != nil {
		return nil, err
	}
	return &EAXReader{r: r, e: e}, nil
}

func (s *EAXReader) Read(p []byte) (int, error) {
	for len(s.buf) == 0 {
		var hdr [2]byte
		if _, err := io.ReadFull(s.r, hdr[:]); err != nil {
			return 0, err
		}
		need := int(binary.BigEndian.Uint16(hdr[:])) + 16
		if cap(s.sealed) < need {
			s.sealed = make([]byte, need)
		} else {
			s.sealed = s.sealed[:need]
		}
		if _, err := io.ReadFull(s.r, s.sealed); err != nil {
			return 0, err
		}
		plain, err := s.e.openInto(s.plain[:0], s.nonce[:], hdr[:], s.sealed)
		if err != nil {
			return 0, err
		}
		incr(&s.nonce)
		s.plain = plain
		s.buf = plain
	}
	n := copy(p, s.buf)
	s.buf = s.buf[n:]
	return n, nil
}

// EAXWriter encrypts the RA2 record stream. Each Write is flushed as one
// or more records of at most 8192 bytes.
type EAXWriter struct {
	w     io.Writer
	e     *eax
	nonce [16]byte
	frame []byte // reusable record frame buffer
}

// NewEAXWriter returns a writer sending records to w.
func NewEAXWriter(w io.Writer, key []byte) (*EAXWriter, error) {
	e, err := newEAX(key)
	if err != nil {
		return nil, err
	}
	return &EAXWriter{w: w, e: e}, nil
}

func (s *EAXWriter) Write(p []byte) (int, error) {
	done := 0
	for done < len(p) {
		n := min(len(p)-done, maxMessageSize)
		var hdr [2]byte
		binary.BigEndian.PutUint16(hdr[:], uint16(n))
		s.frame = append(s.frame[:0], hdr[0], hdr[1])
		s.frame = s.e.sealInto(s.frame, s.nonce[:], hdr[:], p[done:done+n])
		if _, err := s.w.Write(s.frame); err != nil {
			return done, err
		}
		incr(&s.nonce)
		done += n
	}
	return done, nil
}
