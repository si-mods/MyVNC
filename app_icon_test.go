// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/internal/appicon"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/viewer"
)

// The icon's colors are a choice of the settings: it is kept, and the system
// hears of it at once.
func TestAppIconSetting(t *testing.T) {
	a := newTestApp(t)
	path := filepath.Join(a.dir, "config.json")
	shown := []string{}
	a.setAppIcon = func() { shown = append(shown, a.cfg.AppIcon) }
	a.click("Settings")
	names := map[string]bool{}
	for _, p := range appicon.Palettes {
		name := iconPaletteName(p.ID)
		if in, ok := a.tt.AccessByRole(ui.RoleRadio, name); !ok || names[name] || in.Checked != (p.ID == appicon.Default) {
			t.Errorf("the choice of %s: %+v, %v", p.ID, in, ok)
		}
		names[name] = true
	}
	a.click(locales.IconOcean())
	saved, err := viewer.LoadConfig(path)
	if err != nil || a.cfg.AppIcon != "ocean" || saved.AppIcon != "ocean" || len(shown) != 1 || shown[0] != "ocean" {
		t.Errorf("after the choice: %q, saved %q (%v), shown %q", a.cfg.AppIcon, saved.AppIcon, err, shown)
	}
	// Colors of another version are the default ones.
	if err := os.WriteFile(path, []byte(`{"AppIcon":"plaid"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := viewer.LoadConfig(path); err != nil || c.AppIcon != appicon.Default {
		t.Errorf("unknown colors: %q, %v", c.AppIcon, err)
	}
}
