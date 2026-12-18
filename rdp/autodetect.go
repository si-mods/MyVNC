// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"fmt"
	"math"
	"sync"
	"time"
)

// Network characteristics auto-detection ([MS-RDPBCGR] 2.2.14) and the
// server heartbeat ([MS-RDPBCGR] 2.2.16), both on the MCS message channel.
// The server measures round-trip time and bandwidth during the Optional
// Connect-Time Auto-Detection phase of the connection sequence and then
// continuously, and uses the results to pick the frame rate and codec
// quality of the graphics it sends.

// Security header flags of the message channel PDUs ([MS-RDPBCGR] 2.2.8.1.1.2.1).
const (
	secEncrypt       uint16 = 0x0008
	secAutodetectReq uint16 = 0x1000
	secAutodetectRsp uint16 = 0x2000
	secHeartbeat     uint16 = 0x4000
)

// headerTypeId, requestType and responseType values of the auto-detect
// messages ([MS-RDPBCGR] 2.2.14.1, 2.2.14.2). The requestTypes 0x0114 and
// 0x0629 only travel in a UDP multitransport tunnel, which this client does
// not set up.
const (
	autoDetectRequest  uint8 = 0x00 // TYPE_ID_AUTODETECT_REQUEST
	autoDetectResponse uint8 = 0x01 // TYPE_ID_AUTODETECT_RESPONSE

	adRTTContinuous      uint16 = 0x0001 // RTT Measure Request after the connection sequence
	adRTTConnectTime     uint16 = 0x1001 // RTT Measure Request during it
	adBWStartContinuous  uint16 = 0x0014
	adBWStartConnectTime uint16 = 0x1014
	adBWPayload          uint16 = 0x0002 // connect-time only
	adBWStopConnectTime  uint16 = 0x002B // carries a payload
	adBWStopContinuous   uint16 = 0x0429
	adNetCharBaseAvg     uint16 = 0x0840 // baseRTT and averageRTT
	adNetCharBwAvg       uint16 = 0x0880 // bandwidth and averageRTT
	adNetCharAll         uint16 = 0x08C0 // baseRTT, bandwidth and averageRTT

	adRspRTT           uint16 = 0x0000
	adRspBWConnectTime uint16 = 0x0003
	adRspBWContinuous  uint16 = 0x000B
)

// AutoDetectStats reports the network auto-detection and heartbeat PDUs
// the server sent. The RTT and bandwidth fields are the server's last
// Network Characteristics Result; Has* tell which it carried.
type AutoDetectStats struct {
	RTTResponses     int64  // RTT Measure Requests answered
	BandwidthResults int64  // Bandwidth Measure Results sent
	LastTimeDeltaMs  uint32 // timeDelta of the last Bandwidth Measure Results
	LastByteCount    uint32 // byteCount of the last Bandwidth Measure Results

	NetCharResults int64 // Network Characteristics Results received
	HasBaseRTT     bool
	BaseRTTMs      uint32
	HasBandwidth   bool
	BandwidthKbps  uint32
	AverageRTTMs   uint32

	Heartbeats       int64
	HeartbeatPeriodS uint8 // seconds between heartbeats, from the last one
}

// autoDetect is the client's auto-detection state. The measurement fields
// belong to the goroutine that reads the connection; stats is also read by
// AutoDetectStats.
type autoDetect struct {
	measuring   bool
	connectTime bool
	start       time.Time // when the Bandwidth Measure Start was read
	bytes       uint64

	mu    sync.Mutex
	stats AutoDetectStats
}

// observe counts a PDU of size bytes read from the connection. During a
// continuous bandwidth measurement every PDU after the Bandwidth Measure
// Start counts, the Stop included: "the PDUs sent from server to client
// (between start and stop messages) replace the payload messages"
// ([MS-RDPBCGR] 2.2.14.2.2).
func (a *autoDetect) observe(size int) {
	if a.measuring && !a.connectTime {
		a.bytes += uint64(size)
	}
}

