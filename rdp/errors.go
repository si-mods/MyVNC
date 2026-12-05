// SPDX-License-Identifier: GPL-2.0-or-later

// Package rdp implements a pure-Go cross-platform Remote Desktop Protocol
// (MS-RDPBCGR, MS-CSSP, MS-NLMP, MS-RDPECLIP, MS-RDPEDYC, MS-RDPEDISP) client.
package rdp

import (
	"errors"
	"fmt"
)

// Sentinel errors returned by the RDP client.
var (
	ErrTruncated              = errors.New("rdp: truncated PDU")
	ErrMalformed              = errors.New("rdp: malformed PDU")
	ErrUnsupported            = errors.New("rdp: unsupported feature")
	ErrConnectionClosed       = errors.New("rdp: connection closed")
	ErrTimedOut               = errors.New("rdp: timed out")
	ErrTLSFailed              = errors.New("rdp: TLS failed")
	ErrCertificateRejected    = errors.New("rdp: server certificate rejected")
	ErrAuthenticationFailed   = errors.New("rdp: authentication failed")
	ErrAccessDenied           = errors.New("rdp: access denied")
	ErrServerIdentityMismatch = errors.New("rdp: server identity mismatch")
	ErrLicensingRequired      = errors.New("rdp: licensing required")
	ErrRedirected             = errors.New("rdp: server redirected")
	ErrNegotiationFailed      = errors.New("rdp: security negotiation failed")
	ErrEnded                  = errors.New("rdp: session ended")
)

// NegotiationFailure is a failure code from RDP_NEG_FAILURE ([MS-RDPBCGR] 2.2.1.2.2).
type NegotiationFailure uint32

const (
	NegUnknown                     NegotiationFailure = 0
	NegSSLRequired                 NegotiationFailure = 1
	NegSSLNotAllowed               NegotiationFailure = 2
	NegSSLCertNotOnServer          NegotiationFailure = 3
	NegInconsistentFlags           NegotiationFailure = 4
	NegHybridRequired              NegotiationFailure = 5
	NegSSLWithUserAuthRequired     NegotiationFailure = 6
)

func (f NegotiationFailure) String() string {
	switch f {
	case NegSSLRequired:
		return "SSL required by server"
	case NegSSLNotAllowed:
		return "SSL not allowed by server"
	case NegSSLCertNotOnServer:
		return "SSL certificate not on server"
	case NegInconsistentFlags:
		return "inconsistent flags"
	case NegHybridRequired:
		return "CredSSP (NLA) required by server"
	case NegSSLWithUserAuthRequired:
		return "SSL with user authentication required by server"
	default:
		return fmt.Sprintf("unknown (%d)", uint32(f))
	}
}

// NegotiationError reports that the server rejected all offered security protocols.
type NegotiationError struct {
	Reason NegotiationFailure
}

func (e *NegotiationError) Error() string {
	return fmt.Sprintf("rdp: security negotiation failed: %s", e.Reason)
}

func (e *NegotiationError) Unwrap() error { return ErrNegotiationFailed }

// AuthError reports that the server rejected the user's credentials.
type AuthError struct {
	Status    uint32
	HasStatus bool
}

func (e *AuthError) Error() string {
	if e.HasStatus {
		return fmt.Sprintf("rdp: authentication failed (NTSTATUS 0x%08x)", e.Status)
	}
	return "rdp: authentication failed"
}

func (e *AuthError) Unwrap() error { return ErrAuthenticationFailed }

// EndedError reports that the server ended the session with an ERRINFO code.
type EndedError struct {
	Reason uint32
}

func (e *EndedError) Error() string {
	return fmt.Sprintf("rdp: session ended by server (0x%08x)", e.Reason)
}

func (e *EndedError) Unwrap() error { return ErrEnded }

// IsCredentialProblem reports whether asking for credentials again may resolve err.
func IsCredentialProblem(err error) bool {
	return errors.Is(err, ErrAuthenticationFailed)
}

// Common NTSTATUS values returned in CredSSP TSRequest.errorCode.
const (
	NTStatusNoSuchUser               uint32 = 0xC0000064
	NTStatusWrongPassword            uint32 = 0xC000006A
	NTStatusLogonFailure             uint32 = 0xC000006D
	NTStatusAccountRestriction       uint32 = 0xC000006E
	NTStatusInvalidLogonHours        uint32 = 0xC000006F
	NTStatusInvalidWorkstation       uint32 = 0xC0000070
	NTStatusPasswordExpired          uint32 = 0xC0000071
	NTStatusAccountDisabled          uint32 = 0xC0000072
	NTStatusLogonTypeNotGranted      uint32 = 0xC000015B
	NTStatusTrustedRelationshipFail  uint32 = 0xC000018D
	NTStatusAccountExpired           uint32 = 0xC0000193
	NTStatusPasswordMustChange       uint32 = 0xC0000224
	NTStatusAccountLockedOut         uint32 = 0xC0000234
)

func errTruncated(what string) error   { return fmt.Errorf("%w: %s", ErrTruncated, what) }
func errMalformed(what string) error   { return fmt.Errorf("%w: %s", ErrMalformed, what) }
func errUnsupported(what string) error { return fmt.Errorf("%w: %s", ErrUnsupported, what) }
