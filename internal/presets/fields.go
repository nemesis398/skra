// SPDX-License-Identifier: AGPL-3.0-or-later

package presets

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Kind is what a field holds.
type Kind int

const (
	Text Kind = iota // any text
	Enum             // one of the texts in Field.Allowed
	Int              // a whole number from Field.Min to Field.Max
	Bool             // true or false
)

// Field is one key a preset or a folder can set.
type Field struct {
	Key      string
	Kind     Kind
	Allowed  []string // the values of an Enum
	Min, Max int      // the bounds of an Int
	// Fills is the part of the scan form the field belongs to: start, save
	// or send. The print row has no parts, so there it is empty.
	Fills string
}

// ScanFields are the keys of the scan tree, in the order they are shown.
var ScanFields = []Field{
	{Key: "scanner", Kind: Text, Fills: "start"},
	{Key: "source", Kind: Enum, Allowed: []string{"glass", "feeder", "feeder-duplex"}, Fills: "start"},
	{Key: "blank", Kind: Enum, Allowed: []string{"leave-out", "keep"}, Fills: "start"},
	{Key: "color", Kind: Enum, Allowed: []string{"color", "gray", "bw"}, Fills: "start"},
	// The bounds are minDPI and maxDPI of internal/web, which refuses a scan
	// outside them.
	{Key: "resolution", Kind: Int, Min: 100, Max: 600, Fills: "start"},
	{Key: "size", Kind: Enum, Allowed: []string{"Auto", "A4", "Letter", "A3"}, Fills: "start"},
	{Key: "turn", Kind: Enum, Allowed: []string{"none", "upright", "a3-90", "a3-180", "a3-270"}, Fills: "start"},
	{Key: "format", Kind: Enum, Allowed: []string{"pdf", "png", "jpeg"}, Fills: "save"},
	{Key: "destination", Kind: Enum, Allowed: []string{"folder", "paperless"}, Fills: "save"},
	{Key: "folder", Kind: Text, Fills: "save"},
	{Key: "title", Kind: Text, Fills: "save"},
	{Key: "split_name", Kind: Text, Fills: "save"},
	{Key: "searchable", Kind: Bool, Fills: "save"},
	{Key: "document_type", Kind: Text, Fills: "send"},
	{Key: "correspondent", Kind: Text, Fills: "send"},
}

// PrintFields are the keys of a print preset, in the order they are shown.
var PrintFields = []Field{
	{Key: "printer", Kind: Text},
	{Key: "sides", Kind: Enum, Allowed: []string{"one-sided", "two-sided-long-edge", "two-sided-short-edge"}},
	{Key: "color", Kind: Enum, Allowed: []string{"color", "monochrome"}},
	{Key: "quality", Kind: Enum, Allowed: []string{"draft", "normal", "high"}},
	{Key: "paper", Kind: Text},
	{Key: "tray", Kind: Text},
	{Key: "type", Kind: Text},
	{Key: "borderless", Kind: Bool},
	{Key: "pages", Kind: Text},
	{Key: "per_sheet", Kind: Int, Min: 1, Max: 16},
	{Key: "scaling", Kind: Enum, Allowed: []string{"fit", "actual"}},
	{Key: "copies", Kind: Int, Min: 1, Max: 99},
	{Key: "hold", Kind: Bool},
}

// fieldsOf returns the field table of a tree.
func fieldsOf(t Tree) []Field {
	if t == Print {
		return PrintFields
	}
	return ScanFields
}

// check looks at the value of a field. A value of the wrong JSON type is a
// problem, and one of the right type that skrá does not know is a warning.
// null is neither, as it clears the field.
func (fd Field) check(raw json.RawMessage) (problem, warning string) {
	if isNull(raw) {
		return "", ""
	}
	known := true
	switch fd.Kind {
	case Text, Enum:
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return fmt.Sprintf("%q is not a text", fd.Key), ""
		}
		known = fd.Kind == Text || slices.Contains(fd.Allowed, s)
	case Int:
		var n json.Number
		// A json.Number takes a number in quotes as well.
		if raw[0] == '"' || json.Unmarshal(raw, &n) != nil {
			return fmt.Sprintf("%q is not a number", fd.Key), ""
		}
		i, err := strconv.Atoi(n.String())
		known = err == nil && i >= fd.Min && i <= fd.Max
	case Bool:
		var b bool
		if json.Unmarshal(raw, &b) != nil {
			return fmt.Sprintf("%q is neither true nor false", fd.Key), ""
		}
	}
	if !known {
		return "", fmt.Sprintf("%q has the value %s, which skrá does not know", fd.Key, raw)
	}
	return "", ""
}

// checkValues checks the own values of a preset or a folder. problem names
// every key of the wrong JSON type; warnings are the known keys with unknown
// values, in the order of the table, and then the unknown keys.
func checkValues(fields []Field, v Values) (problem string, warnings []string) {
	if _, ok := v[notObject]; ok {
		return "this is not an object", nil
	}
	var problems []string
	known := make(map[string]bool, len(fields))
	for _, fd := range fields {
		known[fd.Key] = true
		raw, ok := v[fd.Key]
		if !ok {
			continue
		}
		p, w := fd.check(raw)
		if p != "" {
			problems = append(problems, p)
		}
		if w != "" {
			warnings = append(warnings, w)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(v)) {
		if !known[k] {
			warnings = append(warnings, unknownKey(k))
		}
	}
	return strings.Join(problems, ", "), warnings
}

func unknownKey(k string) string {
	return fmt.Sprintf("%q is a key skrá does not know", k)
}

func isNull(raw json.RawMessage) bool { return string(raw) == "null" }

// maxNameRunes is the longest name of a preset or a folder, in characters.
const maxNameRunes = 100

// separator stands between the names of a path on screen and in the history.
const separator = "▸"

// CheckName refuses a name a preset or a folder cannot have. Load takes
// such a name from a file all the same, as a person wrote it, and Entries
// warns about it.
func CheckName(name string) error {
	switch {
	case name == "":
		return errors.New("The name is empty.")
	case !utf8.ValidString(name):
		return errors.New("The name is not UTF-8 text.")
	case utf8.RuneCountInString(name) > maxNameRunes:
		return fmt.Errorf("The name is longer than %d characters.", maxNameRunes)
	case strings.ContainsFunc(name, unicode.IsControl):
		return errors.New("The name holds a control character, such as a tab or a line break.")
	case strings.Contains(name, separator):
		return fmt.Errorf("The name holds %s, which separates folders.", separator)
	case strings.TrimSpace(name) != name:
		return errors.New("The name starts or ends with a space.")
	}
	return nil
}

// NameTaken reports whether a preset or a folder in d has that name,
// ignoring case: on screen the two would read as one entry.
func (d *Folder) NameTaken(name string) bool {
	want := fold(name)
	for n := range d.Presets {
		if fold(n) == want {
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

// fold gives two names that differ only in case the same text. The way over
// upper case brings together letters with two lower-case forms, such as σ
// and ς.
func fold(name string) string { return strings.ToLower(strings.ToUpper(name)) }
