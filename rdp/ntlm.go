// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"encoding/binary"
	"strings"
	"time"
)

type ntlmFlags uint32

const (
	ntlmFlagUnicode                 ntlmFlags = 0x00000001
	ntlmFlagRequestTarget           ntlmFlags = 0x00000004
	ntlmFlagSign                    ntlmFlags = 0x00000010
	ntlmFlagSeal                    ntlmFlags = 0x00000020
	ntlmFlagNTLM                    ntlmFlags = 0x00000200
	ntlmFlagAlwaysSign              ntlmFlags = 0x00008000
	ntlmFlagExtendedSessionSecurity ntlmFlags = 0x00080000
	ntlmFlagTargetInfo              ntlmFlags = 0x00800000
	ntlmFlagVersion                 ntlmFlags = 0x02000000
	ntlmFlagKey128                  ntlmFlags = 0x20000000
	ntlmFlagKeyExchange             ntlmFlags = 0x40000000
	ntlmFlagKey56                   ntlmFlags = 0x80000000

	ntlmFlagsRequested = ntlmFlagUnicode | ntlmFlagRequestTarget | ntlmFlagSign | ntlmFlagSeal |
		ntlmFlagNTLM | ntlmFlagAlwaysSign | ntlmFlagExtendedSessionSecurity |
		ntlmFlagTargetInfo | ntlmFlagVersion | ntlmFlagKey128 | ntlmFlagKeyExchange | ntlmFlagKey56
)

type ntlmAVPairID uint16

const (
	avEnd             ntlmAVPairID = 0
	avNBComputerName  ntlmAVPairID = 1
	avNBDomainName    ntlmAVPairID = 2
	avDNSComputerName ntlmAVPairID = 3
	avDNSDomainName   ntlmAVPairID = 4
	avDNSTreeName     ntlmAVPairID = 5
	avFlags           ntlmAVPairID = 6
	avTimestamp       ntlmAVPairID = 7
	avSingleHost      ntlmAVPairID = 8
	avTargetName      ntlmAVPairID = 9
	avChannelBindings ntlmAVPairID = 10
)

var (
	ntlmSignature = []byte{'N', 'T', 'L', 'M', 'S', 'S', 'P', 0}
	ntlmVersion   = []byte{10, 0, 0x61, 0x4A, 0, 0, 0, 0x0F}
)

type ntlmAVPair struct {
	id    uint16
	value []byte
}

type ntlmChallenge struct {
	flags           ntlmFlags
	serverChallenge []byte
	targetInfo      []ntlmAVPair
}

type ntlmClient struct {
	user        string
	domain      string
	password    string
	workstation string

	negotiateMsg    []byte
	challengeMsg    []byte
	negotiatedFlags ntlmFlags
	serverNames     map[ntlmAVPairID]string

	clientSigningKey []byte
	serverSigningKey []byte
	clientSealing    *rc4Cipher
	serverSealing    *rc4Cipher
	clientSeq        uint32
	serverSeq        uint32

	// Test hooks for deterministic vectors.
	fixedClientChallenge []byte
	fixedSessionKey      []byte
	fixedTimestamp       *uint64
}

func newNTLMClient(user, domain, password, workstation string) *ntlmClient {
	return &ntlmClient{
		user:        user,
		domain:      domain,
		password:    password,
		workstation: workstation,
		serverNames: map[ntlmAVPairID]string{},
	}
}

func (n *ntlmClient) negotiate() []byte {
	w := newWireWriter(40)
	w.bytes(ntlmSignature)
	w.u32le(1)
	w.u32le(uint32(ntlmFlagsRequested))
	w.zeros(8) // domain
	w.zeros(8) // workstation
	w.bytes(ntlmVersion)
	n.negotiateMsg = w.data
	return n.negotiateMsg
}

