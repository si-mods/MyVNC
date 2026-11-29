// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/si-mods/MyVNC/rfb"
)

// Conflict is a downloaded item whose name exists where it goes.
type Conflict struct {
	Path string // the existing item
	Dir  bool   // the downloaded item is a folder
}

// ConflictAction answers a Conflict.
type ConflictAction int

const (
	Overwrite ConflictAction = iota // replace the existing file
	Skip                            // keep the existing item, drop the download's
	KeepBoth                        // place the download under a free name, "name (2)"
)

// Resolution is the user's answer to a Conflict; All applies it to the
// rest of the transfer's clashes.
type Resolution struct {
	Action ConflictAction
	All    bool
}

// PlaceStaged moves a download's staged items (stage's entries) into
// dest and returns the top-level paths it placed. Folders merge with
// existing folders of the same name; any other item whose name exists
// is a Conflict, which decide answers. Overwrite never replaces a folder
// with a file: that keeps both. More than one top-level item goes into a
// folder named remoteBase. It runs off the read loop (rfb's Place), so
// decide may wait for the user.
func PlaceStaged(stage, dest, remoteBase string, decide func(Conflict) Resolution) ([]string, error) {
	ents, err := os.ReadDir(stage)
	if err != nil {
		return nil, err
	}
	if len(ents) == 0 {
		return nil, errors.New("myvnc: the download staged nothing")
	}
	p := &placer{decide: decide}
	src, name := filepath.Join(stage, ents[0].Name()), ents[0].Name()
	if len(ents) > 1 {
		// Gather the items in a folder inside the stage, which goes with
		// it, and place that.
		wrap, err := os.MkdirTemp(stage, ".wrap-")
		if err != nil {
			return nil, err
		}
		src, name = filepath.Join(wrap, remoteBase), remoteBase
		if err := os.Mkdir(src, 0o755); err != nil {
			return nil, err
		}
		for _, e := range ents {
			if err := os.Rename(filepath.Join(stage, e.Name()), filepath.Join(src, e.Name())); err != nil {
				return nil, err
			}
		}
	}
	made, err := p.place(src, dest, name)
	if made == "" {
		return nil, err
	}
	return []string{made}, err
}

type placer struct {
	decide func(Conflict) Resolution
	all    *Resolution
}

func (p *placer) resolve(c Conflict) Resolution {
	if p.all != nil {
		return *p.all
	}
	r := p.decide(c)
	if r.All {
		p.all = &r
	}
	return r
}

// place moves src to dir/name and returns where it went, "" if skipped.
func (p *placer) place(src, dir, name string) (string, error) {
	st, err := os.Lstat(src)
	if err != nil {
		return "", err
	}
	dst := filepath.Join(dir, name)
	have, err := os.Lstat(dst)
	if errors.Is(err, os.ErrNotExist) {
		return dst, os.Rename(src, dst)
	}
	if err != nil {
		return "", err
	}
	if st.IsDir() && have.IsDir() {
		ents, err := os.ReadDir(src)
		if err != nil {
			return "", err
		}
		for _, e := range ents {
			if _, err := p.place(filepath.Join(src, e.Name()), dst, e.Name()); err != nil {
				return dst, err
			}
		}
		return dst, nil
	}
	r := p.resolve(Conflict{Path: dst, Dir: st.IsDir()})
	switch {
	case r.Action == Skip:
		return "", nil
	case r.Action == Overwrite && !have.IsDir():
		if err := os.Remove(dst); err != nil {
			return "", err
		}
		return dst, os.Rename(src, dst)
	default: // KeepBoth, or a folder that a file would replace
		u := rfb.FileCopyUnique(dir, name)
		return u, os.Rename(src, u)
	}
}
