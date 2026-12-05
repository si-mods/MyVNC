// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import "bytes"

const credSSPVersion = 6

var (
	credSSPClientServerMagic = append([]byte("CredSSP Client-To-Server Binding Hash"), 0)
	credSSPServerClientMagic = append([]byte("CredSSP Server-To-Client Binding Hash"), 0)
)

type credSSPRequest struct {
	version      int
	negoToken    []byte
	authInfo     []byte
	pubKeyAuth   []byte
	errorCode    uint32
	hasErrorCode bool
	clientNonce  []byte
}

func (r credSSPRequest) encode() []byte {
	var fields [][]byte
	fields = append(fields, asn1Explicit(0, asn1Integer(r.version)))
	if len(r.negoToken) > 0 {
		item := asn1Sequence(asn1Explicit(0, asn1OctetString(r.negoToken)))
		fields = append(fields, asn1Explicit(1, asn1Sequence(item)))
	}
	if len(r.authInfo) > 0 {
		fields = append(fields, asn1Explicit(2, asn1OctetString(r.authInfo)))
	}
	if len(r.pubKeyAuth) > 0 {
		fields = append(fields, asn1Explicit(3, asn1OctetString(r.pubKeyAuth)))
	}
	if r.hasErrorCode {
		fields = append(fields, asn1Explicit(4, asn1Integer(int(int32(r.errorCode)))))
	}
	if len(r.clientNonce) > 0 {
		fields = append(fields, asn1Explicit(5, asn1OctetString(r.clientNonce)))
	}
	return asn1Sequence(fields...)
}

func decodeCredSSPRequest(data []byte) (credSSPRequest, error) {
	outer, err := asn1Parse(data)
	if err != nil {
		return credSSPRequest{}, err
	}
	if outer.tag != tagSequence {
		return credSSPRequest{}, errMalformed("TSRequest is not an ASN.1 sequence")
	}
	children, err := outer.children()
	if err != nil {
		return credSSPRequest{}, err
	}
	var req credSSPRequest
	for _, field := range children {
		if field.tag.class != asn1Context {
			continue
		}
		inner, err := field.unwrapped()
		if err != nil {
			return credSSPRequest{}, err
		}
		switch field.tag.number {
		case 0:
			v, err := inner.integerValue()
			if err != nil {
				return credSSPRequest{}, err
			}
			req.version = v
		case 1:
			items, err := inner.children()
			if err != nil {
				return credSSPRequest{}, err
			}
			if len(items) > 0 {
				sub, err := items[0].children()
				if err != nil {
					return credSSPRequest{}, err
				}
				for _, s := range sub {
					if s.tag == tagContext(0) {
						u, err := s.unwrapped()
						if err != nil {
							return credSSPRequest{}, err
						}
						tok, err := u.octets()
						if err != nil {
							return credSSPRequest{}, err
						}
						req.negoToken = bytes.Clone(tok)
						break
					}
				}
			}
		case 2:
			b, err := inner.octets()
			if err != nil {
				return credSSPRequest{}, err
			}
			req.authInfo = bytes.Clone(b)
		case 3:
			b, err := inner.octets()
			if err != nil {
				return credSSPRequest{}, err
			}
			req.pubKeyAuth = bytes.Clone(b)
		case 4:
			v, err := inner.integerValue()
			if err != nil {
				return credSSPRequest{}, err
			}
			req.errorCode = uint32(int32(v))
			req.hasErrorCode = true
		case 5:
			b, err := inner.octets()
			if err != nil {
				return credSSPRequest{}, err
			}
			req.clientNonce = bytes.Clone(b)
		}
	}
	return req, nil
}

func credSSPPasswordCredentials(domain, user, password string) []byte {
	passCreds := asn1Sequence(
		asn1Explicit(0, asn1OctetString(encodeUTF16LE(domain))),
		asn1Explicit(1, asn1OctetString(encodeUTF16LE(user))),
		asn1Explicit(2, asn1OctetString(encodeUTF16LE(password))),
	)
	return asn1Sequence(
		asn1Explicit(0, asn1Integer(1)),
		asn1Explicit(1, asn1OctetString(passCreds)),
	)
}

