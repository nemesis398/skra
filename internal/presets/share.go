// SPDX-License-Identifier: AGPL-3.0-or-later

package presets

import (
	"encoding/json"
	"errors"
	"fmt"
)

// maxImport is the biggest preset Import takes. A preset is a few lines.
const maxImport = 64 << 10

var (
	// ErrTooBig is the refusal of an import that is bigger than 64 KiB.
	ErrTooBig = errors.New("The file is bigger than 64 KiB, which is too much for one preset.")
	// ErrBadImport is the refusal of an import that is not a preset. The error
	// that wraps it says what is wrong.
	ErrBadImport = errors.New("This is not a preset file")
)

// Export gives a preset as one JSON object that stands alone: each field of
// its table holds the value the preset resolves to, from the preset itself or
// from a folder above, or null when it resolves to nothing. Keys that skrá
// does not know are kept as they are.
func (f *File) Export(r Ref) ([]byte, error) {
	e, err := f.lookup(r)
	if err != nil {
		return nil, err
	}
	if !e.isPreset {
		return nil, ErrNoEntry
	}
	rows, err := f.Resolve(r)
	if err != nil {
		return nil, err
	}
	out := object{keys: map[string]json.RawMessage{}}
	for _, row := range rows {
		if row.Value == nil {
			out.keys[row.Key] = json.RawMessage("null")
		} else {
			out.keys[row.Key] = row.Value
		}
	}
	for k, v := range e.preset {
		if _, known := out.keys[k]; !known {
			out.keys[k] = v
		}
	}
	data, err := out.indented()
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// Import stores a preset, as Export gives it or as a person wrote it, in a
// folder. The values are kept as they are, nulls included: unlike Save, it
// does not leave out what the folder gives. The file is checked as a file of
// presets is when it is read: valid UTF-8 and JSON, not nested deeper than a
// file may be, no key twice, and no known key of the wrong JSON type. A value
// that skrá does not know is stored all the same.
func (f *File) Import(folder Ref, name string, data []byte, replace bool) error {
	if len(data) > maxImport {
		return ErrTooBig
	}
	d, err := f.folder(folder)
	if err != nil {
		return err
	}
	if err := CheckName(name); err != nil {
		return err
	}
	v, err := parseImport(data)
	if err != nil {
		return err
	}
	if problem, _ := checkValues(fieldsOf(folder.Tree), v); problem != "" {
		return fmt.Errorf("%w: %s", ErrBadImport, problem)
	}
	if folder.Tree == Scan {
		if _, err := f.Resolve(folder); err != nil {
			return err
		}
	}
	if d.clashes(name, replace) {
		return ErrNameTaken
	}
	f.target(folder).Presets[name] = v
	return nil
}

// parseImport reads one JSON object into values that share nothing with data.
func parseImport(data []byte) (Values, error) {
	bad := func(reason string) error { return fmt.Errorf("%w: %s", ErrBadImport, reason) }
	p := parser{data: data}
	keys, ok, err := func() (map[string]member, bool, error) {
		if err := p.valid(); err != nil {
			return nil, false, err
		}
		return p.object(member{raw: data})
	}()
	if syn, is := errors.AsType[*SyntaxError](err); is {
		return nil, bad(fmt.Sprintf("it is not valid at line %d: %s", syn.Line, syn.Reason))
	}
	if err != nil {
		return nil, bad(err.Error())
	}
	if !ok {
		return nil, bad("it is not a JSON object")
	}
	// The decoder copied each value out of data.
	return values(keys), nil
}
