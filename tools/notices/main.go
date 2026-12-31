// SPDX-License-Identifier: GPL-2.0-or-later

// Command notices writes THIRD_PARTY_NOTICES.txt: the modules linked into the
// app on Windows and macOS with their license texts, and the notices of the
// code MyVNC took from other projects. Run it from the root of the repository
// after a change of the dependencies:
//
//	go run ./tools/notices
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	noticesFile = "THIRD_PARTY_NOTICES.txt"

	// buildTags are those `mygo build` sets for an app with updates.
	buildTags = "mygo_updates,mygo_nodownload,mygo_noinspector"
)

// platforms are those MyVNC is released for.
var platforms = [][2]string{{"windows", "amd64"}, {"darwin", "arm64"}}

// ported are the projects whose code or fonts are part of MyVNC's own
// sources, with their notices in LICENSES. TigerVNC's own notices are in the sources.
var ported = []struct{ name, file string }{
	{"remotex (https://github.com/aleonnet/remotex): parts of the ARD High Performance code", "remotex-MIT.txt"},
	{"rootshell-vnc (https://github.com/kitknox/rootshell-vnc): Apple's login, clipboard and curtain messages", "rootshell-vnc-MIT.txt"},
	{"X11 keysym definitions (keysymdef.h, by way of TigerVNC)", "x11-keysyms.txt"},
	{"Noob Sans (https://github.com/LVtomatoJ/noob): the font, from Allo and LXGW 975 Yuan", "NoobSans-OFL.txt"},
	{"xf86-input-evdev middle button emulation (by way of TigerVNC)", "xf86-input-evdev.txt"},
}

// linked returns the license files of each module linked into the app in root,
// by module path. The standard library is the module "Go".
func linked(root string) (map[string][]string, error) {
	mods := map[string][]string{}
	for _, p := range platforms {
		cmd := exec.Command("go", "list", "-deps", "-tags", buildTags, "-json=Dir,Standard,Module", ".")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOOS="+p[0], "GOARCH="+p[1], "CGO_ENABLED=0")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list for %s/%s: %w\n%s", p[0], p[1], err, &stderr)
		}
		for dec := json.NewDecoder(bytes.NewReader(out)); ; {
			var pkg struct {
				Dir      string
				Standard bool
				Module   *struct {
					Path, Dir string
					Main      bool
				}
			}
			if err := dec.Decode(&pkg); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				return nil, err
			}
			if pkg.Standard || pkg.Module == nil || pkg.Module.Main {
				continue
			}
			files, err := licenseFiles(pkg.Dir, pkg.Module.Dir)
			if err != nil {
				return nil, err
			}
			for _, f := range files {
				if !slices.Contains(mods[pkg.Module.Path], f) {
					mods[pkg.Module.Path] = append(mods[pkg.Module.Path], f)
				}
			}
		}
	}
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return nil, err
	}
	mods["Go"] = []string{filepath.Join(strings.TrimSpace(string(goroot)), "LICENSE")}
	return mods, nil
}

var licenseName = regexp.MustCompile(`(?i)^(licen[sc]e|notice|copying)([.-].*)?$`)

// licenseFiles are the license files that cover the package in dir: those
// beside it and above it, up to its module's root, and the root's licenses
// directory.
func licenseFiles(dir, root string) (files []string, err error) {
	add := func(dir string, all bool) error {
		entries, err := os.ReadDir(dir)
		for _, e := range entries {
			if !e.IsDir() && (all || licenseName.MatchString(e.Name())) {
				files = append(files, filepath.Join(dir, e.Name()))
			}
		}
		return err
	}
	if err := add(filepath.Join(root, "licenses"), true); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for {
		if err := add(dir, false); err != nil {
			return nil, err
		}
		if dir == root {
			break
		}
		up := filepath.Dir(dir)
		if up == dir {
			return nil, fmt.Errorf("%s is not in %s", dir, root)
		}
		dir = up
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no license file in %s", root)
	}
	return files, nil
}

var copyrightLine = regexp.MustCompile(`(?m)^// (Copyright .*)$`)

// tigerVNCNotices are the copyright lines in the headers of the files in root
// that are derived from TigerVNC.
func tigerVNCNotices(root string) (lines []string, err error) {
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "build") {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		header, _, _ := bytes.Cut(src, []byte("\npackage "))
		if !bytes.Contains(header, []byte("TigerVNC")) {
			return nil
		}
		for _, m := range copyrightLine.FindAllSubmatch(header, -1) {
			lines = append(lines, string(m[1]))
		}
		return nil
	})
	slices.Sort(lines)
	return slices.Compact(lines), err
}

// notices makes the text of THIRD_PARTY_NOTICES.txt for the app in root.
func notices(root string) (string, error) {
	mods, err := linked(root)
	if err != nil {
		return "", err
	}
	var names []string
	for name := range mods {
		names = append(names, name)
	}
	slices.Sort(names)

	// A text that several modules share is given once.
	type license struct {
		text   string
		usedBy []string
	}
	var licenses []*license
	add := func(user, file string) error {
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		text := strings.Trim(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
		i := slices.IndexFunc(licenses, func(l *license) bool { return l.text == text })
		if i < 0 {
			i = len(licenses)
			licenses = append(licenses, &license{text: text})
		}
		if l := licenses[i]; !slices.Contains(l.usedBy, user) {
			l.usedBy = append(l.usedBy, user)
		}
		return nil
	}
	for _, p := range ported {
		if err := add(p.name, filepath.Join(root, "LICENSES", p.file)); err != nil {
			return "", err
		}
	}
	for _, name := range names {
		for _, f := range mods[name] {
			if err := add(name, f); err != nil {
				return "", err
			}
		}
	}

	var b strings.Builder
	rule := strings.Repeat("=", 40) + "\n"
	b.WriteString("MyVNC - third-party notices\n" + rule + `
MyVNC is free software under the GNU General Public License, version 2 or (at
your option) any later version. The packaged app includes libraries under the
Apache License 2.0 and is therefore conveyed under version 3 of the GPL. Both
texts come with the app, as LICENSE and LICENSES/GPL-3.0.txt.

Source code: https://github.com/si-mods/MyVNC

This file is written by tools/notices. The app contains the modules below, on
at least one of its platforms:

`)
	for _, name := range names {
		b.WriteString("* " + name + "\n")
	}
	b.WriteString("\n" + rule + `TigerVNC (https://github.com/TigerVNC/tigervnc)

Parts of MyVNC are ported to Go from TigerVNC, which is under the GNU General
Public License, version 2 or later. The header of each such file names its
source. Their copyright notices are:

`)
	lines, err := tigerVNCNotices(root)
	if err != nil {
		return "", err
	}
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	for _, l := range licenses {
		b.WriteString("\n" + rule + strings.Join(l.usedBy, "\n") + "\n\n" + l.text + "\n")
	}
	return b.String(), nil
}

func main() {
	text, err := notices(".")
	if err == nil {
		err = os.WriteFile(noticesFile, []byte(text), 0o644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
}
