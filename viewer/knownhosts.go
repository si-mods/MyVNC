// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// KnownHosts remembers the RSA-AES host keys and the X509 certificates
// the user trusted, trust on first use, in a JSON file of server address
// (certificates: "x509 " and the address) to SHA-256. It is safe for
// concurrent use.
type KnownHosts struct {
	Path string
	mu   sync.Mutex
}

// ErrUnknownHost is what Check returns for a server never seen before.
var ErrUnknownHost = errors.New("unknown host key")

// HostKeyMismatchError reports a server whose key changed.
type HostKeyMismatchError struct{ Addr, Fingerprint string }

func (e *HostKeyMismatchError) Error() string {
	return fmt.Sprintf("the host key of %s has changed (now %s); this may be an attack. "+
		"If the server was reinstalled, remove its entry from known_hosts.json", e.Addr, e.Fingerprint)
}

func keyHash(key []byte) string {
	h := sha256.Sum256(key)
	return hex.EncodeToString(h[:])
}

func (k *KnownHosts) load() (map[string]string, error) {
	m := map[string]string{}
	b, err := os.ReadFile(k.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", k.Path, err)
	}
	return m, nil
}

// Check returns nil for the key trusted for addr, ErrUnknownHost when
// addr has none, and a *HostKeyMismatchError for another key.
func (k *KnownHosts) Check(addr string, key []byte, fingerprint string) error {
	err := k.check(addr, keyHash(key))
	if errors.Is(err, errMismatch) {
		return &HostKeyMismatchError{addr, fingerprint}
	}
	return err
}

var errMismatch = errors.New("mismatch")

func (k *KnownHosts) check(entry, hash string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	m, err := k.load()
	if err != nil {
		return err
	}
	switch m[entry] {
	case hash:
		return nil
	case "":
		return ErrUnknownHost
	}
	return errMismatch
}

// Add trusts key for addr.
func (k *KnownHosts) Add(addr string, key []byte) error { return k.add(addr, keyHash(key)) }

func (k *KnownHosts) add(entry, hash string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	m, err := k.load()
	if err != nil {
		return err
	}
	m[entry] = hash
	return writeJSON(k.Path, m)
}

// CertMismatchError reports a server whose certificate changed.
type CertMismatchError struct{ Addr, Fingerprint string }

func (e *CertMismatchError) Error() string {
	return fmt.Sprintf("the certificate of %s has changed (now SHA-256 %s); this may be an attack. "+
		"If the server got a new certificate, remove its entry from known_hosts.json", e.Addr, e.Fingerprint)
}

// CheckCert returns nil for the certificate (DER) trusted for addr,
// ErrUnknownHost when addr has none, and a *CertMismatchError for
// another one.
func (k *KnownHosts) CheckCert(addr string, der []byte) error {
	err := k.check("x509 "+addr, keyHash(der))
	if errors.Is(err, errMismatch) {
		return &CertMismatchError{addr, CertFingerprint(der)}
	}
	return err
}

// AddCert trusts the certificate (DER) for addr.
func (k *KnownHosts) AddCert(addr string, der []byte) error {
	return k.add("x509 "+addr, keyHash(der))
}

// CertFingerprint is the SHA-256 of a certificate as colon-separated hex.
func CertFingerprint(der []byte) string {
	h := sha256.Sum256(der)
	b := make([]byte, 0, 3*len(h))
	for i, x := range h {
		if i > 0 {
			b = append(b, ':')
		}
		b = hex.AppendEncode(b, []byte{x})
	}
	return strings.ToUpper(string(b))
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
