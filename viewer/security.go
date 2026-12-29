// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"strconv"

	"github.com/si-mods/MyVNC/rfb"
)

// SecTypeName names a security type for people.
func SecTypeName(t uint32) string {
	if n, ok := secTypeNames[t]; ok {
		return n
	}
	return "security type " + strconv.FormatUint(uint64(t), 10)
}

var secTypeNames = map[uint32]string{
	rfb.SecTypeNone: "None", rfb.SecTypeVncAuth: "VNC auth", rfb.SecTypeRA2: "RSA-AES",
	rfb.SecTypeRA2ne: "RSA-AES (unencrypted)", rfb.SecTypeDH: "ARD DH", rfb.SecTypeMSLogonII: "MS Logon II",
	rfb.SecTypeRA256: "RSA-AES-256", rfb.SecTypeRAne256: "RSA-AES-256 (unencrypted)",
	rfb.SecTypePlain: "Plain", rfb.SecTypeX509None: "X509", rfb.SecTypeX509Vnc: "X509 + VNC auth",
	rfb.SecTypeX509Plain: "X509 + Plain",
}

// Security levels of SecurityLevel.
const (
	LevelSecure      = "Encrypted and authenticated"
	LevelEncrypted   = "Encrypted only"
	LevelUnencrypted = "Unencrypted"
)

// SecurityLevel says how well a session is protected: TLS and RSA-AES
// authenticate the server (by certificate or remembered key) and encrypt
// everything; ARD session encryption follows an anonymous Diffie-Hellman
// that a man in the middle can intercept.
func SecurityLevel(secType uint32, encrypted bool) string {
	switch {
	case !encrypted:
		return LevelUnencrypted
	case secType == rfb.SecTypeDH:
		return LevelEncrypted
	}
	return LevelSecure
}

// SecTypesSecure is the allow-list of Config.SecureOnly: no None,
// VNC auth, Plain outside TLS, MS Logon II or RSA-AES without encryption.
// ARD DH stays, as macOS needs it; it protects the credentials and key
// events, and the session when ARD encryption is negotiated.
var SecTypesSecure = []uint32{
	rfb.SecTypeRA256, rfb.SecTypeRA2, rfb.SecTypeX509Vnc, rfb.SecTypeX509Plain,
	rfb.SecTypeX509None, rfb.SecTypeDH,
}

// The values of Computer.Auth: how a computer authenticates.
const (
	// AuthAuto follows the server's advertised order. A Mac advertises
	// ARD first and its VNC password last, so it picks ARD.
	AuthAuto = ""
	// AuthARD is Apple's Remote Management DH exchange, which asks for
	// the Mac's account name and password.
	AuthARD = "ard"
	// AuthVNC is the classic VNC password, which asks for a password
	// only.
	AuthVNC = "vnc"
)

// AuthSecTypes is the security allow-list auth pins; nil for AuthAuto,
// which lets the server's order decide.
func AuthSecTypes(auth string) []uint32 {
	switch auth {
	case AuthARD:
		return []uint32{rfb.SecTypeDH}
	case AuthVNC:
		return []uint32{rfb.SecTypeVncAuth}
	}
	return nil
}

// NeedsUsername reports whether secType authenticates an account, not
// just a password: ARD DH, Apple's Mac authentication, MS Logon II and
// Plain all reject a login without the account name, unlike VncAuth.
func NeedsUsername(secType uint32) bool {
	switch secType {
	case rfb.SecTypeDH, rfb.SecTypeMacAuth, rfb.SecTypeMSLogonII,
		rfb.SecTypePlain, rfb.SecTypeX509Plain:
		return true
	}
	return false
}

// PasswordUnprotected reports whether a password given for secType
// travels in clear text or opens a session anyone on the path can read:
// what the user is warned about.
func PasswordUnprotected(secType uint32) bool {
	switch secType {
	case rfb.SecTypeVncAuth, rfb.SecTypePlain, rfb.SecTypeMSLogonII, rfb.SecTypeRA2ne, rfb.SecTypeRAne256:
		return true
	}
	return false
}
