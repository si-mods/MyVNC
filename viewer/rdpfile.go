// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf16"
)

// DefaultRDPPort is the standard Remote Desktop Protocol TCP port.
const DefaultRDPPort = 3389

const (
	minRDPDim   = 200
	maxRDPDim   = 8192
	minRDPScale = 100
	maxRDPScale = 300
)

// RDPFile holds the fields of a Microsoft .rdp file that MyVNC understands.
// Passwords and signatures are never read into RDPFile or written by
// FormatRDPFile.
type RDPFile struct {
	Host              string
	Port              int
	Username          string
	Width             int
	Height            int
	Scale             int
	DynamicResolution *bool
}

// DecodeRDPText decodes UTF-8 (with or without BOM) and UTF-16LE/BE (with BOM,
// or BOM-less UTF-16LE detected heuristically) .rdp file bytes into UTF-8 text.
func DecodeRDPText(data []byte) string {
	if len(data) >= 2 {
		if data[0] == 0xFF && data[1] == 0xFE {
			return decodeUTF16(data[2:], binary.LittleEndian)
		}
		if data[0] == 0xFE && data[1] == 0xFF {
			return decodeUTF16(data[2:], binary.BigEndian)
		}
	}
	if len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF {
		return string(data[3:])
	}
	if len(data) >= 4 && len(data)%2 == 0 && data[0] != 0 && data[1] == 0 {
		pairs := min(32, len(data)/2)
		nulOdd := 0
		for i := range pairs {
			if data[i*2+1] == 0 {
				nulOdd++
			}
		}
		if nulOdd*4 >= pairs*3 {
			return decodeUTF16(data, binary.LittleEndian)
		}
	}
	return string(data)
}

func decodeUTF16(b []byte, order binary.ByteOrder) string {
	n := len(b) / 2
	u := make([]uint16, n)
	for i := range n {
		u[i] = order.Uint16(b[i*2:])
	}
	return string(utf16.Decode(u))
}

// ParseRDPFile parses a Microsoft .rdp file's bytes into an RDPFile.
// It validates the resulting host and port through ParseURL.
func ParseRDPFile(data []byte) (RDPFile, error) {
	text := DecodeRDPText(data)
	var (
		fullAddr string
		portProp int
		hasPort  bool
		rawUser  string
		domain   string
		res      RDPFile
	)

	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		typ, val, ok := strings.Cut(rest, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		typ = strings.ToLower(strings.TrimSpace(typ))
		val = strings.TrimSpace(val)

		switch key {
		case "full address":
			if typ == "s" && val != "" {
				fullAddr = val
			}
		case "server port":
			if typ == "i" {
				if p, ok := parseRDPInt(val); ok && p >= 1 && p <= 65535 {
					portProp, hasPort = p, true
				}
			}
		case "username":
			if typ == "s" && val != "" {
				rawUser = val
			}
		case "domain":
			if typ == "s" && val != "" {
				domain = val
			}
		case "desktopwidth":
			if typ == "i" {
				if w, ok := parseRDPInt(val); ok && validRDPDim(w) {
					res.Width = w &^ 1
				}
			}
		case "desktopheight":
			if typ == "i" {
				if h, ok := parseRDPInt(val); ok && validRDPDim(h) {
					res.Height = h
				}
			}
		case "desktopscalefactor":
			if typ == "i" {
				if s, ok := parseRDPInt(val); ok && validRDPScale(s) {
					res.Scale = s
				}
			}
		case "dynamic resolution":
			if typ == "i" {
				if b, ok := parseRDPBool(val); ok {
					res.DynamicResolution = &b
				}
			}
		}
	}

	if fullAddr == "" {
		return RDPFile{}, errors.New("rdp file has no full address")
	}

	host, port, explicitPort, err := splitRDPAddress(fullAddr)
	if err != nil {
		return RDPFile{}, err
	}
	if !explicitPort && hasPort {
		port = portProp
	}
	res.Host = host
	res.Port = port

	if _, err := ParseURL(res.ServerURL()); err != nil {
		return RDPFile{}, err
	}

	res.Username = combineRDPUsername(rawUser, domain)
	return res, nil
}

