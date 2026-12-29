// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
)

// Every source file names its license at its top, outside of the package's
// documentation. Generated files are left as their generator writes them.
func TestSourcesNameTheirLicense(t *testing.T) {
	const spdx = "SPDX-License-Identifier: GPL-2.0-or-later"
	seen := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "build") {
				return filepath.SkipDir
			}
			return nil
		}
		ext := filepath.Ext(path)
		if !slices.Contains([]string{".go", ".swift", ".m", ".h"}, ext) {
			return nil
		}
		seen++
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		src := string(b)
		if ext != ".go" {
			if head := strings.SplitN(src, "\n", 3); !strings.Contains(strings.Join(head[:min(2, len(head))], "\n"), spdx) {
				t.Errorf("%s: no %q in the first two lines", path, spdx)
			}
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.PackageClauseOnly|parser.ParseComments)
		if err != nil {
			return err
		}
		if ast.IsGenerated(f) {
			return nil
		}
		if !strings.Contains(src[:f.Package-1], spdx) {
			t.Errorf("%s: no %q above the package clause", path, spdx)
		}
		if f.Doc != nil && strings.Contains(f.Doc.Text(), "SPDX-License-Identifier") {
			t.Errorf("%s: the license line is part of the package's documentation", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen < 100 {
		t.Fatalf("only %d source files found", seen)
	}
}

// The license files ship beside the app.
func TestLicensesAreResources(t *testing.T) {
	b, err := os.ReadFile("mygo.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct{ Resources []string }
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"LICENSE", "LICENSES", "THIRD_PARTY_NOTICES.txt"} {
		if !slices.Contains(cfg.Resources, name) {
			t.Errorf("mygo.json does not ship %s", name)
		}
	}
}

// The About page shows the version and one license text at a time, and
// comes before Updates, the last page.
func TestSettingsAbout(t *testing.T) {
	a := newTestApp(t)
	a.version = "1.2.3"
	pages := a.settingsPages()
	if n := len(pages); pages[n-2].id != "about" || pages[n-1].id != "updates" {
		t.Errorf("the last pages are %q and %q", pages[n-2].id, pages[n-1].id)
	}
	a.click("Settings", "About")
	if !a.tt.HasText("Version 1.2.3") {
		t.Errorf("no version; texts %q", a.tt.Texts())
	}
	if _, ok := a.tt.AccessByRole(ui.RoleLink, "Source code"); !ok {
		t.Error("no link to the source code")
	}
	for i, l := range licenseTexts {
		if i > 0 {
			a.click(licenseTexts[i-1].name(), l.name())
		}
		in, ok := a.tt.AccessByRole(ui.RoleTextField, l.name())
		if !ok || in.Value != l.text || len(l.text) < 1000 {
			t.Errorf("%s: shown %v, %d of %d bytes", l.name(), ok, len(in.Value), len(l.text))
		}
		for j, other := range licenseTexts {
			if _, ok := a.tt.AccessByRole(ui.RoleTextField, other.name()); ok && j != i {
				t.Errorf("%s shows with %s", other.name(), l.name())
			}
		}
	}
	if menu, ok := a.tt.AccessByRole(ui.RolePopUpButton, locales.Licenses()); !ok || menu.Value != "Apache License 2.0" {
		t.Errorf("the menu of the licenses: %+v", menu)
	}
}
