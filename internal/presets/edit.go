// SPDX-License-Identifier: AGPL-3.0-or-later

package presets

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// The edits work on the tree in memory; the caller writes it with Write. An
// edit that returns an error has changed nothing: it looks at everything
// first and only then changes the tree. No two entries share a map or a slice,
// so changing one never changes another.

var (
	// ErrNameTaken is the refusal of a name that another preset or folder of
	// the folder has, ignoring case.
	ErrNameTaken = errors.New("A preset or folder of that name is already in this folder. Choose another name.")
	// ErrCaseOnly is the refusal of a rename that changes only the case.
	ErrCaseOnly = errors.New("The new name differs from the old one only in case. Choose a different name.")
	// ErrTooDeep is the refusal of a folder that would nest too deep.
	ErrTooDeep = fmt.Errorf("Folders nest at most %d levels. Choose a folder higher up.", maxLevels)
	// ErrIntoItself is the refusal to move a folder into itself or below.
	ErrIntoItself = errors.New("A folder cannot move into itself or into a folder below it. Choose another folder.")
	// ErrNoFolders is the answer for an edit that needs folders in the print
	// list, which is flat.
	ErrNoFolders = errors.New("Print presets are not kept in folders.")
	// ErrOtherTree is the refusal to take an entry from scan to print or back.
	ErrOtherTree = errors.New("A preset cannot go from scan to print or back.")
	// ErrTop is the refusal to rename, move, copy or delete the top folder.
	ErrTop = errors.New("The top folder cannot be renamed, moved, copied or deleted.")
	// ErrBadValues is the refusal of values that do not fit a preset. The
	// error that wraps it names the key.
	ErrBadValues = errors.New("The values do not fit a preset")
)

// found is an entry of the tree. The top of the scan tree has no parent. The
// parent of a print preset is a view of the print list that shares its map.
type found struct {
	parent   *Folder
	name     string
	isPreset bool
	preset   Values
	folder   *Folder
}

func unreadable(problem string) error {
	return fmt.Errorf("%w: %s", ErrUnreadableEntry, problem)
}

// descend walks down the folders by name. The print list is the one folder of
// its tree.
func (f *File) descend(t Tree, names []string) (*Folder, error) {
	if t == Print {
		if len(names) != 0 {
			return nil, ErrNoEntry
		}
		return &Folder{Presets: f.Print}, nil
	}
	d := f.top()
	for _, n := range names {
		sub := d.Folders[n]
		if sub == nil {
			return nil, ErrNoEntry
		}
		d = sub
	}
	return d, nil
}

// folder finds the folder r names, to put something into it. A name that is a
// preset as well is refused, as a Ref cannot say which is meant, and so is a
// folder whose keys have the wrong shape, as nothing can be put in it.
func (f *File) folder(r Ref) (*Folder, error) {
	d, err := f.descend(r.Tree, r.Path)
	if err != nil {
		return nil, err
	}
	if r.Tree == Print {
		if problem := shapeProblem(f.PrintExtra, "presets"); problem != "" {
			return nil, unreadable(problem)
		}
		return d, nil
	}
	if n := len(r.Path); n > 0 {
		parent, _ := f.descend(Scan, r.Path[:n-1])
		if parent.ambiguous(r.Path[n-1]) {
			return nil, unreadable(sameName)
		}
	}
	if problem := shapeProblem(d.Extra, "settings", "presets", "folders"); problem != "" {
		return nil, unreadable(problem)
	}
	return d, nil
}

// lookup finds the preset or folder r names.
func (f *File) lookup(r Ref) (found, error) {
	if r.Tree == Print {
		if len(r.Path) != 1 {
			return found{}, ErrNoEntry
		}
		v, ok := f.Print[r.Path[0]]
		if !ok {
			return found{}, ErrNoEntry
		}
		return found{parent: &Folder{Presets: f.Print}, name: r.Path[0], isPreset: true, preset: v}, nil
	}
	n := len(r.Path)
	if n == 0 {
		return found{folder: f.top()}, nil
	}
	parent, err := f.descend(Scan, r.Path[:n-1])
	if err != nil {
		return found{}, err
	}
	name := r.Path[n-1]
	if parent.ambiguous(name) {
		return found{}, unreadable(sameName)
	}
	if v, ok := parent.Presets[name]; ok {
		return found{parent: parent, name: name, isPreset: true, preset: v}, nil
	}
	if sub := parent.Folders[name]; sub != nil {
		return found{parent: parent, name: name, folder: sub}, nil
	}
	return found{}, ErrNoEntry
}