// stop ends the bandwidth measurement at at and returns timeDelta, in
// milliseconds, and byteCount; zero when none was started. A delta under
// half a millisecond reads 1, so the server's (byteCount * 8) / timeDelta
// stays defined.
func (a *autoDetect) stop(at time.Time) (timeDelta, byteCount uint32) {
	if !a.measuring {
		return 0, 0
	}
	a.measuring = false
	ms := int64((at.Sub(a.start) + time.Millisecond/2) / time.Millisecond)
	if ms < 1 && a.bytes > 0 {
		ms = 1
	}
	return uint32(min(max(ms, 0), math.MaxUint32)), uint32(min(a.bytes, math.MaxUint32))
}

func (a *autoDetect) update(f func(s *AutoDetectStats)) {
	a.mu.Lock()
	f(&a.stats)
	a.mu.Unlock()
}

// AutoDetectStats returns what the server's network auto-detection and
// heartbeat PDUs reported; safe to call from any goroutine.
func (c *Client) AutoDetectStats() AutoDetectStats {
	c.autoDetect.mu.Lock()
	defer c.autoDetect.mu.Unlock()
	return c.autoDetect.stats
}

// handleMessageChannel processes a PDU of the MCS message channel, which
// the read at at completed. Its security header tells what it carries
// ([MS-RDPBCGR] 2.2.14.3, 2.2.16.1); Initiate Multitransport Requests are
// ignored, as the client offers no multitransport.
func (c *Client) handleMessageChannel(data []byte, at time.Time) error {
	r := newWireReader(data)
	flags, err := r.u16le("message channel security flags")
	if err != nil {
		return err
	}
	if _, err := r.u16le("message channel security flagsHi"); err != nil {
		return err
	}
	switch {
	case flags&secEncrypt != 0:
		return errUnsupported("encrypted message channel PDU")
	case flags&secAutodetectReq != 0:
		return c.handleAutoDetect(r.rest(), at)
	case flags&secHeartbeat != 0:
		return c.handleHeartbeat(&r)
	}
	return nil
}

// handleAutoDetect answers an auto-detect request ([MS-RDPBCGR] 2.2.14.1)
// that the read at at completed. RTT Measure Requests and Bandwidth
// Measure Stops are answered at once, on the reading goroutine, so the
// server measures the network and not the client's decoding.
func (c *Client) handleAutoDetect(data []byte, at time.Time) error {
	r := newWireReader(data)
	hdrLen, err := r.u8("auto-detect headerLength")
	if err != nil {
		return err
	}
	typ, err := r.u8("auto-detect headerTypeId")
	if err != nil {
		return err
	}
	seq, err := r.u16le("auto-detect sequenceNumber")
	if err != nil {
		return err
	}
	reqType, err := r.u16le("auto-detect requestType")
	if err != nil {
		return err
	}
	if typ != autoDetectRequest {
		return errMalformed(fmt.Sprintf("auto-detect request headerTypeId 0x%02x", typ))
	}
	if hdrLen < 6 {
		return errMalformed(fmt.Sprintf("auto-detect headerLength %d", hdrLen))
	}
	a := &c.autoDetect
	switch reqType {
	case adRTTContinuous, adRTTConnectTime:
		if err := c.sendAutoDetect(autoDetectRTTResponse(seq)); err != nil {
			return err
		}
		a.update(func(s *AutoDetectStats) { s.RTTResponses++ })

	case adBWStartContinuous, adBWStartConnectTime:
		a.measuring, a.connectTime, a.start, a.bytes = true, reqType == adBWStartConnectTime, at, 0

	case adBWPayload:
		n, err := r.u16le("bandwidth payloadLength")
		if err != nil {
			return err
		}
		if err := r.skip(int(n), "bandwidth payload"); err != nil {
			return err
		}
		// byteCount is "the total data received in the Bandwidth Measure
		// Payload messages" ([MS-RDPBCGR] 2.2.14.2.2): the messages whole.
		if a.measuring && a.connectTime {
			a.bytes += uint64(hdrLen) + uint64(n)
		}

	case adBWStopConnectTime, adBWStopContinuous:
		rspType := adRspBWContinuous
		if reqType == adBWStopConnectTime {
			rspType = adRspBWConnectTime
			n, err := r.u16le("bandwidth stop payloadLength")
			if err != nil {
				return err
			}
			if err := r.skip(int(n), "bandwidth stop payload"); err != nil {
				return err
			}
			// The connect-time Stop carries measured data too.
			if a.measuring && a.connectTime {
				a.bytes += uint64(hdrLen) + uint64(n)
			}
		}
		delta, count := a.stop(at)
		if err := c.sendAutoDetect(autoDetectBandwidthResults(seq, rspType, delta, count)); err != nil {
			return err
		}
		a.update(func(s *AutoDetectStats) {
			s.BandwidthResults++
			s.LastTimeDeltaMs, s.LastByteCount = delta, count
		})
		if c.log != nil {
			c.log.Debug("rdp: bandwidth measured", "connectTime", reqType == adBWStopConnectTime,
				"timeDeltaMs", delta, "byteCount", count)
		}

	case adNetCharBaseAvg, adNetCharBwAvg, adNetCharAll:
		var base, bw uint32
		hasBase := reqType != adNetCharBwAvg
		hasBW := reqType != adNetCharBaseAvg
		if hasBase {
			if base, err = r.u32le("netchar baseRTT"); err != nil {
				return err
			}
		}
		if hasBW {
			if bw, err = r.u32le("netchar bandwidth"); err != nil {
				return err
			}
		}
		avg, err := r.u32le("netchar averageRTT")
		if err != nil {
			return err
		}
		a.update(func(s *AutoDetectStats) {
			s.NetCharResults++
			s.HasBaseRTT, s.HasBandwidth, s.AverageRTTMs = hasBase, hasBW, avg
			if hasBase {
				s.BaseRTTMs = base
			}
			if hasBW {
				s.BandwidthKbps = bw
			}
		})
		if c.log != nil {
			c.log.Debug("rdp: network characteristics", "baseRTTms", base, "bandwidthKbps", bw, "averageRTTms", avg)
		}

	default:
		if c.log != nil {
			c.log.Debug("rdp: ignored auto-detect request", "requestType", reqType)
		}
	}
	return nil
}

