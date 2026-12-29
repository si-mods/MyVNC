// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/si-mods/MyVNC/internal/mf"
	"github.com/si-mods/MyVNC/rfb"
)

func TestKnownHosts(t *testing.T) {
	k := &KnownHosts{Path: filepath.Join(t.TempDir(), "known_hosts.json")}
	key, other := []byte("key one"), []byte("key two")
	if err := k.Check("h:5900", key, "fp"); !errors.Is(err, ErrUnknownHost) {
		t.Fatalf("first use: %v", err)
	}
	if err := k.Add("h:5900", key); err != nil {
		t.Fatal(err)
	}
	if err := k.Check("h:5900", key, "fp"); err != nil {
		t.Errorf("trusted key: %v", err)
	}
	var mm *HostKeyMismatchError
	if err := k.Check("h:5900", other, "fp2"); !errors.As(err, &mm) || mm.Fingerprint != "fp2" {
		t.Errorf("changed key: %v", err)
	}
	if err := k.Check("h:5901", key, "fp"); !errors.Is(err, ErrUnknownHost) {
		t.Errorf("other port: %v", err)
	}
	// A fresh store reads the file.
	if err := (&KnownHosts{Path: k.Path}).Check("h:5900", key, "fp"); err != nil {
		t.Errorf("reloaded: %v", err)
	}
}

func TestConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	c, err := LoadConfig(path)
	if err != nil || c.Encoding != "Auto" || !c.AutoSelect() || c.Quality != 8 || c.Compress != 2 || c.DecoderMode() != mf.Auto {
		t.Fatalf("defaults %+v, %v", c, err)
	}
	for _, s := range []string{"a", "b", "a"} {
		c.AddServer(s)
	}
	c.Encoding = "ZRLE"
	c.VideoDecoding = "GPU" // not a choice: Auto again
	if err := c.Save(path); err != nil {
		t.Fatal(err)
	}
	c, err = LoadConfig(path)
	if err != nil || !slices.Equal(c.Servers, []string{"a", "b"}) || c.Encoding != "ZRLE" || c.VideoDecoding != "Auto" {
		t.Errorf("loaded %+v, %v", c, err)
	}
	l := c.EncodingList()
	if l[0] != rfb.EncodingZRLE || l[2] != rfb.EncodingH264 || l[3] != rfb.EncodingTight || slices.Index(l[1:], rfb.EncodingZRLE) >= 0 ||
		l[len(l)-1] != rfb.PseudoEncodingQualityLevel0+8 {
		t.Errorf("encodings %v", l)
	}
}

func TestVideoMode(t *testing.T) {
	c := DefaultConfig()
	if c.VideoMode() != 0 {
		t.Errorf("default mode %d, want High Performance", c.VideoMode())
	}
	c.SetVideoMode(1)
	if c.HighPerformance || c.Encoding != "H.264" || c.VideoMode() != 1 {
		t.Errorf("direct H.264: hp %v encoding %q mode %d", c.HighPerformance, c.Encoding, c.VideoMode())
	}
	c.SetVideoMode(2)
	if c.HighPerformance || c.Encoding != "Tight" || c.VideoMode() != 2 {
		t.Errorf("legacy: hp %v encoding %q mode %d", c.HighPerformance, c.Encoding, c.VideoMode())
	}
	c.SetVideoMode(0)
	if !c.HighPerformance || c.Encoding != "Auto" || c.VideoMode() != 0 {
		t.Errorf("High Performance: hp %v encoding %q mode %d", c.HighPerformance, c.Encoding, c.VideoMode())
	}
}

func TestApplyProfile(t *testing.T) {
	for _, c := range []struct {
		profile                 string
		q, comp, fps, kbps, gop int
	}{
		{"LAN", 8, 2, 0, 0, 0},
		{"WAN", 6, 4, 30, 15000, 60},
		{"Mobile", 4, 6, 30, 8000, 120},
	} {
		cfg := DefaultConfig()
		cfg.ApplyProfile(c.profile)
		if cfg.Quality != c.q || cfg.Compress != c.comp ||
			cfg.MaxFPS != c.fps || cfg.MaxKbps != c.kbps || cfg.GOP != c.gop ||
			!cfg.HighPerformance || cfg.Encoding != "Auto" {
			t.Errorf("%s: %+v", c.profile, cfg)
		}
	}
}