// ensure gives the file the containers a hand-made one may lack. It is called
// once an edit is sure to go through.
func (f *File) ensure() {
	if f.Scan == nil {
		f.Scan = &Folder{}
	}
	if f.Print == nil {
		f.Print = map[string]Values{}
	}
}

func (d *Folder) ensure() {
	if d.Settings == nil {
		d.Settings = Values{}
	}
	if d.Presets == nil {
		d.Presets = map[string]Values{}
	}
	if d.Folders == nil {
		d.Folders = map[string]*Folder{}
	}
}

// target is a folder that folder found earlier, ready to be changed.
func (f *File) target(r Ref) *Folder {
	f.ensure()
	d, _ := f.folder(r)
	d.ensure()
	return d
}

// clashes reports whether name is taken in d. With replace, a preset of
// exactly that name is not in the way.
func (d *Folder) clashes(name string, replace bool) bool {
	want := fold(name)
	for n := range d.Presets {
		if fold(n) == want && !(replace && n == name) {
			return true
		}
	}
	for n := range d.Folders {
		if fold(n) == want {
			return true
		}
	}
	return false
}

// checkWritten checks values that are about to be written: valid JSON, and no key
// of the wrong JSON type.
func checkWritten(t Tree, v Values) error {
	for _, k := range sortedNames(v) {
		if !json.Valid(v[k]) {
			return fmt.Errorf("%w: the value of %q is not JSON", ErrBadValues, k)
		}
	}
	if problem, _ := checkValues(fieldsOf(t), v); problem != "" {
		return fmt.Errorf("%w: %s", ErrBadValues, problem)
	}
	return nil
}

// sameValue compares two values as compact JSON. null and nothing are the
// same: both leave the field to the form's default.
func sameValue(a, b json.RawMessage) bool {
	if isNull(a) {
		a = nil
	}
	if isNull(b) {
		b = nil
	}
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return false
	}
	return bytes.Equal(ca.Bytes(), cb.Bytes())
}

func (v Values) clone() Values {
	if v == nil {
		return nil
	}
	out := make(Values, len(v))
	for k, raw := range v {
		out[k] = slices.Clone(raw)
	}
	return out
}

func cloneRaw(m map[string]json.RawMessage) map[string]json.RawMessage {
	return Values(m).clone()
}

func clonePresets(m map[string]Values) map[string]Values {
	if m == nil {
		return nil
	}
	out := make(map[string]Values, len(m))
	for k, v := range m {
		out[k] = v.clone()
	}
	return out
}

// clone copies a folder and everything in it.
func (d *Folder) clone() *Folder {
	if d == nil {
		return nil
	}
	out := &Folder{Settings: d.Settings.clone(), Presets: clonePresets(d.Presets), Extra: cloneRaw(d.Extra)}
	if d.Folders != nil {
		out.Folders = make(map[string]*Folder, len(d.Folders))
		for k, sub := range d.Folders {
			out.Folders[k] = sub.clone()
		}
	}
	return out
}

func (f *File) clone() *File {
	return &File{
		Version:    f.Version,
		Scan:       f.Scan.clone(),
		Print:      clonePresets(f.Print),
		Extra:      cloneRaw(f.Extra),
		PrintExtra: cloneRaw(f.PrintExtra),
	}
}

// count is the number of presets and of folders below d, at any depth.
func (d *Folder) count() (presets, folders int) {
	presets = len(d.Presets)
	for _, sub := range d.Folders {
		folders++
		if sub != nil {
			p, f := sub.count()
			presets, folders = presets+p, folders+f
		}
	}
	return presets, folders
}

// height is how many levels of folders are below d.
func (d *Folder) height() int {
	h := 0
	for _, sub := range d.Folders {
		if sub != nil {
			h = max(h, 1+sub.height())
		}
	}
	return h
}

// Save stores a preset in a folder. It keeps of the captured values only those
// that the folder does not give already, so that the preset goes on following
// the folder for the rest. A value that is the form's default is not left out
// for that: the folder may change later. The answer is ErrNameTaken for a name
// that is in use, unless replace is set and the name is that of a preset.
func (f *File) Save(folder Ref, name string, captured Values, replace bool) error {
	d, err := f.folder(folder)
	if err != nil {
		return err
	}
	if err := CheckName(name); err != nil {
		return err
	}
	if err := checkWritten(folder.Tree, captured); err != nil {
		return err
	}
	var inherited []Resolved
	if folder.Tree == Scan {
		if inherited, err = f.Resolve(folder); err != nil {
			return err
		}
	}
	if d.clashes(name, replace) {
		return ErrNameTaken
	}

	own := Values{}
	for k, raw := range captured {
		i := slices.IndexFunc(inherited, func(r Resolved) bool { return r.Key == k })
		if i >= 0 && sameValue(inherited[i].Value, raw) {
			continue
		}
		own[k] = slices.Clone(raw)
	}
	f.target(folder).Presets[name] = own
	return nil
}

