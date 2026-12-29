// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/si-mods/MyVNC/rfb/ard/media"
)

func TestMaxServersCapAndEvictionCleanup(t *testing.T) {
	const extra = 10
	host := func(i int) string { return fmt.Sprintf("host-%d:5900", i) }
	c := DefaultConfig()
	c.Computers = map[string]Computer{}
	for i := 1; i <= MaxServers+extra; i++ {
		addr := host(i)
		c.AddServer(addr)
		c.Computers[addr] = Computer{
			Name:  fmt.Sprintf("Host %d", i),
			Alias: fmt.Sprintf("Alias %d", i),
		}
	}
	if len(c.Servers) != MaxServers {
		t.Fatalf("len(Servers) = %d, want %d", len(c.Servers), MaxServers)
	}
	if first, last := host(MaxServers+extra), host(extra+1); c.Servers[0] != first || c.Servers[MaxServers-1] != last {
		t.Errorf("first=%q last=%q, want %q and %q", c.Servers[0], c.Servers[MaxServers-1], first, last)
	}
	for i := 1; i <= extra; i++ {
		addr := host(i)
		if slices.Contains(c.Servers, addr) {
			t.Errorf("evicted server %q still present in Servers", addr)
		}
		if _, ok := c.Computers[addr]; ok {
			t.Errorf("evicted server %q still present in Computers", addr)
		}
	}
	for i := 11; i <= 60; i++ {
		addr := fmt.Sprintf("host-%02d:5900", i)
		if _, ok := c.Computers[addr]; !ok {
			t.Errorf("retained server %q missing from Computers", addr)
		}
	}
}

func TestRemoveAndRestoreServerEntryUndo(t *testing.T) {
	c := DefaultConfig()
	last := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	c.Servers = []string{"one", "rdp://two", "ard://three"}
	c.Computers = map[string]Computer{
		"rdp://two": {
			Name:       "Work PC",
			Alias:      "Office Desktop",
			Username:   "alice",
			Last:       last,
			Never:      false,
			Width:      2560,
			Height:     1440,
			Scale:      150,
			LocalScale: true,
			Auth:       AuthAuto,
		},
		"ard://three": {
			Name:     "Studio Mac",
			Alias:    "Studio",
			Username: "yibo",
			Never:    true,
			Auth:     AuthARD,
		},
	}

	if _, idx, ok := c.RemoveServerEntry("missing"); ok || idx != -1 {
		t.Fatalf("RemoveServerEntry(missing) = (_, %d, %v), want (-1, false)", idx, ok)
	}

	// Remove middle entry with rich v0.4.0 Computer metadata.
	entry, idx, ok := c.RemoveServerEntry("rdp://two")
	if !ok || idx != 1 || entry.Address != "rdp://two" || !entry.HasMeta {
		t.Fatalf("RemoveServerEntry(rdp://two) = (%+v, %d, %v)", entry, idx, ok)
	}
	if !slices.Equal(c.Servers, []string{"one", "ard://three"}) {
		t.Fatalf("Servers after remove = %v", c.Servers)
	}
	if _, exists := c.Computers["rdp://two"]; exists {
		t.Fatal("metadata for rdp://two was not removed")
	}

	// Restore puts it back at index 1 with every v0.4.0 Computer field intact.
	if !c.RestoreServerEntry(entry, idx) {
		t.Fatal("RestoreServerEntry returned false, want true")
	}
	if !slices.Equal(c.Servers, []string{"one", "rdp://two", "ard://three"}) {
		t.Fatalf("Servers after restore = %v", c.Servers)
	}
	got, exists := c.Computers["rdp://two"]
	if !exists {
		t.Fatal("restored metadata missing for rdp://two")
	}
	if got.Name != "Work PC" || got.Alias != "Office Desktop" || got.Username != "alice" ||
		!got.Last.Equal(last) || got.Never || got.Width != 2560 || got.Height != 1440 ||
		got.Scale != 150 || !got.LocalScale || got.Auth != AuthAuto {
		t.Errorf("restored Computer = %+v, want all fields preserved", got)
	}

	// Duplicate restore returns false and does not duplicate.
	if c.RestoreServerEntry(entry, 0) {
		t.Error("RestoreServerEntry for already-present address returned true, want false")
	}
	if !slices.Equal(c.Servers, []string{"one", "rdp://two", "ard://three"}) {
		t.Errorf("Servers modified by duplicate restore: %v", c.Servers)
	}

	// Empty address returns false.
	if c.RestoreServerEntry(ServerEntry{}, 0) {
		t.Error("RestoreServerEntry for empty address returned true, want false")
	}

	// Remove and restore ARD entry with Never=true and Auth=AuthARD.
	ardEntry, ardIdx, ok := c.RemoveServerEntry("ard://three")
	if !ok || ardIdx != 2 || !ardEntry.HasMeta {
		t.Fatalf("RemoveServerEntry(ard://three) = (%+v, %d, %v)", ardEntry, ardIdx, ok)
	}
	if !c.RestoreServerEntry(ardEntry, -5) { // negative index clamps to 0
		t.Fatal("RestoreServerEntry with negative idx returned false")
	}
	if !slices.Equal(c.Servers, []string{"ard://three", "one", "rdp://two"}) {
		t.Errorf("Servers after negative-index restore = %v", c.Servers)
	}
	gotARD := c.Computers["ard://three"]
	if gotARD.Name != "Studio Mac" || gotARD.Alias != "Studio" || gotARD.Username != "yibo" || !gotARD.Never || gotARD.Auth != AuthARD {
		t.Errorf("restored ARD Computer = %+v", gotARD)
	}

	// Remove and restore entry without metadata keeps HasMeta=false and does not create map entry.
	noMeta, noMetaIdx, ok := c.RemoveServerEntry("one")
	if !ok || noMetaIdx != 1 || noMeta.HasMeta {
		t.Fatalf("RemoveServerEntry(one) = (%+v, %d, %v)", noMeta, noMetaIdx, ok)
	}
	if !c.RestoreServerEntry(noMeta, 99) { // out-of-range index clamps to end
		t.Fatal("RestoreServerEntry(one, 99) returned false")
	}
	if !slices.Equal(c.Servers, []string{"ard://three", "rdp://two", "one"}) {
		t.Errorf("Servers after clamped-end restore = %v", c.Servers)
	}
	if _, exists := c.Computers["one"]; exists {
		t.Error("unexpected Computers entry created for HasMeta=false server")
	}
}