// handleHeartbeat records a Server Heartbeat PDU ([MS-RDPBCGR] 2.2.16.1);
// it needs no reply.
func (c *Client) handleHeartbeat(r *wireReader) error {
	if _, err := r.u8("heartbeat reserved"); err != nil {
		return err
	}
	period, err := r.u8("heartbeat period")
	if err != nil {
		return err
	}
	if err := r.skip(2, "heartbeat count1 and count2"); err != nil {
		return err
	}
	c.autoDetect.update(func(s *AutoDetectStats) {
		s.Heartbeats++
		s.HeartbeatPeriodS = period
	})
	return nil
}

// sendAutoDetect sends an Auto-Detect Response PDU ([MS-RDPBCGR] 2.2.14.4)
// on the message channel. Its security header is the only thing that tells
// the PDUs of that channel apart, so it is always there.
func (c *Client) sendAutoDetect(rsp []byte) error {
	w := newWireWriter(4 + len(rsp))
	w.u16le(secAutodetectRsp)
	w.u16le(0) // flagsHi
	w.bytes(rsp)
	return c.sendX224(mcsSendDataRequest(c.userChannel, c.msgChannel, w.data))
}

// autoDetectRTTResponse builds RDP_RTT_RESPONSE ([MS-RDPBCGR] 2.2.14.2.1).
func autoDetectRTTResponse(seq uint16) []byte {
	w := newWireWriter(6)
	w.u8(0x06)
	w.u8(autoDetectResponse)
	w.u16le(seq)
	w.u16le(adRspRTT)
	return w.data
}

// autoDetectBandwidthResults builds RDP_BW_RESULTS ([MS-RDPBCGR] 2.2.14.2.2).
func autoDetectBandwidthResults(seq, rspType uint16, timeDelta, byteCount uint32) []byte {
	w := newWireWriter(14)
	w.u8(0x0E)
	w.u8(autoDetectResponse)
	w.u16le(seq)
	w.u16le(rspType)
	w.u32le(timeDelta)
	w.u32le(byteCount)
	return w.data
}