func parseNTLMChallenge(msg []byte) (ntlmChallenge, error) {
	r := newWireReader(msg)
	sig, err := r.bytes(8, "NTLM signature")
	if err != nil {
		return ntlmChallenge{}, err
	}
	msgType, err := r.u32le("NTLM message type")
	if err != nil {
		return ntlmChallenge{}, err
	}
	if !bytes.Equal(sig, ntlmSignature) || msgType != 2 {
		return ntlmChallenge{}, errMalformed("server NTLM challenge has invalid header")
	}
	if err := r.skip(8, "NTLM target name fields"); err != nil {
		return ntlmChallenge{}, err
	}
	flagsRaw, err := r.u32le("NTLM flags")
	if err != nil {
		return ntlmChallenge{}, err
	}
	flags := ntlmFlags(flagsRaw)
	srvChal, err := r.bytes(8, "NTLM server challenge")
	if err != nil {
		return ntlmChallenge{}, err
	}
	if err := r.skip(8, "NTLM reserved"); err != nil {
		return ntlmChallenge{}, err
	}
	var targetInfo []ntlmAVPair
	if flags&ntlmFlagTargetInfo != 0 {
		length, err := r.u16le("NTLM target info length")
		if err != nil {
			return ntlmChallenge{}, err
		}
		if _, err := r.u16le("NTLM target info max length"); err != nil {
			return ntlmChallenge{}, err
		}
		offset, err := r.u32le("NTLM target info offset")
		if err != nil {
			return ntlmChallenge{}, err
		}
		off, ln := int(offset), int(length)
		if off < 0 || ln < 0 || off+ln > len(msg) {
			return ntlmChallenge{}, errTruncated("NTLM target information")
		}
		info := newWireReader(msg[off : off+ln])
		for !info.isAtEnd() {
			id, err := info.u16le("AV pair id")
			if err != nil {
				return ntlmChallenge{}, err
			}
			sz, err := info.u16le("AV pair length")
			if err != nil {
				return ntlmChallenge{}, err
			}
			if ntlmAVPairID(id) == avEnd {
				break
			}
			val, err := info.bytes(int(sz), "AV pair value")
			if err != nil {
				return ntlmChallenge{}, err
			}
			targetInfo = append(targetInfo, ntlmAVPair{id: id, value: bytes.Clone(val)})
		}
	}
	return ntlmChallenge{
		flags:           flags,
		serverChallenge: bytes.Clone(srvChal),
		targetInfo:      targetInfo,
	}, nil
}

func ntowfv2(password, user, domain string) []byte {
	ntHash := md4Sum(encodeUTF16LE(password))
	return hmacMD5(ntHash, encodeUTF16LE(strings.ToUpper(user)+domain))
}

func ntlmV2Response(responseKey, serverChallenge, clientChallenge, timeBytes, serverName []byte) (proof, response []byte) {
	temp := make([]byte, 0, 28+len(serverName)+4)
	temp = append(temp, 0x01, 0x01, 0, 0, 0, 0, 0, 0)
	temp = append(temp, timeBytes...)
	temp = append(temp, clientChallenge...)
	temp = append(temp, 0, 0, 0, 0)
	temp = append(temp, serverName...)
	temp = append(temp, 0, 0, 0, 0)
	proof = hmacMD5(responseKey, serverChallenge, temp)
	response = make([]byte, 0, len(proof)+len(temp))
	response = append(response, proof...)
	response = append(response, temp...)
	return proof, response
}

func ntlmLMv2Response(responseKey, serverChallenge, clientChallenge []byte) []byte {
	h := hmacMD5(responseKey, serverChallenge, clientChallenge)
	out := make([]byte, 0, len(h)+len(clientChallenge))
	out = append(out, h...)
	out = append(out, clientChallenge...)
	return out
}

func windowsFileTime(t time.Time) uint64 {
	// Windows FILETIME: 100-nanosecond intervals since 1601-01-01.
	const epochDiff = 11644473600
	sec := t.Unix() + epochDiff
	if sec < 0 {
		return 0
	}
	return uint64(sec)*10_000_000 + uint64(t.Nanosecond()/100)
}

