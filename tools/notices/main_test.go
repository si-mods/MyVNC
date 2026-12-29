// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The committed notices, and the list in README.third-party.md, name every
// module linked into the app and every project with ported code, and the
// notices no other module. Only the names are
// compared: versions and texts may differ between machines.
func TestNoticesNameTheLinkedModules(t *testing.T) {
	root := filepath.Join("..", "..")
	mods, err := linked(root)
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var listed []string
	for _, m := range regexp.MustCompile(`(?m)^\* (\S+)\r?$`).FindAllStringSubmatch(read(noticesFile), -1) {
		listed = append(listed, m[1])
	}
	readme := read("README.third-party.md")
	for _, p := range ported {
		if !strings.Contains(read(noticesFile), "\n"+p.name+"\n") {
			t.Errorf("%s lacks %s; run: go run ./tools/notices", noticesFile, p.name)
		}
		if !strings.Contains(readme, "(LICENSES/"+p.file+")") {
			t.Errorf("README.third-party.md has no link to LICENSES/%s", p.file)
		}
	}
	for name := range mods {
		if !slices.Contains(listed, name) {
			t.Errorf("%s lacks %s; run: go run ./tools/notices", noticesFile, name)
		}
		if name != "Go" && !strings.Contains(readme, name+")") {
			t.Errorf("README.third-party.md has no link to %s", name)
		}
	}
	for _, name := range listed {
		if mods[name] == nil {
			t.Errorf("%s lists %s, which is not linked; run: go run ./tools/notices", noticesFile, name)
		}
	}
}