func credSSPClientKeyBinding(publicKey, nonce []byte, version int) []byte {
	if version >= 5 {
		return sha256Sum(credSSPClientServerMagic, nonce, publicKey)
	}
	return bytes.Clone(publicKey)
}

func credSSPExpectedServerKeyBinding(publicKey, nonce []byte, version int) []byte {
	if version >= 5 {
		return sha256Sum(credSSPServerClientMagic, nonce, publicKey)
	}
	key := bytes.Clone(publicKey)
	if len(key) > 0 {
		key[0]++
	}
	return key
}

// certSubjectPublicKey extracts the raw subjectPublicKey bit-string bytes
// (excluding the leading unused-bits byte) from a DER-encoded X.509 certificate.
func certSubjectPublicKey(der []byte) ([]byte, error) {
	cert, err := asn1Parse(der)
	if err != nil {
		return nil, err
	}
	top, err := cert.children()
	if err != nil || len(top) == 0 {
		return nil, errMalformed("server certificate is empty")
	}
	fields, err := top[0].children()
	if err != nil {
		return nil, err
	}
	if len(fields) > 0 && fields[0].tag == tagContext(0) {
		fields = fields[1:] // optional version
	}
	// serialNumber, signature, issuer, validity, subject, subjectPublicKeyInfo
	if len(fields) <= 5 {
		return nil, errMalformed("server certificate has no subjectPublicKeyInfo")
	}
	keyInfo, err := fields[5].children()
	if err != nil {
		return nil, err
	}
	if len(keyInfo) != 2 || keyInfo[1].tag != tagBitString || len(keyInfo[1].contents) == 0 {
		return nil, errMalformed("server certificate key is not a bit string")
	}
	return bytes.Clone(keyInfo[1].contents[1:]), nil
}

// certChannelBindingsHash computes the MD5 of the gss_channel_bindings_struct
// for tls-server-end-point (RFC 5929), as carried in NTLMv2 MsvAvChannelBindings.
func certChannelBindingsHash(der []byte) ([]byte, error) {
	sigHash, err := certSignatureHash(der)
	if err != nil {
		return nil, err
	}
	var digest []byte
	switch sigHash {
	case "sha384":
		digest = sha384Sum(der)
	case "sha512":
		digest = sha512Sum(der)
	default:
		digest = sha256Sum(der)
	}
	appData := append([]byte("tls-server-end-point:"), digest...)
	w := newWireWriter(20 + len(appData))
	w.u32le(0)
	w.u32le(0)
	w.u32le(0)
	w.u32le(0)
	w.u32le(uint32(len(appData)))
	w.bytes(appData)
	return md5Sum(w.data), nil
}

func certSignatureHash(der []byte) (string, error) {
	cert, err := asn1Parse(der)
	if err != nil {
		return "", err
	}
	fields, err := cert.children()
	if err != nil || len(fields) < 2 {
		return "sha256", nil
	}
	algFields, err := fields[1].children()
	if err != nil || len(algFields) == 0 || algFields[0].tag != tagObjectIdentifier {
		return "sha256", nil
	}
	oid := algFields[0].contents
	// sha384WithRSAEncryption / ecdsa-with-SHA384
	if bytes.Equal(oid, []byte{0x2A, 0x86, 0x48, 0x86, 0xF7, 0x0D, 0x01, 0x01, 0x0C}) ||
		bytes.Equal(oid, []byte{0x2A, 0x86, 0x48, 0xCE, 0x3D, 0x04, 0x03, 0x03}) {
		return "sha384", nil
	}
	// sha512WithRSAEncryption / ecdsa-with-SHA512
	if bytes.Equal(oid, []byte{0x2A, 0x86, 0x48, 0x86, 0xF7, 0x0D, 0x01, 0x01, 0x0D}) ||
		bytes.Equal(oid, []byte{0x2A, 0x86, 0x48, 0xCE, 0x3D, 0x04, 0x03, 0x04}) {
		return "sha512", nil
	}
	return "sha256", nil
}
