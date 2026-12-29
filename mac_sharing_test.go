// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"encoding/json"
	"os"
	"testing"
)

func TestMacOSCanShare(t *testing.T) {
	for v, want := range map[string]bool{"13.7.8": false, "13": false, "14.0": true, "26.1": true, "27.2": true, "?": true} {
		if got := macOSCanShare(v); got != want {
			t.Errorf("macOSCanShare(%q) = %v, want %v", v, got, want)
		}
	}
}

// Released versions install an update without checking the system, so a higher
// minimum would leave users of macOS 13 with an app that cannot start.
func TestMinimumMacOSStays(t *testing.T) {
	b, err := os.ReadFile("mygo.json")
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		MacOS struct{ MinimumSystemVersion string }
	}
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	if v := c.MacOS.MinimumSystemVersion; v != "" && v != "13.0" {
		t.Errorf("macos.minimumSystemVersion is %s; macOS 13 users would get an update that cannot start", v)
	}
}
