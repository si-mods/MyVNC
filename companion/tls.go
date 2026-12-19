// SPDX-License-Identifier: GPL-2.0-or-later

package companion

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"time"
)

// GenerateSelfSignedCert creates an ECDSA P-256 self-signed TLS 1.3 server
// certificate for hostName and returns it along with its SHA-256 fingerprint.
func GenerateSelfSignedCert(hostName string) (tls.Certificate, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("companion: generate ECDSA key: %w", err)
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("companion: generate cert serial: %w", err)
	}

	name := strings.Trim(strings.TrimSpace(hostName), "[]")
	cn := name
	if cn == "" {
		cn = "MyVNC Mac Companion"
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if ip := net.ParseIP(name); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else if name != "" {
		tmpl.DNSNames = []string{name}
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("companion: create certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("companion: parse generated certificate: %w", err)
	}
	cert := tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  key,
		Leaf:        leaf,
	}
	return cert, CertFingerprint(leaf), nil
}

// CertFingerprint returns the SHA-256 fingerprint of cert as uppercase
// colon-separated hexadecimal bytes (matching viewer.CertFingerprint).
func CertFingerprint(cert *x509.Certificate) string {
	if cert == nil {
		return ""
	}
	h := sha256.Sum256(cert.Raw)
	b := make([]byte, 0, 3*len(h)-1)
	for i, x := range h {
		if i > 0 {
			b = append(b, ':')
		}
		b = hex.AppendEncode(b, []byte{x})
	}
	return strings.ToUpper(string(b))
}

// ClientTLSConfig builds a strict TLS 1.3 client configuration that runs
// certificate verification through verify for TOFU support. When verify is nil,
// standard x509 verification errors fail closed.
func ClientTLSConfig(serverName string, verify func(certs []*x509.Certificate, verr error) error) *tls.Config {
	host := strings.Trim(strings.TrimSpace(serverName), "[]")
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // Delegated to VerifyPeerCertificate so TOFU hooks run.
		ServerName:         sniHostName(host),
	}
	cfg.VerifyPeerCertificate = func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
		if len(rawCerts) == 0 {
			return errors.New("companion: server sent no certificate")
		}
		certs := make([]*x509.Certificate, 0, len(rawCerts))
		for _, raw := range rawCerts {
			c, err := x509.ParseCertificate(raw)
			if err != nil {
				return fmt.Errorf("companion: parse server certificate: %w", err)
			}
			certs = append(certs, c)
		}
		opts := x509.VerifyOptions{
			DNSName:       host,
			Intermediates: x509.NewCertPool(),
		}
		for _, ic := range certs[1:] {
			opts.Intermediates.AddCert(ic)
		}
		_, verr := certs[0].Verify(opts)
		if verify != nil {
			if err := verify(certs, verr); err != nil {
				return fmt.Errorf("%w: %w", ErrCertificateRejected, err)
			}
			return nil
		}
		if verr != nil {
			return fmt.Errorf("%w: %w", ErrCertificateRejected, verr)
		}
		return nil
	}
	return cfg
}

// ServerTLSConfig returns a strict TLS 1.3 server configuration presenting cert.
func ServerTLSConfig(cert tls.Certificate) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		MaxVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
	}
}

func sniHostName(host string) string {
	trimmed := strings.Trim(strings.TrimSpace(host), "[]")
	if trimmed == "" || net.ParseIP(trimmed) != nil {
		return ""
	}
	return trimmed
}

func hostFromAddr(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return strings.Trim(strings.TrimSpace(addr), "[]")
	}
	return strings.Trim(strings.TrimSpace(host), "[]")
}
