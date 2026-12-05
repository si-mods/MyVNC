// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"bytes"
	"fmt"
)

const mcsUserIDBase = 1001

func mcsConnectInitial(gccUserData []byte) []byte {
	params := func(vals ...int) []byte {
		items := make([][]byte, len(vals))
		for i, v := range vals {
			items[i] = asn1Integer(v)
		}
		return asn1Sequence(items...)
	}
	parts := [][]byte{
		asn1OctetString([]byte{0x01}),
		asn1OctetString([]byte{0x01}),
		asn1Boolean(true),
		params(34, 2, 0, 1, 0, 1, 65535, 2),
		params(1, 1, 1, 1, 0, 1, 1056, 2),
		params(65535, 64535, 65535, 1, 0, 1, 65535, 2),
		asn1OctetString(gccUserData),
	}
	var body []byte
	for _, p := range parts {
		body = append(body, p...)
	}
	return asn1Element(tagApplication(101), body)
}

func mcsConferenceCreateRequest(clientData []byte) []byte {
	var pdu []byte
	pdu = append(pdu, 0x00, 0x08)
	pdu = append(pdu, perNumericString("1", 1)...)
	pdu = append(pdu, 0x00) // padding
	pdu = append(pdu, 0x01) // one set of user data
	pdu = append(pdu, 0xC0) // value present, h221NonStandard
	pdu = append(pdu, perOctetString([]byte("Duca"), 4)...)
	pdu = append(pdu, perLength(len(clientData))...)
	pdu = append(pdu, clientData...)

	var out []byte
	out = append(out, 0x00)
	out = append(out, perObjectIdentifier(perT124Identifier)...)
	out = append(out, perLength(len(pdu))...)
	out = append(out, pdu...)
	return out
}

func parseMCSConnectResponse(data []byte) ([]byte, error) {
	resp, err := asn1Parse(data)
	if err != nil {
		return nil, err
	}
	if resp.tag != tagApplication(102) {
		return nil, errMalformed("server did not reply with MCS Connect Response")
	}
	fields, err := resp.children()
	if err != nil {
		return nil, err
	}
	if len(fields) < 4 {
		return nil, errTruncated("MCS Connect Response")
	}
	result, err := fields[0].integerValue()
	if err != nil {
		return nil, err
	}
	if result != 0 {
		return nil, errMalformed(fmt.Sprintf("server refused MCS connection (result %d)", result))
	}
	gcc, err := fields[3].octets()
	if err != nil {
		return nil, err
	}

	per := newPERReader(gcc)
	if _, err := per.choice(); err != nil {
		return nil, err
	}
	if err := per.objectIdentifier(perT124Identifier); err != nil {
		return nil, err
	}
	if _, err := per.length(); err != nil {
		return nil, err
	}
	if _, err := per.choice(); err != nil { // conferenceCreateResponse
		return nil, err
	}
	if _, err := per.integer16(1001); err != nil { // node
		return nil, err
	}
	if _, err := per.integer(); err != nil { // tag
		return nil, err
	}
	if _, err := per.enumerated(); err != nil { // result
		return nil, err
	}
	if _, err := per.numberOfSets(); err != nil {
		return nil, err
	}
	if _, err := per.choice(); err != nil {
		return nil, err
	}
	key, err := per.octetString(4)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(key, []byte("McDn")) {
		return nil, errMalformed("conference response is not from an RDP server")
	}
	length, err := per.length()
	if err != nil {
		return nil, err
	}
	blocks := per.rest()
	if len(blocks) < length {
		return nil, errTruncated("server conference data blocks")
	}
	return bytes.Clone(blocks[:length]), nil
}

var (
	mcsErectDomainRequest = []byte{0x04, 0x01, 0x00, 0x01, 0x00}
	mcsAttachUserRequest  = []byte{0x28}
)

func mcsChannelJoinRequest(user, channel uint16) []byte {
	out := make([]byte, 0, 5)
	out = append(out, 0x38)
	out = append(out, perInteger16(int(user), mcsUserIDBase)...)
	out = append(out, byte(channel>>8), byte(channel&0xFF))
	return out
}

func mcsSendDataRequest(user, channel uint16, payload []byte) []byte {
	plen := perLength(len(payload))
	out := make([]byte, 0, 6+len(plen)+len(payload))
	out = append(out, 0x64)
	out = append(out, perInteger16(int(user), mcsUserIDBase)...)
	out = append(out, byte(channel>>8), byte(channel&0xFF), 0x70)
	out = append(out, plen...)
	out = append(out, payload...)
	return out
}

type mcsDomainKind uint8

const (
	mcsAttachUserConfirm mcsDomainKind = iota
	mcsChannelJoinConfirm
	mcsSendDataIndication
	mcsDisconnectUltimatum
	mcsOther
)

type mcsDomainPDU struct {
	kind    mcsDomainKind
	result  int
	user    uint16
	hasUser bool
	channel uint16
	data    []byte
	reason  int
	pduType int
}

