// SPDX-License-Identifier: AGPL-3.0-or-later

package presets

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// resolve gives the rows of a ref by key, and checks that there is one for
// each field of its tree, in the order of the table.
func resolve(t *testing.T, f *File, r Ref) map[string]Resolved {
	t.Helper()
	rows, err := f.Resolve(r)
	if err != nil {
		t.Fatalf("Resolve(%s): %v", r, err)
	}
	fields := ScanFields
	if r.Tree == Print {
		fields = PrintFields
	}
	if len(rows) != len(fields) {
		t.Fatalf("%d rows, want %d", len(rows), len(fields))
	}
	out := map[string]Resolved{}
	for i, row := range rows {
		if row.Key != fields[i].Key {
			t.Errorf("row %d is %q, want %q", i, row.Key, fields[i].Key)
		}
		out[row.Key] = row
	}
	return out
}

func TestResolveNearestWins(t *testing.T) {
	f, _ := load(t, put(t, `{"scan": {
  "settings": {"resolution": 200, "size": "A4"},
  "folders": {"Versicherungen": {
    "settings": {"resolution": 300, "destination": "paperless"},
    "presets": {"Nordlicht Kasse": {"correspondent": "Nordlicht Kasse"}}
  }}
}}`))
	r := Ref{Scan, []string{"Versicherungen", "Nordlicht Kasse"}}
	folder := Ref{Scan, []string{"Versicherungen"}}
	got := resolve(t, f, r)
	for _, want := range []Resolved{
		{Key: "resolution", Value: raw(`300`), From: folder},
		{Key: "destination", Value: raw(`"paperless"`), From: folder},
		{Key: "size", Value: raw(`"A4"`), From: Ref{Scan, nil}},
		{Key: "correspondent", Value: raw(`"Nordlicht Kasse"`), From: r, Own: true},
		{Key: "color"},
	} {
		if !reflect.DeepEqual(got[want.Key], want) {
			t.Errorf("%s = %+v, want %+v", want.Key, got[want.Key], want)
		}
	}

	// A folder resolves like a preset, for what it passes down.
	got = resolve(t, f, folder)
	if row := got["resolution"]; string(row.Value) != "300" || !row.Own {
		t.Errorf("the folder's resolution = %+v", row)
	}
	if row := got["size"]; string(row.Value) != `"A4"` || row.Own {
		t.Errorf("the folder's size = %+v", row)
	}
	if row := resolve(t, f, Ref{Scan, nil})["resolution"]; string(row.Value) != "200" || !row.Own {
		t.Errorf("the top's resolution = %+v", row)
	}
}

func TestResolveNullClears(t *testing.T) {
	f, _ := load(t, put(t, `{"scan": {
  "settings": {"size": "A3"},
  "folders": {"F": {
    "settings": {"title": "Letter", "size": null},
    "presets": {"P": {"title": null}}
  }}
}}`))
	got := resolve(t, f, Ref{Scan, []string{"F", "P"}})
	if row := got["title"]; row.Value != nil || !row.Own {
		t.Errorf("title = %+v, want cleared by the preset", row)
	}
	if row := got["size"]; row.Value != nil || row.Own || row.From.String() != "scan ▸ F" {
		t.Errorf("size = %+v, want cleared by the folder", row)
	}
}

func TestResolveEightLevels(t *testing.T) {
	nest := func(levels int) string {
		return `{"scan": {"settings": {"title": "top"}, "folders": ` +
			strings.Repeat(`{"F": {"folders": `, levels-1) +
			`{"F": {"presets": {"P": {}}}}` + strings.Repeat(`}}`, levels-1) + `}}`
	}
	path := func(levels int) []string {
		return strings.Split(strings.Repeat("F ", levels)+"P", " ")
	}

	f, _ := load(t, put(t, nest(8)))
	if row := resolve(t, f, Ref{Scan, path(8)})["title"]; string(row.Value) != `"top"` {
		t.Errorf("title = %+v", row)
	}
	for _, e := range f.Entries(Scan) {
		if e.Problem != "" {
			t.Errorf("%s: %s", e.Ref, e.Problem)
		}
	}

	// The first folder that is too deep stands for all below it: each entry
	// there would carry a longer path than the last.
	for _, levels := range []int{9, 14} {
		f, _ = load(t, put(t, nest(levels)))
		entries := f.Entries(Scan)
		if len(entries) != 9 {
			t.Errorf("%d folders deep: %d entries, want 9", levels, len(entries))
		}
		for _, e := range entries {
			if deep := len(e.Ref.Path) >= 9; deep != (e.Problem != "") {
				t.Errorf("%s: problem %q", e.Ref, e.Problem)
			}
		}
	}
	f, _ = load(t, put(t, nest(9)))
	if _, err := f.Resolve(Ref{Scan, path(9)}); !errors.Is(err, ErrUnreadableEntry) {
		t.Errorf("Resolve: %v, want ErrUnreadableEntry", err)
	}
}

