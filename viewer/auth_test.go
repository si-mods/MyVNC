// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"slices"
	"testing"

	"github.com/si-mods/MyVNC/rfb"
)

func TestAuthSecTypes(t *testing.T) {
	for _, c := range []struct {
		auth string
		want []uint32
	}{
		{AuthAuto, nil},
		{"", nil},
		{AuthARD, []uint32{rfb.SecTypeDH}},
		{AuthVNC, []uint32{rfb.SecTypeVncAuth}},
		{"bogus", nil},
	} {
		if got := AuthSecTypes(c.auth); !slices.Equal(got, c.want) {
			t.Errorf("AuthSecTypes(%q) = %v, want %v", c.auth, got, c.want)
		}
	}
}

func TestSecurityAllowList(t *testing.T) {
	mac := "mac:0"
	cfg := Config{Computers: map[string]Computer{mac: {Auth: AuthVNC}}}
	pinned := []uint32{rfb.SecTypeDH}
	cli := []uint32{rfb.SecTypeVncAuth}

	if got := cfg.SecurityAllowList(mac, nil, pinned); !slices.Equal(got, []uint32{rfb.SecTypeVncAuth}) {
		t.Errorf("the computer's choice should outrank the scheme pin: %v", got)
	}
	if got := cfg.SecurityAllowList(mac, cli, pinned); !slices.Equal(got, cli) {
		t.Errorf("the command line should outrank both: %v", got)
	}
	if got := cfg.SecurityAllowList("other:0", nil, pinned); !slices.Equal(got, pinned) {
		t.Errorf("without a choice the scheme pins: %v", got)
	}
	if got := cfg.SecurityAllowList("other:0", nil, nil); got != nil {
		t.Errorf("no choice and no pin should leave the order to the server: %v", got)
	}

	cfg.SecureOnly = true
	if got := cfg.SecurityAllowList(mac, nil, nil); slices.Contains(got, rfb.SecTypeVncAuth) {
		t.Errorf("SecureOnly must drop the computer's VNC password choice: %v", got)
	}
	cfg.Computers[mac] = Computer{Auth: AuthARD}
	if got := cfg.SecurityAllowList(mac, nil, nil); !slices.Equal(got, []uint32{rfb.SecTypeDH}) {
		t.Errorf("SecureOnly with ARD keeps only DH: %v", got)
	}
	cfg.Computers["plain:0"] = Computer{}
	if got := cfg.SecurityAllowList("plain:0", nil, nil); !slices.Equal(got, SecTypesSecure) {
		t.Errorf("SecureOnly alone keeps SecTypesSecure: %v", got)
	}
}
