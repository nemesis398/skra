// SPDX-License-Identifier: AGPL-3.0-or-later

package presets

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// maxLevels is how many levels folders nest below the top of the scan tree.
const maxLevels = 8

var (
	// ErrNoEntry is the answer for a preset or a folder that is not there.
	ErrNoEntry = errors.New("There is no such preset.")
	// ErrUnreadableEntry is the answer for an entry with a Problem. The
	// error that wraps it names the problem.
	ErrUnreadableEntry = errors.New("The preset cannot be read")
)

// Entry is one preset or folder in a list.
type Entry struct {
	Ref    Ref
	Folder bool
	// Problem says why the entry cannot be read; empty when it can. Such an
	// entry is listed and kept in the file, but not picked.
	Problem string
	// Warnings are unknown keys, known keys with unknown values, and a name
	// against the rules. The entry can be picked.
	Warnings []string
}

// Entries lists a tree depth first, folders before presets at each level and
// each by name. Everything in a folder with a problem has that problem too,
// as a preset that misses what its folder says could send a document to
// where nobody meant it to go. The one exception is a folder whose only
// problem is that a preset beside it has its name: the two share a path, but
// what is inside the folder has one of its own and can be read.
//
// Of folders that nest too deep the first is listed, with its problem, and
// what is in it is not.
//
// The top of the tree, a Ref without a path, comes first when it has a
// problem or a warning of its own, and is left out otherwise.
func (f *File) Entries(t Tree) []Entry {
	top := Entry{Ref: Ref{Tree: t}, Folder: true}
	var rest []Entry
	if t == Print {
		top.Problem = shapeProblem(f.PrintExtra, "presets")
		top.Warnings = unknownKeys(f.PrintExtra)
		rest = level(top.Ref, &Folder{Presets: f.Print}, top.Problem)
	} else {
		d := f.top()
		top.Problem, top.Warnings = d.check(0)
		rest = level(top.Ref, d, top.Problem)
	}
	if top.Problem == "" && len(top.Warnings) == 0 {
		return rest
	}
	return append([]Entry{top}, rest...)
}

// level lists what is in the folder d at r. above is the problem of d or of
// a folder around it, a name shared with a preset left out.
func level(r Ref, d *Folder, above string) []Entry {
	alike := map[string]int{}
	for n := range d.Folders {
		alike[fold(n)]++
	}
	for n := range d.Presets {
		alike[fold(n)]++
	}
	// finish adds what the name of an entry and the folder around it bring.
	finish := func(e Entry, name string) Entry {
		switch {
		case d.ambiguous(name):
			e.Problem = join(e.Problem, sameName)
		case alike[fold(name)] > 1:
			e.Warnings = append(e.Warnings, "Another name in this folder differs only in case.")
		}
		if err := CheckName(name); err != nil {
			e.Warnings = append(e.Warnings, err.Error())
		}
		if e.Problem == "" {
			e.Problem = above
		}
		return e
	}

	var out []Entry
	for _, name := range sortedNames(d.Folders) {
		sub, e := d.Folders[name], Entry{Ref: r.child(name), Folder: true}
		e.Problem, e.Warnings = sub.check(len(e.Ref.Path))
		inside := cmp.Or(e.Problem, above)
		out = append(out, finish(e, name))
		if len(e.Ref.Path) <= maxLevels {
			out = append(out, level(e.Ref, sub, inside)...)
		}
	}
	for _, name := range sortedNames(d.Presets) {
		e := Entry{Ref: r.child(name)}
		e.Problem, e.Warnings = checkValues(fieldsOf(r.Tree), d.Presets[name])
		out = append(out, finish(e, name))
	}
	return out
}

// sameName is the problem of a preset and a folder that share one path. It is
// theirs alone and not that of the entries in the folder.
const sameName = "a preset and a folder here have the same name"

// ambiguous reports whether name is both a preset and a folder in d, so that
// a path cannot say which of the two it means.
func (d *Folder) ambiguous(name string) bool {
	_, preset := d.Presets[name]
	_, folder := d.Folders[name]
	return preset && folder
}

// check looks at the folder itself, not at what is in it. depth is its level
// below the top.
func (d *Folder) check(depth int) (problem string, warnings []string) {
	if depth > maxLevels {
		problem = fmt.Sprintf("folders nest at most %d levels", maxLevels)
	}
	settings, warnings := checkValues(ScanFields, d.Settings)
	shape := shapeProblem(d.Extra, "settings", "presets", "folders")
	return join(problem, shape, settings), append(unknownKeys(d.Extra), warnings...)
}

