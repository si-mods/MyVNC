// SPDX-License-Identifier: GPL-2.0-or-later

package mcpserver

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/viewer"
)

// mdpPort is the Mac Companion's default TCP port.
const mdpPort = 5910

// mdpFPS is enough for screenshots, and spares the link and the decoder.
const mdpFPS = 30

// dialMDP connects to a Mac Companion host and starts the read loop. The
// host always makes a virtual display, w×h points at 1 pixel a point. code
// is the pairing code; it comes from the environment and is not logged.
func dialMDP(addr, code string, w, h uint16, trust func(*x509.Certificate) error, log *slog.Logger) (*conn, error) {
	if code == "" {
		return nil, errors.New("pairing_code_missing: set MYVNC_MCP_PAIRING_CODE to the code in MyVNC on the Mac, Settings -> Share This Mac")
	}
	ctx, cancel := context.WithCancel(context.Background())
	hs := time.AfterFunc(30*time.Second, cancel) // the handshake only, as dial
	defer hs.Stop()
	c := newConn()
	c.cancel, c.mdp = cancel, true
	var certErr error
	s, err := viewer.ConnectCompanionHeadless(ctx, addr, companion.Options{
		ClientName:    "MyVNC MCP",
		Token:         code,
		LogicalWidth:  w,
		LogicalHeight: h,
		ScaleMilli:    1000,
		MaxFPS:        mdpFPS,
		Logger:        log.With("addr", addr, "proto", "companion"),
		VerifyCertificate: func(certs []*x509.Certificate, verr error) error {
			if verr == nil {
				return nil
			}
			certErr = trust(certs[0])
			return certErr
		},
	}, mf.Auto, c.post, c.onFrame)
	if err != nil {
		cancel()
		switch {
		case certErr != nil:
			return nil, certErr
		case errors.Is(err, companion.ErrScreenLocked):
			return nil, fmt.Errorf("screen_locked: %w; unlock the Mac first, for example with protocol vnc", err)
		case errors.Is(err, companion.ErrAuthFailed):
			return nil, fmt.Errorf("auth_failed: %w; check MYVNC_MCP_PAIRING_CODE", err)
		}
		return nil, fmt.Errorf("connect_failed: %w", err)
	}
	c.name = s.CompanionHostName()
	c.run(s)
	return c, nil
}

// trustCert decides on a certificate the system does not trust, as a Mac
// Companion's self-signed one never is: it must be the one the user trusted
// for addr in the MyVNC window, or have the fingerprint pin. Nothing is
// remembered here.
func trustCert(known *viewer.KnownHosts, addr, pin string) func(*x509.Certificate) error {
	return func(cert *x509.Certificate) error {
		fp := viewer.CertFingerprint(cert.Raw)
		if pin != "" {
			if normFingerprint(pin) == normFingerprint(fp) {
				return nil
			}
			return fmt.Errorf("certificate_mismatch: %s has the certificate SHA-256 %s, not cert_sha256", addr, fp)
		}
		err := viewer.ErrUnknownHost
		if known != nil {
			err = known.CheckCert(addr, cert.Raw)
		}
		if errors.Is(err, viewer.ErrUnknownHost) {
			return fmt.Errorf("certificate_unknown: %s has the certificate SHA-256 %s, which was never trusted. "+
				"Connect once in the MyVNC window and trust it for good, or, once the user has confirmed the fingerprint, pass it as cert_sha256", addr, fp)
		}
		if err != nil {
			return fmt.Errorf("certificate_mismatch: %w", err)
		}
		return nil
	}
}

func normFingerprint(s string) string {
	return strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(s))
}