func parseMCSDomainPDU(data []byte) (mcsDomainPDU, error) {
	r := newWireReader(data)
	first, err := r.u8("MCS domain PDU")
	if err != nil {
		return mcsDomainPDU{}, err
	}
	pduType := int(first >> 2)
	switch pduType {
	case 11: // AttachUserConfirm
		res, err := r.u8("MCS attach result")
		if err != nil {
			return mcsDomainPDU{}, err
		}
		var user uint16
		hasUser := first&0x02 != 0
		if hasUser {
			u, err := r.u16be("MCS user id")
			if err != nil {
				return mcsDomainPDU{}, err
			}
			user = uint16(int(u) + mcsUserIDBase)
		}
		return mcsDomainPDU{kind: mcsAttachUserConfirm, result: int(res), user: user, hasUser: hasUser}, nil
	case 15: // ChannelJoinConfirm
		res, err := r.u8("MCS join result")
		if err != nil {
			return mcsDomainPDU{}, err
		}
		if _, err := r.u16be("MCS join initiator"); err != nil {
			return mcsDomainPDU{}, err
		}
		reqCh, err := r.u16be("MCS requested channel")
		if err != nil {
			return mcsDomainPDU{}, err
		}
		ch := reqCh
		if first&0x02 != 0 && r.remaining() >= 2 {
			ch, err = r.u16be("MCS joined channel")
			if err != nil {
				return mcsDomainPDU{}, err
			}
		}
		return mcsDomainPDU{kind: mcsChannelJoinConfirm, result: int(res), channel: ch}, nil
	case 26: // SendDataIndication
		if _, err := r.u16be("MCS initiator"); err != nil {
			return mcsDomainPDU{}, err
		}
		ch, err := r.u16be("MCS channel")
		if err != nil {
			return mcsDomainPDU{}, err
		}
		if _, err := r.u8("MCS priority"); err != nil {
			return mcsDomainPDU{}, err
		}
		lnByte, err := r.u8("MCS data length")
		if err != nil {
			return mcsDomainPDU{}, err
		}
		length := int(lnByte)
		if length&0x80 != 0 {
			lo, err := r.u8("MCS data length")
			if err != nil {
				return mcsDomainPDU{}, err
			}
			length = (length&0x7F)<<8 | int(lo)
		}
		payload, err := r.bytes(length, "MCS data payload")
		if err != nil {
			return mcsDomainPDU{}, err
		}
		return mcsDomainPDU{kind: mcsSendDataIndication, channel: ch, data: bytes.Clone(payload)}, nil
	case 8: // DisconnectProviderUltimatum
		var second byte
		if !r.isAtEnd() {
			second, err = r.u8("MCS disconnect reason")
			if err != nil {
				return mcsDomainPDU{}, err
			}
		}
		reason := int(first&0x01)<<1 | int(second>>7)
		return mcsDomainPDU{kind: mcsDisconnectUltimatum, reason: reason}, nil
	default:
		return mcsDomainPDU{kind: mcsOther, pduType: pduType}, nil
	}
}

type serverData struct {
	version              uint32
	earlyCapabilityFlags uint32
	encryptionMethod     uint32
	ioChannel            uint16
	channelIDs           []uint16
	messageChannel       uint16
	hasMessageChannel    bool
}

func (s serverData) skipsChannelJoin() bool {
	return s.earlyCapabilityFlags&0x08 != 0
}

func parseServerData(blocks []byte) (serverData, error) {
	sd := serverData{ioChannel: 1003}
	r := newWireReader(blocks)
	for r.remaining() >= 4 {
		typ, err := r.u16le("server data block type")
		if err != nil {
			return sd, err
		}
		length, err := r.u16le("server data block length")
		if err != nil {
			return sd, err
		}
		if length < 4 {
			return sd, errMalformed(fmt.Sprintf("server data block length %d < 4", length))
		}
		blk, err := r.sub(int(length)-4, "server data block")
		if err != nil {
			return sd, err
		}
		switch typ {
		case 0x0C01: // SC_CORE
			sd.version, err = blk.u32le("SC_CORE version")
			if err != nil {
				return sd, err
			}
			if blk.remaining() >= 4 {
				_, _ = blk.u32le("SC_CORE clientRequestedProtocols")
			}
			if blk.remaining() >= 4 {
				sd.earlyCapabilityFlags, _ = blk.u32le("SC_CORE earlyCapabilityFlags")
			}
		case 0x0C02: // SC_SECURITY
			sd.encryptionMethod, err = blk.u32le("SC_SECURITY encryptionMethod")
			if err != nil {
				return sd, err
			}
		case 0x0C03: // SC_NET
			sd.ioChannel, err = blk.u16le("SC_NET ioChannel")
			if err != nil {
				return sd, err
			}
			cnt, err := blk.u16le("SC_NET channelCount")
			if err != nil {
				return sd, err
			}
			for range cnt {
				id, err := blk.u16le("SC_NET channelID")
				if err != nil {
					return sd, err
				}
				sd.channelIDs = append(sd.channelIDs, id)
			}
		case 0x0C04: // SC_MCS_MSGCHANNEL
			ch, err := blk.u16le("SC_MCS_MSGCHANNEL")
			if err != nil {
				return sd, err
			}
			sd.messageChannel = ch
			sd.hasMessageChannel = true
		}
	}
	return sd, nil
}
