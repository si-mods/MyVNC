// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"math/big"
	"testing"
	"time"
)

func TestMD4Vectors(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "31d6cfe0d16ae931b73c59d7e0c089c0"},
		{"a", "bde52cb31de33e46245e05fbdbd6fb24"},
		{"abc", "a448017aaf21d8525fc10ae87aa6729d"},
		{"message digest", "d9130a8164549fe818874806e1c7014b"},
		{"abcdefghijklmnopqrstuvwxyz", "d79e1c308aa5bbcdeea8ed63df412da9"},
	}
	for _, tc := range cases {
		got := hex.EncodeToString(md4Sum([]byte(tc.in)))
		if got != tc.want {
			t.Errorf("md4(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}
}

func TestRC4Vector(t *testing.T) {
	// RFC 6229 / standard "Key" -> "Plaintext" vector.
	c := newRC4([]byte("Key"))
	got := hex.EncodeToString(c.process([]byte("Plaintext")))
	const want = "bbf316e8d940af0ad3"
	if got != want {
		t.Fatalf("rc4 = %s, want %s", got, want)
	}
}

func TestNTOWFv2Vector(t *testing.T) {
	// MS-NLMP 4.2.4.1.1 test vector: User="User", Domain="Domain", Password="Password".
	got := hex.EncodeToString(ntowfv2("Password", "User", "Domain"))
	const want = "0c868a403bfd7a93a3001ef22ef02e3f"
	if got != want {
		t.Fatalf("ntowfv2 = %s, want %s", got, want)
	}
}

func TestNTLMSealUnsealRoundTrip(t *testing.T) {
	sessionKey := bytes.Repeat([]byte{0x42}, 16)
	flags := ntlmFlagKey128 | ntlmFlagKeyExchange | ntlmFlagSign | ntlmFlagSeal

	client := newNTLMClient("alice", "CORP", "secret", "WORKSTATION")
	client.deriveKeys(sessionKey, flags)

	// Swap client/server keys on a peer to simulate the server side.
	server := newNTLMClient("alice", "CORP", "secret", "WORKSTATION")
	server.deriveKeys(sessionKey, flags)
	server.serverSigningKey, server.clientSigningKey = server.clientSigningKey, server.serverSigningKey
	server.serverSealing, server.clientSealing = server.clientSealing, server.serverSealing

	plain := []byte("hello credssp")
	sealed, err := client.seal(plain)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	unsealed, err := server.unseal(sealed)
	if err != nil {
		t.Fatalf("unseal: %v", err)
	}
	if !bytes.Equal(unsealed, plain) {
		t.Fatalf("unsealed = %q, want %q", unsealed, plain)
	}

	// Tampering with ciphertext must fail identity check.
	sealed2, err := client.seal([]byte("second"))
	if err != nil {
		t.Fatalf("seal2: %v", err)
	}
	sealed2[len(sealed2)-1] ^= 0xFF
	if _, err := server.unseal(sealed2); err != ErrServerIdentityMismatch {
		t.Fatalf("tampered unseal err = %v, want ErrServerIdentityMismatch", err)
	}
}

func TestCredSSPRoundTripAndCertHelpers(t *testing.T) {
	req := credSSPRequest{
		version:      credSSPVersion,
		negoToken:    []byte{1, 2, 3, 4},
		pubKeyAuth:   []byte{5, 6, 7},
		clientNonce:  bytes.Repeat([]byte{0xAB}, 32),
		errorCode:    NTStatusLogonFailure,
		hasErrorCode: true,
	}
	raw := req.encode()
	n, ok := asn1EncodedLength(raw)
	if !ok || n != len(raw) {
		t.Fatalf("asn1EncodedLength = (%d, %v), want (%d, true)", n, ok, len(raw))
	}
	got, err := decodeCredSSPRequest(raw)
	if err != nil {
		t.Fatalf("decodeCredSSPRequest: %v", err)
	}
	if got.version != req.version || !bytes.Equal(got.negoToken, req.negoToken) ||
		!bytes.Equal(got.pubKeyAuth, req.pubKeyAuth) || !bytes.Equal(got.clientNonce, req.clientNonce) ||
		!got.hasErrorCode || got.errorCode != req.errorCode {
		t.Fatalf("decoded CredSSP mismatch: %+v vs %+v", got, req)
	}

	// Self-signed test certificate for subjectPublicKey and channelBindingsHash.
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "rdp.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	pub, err := certSubjectPublicKey(der)
	if err != nil || len(pub) == 0 {
		t.Fatalf("certSubjectPublicKey: len=%d err=%v", len(pub), err)
	}
	cb, err := certChannelBindingsHash(der)
	if err != nil || len(cb) != 16 {
		t.Fatalf("certChannelBindingsHash: len=%d err=%v", len(cb), err)
	}
}
