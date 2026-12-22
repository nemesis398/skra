// SPDX-License-Identifier: AGPL-3.0-or-later

// Package folders lists and makes the folders a scan can be saved to under
// the roots the config allows. A path is accepted only when every link on the
// way is followed and the folder still lies inside a root, and the folder is
// reached through os.Root so that a link swapped after the check cannot lead
// anywhere else.
package folders

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrOutside is the answer for a path that is not a folder inside a root, or
// that is hidden or named with a control character.
var ErrOutside = errors.New("That folder is not inside a folder root.")

// maxList is the most folder names List returns.
const maxList = 500

// Root is a folder the config allows scans to be saved under: the name the
// page shows and its path.
type Root struct {
	Name string
	Path string
}

// Tree is the set of folder roots a person may pick a folder from. An empty
// Tree allows nothing.
type Tree struct {
	Roots []Root
}

// location is a folder that was found inside a root. rel is relative to the
// root as the links resolve it, for opening through os.Root; clean is the
// path as the person gave it, cleaned.
type location struct {
	root  Root
	rel   string
	clean string
}

// List returns the names of the folders in the folder at path, at most 500,
// and whether there are more. Hidden folders, files, and links that lead
// outside their root are left out. The names are sorted ignoring case.
func (t Tree) List(path string) (dirs []string, more bool, err error) {
	loc, err := t.locate(path)
	if err != nil {
		return nil, false, err
	}
	f, err := t.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, false, err
	}
	dirs = make([]string, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if !usableName(name) {
			continue
		}
		switch {
		case e.IsDir():
			dirs = append(dirs, name)
		case e.Type()&fs.ModeSymlink != 0:
			// A link is a folder here only when it leads to one inside the
			// root. Resolve follows it safely, including an absolute link
			// whose target os.Root itself would refuse.
			if _, err := t.Resolve(filepath.Join(loc.clean, name)); err == nil {
				dirs = append(dirs, name)
			}
		}
	}
	slices.SortFunc(dirs, func(a, b string) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a), strings.ToLower(b)), cmp.Compare(a, b))
	})
	if len(dirs) > maxList {
		dirs, more = dirs[:maxList], true
	}
	return dirs, more, nil
}

// Resolve returns path cleaned when it is a folder inside a root after every
// link in it is followed, and ErrOutside when it is not.
func (t Tree) Resolve(path string) (string, error) {
	loc, err := t.locate(path)
	if err != nil {
		return "", err
	}
	return loc.clean, nil
}

// Open opens the folder at path, reached through its root. What is written
// below /proc/self/fd/<its descriptor> lands in this folder, even when a link
// on the way to it is swapped in the meantime.
func (t Tree) Open(path string) (*os.File, error) {
	loc, err := t.locate(path)
	if err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(loc.root.Path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return r.Open(loc.rel)
}

// Make makes the folder name in the folder at parent and returns its path.
// It refuses a name that is a path, hidden, or holds a control character,
// and a parent that is not a folder inside a root.
func (t Tree) Make(parent, name string) (string, error) {
	switch {
	case name == "", name == ".", name == "..":
		return "", errors.New("The folder needs a name other than . or ..")
	case strings.ContainsRune(name, filepath.Separator):
		return "", errors.New("The folder name must be a single name, not a path.")
	}
	if err := checkRel(name); err != nil {
		return "", err
	}
	loc, err := t.locate(parent)
	if err != nil {
		return "", err
	}
	r, err := os.OpenRoot(loc.root.Path)
	if err != nil {
		return "", err
	}
	defer r.Close()
	if err := r.Mkdir(filepath.Join(loc.rel, name), 0o755); err != nil {
		return "", err
	}
	return filepath.Join(loc.clean, name), nil
}

// locate finds the folder at path inside a root. It cleans the path, refuses
// one that is not written as a path below a root, or that has a hidden or
// control-character name, follows every link, and checks that the target is a
// folder inside a root's resolved path.
func (t Tree) locate(path string) (location, error) {
	if path == "" || !filepath.IsAbs(path) {
		return location{}, ErrOutside
	}
	clean := filepath.Clean(path)

	// Check the path as written against the most specific root it lies under,
	// by the root's own path or the one its links resolve to. A hidden folder
	// is so refused even when it is a link to a visible one, and another way
	// to a root, such as /proc/self/root, is no way in.
	resolved := make([]string, len(t.Roots)) // empty for a root that cannot be used
	lex, lexLen := "", -1
	for i, r := range t.Roots {
		if r.Path == "" || !filepath.IsAbs(r.Path) {
			continue
		}
		written := filepath.Clean(r.Path)
		if rr, err := filepath.EvalSymlinks(written); err == nil {
			resolved[i] = rr
		}
		for _, rp := range []string{written, resolved[i]} {
			if rp == "" || len(rp) <= lexLen {
				continue
			}
			if rel, ok := relInside(rp, clean); ok {
				lex, lexLen = rel, len(rp)
			}
		}
	}
	if lexLen < 0 {
		return location{}, ErrOutside
	}
	if err := checkRel(lex); err != nil {
		return location{}, err
	}

	// A path that does not resolve is judged by the deepest part of it that
	// does, so that a link out of a root is outside whether or not there is
	// something behind it.
	real, missing := filepath.EvalSymlinks(clean)
	if missing != nil {
		var ok bool
		if real, ok = deepest(clean); !ok {
			return location{}, ErrOutside
		}
	}
	// Find the most specific root whose resolved path holds the target, so a
	// root that is itself a link matches either its path or its target.
	var best location
	bestLen := -1
	for i, rr := range resolved {
		if rr == "" || len(rr) <= bestLen {
			continue
		}
		if rel, ok := relInside(rr, real); ok {
			best = location{root: t.Roots[i], rel: rel, clean: clean}
			bestLen = len(rr)
		}
	}
	// A hidden folder that a visible link leads to is not named: the person
	// did not type it.
	if bestLen < 0 || checkRel(best.rel) != nil {
		return location{}, ErrOutside
	}
	// Only now, as the answer for a path outside must not tell what is there.
	if missing != nil {
		return location{}, missing
	}
	info, err := os.Stat(real)
	if err != nil {
		return location{}, err
	}
	if !info.IsDir() {
		return location{}, errors.New("The path is not a folder.")
	}
	return best, nil
}

// deepest resolves the deepest part of the absolute path that exists. It
// returns false when that part is a link that leads to nothing.
func deepest(path string) (string, bool) {
	for p := path; ; p = filepath.Dir(p) {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return real, true
		}
		if _, err := os.Lstat(p); err == nil || p == filepath.Dir(p) {
			return "", false
		}
	}
}

// relInside returns path relative to root when path is root or lies under
// it, and false otherwise.
func relInside(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return rel, true
}

// checkRel refuses a relative path with a hidden component or a component
// that is not UTF-8 or holds a control character, such as a newline.
func checkRel(rel string) error {
	if rel == "." || rel == "" {
		return nil
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if strings.HasPrefix(part, ".") {
			return fmt.Errorf("%w The folder %q is hidden.", ErrOutside, part)
		}
		if !utf8.ValidString(part) || strings.ContainsFunc(part, unicode.IsControl) {
			return fmt.Errorf("%w The folder name holds a control character.", ErrOutside)
		}
	}
	return nil
}

// usableName reports whether List shows a folder of that name: one with a
// leading dot is never listed, and neither is one that cannot be taken back.
func usableName(name string) bool {
	return !strings.HasPrefix(name, ".") && utf8.ValidString(name) &&
		!strings.ContainsFunc(name, unicode.IsControl)
}
