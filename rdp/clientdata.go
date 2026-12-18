// SPDX-License-Identifier: GPL-2.0-or-later

package rdp

import (
	"math"
	"strings"
	"time"
)

type staticChannelDef struct {
	name    string
	options uint32
}

var (
	channelCliprdr = staticChannelDef{name: "cliprdr", options: 0xC0A00000}
	channelDrdynvc = staticChannelDef{name: "drdynvc", options: 0xC0800000}
)

const (
	// RNS_UD_CS_* early capability flags.
	earlyCapSupportErrInfo         uint16 = 0x0001
	earlyCapWant32BPPSession       uint16 = 0x0002
	earlyCapValidConnectionType    uint16 = 0x0020
	earlyCapSupportNetcharAutoDet  uint16 = 0x0080
	earlyCapSupportDynVCGFX        uint16 = 0x0100
	earlyCapSupportHeartbeatPDU    uint16 = 0x0400
	earlyCapSupportSkipChannelJoin uint16 = 0x0800

	clientEarlyCaps = earlyCapSupportErrInfo | earlyCapWant32BPPSession |
		earlyCapValidConnectionType | earlyCapSupportSkipChannelJoin

	// connectionType values of TS_UD_CS_CORE ([MS-RDPBCGR] 2.2.1.3.2).
	connectionTypeLAN        uint8 = 0x06
	connectionTypeAutoDetect uint8 = 0x07
)

// UsableSize clamps desktop dimensions to RDP's protocol limits: even width, 200..8192.
func UsableSize(w, h int) (int, int) {
	clamp := func(v int) int {
		if v < 200 {
			v = 200
		}
		if v > 8192 {
			v = 8192
		}
		return v &^ 1
	}
	return clamp(w), clamp(h)
}

