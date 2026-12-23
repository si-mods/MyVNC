// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"testing"

	"github.com/si-mods/MyVNC/internal/mf"
)

func TestDecodes444(t *testing.T) {
	old := mf.GPU{Name: "old", Profiles: []string{mf.ProfileH264, mf.ProfileHEVCMain}}
	able := mf.GPU{Name: "able", Profiles: []string{mf.ProfileHEVCMain, mf.ProfileHEVCMain444}}
	for _, c := range []struct {
		name string
		mode mf.Mode
		gpus []mf.GPU
		want bool
	}{
		{"no GPU", mf.Auto, nil, false},
		{"4:2:0 only", mf.Auto, []mf.GPU{old}, false},
		{"second GPU", mf.Auto, []mf.GPU{old, able}, true},
		{"software decoding", mf.Software, []mf.GPU{able}, false},
	} {
		if got := decodes444(c.mode, c.gpus); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