// ServerURL returns the MyVNC rdp:// URL for f.
func (f RDPFile) ServerURL() string {
	host := formatRDPHost(f.Host)
	if f.Port == 0 || f.Port == DefaultRDPPort {
		return "rdp://" + host
	}
	return fmt.Sprintf("rdp://%s:%d", host, f.Port)
}

// ApplyComputer merges f onto existing without dropping unrelated metadata.
// fallbackName is used only when existing.Name is empty (for example, the
// imported .rdp file's base name).
func (f RDPFile) ApplyComputer(existing Computer, fallbackName string) Computer {
	c := existing
	if c.Name == "" {
		name := strings.TrimSpace(trimRDPExt(fallbackName))
		if name != "" {
			c.Name = name
		} else {
			c.Name = f.Host
		}
	}
	if f.Username != "" {
		c.Username = f.Username
	}
	if f.DynamicResolution != nil && *f.DynamicResolution {
		c.Width, c.Height = 0, 0
	} else if validRDPSize(f.Width, f.Height) {
		c.Width, c.Height = f.Width&^1, f.Height
	}
	if validRDPScale(f.Scale) {
		c.Scale = f.Scale
	}
	return c
}

// ApplyRDP merges a parsed RDPFile into cfg, adds or promotes the server in
// cfg.Servers, and returns its rdp:// URL.
func (cfg *Config) ApplyRDP(f RDPFile, fallbackName string) string {
	server := f.ServerURL()
	if cfg.Computers == nil {
		cfg.Computers = map[string]Computer{}
	}
	cfg.Computers[server] = f.ApplyComputer(cfg.Computers[server], fallbackName)
	cfg.AddServer(server)
	return server
}

// ImportRDP parses .rdp bytes and applies them to cfg, returning the rdp:// URL.
func (cfg *Config) ImportRDP(data []byte, filename string) (string, error) {
	f, err := ParseRDPFile(data)
	if err != nil {
		return "", err
	}
	return cfg.ApplyRDP(f, filename), nil
}