func (n *ntlmClient) authenticate(challengeMsg, channelBindings []byte, targetName string) ([]byte, error) {
	n.challengeMsg = bytes.Clone(challengeMsg)
	chal, err := parseNTLMChallenge(challengeMsg)
	if err != nil {
		return nil, err
	}
	n.negotiatedFlags = chal.flags
	if chal.flags&(ntlmFlagExtendedSessionSecurity|ntlmFlagNTLM) == 0 {
		return nil, errUnsupported("server NTLM does not offer NTLMv2")
	}

	for _, pair := range chal.targetInfo {
		switch id := ntlmAVPairID(pair.id); id {
		case avNBComputerName, avNBDomainName, avDNSComputerName, avDNSDomainName:
			n.serverNames[id] = decodeUTF16LE(pair.value)
		}
	}

	var timestamp []byte
	var pairs []ntlmAVPair
	var avFlagsVal uint32
	for _, pair := range chal.targetInfo {
		switch ntlmAVPairID(pair.id) {
		case avTimestamp:
			timestamp = pair.value
			pairs = append(pairs, pair)
		case avFlags:
			if len(pair.value) == 4 {
				avFlagsVal = binary.LittleEndian.Uint32(pair.value)
			}
		case avChannelBindings, avTargetName:
			// Replaced below.
		default:
			pairs = append(pairs, pair)
		}
	}

	sendsMIC := timestamp != nil
	if sendsMIC {
		avFlagsVal |= 0x00000002
	}
	if avFlagsVal != 0 {
		var b [4]byte
		binary.LittleEndian.PutUint32(b[:], avFlagsVal)
		pairs = append(pairs, ntlmAVPair{id: uint16(avFlags), value: b[:]})
	}
	cb := channelBindings
	if len(cb) == 0 {
		cb = make([]byte, 16)
	}
	pairs = append(pairs, ntlmAVPair{id: uint16(avChannelBindings), value: cb})
	if targetName != "" {
		pairs = append(pairs, ntlmAVPair{id: uint16(avTargetName), value: encodeUTF16LE(targetName)})
	}

	srvName := newWireWriter(256)
	for _, p := range pairs {
		srvName.u16le(p.id)
		srvName.u16le(uint16(len(p.value)))
		srvName.bytes(p.value)
	}
	srvName.u32le(0) // MsvAvEOL

	timeBytes := timestamp
	if timeBytes == nil {
		ft := windowsFileTime(time.Now())
		if n.fixedTimestamp != nil {
			ft = *n.fixedTimestamp
		}
		var b [8]byte
		binary.LittleEndian.PutUint64(b[:], ft)
		timeBytes = b[:]
	}

	clientChal := n.fixedClientChallenge
	if len(clientChal) == 0 {
		clientChal, err = randomBytes(8)
		if err != nil {
			return nil, err
		}
	}

	responseKey := ntowfv2(n.password, n.user, n.domain)
	ntProof, ntResponse := ntlmV2Response(responseKey, chal.serverChallenge, clientChal, timeBytes, srvName.data)
	var lmResponse []byte
	if sendsMIC {
		lmResponse = make([]byte, 24)
	} else {
		lmResponse = ntlmLMv2Response(responseKey, chal.serverChallenge, clientChal)
	}

	keyExchangeKey := hmacMD5(responseKey, ntProof)
	var exportedSessionKey, encryptedSessionKey []byte
	if chal.flags&ntlmFlagKeyExchange != 0 {
		exportedSessionKey = n.fixedSessionKey
		if len(exportedSessionKey) == 0 {
			exportedSessionKey, err = randomBytes(16)
			if err != nil {
				return nil, err
			}
		}
		rc4 := newRC4(keyExchangeKey)
		encryptedSessionKey = rc4.process(exportedSessionKey)
	} else {
		exportedSessionKey = keyExchangeKey
	}

	domainBytes := encodeUTF16LE(n.domain)
	userBytes := encodeUTF16LE(n.user)
	workstationBytes := encodeUTF16LE(n.workstation)

	const headerLen = 88
	var payload []byte
	w := newWireWriter(512)
	writeField := func(b []byte) {
		w.u16le(uint16(len(b)))
		w.u16le(uint16(len(b)))
		w.u32le(uint32(headerLen + len(payload)))
		payload = append(payload, b...)
	}

	w.bytes(ntlmSignature)
	w.u32le(3)
	writeField(lmResponse)
	writeField(ntResponse)
	writeField(domainBytes)
	writeField(userBytes)
	writeField(workstationBytes)
	writeField(encryptedSessionKey)
	w.u32le(uint32(chal.flags))
	w.bytes(ntlmVersion)
	micOffset := w.len()
	w.zeros(16)
	w.bytes(payload)
	authMsg := w.data

	if sendsMIC {
		mic := hmacMD5(exportedSessionKey, n.negotiateMsg, n.challengeMsg, authMsg)
		copy(authMsg[micOffset:micOffset+16], mic)
	}

	n.deriveKeys(exportedSessionKey, chal.flags)
	return authMsg, nil
}