func TestResolveUnknownValue(t *testing.T) {
	f, _ := load(t, put(t, `{"scan": {
  "settings": {"source": "glass", "resolution": 50},
  "presets": {"P": {"source": "adf", "title": "x"}}
}}`))
	got := resolve(t, f, Ref{Scan, []string{"P"}})
	// The preset meant to say something else than its folder, so the folder's
	// value does not stand in.
	if row := got["source"]; row.Value != nil || !row.Own || !strings.Contains(row.Warning, "adf") {
		t.Errorf("source = %+v, want none and a warning naming adf", row)
	}
	if row := got["resolution"]; row.Value != nil || row.Own || !strings.Contains(row.Warning, "50") {
		t.Errorf("resolution = %+v, want none and a warning naming 50", row)
	}
	if row := got["title"]; string(row.Value) != `"x"` || row.Warning != "" {
		t.Errorf("title = %+v", row)
	}
}

func TestResolvePrint(t *testing.T) {
	f, _ := load(t, put(t, `{"print": {"presets": {"Draft": {"quality": "draft", "copies": 100, "hold": true}, "Bad": {"hold": "yes"}}}}`))
	got := resolve(t, f, Ref{Print, []string{"Draft"}})
	if row := got["quality"]; string(row.Value) != `"draft"` || !row.Own {
		t.Errorf("quality = %+v", row)
	}
	if row := got["copies"]; row.Value != nil || row.Warning == "" {
		t.Errorf("copies = %+v, want none and a warning", row)
	}
	if _, err := f.Resolve(Ref{Print, []string{"Bad"}}); !errors.Is(err, ErrUnreadableEntry) {
		t.Errorf("Resolve: %v, want ErrUnreadableEntry", err)
	}
}

func TestResolveErrors(t *testing.T) {
	f, _ := load(t, put(t, `{"scan": {
  "folders": {"Bad": {"settings": {"title": 1}, "presets": {"P": {}}}},
  "presets": {"P": {"resolution": "300"}}
}}`))
	for _, r := range []Ref{
		{Scan, []string{"No"}}, {Scan, []string{"No", "P"}}, {Scan, []string{"P", "P"}},
		{Print, nil}, {Print, []string{"No"}}, {Print, []string{"P", "P"}},
	} {
		if _, err := f.Resolve(r); !errors.Is(err, ErrNoEntry) {
			t.Errorf("Resolve(%s): %v, want ErrNoEntry", r, err)
		}
	}
	for _, r := range []Ref{{Scan, []string{"P"}}, {Scan, []string{"Bad"}}, {Scan, []string{"Bad", "P"}}} {
		if _, err := f.Resolve(r); !errors.Is(err, ErrUnreadableEntry) {
			t.Errorf("Resolve(%s): %v, want ErrUnreadableEntry", r, err)
		}
	}
}

func TestFieldChecks(t *testing.T) {
	for _, tc := range []struct {
		tree             Tree
		key, value       string
		problem, warning bool
	}{
		{Scan, "resolution", `100`, false, false},
		{Scan, "resolution", `600`, false, false},
		{Scan, "resolution", `99`, false, true},
		{Scan, "resolution", `300.5`, false, true},
		{Scan, "resolution", `3e2`, false, true},
		{Scan, "resolution", `99999999999999999999`, false, true},
		{Scan, "resolution", `"300"`, true, false},
		{Scan, "resolution", `null`, false, false},
		{Scan, "title", `""`, false, false},
		{Scan, "title", `{}`, true, false},
		{Scan, "source", `"Glass"`, false, true},
		{Scan, "source", `"glass"`, false, false},
		{Scan, "source", `true`, true, false},
		{Print, "copies", `99`, false, false},
		{Print, "copies", `0`, false, true},
		{Print, "hold", `false`, false, false},
		{Print, "hold", `0`, true, false},
	} {
		fields := ScanFields
		if tc.tree == Print {
			fields = PrintFields
		}
		problem, warnings := checkValues(fields, Values{tc.key: raw(tc.value)})
		if (problem != "") != tc.problem || (len(warnings) > 0) != tc.warning {
			t.Errorf("%s %s: problem %q, warnings %q", tc.key, tc.value, problem, warnings)
		}
	}
}

// The path of a source is its own: a caller that adds to it must not change
// the path it asked with.
func TestResolveSourceHasItsOwnPath(t *testing.T) {
	f, _ := load(t, put(t, `{"scan":{"folders":{"F":{"settings":{"title":"x"},"presets":{"P":{}}}}}}`))
	r := Ref{Scan, []string{"F", "P"}}
	rows, err := f.Resolve(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		_ = append(row.From.Path, "other")
	}
	if r.Path[1] != "P" {
		t.Errorf("the asked path is now %q", r.Path)
	}
}
