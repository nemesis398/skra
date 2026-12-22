// SPDX-License-Identifier: AGPL-3.0-or-later

package presets

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestExportFillsAndNulls(t *testing.T) {
	f := fresh(t)
	ok(t, f.Update(S("Versicherungen", "Nordlicht Kasse"), vals("future", `{"a":  [1, 2]}`)))
	data, err := f.Export(S("Versicherungen", "Nordlicht Kasse"))
	ok(t, err)

	var got map[string]json.RawMessage
	ok(t, json.Unmarshal(data, &got))
	want := map[string]string{
		"source": `"feeder-duplex"`, "blank": `null`, "resolution": `300`, "destination": `"paperless"`, "document_type": `"Letter"`,
		"correspondent": `"Nordlicht Kasse"`, "title": `null`, "scanner": `null`, "color": `null`, "size": `null`,
		"format": `null`, "folder": `null`, "future": `{"a":[1,2]}`, "turn": `null`, "split_name": `null`, "searchable": `null`,
	}
	if len(got) != len(want) {
		t.Errorf("%d keys, want %d: %s", len(got), len(want), data)
	}
	for k, v := range want {
		var c bytes.Buffer
		_ = json.Compact(&c, got[k])
		if c.String() != v {
			t.Errorf("%s is %s, want %s", k, c.String(), v)
		}
	}
	for _, fd := range ScanFields {
		if _, ok := got[fd.Key]; !ok {
			t.Errorf("the field %s is missing", fd.Key)
		}
	}
	if !bytes.HasPrefix(data, []byte("{\n  \"blank\": null,")) || !bytes.HasSuffix(data, []byte("}\n")) {
		t.Errorf("not indented and sorted: %s", data)
	}

	// Into an empty tree it resolves field for field as it did.
	g := &File{Version: 1, Scan: &Folder{}}
	ok(t, g.Import(S(), "Nordlicht Kasse", data, false))
	was := resolve(t, f, S("Versicherungen", "Nordlicht Kasse"))
	now := resolve(t, g, S("Nordlicht Kasse"))
	for k, w := range was {
		if string(w.Value) != string(now[k].Value) {
			t.Errorf("%s is %s, was %s", k, now[k].Value, w.Value)
		}
	}
	// The nulls are kept as they are.
	if got := own(t, g, S("Nordlicht Kasse")); !strings.Contains(got, `"title":null`) || !strings.Contains(got, `"color":null`) {
		t.Errorf("the import holds %s", got)
	}
	if _, err := g.Export(S("Nordlicht Kasse")); err != nil {
		t.Error(err)
	}

	// A print preset.
	data, err = f.Export(P("Draft"))
	ok(t, err)
	ok(t, f.Import(Ref{Tree: Print}, "Draft again", data, false))
	if string(resolve(t, f, P("Draft again"))["quality"].Value) != `"draft"` {
		t.Error("the print preset lost its quality")
	}
}

func TestExportRefuses(t *testing.T) {
	f := fresh(t)
	refuses(t, f, ErrNoEntry, func() error { _, err := f.Export(S("Versicherungen")); return err })
	refuses(t, f, ErrNoEntry, func() error { _, err := f.Export(S()); return err })
	refuses(t, f, ErrNoEntry, func() error { _, err := f.Export(S("Nope")); return err })
	g, _ := load(t, put(t, `{"scan": {"presets": {"A": {"resolution": "x"}}}}`))
	refuses(t, g, ErrUnreadableEntry, func() error { _, err := g.Export(S("A")); return err })
}

func TestImportRefuses(t *testing.T) {
	f := fresh(t)
	big := `{"title": "` + strings.Repeat("x", 65<<10) + `"}`
	refuses(t, f, ErrTooBig, func() error { return f.Import(S(), "x", []byte(big), false) })
	for _, bad := range []string{`[]`, `null`, `"x"`, `3`, ``, `{`, `{} {}`, `{"a": 1, "a": 2}`, "{\"title\": \"\xff\"}"} {
		refuses(t, f, ErrBadImport, func() error { return f.Import(S(), "x", []byte(bad), false) })
	}
	// The wrong JSON type names the key.
	err := f.Import(S(), "x", []byte(`{"resolution": "x"}`), false)
	if !errors.Is(err, ErrBadImport) || !strings.Contains(err.Error(), "resolution") {
		t.Errorf("a wrong type: %v", err)
	}
	refuses(t, f, ErrBadImport, func() error { return f.Import(S(), "x", []byte(`{"color": 3}`), false) })
	refuses(t, f, ErrBadImport, func() error { return f.Import(Ref{Tree: Print}, "x", []byte(`{"copies": "2"}`), false) })
	// Scan keys are not print keys, but that is a warning, not a refusal.
	ok(t, f.Import(Ref{Tree: Print}, "Odd", []byte(`{"source": "feeder"}`), false))

	// A taken name, unless replace is set, and then only a preset's.
	refuses(t, f, ErrNameTaken, func() error { return f.Import(S(), "plain", []byte(`{}`), false) })
	refuses(t, f, ErrNameTaken, func() error { return f.Import(S(), "Büro", []byte(`{}`), true) })
	refuses(t, f, ErrNameTaken, func() error { return f.Import(S(), "plain", []byte(`{}`), true) })
	refuses(t, f, nil, func() error { return f.Import(S(), "a▸b", []byte(`{}`), false) })
	refuses(t, f, ErrNoEntry, func() error { return f.Import(S("Nope"), "x", []byte(`{}`), false) })
	ok(t, f.Import(S(), "Plain", []byte(`{"color": "bw"}`), true))
	if got := own(t, f, S("Plain")); got != `{"color":"bw"}` {
		t.Errorf("replace left %s", got)
	}
}

// An import nests as deep as a file may, and not deeper, however small it is:
// this held 22 GB of memory for a file of 4,900 levels once.
func TestImportHoldsTheNestingLimitOfALoad(t *testing.T) {
	f := fresh(t)
	nest := func(n int) []byte {
		return []byte(`{"future": ` + strings.Repeat(`[`, n) + strings.Repeat(`]`, n) + `}`)
	}
	// The object takes a level, so 63 more are what a file allows.
	ok(t, f.Import(S(), "Deep enough", nest(maxNesting-1), false))
	for _, n := range []int{maxNesting, 4900, 30000} {
		refuses(t, f, ErrBadImport, func() error { return f.Import(S(), "Too deep", nest(n), false) })
	}
	// What the import made can be written, as it can be read back.
	if _, err := f.MarshalJSON(); err != nil {
		t.Error(err)
	}
}

func TestImportSharesNothingWithItsData(t *testing.T) {
	f := fresh(t)
	data := []byte(`{"title": "Brief", "future": [1]}`)
	ok(t, f.Import(S(), "A", data, false))
	for i := range data {
		data[i] = 'x'
	}
	if got := own(t, f, S("A")); got != `{"future":[1],"title":"Brief"}` {
		t.Errorf("the preset holds %s", got)
	}
}