func (n *ntlmClient) deriveKeys(sessionKey []byte, flags ntlmFlags) {
	n.negotiatedFlags = flags
	magic := func(s string) []byte { return append([]byte(s), 0) }
	n.clientSigningKey = md5Sum(sessionKey, magic("session key to client-to-server signing key magic constant"))
	n.serverSigningKey = md5Sum(sessionKey, magic("session key to server-to-client signing key magic constant"))

	var sealKey []byte
	switch {
	case flags&ntlmFlagKey128 != 0:
		sealKey = sessionKey
	case flags&ntlmFlagKey56 != 0:
		sealKey = sessionKey[:min(7, len(sessionKey))]
	default:
		sealKey = sessionKey[:min(5, len(sessionKey))]
	}
	n.clientSealing = newRC4(md5Sum(sealKey, magic("session key to client-to-server sealing key magic constant")))
	n.serverSealing = newRC4(md5Sum(sealKey, magic("session key to server-to-client sealing key magic constant")))
	n.clientSeq = 0
	n.serverSeq = 0
}

func (n *ntlmClient) seal(message []byte) ([]byte, error) {
	if n.clientSealing == nil {
		return nil, errMalformed("NTLM sealing before sign-in")
	}
	sealed := n.clientSealing.process(message)
	var seq [4]byte
	binary.LittleEndian.PutUint32(seq[:], n.clientSeq)
	checksum := hmacMD5(n.clientSigningKey, seq[:], message)[:8]
	if n.negotiatedFlags&ntlmFlagKeyExchange != 0 {
		checksum = n.clientSealing.process(checksum)
	}
	n.clientSeq++

	out := make([]byte, 0, 16+len(sealed))
	out = append(out, 1, 0, 0, 0)
	out = append(out, checksum...)
	out = append(out, seq[:]...)
	out = append(out, sealed...)
	return out, nil
}

func (n *ntlmClient) unseal(sealedMsg []byte) ([]byte, error) {
	if len(sealedMsg) < 16 || n.serverSealing == nil {
		return nil, errMalformed("sealed NTLM message is too short")
	}
	sig := sealedMsg[:16]
	msg := n.serverSealing.process(sealedMsg[16:])
	var seq [4]byte
	binary.LittleEndian.PutUint32(seq[:], n.serverSeq)
	checksum := hmacMD5(n.serverSigningKey, seq[:], msg)[:8]
	if n.negotiatedFlags&ntlmFlagKeyExchange != 0 {
		checksum = n.serverSealing.process(checksum)
	}
	expected := make([]byte, 0, 16)
	expected = append(expected, 1, 0, 0, 0)
	expected = append(expected, checksum...)
	expected = append(expected, seq[:]...)
	if !bytes.Equal(expected, sig) {
		return nil, ErrServerIdentityMismatch
	}
	n.serverSeq++
	return msg, nil
}