// A file with settings that no longer exist loads with the others intact, and
// the next save leaves the old ones out.
func TestLoadConfigRemovedSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	old := `{"Profile":"Mobile","MacHostLidAwake":true,"MacHostEnabled":true,"Quality":6,"MaxKbps":15000}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.MacHostEnabled || got.Quality != 6 || got.MaxKbps != 15000 {
		t.Errorf("loaded %+v", got)
	}
	if err := got.Save(path); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"Profile"`, `"MacHostLidAwake"`} {
		if strings.Contains(string(b), key) {
			t.Errorf("%s is still saved", key)
		}
	}
}

// The display choices of a Remote Desktop computer are saved, and a
// computer with none keeps them out of the file.
func TestComputerDisplayRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	c := DefaultConfig()
	c.Computers = map[string]Computer{
		"rdp://pc": {Name: "pc", Width: 1920, Height: 1080, Scale: 150, LocalScale: true},
		"plain":    {Name: "plain"},
	}
	if err := c.Save(path); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Computers["rdp://pc"]; got.Width != 1920 || got.Height != 1080 || got.Scale != 150 || !got.LocalScale {
		t.Errorf("loaded %+v", got)
	}
	b, _ := json.Marshal(c.Computers["plain"])
	if strings.Contains(string(b), "Width") || strings.Contains(string(b), "Scale") {
		t.Errorf("plain computer saved as %s", b)
	}
}

func TestConfigWheelLinesClamp(t *testing.T) {
	for _, tc := range []struct {
		in, want int
	}{
		{-5, 0},
		{0, 0},
		{3, 3},
		{15, 15},
		{42, 15},
	} {
		path := filepath.Join(t.TempDir(), "config.json")
		c := DefaultConfig()
		c.WheelLines = tc.in
		if err := c.Save(path); err != nil {
			t.Fatal(err)
		}
		got, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig(%d): %v", tc.in, err)
		}
		if got.WheelLines != tc.want {
			t.Errorf("WheelLines(%d) = %d, want %d", tc.in, got.WheelLines, tc.want)
		}
	}
}

func TestConfigRenameServer(t *testing.T) {
	c := DefaultConfig()
	c.Servers = []string{"192.0.2.1", "ard://192.0.2.2", "rdp://192.0.2.3"}
	c.Computers = map[string]Computer{
		"192.0.2.1":       {Name: "one"},
		"ard://192.0.2.2": {Name: "mac", Alias: "Studio", Username: "jdoe"},
		"rdp://192.0.2.3": {Name: "win", Width: 1920, Height: 1080},
	}

	c.RenameServer("ard://192.0.2.2", "rdp://192.0.2.20:3399")
	wantServers := []string{"192.0.2.1", "rdp://192.0.2.20:3399", "rdp://192.0.2.3"}
	if !slices.Equal(c.Servers, wantServers) {
		t.Fatalf("Servers = %v, want %v", c.Servers, wantServers)
	}
	if _, ok := c.Computers["ard://192.0.2.2"]; ok {
		t.Errorf("old computer entry was not deleted")
	}
	got, ok := c.Computers["rdp://192.0.2.20:3399"]
	if !ok || got.Name != "mac" || got.Alias != "Studio" || got.Username != "jdoe" {
		t.Errorf("renamed computer = %+v (ok=%v)", got, ok)
	}

	// Same address is a no-op.
	c.RenameServer("192.0.2.1", "192.0.2.1")
	if !slices.Equal(c.Servers, wantServers) || c.Computers["192.0.2.1"].Name != "one" {
		t.Errorf("no-op rename altered config: %v %+v", c.Servers, c.Computers)
	}
}