// shapeProblem names the keys of a folder whose value has the wrong shape.
// Load puts those into the extra keys, where they are kept as they are.
func shapeProblem(extra map[string]json.RawMessage, keys ...string) string {
	if _, ok := extra[notObject]; ok {
		return "this is not an object"
	}
	var problems []string
	for _, k := range keys {
		if _, ok := extra[k]; ok {
			problems = append(problems, fmt.Sprintf("%q is not an object", k))
		}
	}
	return join(problems...)
}

func unknownKeys(extra map[string]json.RawMessage) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(extra)) {
		switch k {
		case notObject, "settings", "presets", "folders":
		default:
			out = append(out, unknownKey(k))
		}
	}
	return out
}

// join puts the texts that are not empty into one.
func join(texts ...string) string {
	return strings.Join(slices.DeleteFunc(texts, func(s string) bool { return s == "" }), ", ")
}

// sortedNames gives the names of m in the order they are shown: ignoring
// case, and byte by byte where that leaves two the same.
func sortedNames[V any](m map[string]V) []string {
	return slices.SortedFunc(maps.Keys(m), func(a, b string) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a), strings.ToLower(b)), cmp.Compare(a, b))
	})
}

// Resolved is what one field of a preset comes to.
type Resolved struct {
	Key string
	// Value is nil for the form's own default: nothing sets the field, the
	// nearest that does clears it, or its value is one skrá does not know.
	Value json.RawMessage
	// From is the folder that set or cleared the field, or the resolved
	// entry itself when Own is true. When nothing sets the field it is the
	// zero Ref, which reads like the top folder, so look at Value first.
	From Ref
	Own  bool
	// Warning names a value skrá does not know.
	Warning string
}

// Resolve works out a preset: for each field of the tree, in the order of
// its table, the value set nearest to the preset, from the preset itself up
// to the top folder. A folder resolves the same way, to what it passes down.
//
// A value skrá does not know leaves the field unset and is not looked for
// further up: whoever wrote it wanted something else than the folder gives.
//
// The error is ErrNoEntry when there is no such entry, and ErrUnreadableEntry
// when it or a folder around it has a problem.
func (f *File) Resolve(r Ref) ([]Resolved, error) {
	chain, err := f.chain(r)
	if err != nil {
		return nil, err
	}
	fields := fieldsOf(r.Tree)
	out := make([]Resolved, 0, len(fields))
	for _, fd := range fields {
		row := Resolved{Key: fd.Key}
		for i, v := range slices.Backward(chain) {
			raw, ok := v[fd.Key]
			if !ok {
				continue
			}
			row.Own = i == len(chain)-1
			row.From = Ref{Tree: r.Tree, Path: slices.Clone(r.Path[:min(i, len(r.Path))])}
			if row.Own {
				row.From.Path = slices.Clone(r.Path)
			}
			_, row.Warning = fd.check(raw)
			if row.Warning == "" && !isNull(raw) {
				row.Value = raw
			}
			break
		}
		if len(row.From.Path) == 0 {
			row.From.Path = nil
		}
		out = append(out, row)
	}
	return out, nil
}

// chain returns the values that make up an entry, from the top folder down
// to its own. A print preset is alone in its chain.
func (f *File) chain(r Ref) ([]Values, error) {
	unreadable := func(problem string) error {
		return fmt.Errorf("%w: %s", ErrUnreadableEntry, problem)
	}
	if r.Tree == Print {
		if len(r.Path) != 1 {
			return nil, ErrNoEntry
		}
		v, ok := f.Print[r.Path[0]]
		if !ok {
			return nil, ErrNoEntry
		}
		if problem, _ := checkValues(PrintFields, v); problem != "" {
			return nil, unreadable(problem)
		}
		return []Values{v}, nil
	}

	d := f.top()
	var chain []Values
	for depth := 0; ; depth++ {
		if problem, _ := d.check(depth); problem != "" {
			return nil, unreadable(problem)
		}
		chain = append(chain, d.Settings)
		if depth == len(r.Path) {
			return chain, nil
		}
		name, last := r.Path[depth], depth == len(r.Path)-1
		// Further up the path the name can only mean the folder.
		if last && d.ambiguous(name) {
			return nil, unreadable(sameName)
		}
		if v, ok := d.Presets[name]; ok && last {
			if problem, _ := checkValues(ScanFields, v); problem != "" {
				return nil, unreadable(problem)
			}
			return append(chain, v), nil
		}
		sub, ok := d.Folders[name]
		if !ok {
			return nil, ErrNoEntry
		}
		d = sub
	}
}