// Update writes the keys into the preset itself, and never into a folder.
func (f *File) Update(r Ref, changed Values) error {
	e, err := f.lookup(r)
	if err != nil {
		return err
	}
	if !e.isPreset {
		return ErrNoEntry
	}
	if err := checkWritten(r.Tree, changed); err != nil {
		return err
	}
	if _, bad := e.preset[notObject]; bad {
		return unreadable("this is not an object")
	}
	f.ensure()
	e, _ = f.lookup(r)
	v := e.preset
	if v == nil {
		v = Values{}
	}
	for k, raw := range changed {
		v[k] = slices.Clone(raw)
	}
	e.parent.Presets[e.name] = v
	return nil
}

// Set is the edit of the Settings tab, on a preset or a folder: the keys of
// set are written, a null among them clears the field to the form's default,
// and the keys of inherit are removed, so the entry takes them from the
// folder above again.
func (f *File) Set(r Ref, set Values, inherit []string) error {
	e, err := f.lookup(r)
	if err != nil {
		return err
	}
	if err := checkWritten(r.Tree, set); err != nil {
		return err
	}
	for _, k := range inherit {
		if _, both := set[k]; both {
			return fmt.Errorf("%w: %q is both set and left to the folder above", ErrBadValues, k)
		}
	}
	own := e.preset
	if !e.isPreset {
		if problem := shapeProblem(e.folder.Extra, "settings"); problem != "" {
			return unreadable(problem)
		}
		own = e.folder.Settings
	}
	if _, bad := own[notObject]; bad {
		return unreadable("this is not an object")
	}

	f.ensure()
	e, _ = f.lookup(r)
	if e.isPreset {
		own = e.preset
		if own == nil {
			own = Values{}
		}
		e.parent.Presets[e.name] = own
	} else {
		e.folder.ensure()
		own = e.folder.Settings
	}
	for k, raw := range set {
		own[k] = slices.Clone(raw)
	}
	for _, k := range inherit {
		delete(own, k)
	}
	return nil
}

// NewFolder makes an empty folder in parent.
func (f *File) NewFolder(parent Ref, name string) error {
	if parent.Tree == Print {
		return ErrNoFolders
	}
	d, err := f.folder(parent)
	if err != nil {
		return err
	}
	if err := CheckName(name); err != nil {
		return err
	}
	if len(parent.Path)+1 > maxLevels {
		return ErrTooDeep
	}
	if d.NameTaken(name) {
		return ErrNameTaken
	}
	d = f.target(parent)
	d.Folders[name] = &Folder{Settings: Values{}, Presets: map[string]Values{}, Folders: map[string]*Folder{}}
	return nil
}

// Rename gives a preset or a folder another name. A change of case alone is
// refused: on a disk that ignores case the two names would be one, and the
// list would show both as one.
func (f *File) Rename(r Ref, name string) error {
	e, err := f.lookup(r)
	if err != nil {
		return err
	}
	if e.parent == nil {
		return ErrTop
	}
	if err := CheckName(name); err != nil {
		return err
	}
	switch {
	case name == e.name:
		return nil
	case fold(name) == fold(e.name):
		return ErrCaseOnly
	case e.parent.NameTaken(name):
		return ErrNameTaken
	}
	if e.isPreset {
		delete(e.parent.Presets, e.name)
		e.parent.Presets[name] = e.preset
	} else {
		delete(e.parent.Folders, e.name)
		e.parent.Folders[name] = e.folder
	}
	return nil
}

// Delete removes a preset, or a folder with all that is in it. It counts what
// goes: a preset is one preset, and a folder is the presets and the folders
// below it, not itself.
func (f *File) Delete(r Ref) (presets, folders int, err error) {
	e, err := f.lookup(r)
	if err != nil {
		return 0, 0, err
	}
	if e.parent == nil {
		return 0, 0, ErrTop
	}
	if e.isPreset {
		delete(e.parent.Presets, e.name)
		return 1, 0, nil
	}
	presets, folders = e.folder.count()
	delete(e.parent.Folders, e.name)
	return presets, folders, nil
}

// Change is one field that comes to another value, as the form's default
// when nil.
type Change struct {
	Key      string
	From, To json.RawMessage
}

// changes lists the fields whose value differs, in the order of the table.
func changes(before, after []Resolved) []Change {
	var out []Change
	for i, b := range before {
		if a := after[i]; !sameValue(b.Value, a.Value) {
			out = append(out, Change{Key: b.Key, From: slices.Clone(b.Value), To: slices.Clone(a.Value)})
		}
	}
	return out
}

