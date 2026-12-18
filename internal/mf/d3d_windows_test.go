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

func TestSortDevicesPrefersTargetLUIDAndEnvOverride(t *testing.T) {
	igpu := &device{
		GPU:  GPU{Name: "Intel UHD"},
		luid: adapterLUID{low: 0x11, high: 0, ok: true},
		mem:  512 << 20,
	}
	dgpu := &device{
		GPU:  GPU{Name: "NVIDIA RTX"},
		luid: adapterLUID{low: 0x22, high: 1, ok: true},
		mem:  8 << 30,
	}
	noLUID := &device{
		GPU: GPU{Name: "Unknown GPU"},
		mem: 4 << 30,
	}

	// No MYVNC_GPU and unset LUID sorts by dedicated memory descending.
	devs := []*device{igpu, noLUID, dgpu}
	sortDevices(devs, "", adapterLUID{})
	if devs[0] != dgpu || devs[1] != noLUID || devs[2] != igpu {
		t.Fatalf("default order = [%s, %s, %s]", devs[0].Name, devs[1].Name, devs[2].Name)
	}

	// No MYVNC_GPU and target LUID puts the matching adapter first.
	devs = []*device{dgpu, noLUID, igpu}
	sortDevices(devs, "", igpu.luid)
	if devs[0] != igpu || devs[1] != dgpu || devs[2] != noLUID {
		t.Fatalf("target LUID order = [%s, %s, %s]", devs[0].Name, devs[1].Name, devs[2].Name)
	}

	// Explicit MYVNC_GPU overrides target LUID.
	devs = []*device{igpu, dgpu, noLUID}
	sortDevices(devs, "rtx", igpu.luid)
	if devs[0] != dgpu || devs[1] != noLUID || devs[2] != igpu {
		t.Fatalf("MYVNC_GPU override order = [%s, %s, %s]", devs[0].Name, devs[1].Name, devs[2].Name)
	}

	if dgpu.matchesSharedAdapter(adapterLUID{}) {
		t.Fatal("unset target LUID must not match")
	}
	if dgpu.matchesSharedAdapter(igpu.luid) {
		t.Fatal("mismatched target LUID must not match")
	}
	if noLUID.matchesSharedAdapter(adapterLUID{ok: true}) {
		t.Fatal("device without LUID must not match")
	}
	if !dgpu.matchesSharedAdapter(dgpu.luid) {
		t.Fatal("matching target LUID should match")
	}
}
