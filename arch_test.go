// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/si-mods/MyVNC/viewer"
	"github.com/si-mods/MyVNC/viewer/params"
)

const modulePrefix = "github.com/si-mods/MyVNC"

// walkProdGo visits every non-test, non-generated Go source file in the repo.
func walkProdGo(t *testing.T, fn func(relDir, relPath string, f *ast.File)) {
	t.Helper()
	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "build" || name == "dist" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, p, nil, 0)
		if perr != nil {
			t.Fatalf("parse %s: %v", p, perr)
		}
		rel := filepath.ToSlash(p)
		dir := filepath.ToSlash(filepath.Dir(p))
		fn(dir, rel, f)
		return nil
	})
	if err != nil {
		t.Fatalf("walk repo: %v", err)
	}
}

func importPaths(f *ast.File) []string {
	out := make([]string, 0, len(f.Imports))
	for _, imp := range f.Imports {
		s, err := strconv.Unquote(imp.Path.Value)
		if err == nil {
			out = append(out, s)
		}
	}
	return out
}

func hasPrefixOrEq(pkg, prefix string) bool {
	return pkg == prefix || strings.HasPrefix(pkg, prefix+"/")
}

// TestArchLayerBoundaries enforces package dependency direction across layers.
func TestArchLayerBoundaries(t *testing.T) {
	leafDirs := map[string]bool{
		"viewer/keymap":    true,
		"viewer/gesture":   true,
		"viewer/emulatemb": true,
		"internal/text":    true,
		"internal/mf":      true,
		"rfb/pixel":        true,
		"rfb/apple":        true,
		"rfb/ard":          true,
		"rfb/auth":         true,
	}

	walkProdGo(t, func(dir, rel string, f *ast.File) {
		for _, imp := range importPaths(f) {
			// Protocol layers (rfb/..., rdp/...) must never depend on viewer, win32, mcpserver, or mygo UI.
			if dir == "rfb" || strings.HasPrefix(dir, "rfb/") || dir == "rdp" || strings.HasPrefix(dir, "rdp/") {
				for _, forbidden := range []string{
					modulePrefix + "/viewer",
					modulePrefix + "/internal/win32",
					modulePrefix + "/internal/mcpserver",
					"github.com/egoist/mygo",
				} {
					if hasPrefixOrEq(imp, forbidden) {
						t.Errorf("%s: protocol layer must not import %q", rel, imp)
					}
				}
			}

			// Pure leaf packages must remain free of UI, OS-glue, viewer, and mcpserver dependencies.
			if leafDirs[dir] {
				for _, forbidden := range []string{
					"github.com/egoist/mygo",
					modulePrefix + "/internal/win32",
					modulePrefix + "/internal/mcpserver",
				} {
					if hasPrefixOrEq(imp, forbidden) {
						t.Errorf("%s: leaf package %s must not import %q", rel, dir, imp)
					}
				}
				if imp == modulePrefix+"/viewer" {
					t.Errorf("%s: leaf package %s must not import %q", rel, dir, imp)
				}
			}

			// internal/win32 may only depend on viewer/keymap within this module.
			if dir == "internal/win32" {
				if hasPrefixOrEq(imp, "github.com/egoist/mygo") {
					t.Errorf("%s: internal/win32 must not import %q", rel, imp)
				}
				if hasPrefixOrEq(imp, modulePrefix) && imp != modulePrefix+"/viewer/keymap" {
					t.Errorf("%s: internal/win32 must not import %q (only viewer/keymap is allowed)", rel, imp)
				}
			}

			// viewer/params must remain decoupled from viewer, internal/..., and mygo.
			if dir == "viewer/params" {
				for _, forbidden := range []string{
					"github.com/egoist/mygo",
					modulePrefix + "/internal",
				} {
					if hasPrefixOrEq(imp, forbidden) {
						t.Errorf("%s: viewer/params must not import %q", rel, imp)
					}
				}
				if imp == modulePrefix+"/viewer" {
					t.Errorf("%s: viewer/params must not import %q", rel, imp)
				}
			}
		}
	})
}

// TestArchCanonicalLogging enforces log/slog across library/internal packages.
func TestArchCanonicalLogging(t *testing.T) {
	walkProdGo(t, func(dir, rel string, f *ast.File) {
		if dir == "." || strings.HasPrefix(dir, "cmd/") {
			return
		}
		for _, imp := range importPaths(f) {
			if imp == "log" {
				t.Errorf("%s: use log/slog instead of stdlib log", rel)
			}
		}
	})
}

// TestArchNoDirectRunOnMain ensures root app code routes UI-thread callbacks through a.post.
func TestArchNoDirectRunOnMain(t *testing.T) {
	walkProdGo(t, func(dir, rel string, f *ast.File) {
		if dir != "." {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "mygo" && sel.Sel.Name == "RunOnMain" {
				t.Errorf("%s: call a.post(...) instead of mygo.RunOnMain(...)", rel)
			}
			return true
		})
	})
}

// TestArchScaledFontSizes ensures the app's own texts follow the desktop's
// text size (scaled), as the stock widgets do.
func TestArchScaledFontSizes(t *testing.T) {
	walkProdGo(t, func(dir, rel string, f *ast.File) {
		if dir != "." {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "FontSize" {
				return true
			}
			if lit, ok := call.Args[0].(*ast.BasicLit); ok {
				t.Errorf("%s: FontSize(%s) ignores the desktop's text size; use FontSize(scaled(%s))", rel, lit.Value, lit.Value)
			}
			return true
		})
	})
}

// TestArchConfigParamsSSOT ensures viewer.Config option tables stay in sync with viewer/params.
func TestArchConfigParamsSSOT(t *testing.T) {
	for _, enc := range viewer.Encodings() {
		if enc == "Auto" {
			// "Auto" maps to params.Viewer.AutoSelect, not PreferredEncoding.
			continue
		}
		v := params.NewViewer()
		if !v.PreferredEncoding.SetString(enc) {
			t.Errorf("viewer.Encodings() entry %q rejected by params.Viewer.PreferredEncoding", enc)
		}
	}
	for _, dec := range viewer.VideoDecodings {
		v := params.NewViewer()
		if !v.VideoDecoding.SetString(dec) {
			t.Errorf("viewer.VideoDecodings entry %q rejected by params.Viewer.VideoDecoding", dec)
		}
	}
}