func TestRestoreServerEntryNilComputersMapAndCap(t *testing.T) {
	c := DefaultConfig() // c.Computers is nil
	entry := ServerEntry{
		Address:  "mac.local:5900",
		Computer: Computer{Alias: "Mini", Username: "yibo", Auth: AuthVNC},
		HasMeta:  true,
	}
	if !c.RestoreServerEntry(entry, 0) {
		t.Fatal("RestoreServerEntry into nil Computers map returned false")
	}
	if got := c.Computers["mac.local:5900"]; got.Alias != "Mini" || got.Username != "yibo" || got.Auth != AuthVNC {
		t.Errorf("restored metadata = %+v", got)
	}

	// Fill up to MaxServers and verify restoring at index 0 evicts the tail cleanly.
	for i := 1; i <= MaxServers; i++ {
		addr := fmt.Sprintf("srv-%02d:5900", i)
		c.AddServer(addr)
		c.Computers[addr] = Computer{Alias: addr}
	}
	tail := c.Servers[MaxServers-1]
	if !c.RestoreServerEntry(ServerEntry{
		Address:  "restored:5900",
		Computer: Computer{Alias: "Restored"},
		HasMeta:  true,
	}, 0) {
		t.Fatal("RestoreServerEntry at idx 0 on full list returned false")
	}
	if len(c.Servers) != MaxServers || c.Servers[0] != "restored:5900" {
		t.Fatalf("Servers len=%d first=%q", len(c.Servers), c.Servers[0])
	}
	if slices.Contains(c.Servers, tail) {
		t.Errorf("tail %q was not evicted", tail)
	}
	if _, ok := c.Computers[tail]; ok {
		t.Errorf("tail %q metadata was not evicted", tail)
	}
}

func TestConfigARDCodec(t *testing.T) {
	for _, tc := range []struct {
		in   string
		norm string
		want []media.Codec
	}{
		{"", "", nil},
		{"hevc", "hevc", []media.Codec{media.HEVC}},
		{"HEVC", "hevc", []media.Codec{media.HEVC}},
		{"h264", "h264", []media.Codec{media.H264}},
		{" H264 ", "h264", []media.Codec{media.H264}},
		{"vp9", "", nil},
	} {
		path := filepath.Join(t.TempDir(), "config.json")
		c := DefaultConfig()
		c.ARDCodec = tc.in
		if err := c.Save(path); err != nil {
			t.Fatal(err)
		}
		got, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig(%q): %v", tc.in, err)
		}
		if got.ARDCodec != tc.norm {
			t.Errorf("ARDCodec(%q) normalized to %q, want %q", tc.in, got.ARDCodec, tc.norm)
		}
		if codecs := got.OfferCodecs(); !slices.Equal(codecs, tc.want) {
			t.Errorf("OfferCodecs(%q) = %v, want %v", tc.in, codecs, tc.want)
		}
	}
}