// FormatRDPFile formats an rdp:// server and its Computer settings as a
// standard CRLF-delimited Microsoft .rdp file. It never writes passwords.
func FormatRDPFile(server string, c Computer) (string, error) {
	t, err := ParseURL(server)
	if err != nil {
		return "", err
	}
	if t.Scheme != SchemeRDP {
		return "", fmt.Errorf("not an rdp address: %q", server)
	}
	addr := formatRDPHost(sanitizeRDPLine(t.Host))
	if t.Port != DefaultRDPPort {
		addr = fmt.Sprintf("%s:%d", addr, t.Port)
	}

	lines := []string{
		"full address:s:" + addr,
		fmt.Sprintf("server port:i:%d", t.Port),
		"prompt for credentials:i:1",
		"use redirection server name:i:1",
		"screen mode id:i:2",
	}

	user := sanitizeRDPLine(c.Username)
	if user != "" {
		lines = append(lines, "username:s:"+user)
		if domain, _, ok := strings.Cut(user, `\`); ok && domain != "" {
			lines = append(lines, "domain:s:"+domain)
		}
	}

	if validRDPSize(c.Width, c.Height) {
		lines = append(lines,
			fmt.Sprintf("desktopwidth:i:%d", c.Width&^1),
			fmt.Sprintf("desktopheight:i:%d", c.Height),
			"dynamic resolution:i:0",
			"smart sizing:i:1",
		)
	} else {
		lines = append(lines,
			"dynamic resolution:i:1",
			"smart sizing:i:0",
		)
	}

	if validRDPScale(c.Scale) {
		lines = append(lines, fmt.Sprintf("desktopscalefactor:i:%d", c.Scale))
	}

	return strings.Join(lines, "\r\n") + "\r\n", nil
}

// RDPDefaultFilename returns a safe default .rdp filename for server and c.
func RDPDefaultFilename(server string, c Computer) string {
	base := strings.TrimSpace(c.DisplayName())
	if base == "" {
		if t, err := ParseURL(server); err == nil {
			base = t.Host
		} else {
			base = "MyVNC"
		}
	}
	var b strings.Builder
	for _, r := range base {
		switch r {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			b.WriteByte('-')
		default:
			if r >= 0x20 {
				b.WriteRune(r)
			}
		}
	}
	name := strings.Trim(strings.TrimSpace(b.String()), ".")
	if strings.EqualFold(filepath.Ext(name), ".rdp") {
		name = strings.Trim(strings.TrimSpace(name[:len(name)-4]), ".")
	}
	if name == "" {
		name = "MyVNC"
	}
	return name + ".rdp"
}

// IsRDPFilePath reports whether arg looks like a local .rdp file path rather
// than a URL scheme.
func IsRDPFilePath(arg string) bool {
	if strings.Contains(arg, "://") {
		return false
	}
	return strings.EqualFold(filepath.Ext(strings.TrimSpace(arg)), ".rdp")
}

func validRDPDim(v int) bool {
	return v >= minRDPDim && v <= maxRDPDim
}

func validRDPSize(w, h int) bool {
	return validRDPDim(w) && validRDPDim(h)
}

func validRDPScale(s int) bool {
	return s >= minRDPScale && s <= maxRDPScale
}

func formatRDPHost(host string) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return "[" + host + "]"
	}
	return host
}

func parseRDPInt(s string) (int, bool) {
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		v, err := strconv.ParseInt(s[2:], 16, 64)
		return int(v), err == nil
	}
	v, err := strconv.Atoi(s)
	return v, err == nil
}

func parseRDPBool(s string) (bool, bool) {
	n, ok := parseRDPInt(s)
	if !ok {
		return false, false
	}
	return n != 0, true
}

func splitRDPAddress(addr string) (host string, port int, explicitPort bool, err error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", 0, false, errors.New("empty rdp address")
	}
	if strings.HasPrefix(addr, "[") {
		if h, p, err := net.SplitHostPort(addr); err == nil {
			n, perr := strconv.Atoi(p)
			if perr != nil || n < 1 || n > 65535 {
				return "", 0, false, fmt.Errorf("invalid port %q", p)
			}
			return h, n, true, nil
		}
		if strings.HasSuffix(addr, "]") {
			return strings.TrimSuffix(strings.TrimPrefix(addr, "["), "]"), DefaultRDPPort, false, nil
		}
		return "", 0, false, fmt.Errorf("invalid ipv6 address %q", addr)
	}
	if strings.Count(addr, ":") == 1 {
		h, p, err := net.SplitHostPort(addr)
		if err != nil {
			return "", 0, false, err
		}
		n, perr := strconv.Atoi(p)
		if perr != nil || n < 1 || n > 65535 {
			return "", 0, false, fmt.Errorf("invalid port %q", p)
		}
		return h, n, true, nil
	}
	return addr, DefaultRDPPort, false, nil
}

func combineRDPUsername(user, domain string) string {
	user = strings.TrimSpace(user)
	domain = strings.TrimSpace(domain)
	if user == "" {
		return ""
	}
	if domain != "" && !strings.ContainsAny(user, `\@`) {
		return domain + `\` + user
	}
	return user
}

func sanitizeRDPLine(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	s = strings.ReplaceAll(s, "\x00", "")
	return strings.TrimSpace(s)
}

func trimRDPExt(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	if base == "." || base == string(filepath.Separator) {
		return ""
	}
	if strings.EqualFold(filepath.Ext(base), ".rdp") {
		return base[:len(base)-4]
	}
	return base
}
