package tree

import (
	"errors"
	"path"

	"github.com/wolvever/packfs/api"
)

// Disjoint uploads only replace individual files. A recursive delete or
// an overwrite needs the original, strict head condition.
func validateEdits(u api.Upload) error {
	if u.RemoveFilesOnly && (u.Paths || u.Overwrite || !revisionID(u.Base)) {
		return Bad
	}
	if u.Paths && (u.Base != "0" && !revisionID(u.Base) || u.Overwrite || len(u.Dirs) > 0) {
		return Bad
	}
	if len(u.Copies) > api.MaxCopies {
		return api.TooLarge
	}
	if len(u.Symlinks) > api.MaxFiles {
		return api.TooManyFiles
	}
	for _, s := range u.Symlinks {
		if u.Single || !api.Valid(s.Path) || !api.Under(s.Path, u.Path) || s.Path == u.Path || !api.SafeSymlink("/", s.Path, s.Target) {
			return Bad
		}
	}
	for _, c := range u.Copies {
		if u.Single || !api.Valid(c.Path) || !api.Valid(c.From) || !api.Under(c.Path, u.Path) || !api.Under(c.From, u.Path) || c.Path == u.Path || c.From == u.Path || !validDigest(c.Digest) || !c.Uploaded && !revisionID(u.Base) {
			return Bad
		}
	}
	return nil
}

type PathConflict struct {
	Head  string   `json:"head"`
	Base  string   `json:"base"`
	Paths []string `json:"conflicts"`
}

func (e *PathConflict) Error() string { return "file changed since base revision" }
func (e *PathConflict) Unwrap() error { return Conflict }

type pathGuard struct {
	base, head *Tx
}

func (x *Tx) newGuard(u api.Upload) (*pathGuard, error) {
	if !u.Paths || u.Base == x.ID {
		return nil, nil
	}
	var old *Tx
	var err error
	if u.Base == "0" {
		old = &Tx{Tree: x.Tree, ctx: x.ctx, View: View{Revision: api.Revision{ID: "0"}}}
	} else {
		old, err = x.At(u.Base)
		if err != nil {
			return nil, err
		}
	}
	current, err := x.At("")
	if err != nil {
		return nil, err
	}
	return &pathGuard{old, current}, nil
}
func (guard *pathGuard) check(name string) error {
	if guard == nil {
		return nil
	}
	for p := name; p != "/"; p = path.Dir(p) {
		a, ae := guard.base.Lookup(p)
		b, be := guard.head.Lookup(p)
		if ae != nil && !errors.Is(ae, Missing) {
			return ae
		}
		if be != nil && !errors.Is(be, Missing) {
			return be
		}
		if ae != nil && be != nil {
			continue
		}
		if p != name && be == nil && b.Directory && (ae != nil || a.Directory) {
			continue
		}
		if p == name && ae == nil && be == nil && a.File == b.File && !a.Directory && a.Verification == "" {
			continue
		}
		return &PathConflict{Head: guard.head.ID, Base: guard.base.ID, Paths: []string{p}}
	}
	return nil
}
func (x *Tx) baseCopies(copies []api.FileCopy) ([]Entry, error) {
	if len(copies) == 0 {
		return nil, nil
	}
	rows := make([]Entry, len(copies))
	for i, c := range copies {
		if c.Uploaded {
			continue
		}
		v, err := x.Lookup(c.From)
		if err != nil {
			return nil, err
		}
		if v.Directory || v.Symlink != "" || v.Verification != "" || v.Digest != c.Digest {
			return nil, Conflict
		}
		rows[i] = v
	}
	return rows, nil
}

func (x *Tx) applyCopies(copies []api.FileCopy, rows []Entry, seen map[string]bool, guard *pathGuard) error {
	if len(copies)+len(seen) > api.MaxFiles {
		return api.TooManyFiles
	}
	// Validate every source before applying any copies. This rejects chains
	// and prevents a user-supplied digest or key from selecting stored bytes.
	for i, c := range copies {
		if err := guard.check(c.Path); err != nil {
			return err
		}
		if c.Uploaded {
			if !seen[c.From] {
				return Bad
			}
			v, err := x.Lookup(c.From)
			if err != nil {
				return err
			}
			if v.Directory || v.Symlink != "" || v.Verification != "" || v.Digest != c.Digest {
				return Bad
			}
			rows[i] = v
		}
	}
	for i, c := range copies {
		if seen[c.Path] {
			return Bad
		}
		seen[c.Path] = true
		v := rows[i]
		v.Path = c.Path
		v.Executable = c.Executable
		if err := x.Set(v); err != nil {
			return err
		}
	}
	return nil
}
