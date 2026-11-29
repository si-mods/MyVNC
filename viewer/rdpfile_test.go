// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"encoding/binary"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func encodeUTF16(s string, order binary.ByteOrder, bom bool) []byte {
	u := utf16.Encode([]rune(s))
	out := make([]byte, 0, len(u)*2+2)
	if bom {
		if order == binary.LittleEndian {
			out = append(out, 0xFF, 0xFE)
		} else {
			out = append(out, 0xFE, 0xFF)
		}
	}
	var buf [2]byte
	for _, c := range u {
		order.PutUint16(buf[:], c)
		out = append(out, buf[:]...)
	}
	return out
}

func TestDecodeRDPText(t *testing.T) {
	sample := "full address:s:192.0.2.20\r\nusername:s:yibo\r\n"
	cases := []struct {
		name string
		in   []byte
	}{
		{"utf8", []byte(sample)},
		{"utf8-bom", append([]byte{0xEF, 0xBB, 0xBF}, []byte(sample)...)},
		{"utf16le-bom", encodeUTF16(sample, binary.LittleEndian, true)},
		{"utf16be-bom", encodeUTF16(sample, binary.BigEndian, true)},
		{"utf16le-no-bom", encodeUTF16(sample, binary.LittleEndian, false)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DecodeRDPText(tc.in); got != sample {
				t.Errorf("got %q, want %q", got, sample)
			}
		})
	}
}

func TestParseRDPFile(t *testing.T) {
	raw := strings.Join([]string{
		"full address:s:192.0.2.20:3399",
		"server port:i:3389",
		"username:s:jdoe",
		"domain:s:CORP",
		"desktopwidth:i:1921",
		"desktopheight:i:1080",
		"desktopscalefactor:i:150",
		"dynamic resolution:i:0",
		"smart sizing:i:1",
		"password 51:b:01020304",
		"signature:s:AQAB...",
	}, "\r\n")

	f, err := ParseRDPFile(encodeUTF16(raw, binary.LittleEndian, true))
	if err != nil {
		t.Fatalf("ParseRDPFile: %v", err)
	}
	if f.Host != "192.0.2.20" || f.Port != 3399 {
		t.Errorf("host/port = %s:%d, want 192.0.2.20:3399", f.Host, f.Port)
	}
	if f.ServerURL() != "rdp://192.0.2.20:3399" {
		t.Errorf("ServerURL = %q", f.ServerURL())
	}
	if f.Username != `CORP\jdoe` {
		t.Errorf("Username = %q, want CORP\\jdoe", f.Username)
	}
	if f.Width != 1920 || f.Height != 1080 || f.Scale != 150 {
		t.Errorf("display = %dx%d @%d%%, want 1920x1080 @150%%", f.Width, f.Height, f.Scale)
	}
	if !f.HasSignature {
		t.Error("HasSignature = false, want true")
	}
}

func TestParseRDPFileServerPortAndIPv6(t *testing.T) {
	raw := "full address:s:[2001:db8::1]\r\nserver port:i:0x0d3e\r\nusername:s:user@example.com\r\ndomain:s:IGNORED\r\n"
	f, err := ParseRDPFile([]byte(raw))
	if err != nil {
		t.Fatalf("ParseRDPFile: %v", err)
	}
	if f.Host != "2001:db8::1" || f.Port != 0x0d3e {
		t.Errorf("host/port = %s:%d", f.Host, f.Port)
	}
	if f.ServerURL() != "rdp://[2001:db8::1]:3390" {
		t.Errorf("ServerURL = %q", f.ServerURL())
	}
	if f.Username != "user@example.com" {
		t.Errorf("UPN username should not be prefixed with domain, got %q", f.Username)
	}
}

func TestParseRDPFileErrors(t *testing.T) {
	for _, raw := range []string{
		"",
		"username:s:yibo\r\n",
		"full address:s:192.0.2.20:99999\r\n",
		"full address:s:bad host\r\n",
	} {
		if _, err := ParseRDPFile([]byte(raw)); err == nil {
			t.Errorf("expected error for %q", raw)
		}
	}
}

func TestConfigImportRDPAndFormatRoundTrip(t *testing.T) {
	last := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	cfg := Config{
		Computers: map[string]Computer{
			"rdp://192.0.2.20": {Name: "Existing PC", Last: last, LocalScale: true},
		},
	}

	raw := "full address:s:192.0.2.20\r\nusername:s:CONTOSO\\alice\r\ndesktopwidth:i:1600\r\ndesktopheight:i:900\r\ndesktopscalefactor:i:125\r\ndynamic resolution:i:0\r\n"
	server, err := cfg.ImportRDP([]byte(raw), "office.rdp")
	if err != nil {
		t.Fatalf("ImportRDP: %v", err)
	}
	if server != "rdp://192.0.2.20" {
		t.Fatalf("server = %q", server)
	}
	got := cfg.Computers[server]
	if got.Name != "Existing PC" || !got.Last.Equal(last) || !got.LocalScale {
		t.Errorf("existing metadata lost: %+v", got)
	}
	if got.Username != `CONTOSO\alice` || got.Width != 1600 || got.Height != 900 || got.Scale != 125 {
		t.Errorf("imported fields = %+v", got)
	}

	out, err := FormatRDPFile(server, got)
	if err != nil {
		t.Fatalf("FormatRDPFile: %v", err)
	}
	if !strings.Contains(out, "\r\n") || strings.Contains(strings.ToLower(out), "password") {
		t.Errorf("unexpected format output: %q", out)
	}
	if !strings.Contains(out, "domain:s:CONTOSO\r\n") {
		t.Errorf("missing domain line in %q", out)
	}

	parsed, err := ParseRDPFile([]byte(out))
	if err != nil {
		t.Fatalf("re-parse: %v", err)
	}
	if parsed.Host != "192.0.2.20" || parsed.Port != DefaultRDPPort || parsed.Username != `CONTOSO\alice` || parsed.Width != 1600 || parsed.Height != 900 || parsed.Scale != 125 {
		t.Errorf("round-trip mismatch: %+v", parsed)
	}
}

func TestFormatRDPFileSanitizesAndRejectsNonRDP(t *testing.T) {
	if _, err := FormatRDPFile("192.0.2.20:0", Computer{}); err == nil {
		t.Error("expected error for non-RDP server")
	}
	out, err := FormatRDPFile("rdp://192.0.2.20", Computer{Username: "alice\r\nevil:s:1"})
	if err != nil {
		t.Fatalf("FormatRDPFile: %v", err)
	}
	if strings.Contains(out, "\r\nevil:s:1") {
		t.Errorf("line injection not stripped: %q", out)
	}
	if !strings.Contains(out, "dynamic resolution:i:1\r\n") {
		t.Errorf("expected dynamic resolution for follow-window config: %q", out)
	}
}

func TestRDPDefaultFilenameAndPathDetection(t *testing.T) {
	if got := RDPDefaultFilename("rdp://192.0.2.20", Computer{Name: "Office: PC/1"}); got != "Office- PC-1.rdp" {
		t.Errorf("filename = %q", got)
	}
	if got := RDPDefaultFilename("rdp://192.0.2.20", Computer{}); got != "192.0.2.20.rdp" {
		t.Errorf("fallback filename = %q", got)
	}
	if !IsRDPFilePath("office.rdp") || !IsRDPFilePath(`C:\tmp\OFFICE.RDP`) {
		t.Error("IsRDPFilePath failed for .rdp paths")
	}
	if IsRDPFilePath("rdp://192.0.2.20") || IsRDPFilePath("mac.tigervnc") {
		t.Error("IsRDPFilePath false positive")
	}
}