// DeviceScaleFactor returns the nearest RDP deviceScaleFactor value (100, 140, or 180).
func DeviceScaleFactor(percent int) int {
	best := 100
	bestDiff := absInt(100 - percent)
	for _, cand := range []int{140, 180} {
		if d := absInt(cand - percent); d < bestDiff {
			best, bestDiff = cand, d
		}
	}
	return best
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func splitAccount(username string) (domain, user string) {
	trimmed := strings.TrimSpace(username)
	if d, u, ok := strings.Cut(trimmed, `\`); ok {
		return d, u
	}
	return "", trimmed
}

// clientDataBlocks builds the GCC client data. With msgChannel the client
// asks for the MCS message channel (CS_MCS_MSGCHANNEL, an Extended Client
// Data Block, so only for a server that sets EXTENDED_CLIENT_DATA_SUPPORTED)
// and, as the auto-detect and heartbeat PDUs travel on it, offers network
// auto-detection ([MS-RDPBCGR] 2.2.14) and the Heartbeat PDU (2.2.16).
// By default connectionType stays CONNECTION_TYPE_LAN (0x06) so servers that
// skip connect-time probing keep their LAN bandwidth baseline;
// cfg.autoDetectConnType opts into CONNECTION_TYPE_AUTODETECT (0x07).
func clientDataBlocks(cfg clientConfig, selected SecurityProtocol, channels []staticChannelDef, msgChannel bool) []byte {
	width, height := UsableSize(cfg.desktopWidth, cfg.desktopHeight)
	scale := min(500, max(100, cfg.desktopScaleFactor))
	devScale := cfg.deviceScaleFactor
	if devScale == 0 {
		devScale = DeviceScaleFactor(scale)
	}

	w := newWireWriter(512)

	// CS_CORE
	coreStart := w.len()
	w.u16le(0xC001)
	w.u16le(0)          // patched below
	w.u32le(0x0008000C) // RDP 10.2+ ([MS-RDPBCGR] 2.2.1.3.2)
	w.u16le(uint16(width))
	w.u16le(uint16(height))
	w.u16le(0xCA01) // RNS_UD_COLOR_8BPP (superseded below)
	w.u16le(0xAA03) // RNS_UD_SAS_DEL
	w.u32le(cfg.keyboardLayout)
	w.u32le(19041) // client build (Windows 10/11)
	name := cfg.clientName
	if len(name) > 15 {
		name = name[:15]
	}
	w.fixedUTF16LE(name, 32)
	w.u32le(4)  // IBM enhanced 101/102 keyboard
	w.u32le(0)  // keyboard subtype
	w.u32le(12) // function keys
	w.zeros(64) // IME file name
	w.u16le(0xCA01)
	w.u16le(1)
	w.u32le(0)
	w.u16le(24)     // high color depth; 32 via WANT_32BPP_SESSION
	w.u16le(0x000F) // 24, 16, 15, 32 bpp
	caps, connType := earlyCaps(), connectionTypeLAN
	if msgChannel {
		caps |= earlyCapSupportNetcharAutoDet | earlyCapSupportHeartbeatPDU
		if cfg.autoDetectConnType {
			connType = connectionTypeAutoDetect
		}
	}
	w.u16le(caps)
	w.zeros(64) // clientDigProductId
	w.u8(connType)
	w.u8(0)
	w.u32le(uint32(selected))
	mm := func(px int) uint32 {
		return uint32(math.Round(float64(px) * 25.4 / 96.0 * 100.0 / float64(scale)))
	}
	w.u32le(mm(width))
	w.u32le(mm(height))
	w.u16le(0) // landscape
	w.u32le(uint32(scale))
	w.u32le(uint32(devScale))
	w.patchU16le(coreStart+2, uint16(w.len()-coreStart))

	// CS_CLUSTER (redirection v4)
	w.u16le(0xC004)
	w.u16le(12)
	w.u32le(0x0000000D)
	w.u32le(0)

	// CS_SECURITY (TLS handles encryption)
	w.u16le(0xC002)
	w.u16le(12)
	w.u32le(0)
	w.u32le(0)

	// CS_NET
	if len(channels) > 0 {
		w.u16le(0xC003)
		w.u16le(uint16(8 + 12*len(channels)))
		w.u32le(uint32(len(channels)))
		for _, ch := range channels {
			var chName [8]byte
			copy(chName[:7], ch.name)
			w.bytes(chName[:])
			w.u32le(ch.options)
		}
	}

	// CS_MCS_MSGCHANNEL ([MS-RDPBCGR] 2.2.1.3.7)
	if msgChannel {
		w.u16le(0xC006)
		w.u16le(8)
		w.u32le(0) // flags: reserved
	}
	return w.data
}

const (
	infoMouse             uint32 = 0x00000001
	infoDisableCtrlAltDel uint32 = 0x00000002
	infoAutoLogon         uint32 = 0x00000008
	infoUnicode           uint32 = 0x00000010
	infoMaximizeShell     uint32 = 0x00000020
	infoLogonNotify       uint32 = 0x00000040
	infoEnableWindowsKey  uint32 = 0x00000100
	infoLogonErrors       uint32 = 0x00010000
	infoMouseHasWheel     uint32 = 0x00020000
	infoNoAudioPlayback   uint32 = 0x00080000

	perfEnableFontSmoothing      uint32 = 0x00000080
	perfEnableDesktopComposition uint32 = 0x00000100
)

func clientInfoPDU(cfg clientConfig, autoLogon bool) []byte {
	domain, user := splitAccount(cfg.username)
	flags := infoMouse | infoDisableCtrlAltDel | infoUnicode | infoMaximizeShell |
		infoLogonNotify | infoEnableWindowsKey | infoLogonErrors | infoMouseHasWheel |
		infoNoAudioPlayback
	if autoLogon && cfg.password != "" {
		flags |= infoAutoLogon
	}

	domBytes := encodeUTF16LE(domain)
	userBytes := encodeUTF16LE(user)
	var passBytes []byte
	if autoLogon {
		passBytes = encodeUTF16LE(cfg.password)
	}

	w := newWireWriter(512)
	// Basic security header: SEC_INFO_PKT
	w.u16le(0x0040)
	w.u16le(0)

	w.u32le(0) // codePage
	w.u32le(flags)
	w.u16le(uint16(len(domBytes)))
	w.u16le(uint16(len(userBytes)))
	w.u16le(uint16(len(passBytes)))
	w.u16le(0) // alternateShell
	w.u16le(0) // workingDir
	w.bytes(domBytes)
	w.u16le(0)
	w.bytes(userBytes)
	w.u16le(0)
	w.bytes(passBytes)
	w.u16le(0)
	w.u16le(0)
	w.u16le(0)

	// TS_EXTENDED_INFO_PACKET
	addr := encodeUTF16LEWithNull("0.0.0.0")
	w.u16le(0x0002) // AF_INET
	w.u16le(uint16(len(addr)))
	w.bytes(addr)

	dir := encodeUTF16LEWithNull(`C:\Windows\System32\mstscax.dll`)
	w.u16le(uint16(len(dir)))
	w.bytes(dir)

	w.bytes(timeZoneInfo(time.Now()))
	w.u32le(0) // clientSessionId
	w.u32le(perfEnableFontSmoothing | perfEnableDesktopComposition)
	w.u16le(0) // cbAutoReconnectLen
	return w.data
}

func timeZoneInfo(now time.Time) []byte {
	name, offsetSec := now.Zone()
	w := newWireWriter(172)
	// Windows bias is minutes west of UTC.
	w.i32le(int32(-offsetSec / 60))
	w.fixedUTF16LE(name, 64)
	w.zeros(16) // standardDate
	w.i32le(0)  // standardBias
	w.fixedUTF16LE(name, 64)
	w.zeros(16) // daylightDate
	w.i32le(0)  // daylightBias
	return w.data
}

// earlyCaps offers the graphics pipeline only where the channel is accepted
// (see dynamicChannels.receive): with a bulk decompressor and a video decoder.
func earlyCaps() uint16 {
	if newGFXDecompressor != nil && newGFXVideoDecoder != nil {
		return clientEarlyCaps | earlyCapSupportDynVCGFX
	}
	return clientEarlyCaps
}
