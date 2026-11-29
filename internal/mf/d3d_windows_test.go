// SPDX-License-Identifier: GPL-2.0-or-later

package mf

import "testing"

func TestBaseProfileMatchesDXVAProfiles(t *testing.T) {
	known := make(map[string]bool, len(dxvaProfiles))
	for _, name := range dxvaProfiles {
		known[name] = true
	}
	for _, c := range []Codec{H264, HEVC, AV1} {
		p := baseProfile(c)
		if !known[p] {
			t.Errorf("baseProfile(%v) = %q is not present in dxvaProfiles", c, p)
		}
	}
}
