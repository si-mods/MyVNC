// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"testing"

	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/viewer"
)

// TestComputerAuthChoosesSecurityType checks that a saved computer's
// authentication choice reaches the wire: the server offers the VNC password
// first, so only a pin can select ARD, and only ARD can select ARD.
func TestComputerAuthChoosesSecurityType(t *testing.T) {
	for _, c := range []struct {
		name string
		auth string
		want byte
	}{
		{"auto follows the server", viewer.AuthAuto, byte(rfb.SecTypeVncAuth)},
		{"VNC password", viewer.AuthVNC, byte(rfb.SecTypeVncAuth)},
		{"ARD", viewer.AuthARD, byte(rfb.SecTypeDH)},
	} {
		t.Run(c.name, func(t *testing.T) {
			server, picked := offerServer(t, byte(rfb.SecTypeVncAuth), byte(rfb.SecTypeDH))
			a := newTestApp(t)
			a.cfg.Computers = map[string]viewer.Computer{server: {Auth: c.auth}}
			a.add(server)
			if p := <-picked; p != c.want {
				t.Errorf("the client picked %d, want %d", p, c.want)
			}
			a.until("the authentication", func() bool { return a.tt.HasText("Authenticating…") })
			a.tt.Click("Cancel")
			a.until("the end", func() bool { return !a.tab().connecting })
		})
	}
}