func TestConfigCompanionDefaultsAndNormalization(t *testing.T) {
	def := DefaultConfig()
	if def.CompanionMode != "auto" || def.CompanionPort != 5910 || def.CompanionFPS != 120 {
		t.Fatalf("DefaultConfig companion = (%q, %d, %d), want (auto, 5910, 120)",
			def.CompanionMode, def.CompanionPort, def.CompanionFPS)
	}

	for _, tc := range []struct {
		mode, wantMode string
		port, wantPort int
		fps, wantFPS   int
	}{
		{"", "auto", 0, 5910, 0, 120},
		{" AUTO ", "auto", -5, 5910, 15, 30},
		{"off", "off", 70000, 5910, 60, 60},
		{"Only", "auto", 5912, 5912, 90, 90},
		{"bogus", "auto", 1, 5910, 240, 120},
	} {
		// port=1 is valid; fix test expectation inline below.
		if tc.port == 1 {
			tc.wantPort = 1
		}
		path := filepath.Join(t.TempDir(), "config.json")
		c := DefaultConfig()
		c.CompanionMode = tc.mode
		c.CompanionPort = tc.port
		c.CompanionFPS = tc.fps
		if err := c.Save(path); err != nil {
			t.Fatal(err)
		}
		got, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig(%q, %d, %d): %v", tc.mode, tc.port, tc.fps, err)
		}
		if got.CompanionMode != tc.wantMode || got.EffectiveCompanionMode() != tc.wantMode {
			t.Errorf("mode(%q) = %q / %q, want %q", tc.mode, got.CompanionMode, got.EffectiveCompanionMode(), tc.wantMode)
		}
		if got.CompanionPort != tc.wantPort || got.EffectiveCompanionPort() != tc.wantPort {
			t.Errorf("port(%d) = %d / %d, want %d", tc.port, got.CompanionPort, got.EffectiveCompanionPort(), tc.wantPort)
		}
		if got.CompanionFPS != tc.wantFPS || got.EffectiveCompanionFPS() != tc.wantFPS {
			t.Errorf("fps(%d) = %d / %d, want %d", tc.fps, got.CompanionFPS, got.EffectiveCompanionFPS(), tc.wantFPS)
		}
	}
}

func TestConfigMacHostOptionsAndAdaptiveFPS(t *testing.T) {
	def := DefaultConfig()
	if def.MacHostCurtain != nil || !def.EffectiveMacHostCurtain() || def.MacHostLockOnDisconnect || def.MacHostLidAwake || def.MacHostLaunchAtLogin {
		t.Fatalf("expected the curtain on and the other new MacHost options off, got %+v", def)
	}
	if def.MacHostAdaptiveFPS != nil {
		t.Fatalf("expected DefaultConfig().MacHostAdaptiveFPS == nil, got %v", *def.MacHostAdaptiveFPS)
	}
	if !def.EffectiveMacHostAdaptiveFPS() {
		t.Fatal("expected EffectiveMacHostAdaptiveFPS() == true when nil")
	}

	// Default config omits new omitempty fields in serialized JSON.
	defPath := filepath.Join(t.TempDir(), "default.json")
	if err := def.Save(defPath); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(defPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"MacHostCurtain",
		"MacHostLockOnDisconnect",
		"MacHostLidAwake",
		"MacHostLaunchAtLogin",
		"MacHostAdaptiveFPS",
	} {
		if strings.Contains(string(raw), key) {
			t.Errorf("default JSON should omit %q via omitempty; got:\n%s", key, string(raw))
		}
	}

	// Legacy JSON without new fields loads cleanly with safe defaults.
	legacyPath := filepath.Join(t.TempDir(), "legacy.json")
	if err := os.WriteFile(legacyPath, []byte(`{"MacHostEnabled":true,"MacHostPort":5910}`), 0o600); err != nil {
		t.Fatal(err)
	}
	legacy, err := LoadConfig(legacyPath)
	if err != nil {
		t.Fatalf("LoadConfig(legacy): %v", err)
	}
	if !legacy.EffectiveMacHostCurtain() || legacy.MacHostLockOnDisconnect || legacy.MacHostLidAwake || legacy.MacHostLaunchAtLogin {
		t.Fatalf("legacy config should turn on the curtain only: %+v", legacy)
	}
	if legacy.MacHostAdaptiveFPS != nil || !legacy.EffectiveMacHostAdaptiveFPS() {
		t.Fatalf("legacy config should default AdaptiveFPS to nil/true")
	}

	// Explicit false for MacHostAdaptiveFPS and true for new booleans round-trip accurately.
	off := false
	c := DefaultConfig()
	c.MacHostCurtain = &off
	c.MacHostLockOnDisconnect = true
	c.MacHostLidAwake = true
	c.MacHostLaunchAtLogin = true
	c.MacHostAdaptiveFPS = &off
	path := filepath.Join(t.TempDir(), "custom.json")
	if err := c.Save(path); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig(custom): %v", err)
	}
	if got.EffectiveMacHostCurtain() || !got.MacHostLockOnDisconnect || !got.MacHostLidAwake || !got.MacHostLaunchAtLogin {
		t.Fatalf("custom MacHost booleans did not persist: %+v", got)
	}
	if got.MacHostAdaptiveFPS == nil || *got.MacHostAdaptiveFPS || got.EffectiveMacHostAdaptiveFPS() {
		t.Fatalf("expected MacHostAdaptiveFPS=*false / EffectiveMacHostAdaptiveFPS()=false, got %v", got.MacHostAdaptiveFPS)
	}

	// Explicit true for MacHostAdaptiveFPS also round-trips.
	on := true
	got.MacHostAdaptiveFPS = &on
	if !got.EffectiveMacHostAdaptiveFPS() {
		t.Fatal("expected EffectiveMacHostAdaptiveFPS() == true when *true")
	}
}