// MoveChanges lists what the entry takes on when it moves into to: the
// fields that resolve to another value there. A preset keeps its own values,
// so these are the ones it took from the folders above. For a folder, it is
// what the folder passes down.
func (f *File) MoveChanges(r Ref, to Ref) ([]Change, error) {
	before, err := f.Resolve(r)
	if err != nil {
		return nil, err
	}
	moved := f.clone()
	if err := moved.Move(r, to); err != nil {
		return nil, err
	}
	after, err := moved.Resolve(to.child(r.Path[len(r.Path)-1]))
	if err != nil {
		return nil, err
	}
	return changes(before, after), nil
}

// FolderMoveChanges lists the presets below a folder, by where they are now,
// whose values change when the folder moves into to.
func (f *File) FolderMoveChanges(r, to Ref) ([]Ref, error) {
	e, err := f.lookup(r)
	if err != nil {
		return nil, err
	}
	if e.isPreset || e.parent == nil {
		return nil, ErrNoEntry
	}
	moved := f.clone()
	if err := moved.Move(r, to); err != nil {
		return nil, err
	}
	now := to.child(r.Path[len(r.Path)-1])

	var out []Ref
	var walk func(d *Folder, old, now Ref) error
	walk = func(d *Folder, old, now Ref) error {
		for _, name := range sortedNames(d.Folders) {
			if sub := d.Folders[name]; sub != nil {
				if err := walk(sub, old.child(name), now.child(name)); err != nil {
					return err
				}
			}
		}
		for _, name := range sortedNames(d.Presets) {
			before, err := f.Resolve(old.child(name))
			if err != nil {
				continue // a preset that cannot be read has no values to change
			}
			after, err := moved.Resolve(now.child(name))
			if err != nil {
				return err
			}
			if len(changes(before, after)) > 0 {
				out = append(out, old.child(name))
			}
		}
		return nil
	}
	if err := walk(e.folder, r, now); err != nil {
		return nil, err
	}
	return out, nil
}

// hasPrefix reports whether path is, or is below, prefix.
func hasPrefix(path, prefix []string) bool {
	return len(path) >= len(prefix) && slices.Equal(path[:len(prefix)], prefix)
}

// Move puts a preset or a folder into another folder of the scan tree. Its own
// values stay as they are, so what it takes from the folders above may change:
// MoveChanges tells what.
func (f *File) Move(r, to Ref) error {
	if r.Tree == Print || to.Tree == Print {
		return ErrNoFolders
	}
	e, err := f.lookup(r)
	if err != nil {
		return err
	}
	if e.parent == nil {
		return ErrTop
	}
	dest, err := f.folder(to)
	if err != nil {
		return err
	}
	if !e.isPreset && hasPrefix(to.Path, r.Path) {
		return ErrIntoItself
	}
	if dest == e.parent {
		return nil
	}
	if !e.isPreset && len(to.Path)+1+e.folder.height() > maxLevels {
		return ErrTooDeep
	}
	if dest.NameTaken(e.name) {
		return ErrNameTaken
	}
	// Whatever is wrong with the folder would be wrong with what moves in.
	if _, err := f.Resolve(to); err != nil {
		return err
	}

	dest.ensure()
	if e.isPreset {
		delete(e.parent.Presets, e.name)
		dest.Presets[e.name] = e.preset
	} else {
		delete(e.parent.Folders, e.name)
		dest.Folders[e.name] = e.folder
	}
	return nil
}

// Duplicate copies a preset, or a folder with all that is in it, into a
// folder of the same tree under a new name.
func (f *File) Duplicate(r, to Ref, name string) error {
	if r.Tree != to.Tree {
		return ErrOtherTree
	}
	e, err := f.lookup(r)
	if err != nil {
		return err
	}
	if e.parent == nil {
		return ErrTop
	}
	dest, err := f.folder(to)
	if err != nil {
		return err
	}
	if err := CheckName(name); err != nil {
		return err
	}
	if !e.isPreset && len(to.Path)+1+e.folder.height() > maxLevels {
		return ErrTooDeep
	}
	if dest.NameTaken(name) {
		return ErrNameTaken
	}
	if to.Tree == Scan {
		if _, err := f.Resolve(to); err != nil {
			return err
		}
	}

	// The copy is made before it is put in, as the folder may be in itself.
	dest.ensure()
	if e.isPreset {
		dest.Presets[name] = e.preset.clone()
		if dest.Presets[name] == nil {
			dest.Presets[name] = Values{}
		}
	} else {
		dest.Folders[name] = e.folder.clone()
	}
	return nil
}
