// SPDX-License-Identifier: AGPL-3.0-or-later

package presets

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// fixture is a file with a folder that sets four fields, a preset in it, a
// folder that sets two others, and a print list. "future" is a key skrá does
// not know.
const fixture = `{"future": 1, "scan": {
  "folders": {
    "Versicherungen": {
      "settings": {"source": "feeder-duplex", "resolution": 300, "destination": "paperless", "document_type": "Letter"},
      "presets": {
        "Nordlicht Kasse": {"correspondent": "Nordlicht Kasse", "title": null},
        "Own": {"source": "glass", "resolution": 200, "destination": "folder", "document_type": "Bill", "color": "gray"}
      }
    },
    "Büro": {"settings": {"source": "glass", "color": "bw"}},
    "Empty": {}
  },
  "presets": {"Plain": {"format": "png"}}
}, "print": {"presets": {"Draft": {"quality": "draft"}}}}`

func fresh(t *testing.T) *File {
	t.Helper()
	f, _ := load(t, put(t, fixture))
	return f
}

func S(names ...string) Ref { return Ref{Tree: Scan, Path: names} }
func P(name string) Ref     { return Ref{Tree: Print, Path: []string{name}} }

// vals makes Values from pairs of a key and its JSON.
func vals(pairs ...string) Values {
	v := Values{}
	for i := 0; i < len(pairs); i += 2 {
		v[pairs[i]] = json.RawMessage(pairs[i+1])
	}
	return v
}

// own gives the own values of a preset, or the settings of a folder, as
// compact JSON.
func own(t *testing.T, f *File, r Ref) string {
	t.Helper()
	e, err := f.lookup(r)
	if err != nil {
		t.Fatalf("%s: %v", r, err)
	}
	v := e.preset
	if !e.isPreset {
		v = e.folder.Settings
	}
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func dump(t *testing.T, f *File) string {
	t.Helper()
	data, err := f.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// refuses runs an edit that must fail with want (any error when nil) and
// leave the tree as it was.
func refuses(t *testing.T, f *File, want error, edit func() error) {
	t.Helper()
	before, text := f.clone(), dump(t, f)
	err := edit()
	if err == nil || (want != nil && !errors.Is(err, want)) {
		t.Errorf("error %v, want %v", err, want)
	}
	if !reflect.DeepEqual(f, before) || dump(t, f) != text {
		t.Errorf("the tree changed after the error %v", err)
	}
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSaveStoresWhatTheFolderDoesNotGive(t *testing.T) {
	f := fresh(t)
	ok(t, f.Save(S("Versicherungen"), "Fresh", vals(
		"source", `"feeder-duplex"`, "resolution", `300`, "destination", `"paperless"`, "document_type", `"Letter"`,
		"correspondent", `"Nordlicht Kasse"`, "color", `"gray"`), false))
	if got := own(t, f, S("Versicherungen", "Fresh")); got != `{"color":"gray","correspondent":"Nordlicht Kasse"}` {
		t.Errorf("the preset holds %s", got)
	}

	// A value that is the form's default is stored as long as nothing above
	// gives it.
	ok(t, f.Save(S(), "Gray", vals("color", `"gray"`), false))
	if got := own(t, f, S("Gray")); got != `{"color":"gray"}` {
		t.Errorf("the preset in the top folder holds %s", got)
	}

	// Compared as compact JSON, not as bytes.
	ok(t, f.Save(S("Versicherungen"), "Spaced", vals("document_type", ` "Letter" `, "resolution", `300`), false))
	if got := own(t, f, S("Versicherungen", "Spaced")); got != `{}` {
		t.Errorf("the preset holds %s", got)
	}

	// null clears what the folder gives, and is left out where it gives nothing.
	ok(t, f.Save(S("Versicherungen"), "Cleared", vals("document_type", `null`, "color", `null`), false))
	if got := own(t, f, S("Versicherungen", "Cleared")); got != `{"document_type":null}` {
		t.Errorf("the preset holds %s", got)
	}

	// The preset resolves as what was captured.
	rows := resolve(t, f, S("Versicherungen", "Fresh"))
	if string(rows["color"].Value) != `"gray"` || !rows["color"].Own || string(rows["source"].Value) != `"feeder-duplex"` {
		t.Errorf("resolved %+v", rows)
	}
}

func TestSaveInThePrintList(t *testing.T) {
	f := fresh(t)
	ok(t, f.Save(Ref{Tree: Print}, "Two", vals("copies", `2`, "color", `"monochrome"`), false))
	if got := own(t, f, P("Two")); got != `{"color":"monochrome","copies":2}` {
		t.Errorf("the print preset holds %s", got)
	}
	refuses(t, f, ErrNoEntry, func() error { return f.Save(Ref{Tree: Print, Path: []string{"Draft"}}, "x", nil, false) })
	refuses(t, f, ErrNameTaken, func() error { return f.Save(Ref{Tree: Print}, "draft", nil, false) })
	// A file made by hand may have no print list at all.
	h := &File{}
	ok(t, h.Save(Ref{Tree: Print}, "Two", vals("copies", `2`), false))
	ok(t, h.Save(S(), "One", vals("color", `"gray"`), false))
	if len(h.Print) != 1 || len(h.Scan.Presets) != 1 {
		t.Errorf("a file without containers holds %+v", h)
	}
}

func TestSaveRefusesATakenName(t *testing.T) {
	f := fresh(t)
	in := S("Versicherungen")
	refuses(t, f, ErrNameTaken, func() error { return f.Save(in, "Nordlicht Kasse", vals("color", `"gray"`), false) })
	refuses(t, f, ErrNameTaken, func() error { return f.Save(in, "nordlicht Kasse", nil, false) })
	// A folder's name is taken, also with replace: that would drop the folder.
	refuses(t, f, ErrNameTaken, func() error { return f.Save(S(), "Büro", nil, true) })
	refuses(t, f, ErrNameTaken, func() error { return f.Save(S(), "büro", nil, true) })
	// Replace takes the preset of exactly that name, and no other.
	refuses(t, f, ErrNameTaken, func() error { return f.Save(S(), "plain", nil, true) })

	ok(t, f.Save(in, "Nordlicht Kasse", vals("color", `"bw"`), true))
	if got := own(t, f, S("Versicherungen", "Nordlicht Kasse")); got != `{"color":"bw"}` {
		t.Errorf("replace left %s: the old values must go", got)
	}
}

func TestSaveRefuses(t *testing.T) {
	f := fresh(t)
	refuses(t, f, nil, func() error { return f.Save(S(), "", nil, false) })
	refuses(t, f, nil, func() error { return f.Save(S(), "a▸b", nil, false) })
	refuses(t, f, nil, func() error { return f.Save(S(), strings.Repeat("x", 101), nil, false) })
	refuses(t, f, ErrNoEntry, func() error { return f.Save(S("Nowhere"), "x", nil, false) })
	refuses(t, f, ErrNoEntry, func() error { return f.Save(S("Versicherungen", "Nordlicht Kasse"), "x", nil, false) })
	refuses(t, f, ErrBadValues, func() error { return f.Save(S(), "x", vals("resolution", `"300"`), false) })
	refuses(t, f, ErrBadValues, func() error { return f.Save(S(), "x", vals("color", `gray`), false) })
	refuses(t, f, ErrBadValues, func() error { return f.Save(S(), "x", vals("color", ``), false) })

	// A folder with a value of the wrong type cannot say what it gives.
	g, _ := load(t, put(t, `{"scan": {"folders": {"F": {"settings": {"resolution": "x"}}}}}`))
	refuses(t, g, ErrUnreadableEntry, func() error { return g.Save(S("F"), "x", nil, false) })
	g, _ = load(t, put(t, `{"scan": {"folders": {"F": {"settings": 3}}}}`))
	refuses(t, g, ErrUnreadableEntry, func() error { return g.Save(S("F"), "x", nil, false) })
}

func TestUpdateNeverTouchesTheFolder(t *testing.T) {
	f := fresh(t)
	folder := own(t, f, S("Versicherungen"))
	ok(t, f.Update(S("Versicherungen", "Nordlicht Kasse"), vals("resolution", `400`, "title", `"Brief"`, "future", `[1]`)))
	if got := own(t, f, S("Versicherungen", "Nordlicht Kasse")); got != `{"correspondent":"Nordlicht Kasse","future":[1],"resolution":400,"title":"Brief"}` {
		t.Errorf("the preset holds %s", got)
	}
	if got := own(t, f, S("Versicherungen")); got != folder {
		t.Errorf("the folder became %s", got)
	}
	ok(t, f.Update(P("Draft"), vals("copies", `3`)))
	if got := own(t, f, P("Draft")); got != `{"copies":3,"quality":"draft"}` {
		t.Errorf("the print preset holds %s", got)
	}

	refuses(t, f, ErrNoEntry, func() error { return f.Update(S("Versicherungen"), vals("color", `"gray"`)) })
	refuses(t, f, ErrNoEntry, func() error { return f.Update(S(), vals("color", `"gray"`)) })
	refuses(t, f, ErrNoEntry, func() error { return f.Update(S("Versicherungen", "Nope"), nil) })
	refuses(t, f, ErrBadValues, func() error { return f.Update(S("Plain"), vals("resolution", `true`)) })
	refuses(t, f, ErrBadValues, func() error { return f.Update(P("Draft"), vals("copies", `"2"`)) })
}

func TestSetInheritAndClear(t *testing.T) {
	f := fresh(t)
	r := S("Versicherungen", "Own")
	ok(t, f.Set(r, vals("title", `null`), []string{"resolution", "never-there"}))
	if got := own(t, f, r); got != `{"color":"gray","destination":"folder","document_type":"Bill","source":"glass","title":null}` {
		t.Errorf("the preset holds %s", got)
	}
	rows := resolve(t, f, r)
	if rows["resolution"].Own || string(rows["resolution"].Value) != `300` || rows["title"].Value != nil || !rows["title"].Own {
		t.Errorf("resolved %+v", rows)
	}

	// A folder, and the top folder.
	ok(t, f.Set(S("Versicherungen"), vals("color", `"color"`), []string{"document_type"}))
	if got := own(t, f, S("Versicherungen")); got != `{"color":"color","destination":"paperless","resolution":300,"source":"feeder-duplex"}` {
		t.Errorf("the folder holds %s", got)
	}
	ok(t, f.Set(S(), vals("size", `"A4"`), nil))
	ok(t, f.Set(S("Empty"), vals("size", `"A3"`), nil))
	if got := own(t, f, S()); got != `{"size":"A4"}` {
		t.Errorf("the top folder holds %s", got)
	}
	if got := own(t, f, S("Empty")); got != `{"size":"A3"}` {
		t.Errorf("the empty folder holds %s", got)
	}
	ok(t, f.Set(P("Draft"), nil, []string{"quality"}))
	if got := own(t, f, P("Draft")); got != `{}` {
		t.Errorf("the print preset holds %s", got)
	}

	refuses(t, f, ErrBadValues, func() error { return f.Set(r, vals("title", `"x"`), []string{"title"}) })
	refuses(t, f, ErrBadValues, func() error { return f.Set(r, vals("resolution", `"x"`), nil) })
	refuses(t, f, ErrNoEntry, func() error { return f.Set(S("Nope"), nil, nil) })
	refuses(t, f, ErrNoEntry, func() error { return f.Set(Ref{Tree: Print}, nil, nil) })
	h := &File{}
	ok(t, h.Set(S(), vals("size", `"A4"`), nil))
	if got := own(t, h, S()); got != `{"size":"A4"}` {
		t.Errorf("a file without a top folder holds %s", got)
	}
}

func TestNewFolder(t *testing.T) {
	f := fresh(t)
	ok(t, f.NewFolder(S("Büro"), "Strom"))
	if got := own(t, f, S("Büro", "Strom")); got != `{}` {
		t.Errorf("the new folder holds %s", got)
	}
	// What is new is complete: the next edit finds every map in place.
	ok(t, f.Save(S("Büro", "Strom"), "A", nil, false))
	ok(t, f.NewFolder(S("Büro", "Strom"), "Deeper"))
	if !strings.Contains(dump(t, f), `"Strom"`) {
		t.Error("the folder is not in the file")
	}

	refuses(t, f, ErrNameTaken, func() error { return f.NewFolder(S(), "büro") })
	refuses(t, f, ErrNameTaken, func() error { return f.NewFolder(S(), "PLAIN") })
	refuses(t, f, nil, func() error { return f.NewFolder(S(), "a▸b") })
	refuses(t, f, nil, func() error { return f.NewFolder(S(), " x") })
	refuses(t, f, ErrNoEntry, func() error { return f.NewFolder(S("Nope"), "x") })
	refuses(t, f, ErrNoEntry, func() error { return f.NewFolder(S("Plain"), "x") })
	refuses(t, f, ErrNoFolders, func() error { return f.NewFolder(Ref{Tree: Print}, "x") })
}

// deep makes folders d1 below the top, d2 below d1 and so on, and returns the
// last.
func deep(t *testing.T, f *File, n int) Ref {
	t.Helper()
	r := S()
	for i := 1; i <= n; i++ {
		name := fmt.Sprintf("d%d", i)
		ok(t, f.NewFolder(r, name))
		r = r.child(name)
	}
	return r
}

func TestFoldersNestAtMostEightLevels(t *testing.T) {
	f := fresh(t)
	last := deep(t, f, 8)
	if len(last.Path) != 8 {
		t.Fatalf("%s", last)
	}
	refuses(t, f, ErrTooDeep, func() error { return f.NewFolder(last, "d9") })
	// A preset in the eighth folder is fine, and it resolves.
	ok(t, f.Save(last, "Deep", vals("color", `"gray"`), false))
	resolve(t, f, last.child("Deep"))
}

func TestMoveTakesOnTheNewFolder(t *testing.T) {
	f := fresh(t)
	r, to := S("Versicherungen", "Nordlicht Kasse"), S("Büro")
	before := own(t, f, r)

	changes, err := f.MoveChanges(r, to)
	ok(t, err)
	var keys []string
	for _, c := range changes {
		keys = append(keys, c.Key)
	}
	if want := []string{"source", "color", "resolution", "destination", "document_type"}; !slices.Equal(keys, want) {
		t.Fatalf("the changes are %v, want %v", keys, want)
	}
	c := changes[0]
	if string(c.From) != `"feeder-duplex"` || string(c.To) != `"glass"` {
		t.Errorf("source %s to %s", c.From, c.To)
	}
	if c := changes[1]; c.From != nil || string(c.To) != `"bw"` {
		t.Errorf("color %s to %s", c.From, c.To)
	}
	if c := changes[2]; string(c.From) != `300` || c.To != nil {
		t.Errorf("resolution %s to %s", c.From, c.To)
	}
	if got := own(t, f, r); got != before {
		t.Fatalf("MoveChanges changed the preset: %s", got)
	}

	ok(t, f.Move(r, to))
	moved := S("Büro", "Nordlicht Kasse")
	if got := own(t, f, moved); got != before {
		t.Errorf("the own values are %s, were %s", got, before)
	}
	if string(resolve(t, f, moved)["source"].Value) != `"glass"` {
		t.Error("the preset does not resolve to glass")
	}
	if _, err := f.Resolve(r); !errors.Is(err, ErrNoEntry) {
		t.Errorf("the old place resolves: %v", err)
	}

	// Into a folder that gives the same: no change.
	ok(t, f.Move(S("Versicherungen", "Own"), S("Empty")))
	// A move that is none.
	changes, err = f.MoveChanges(S("Büro", "Nordlicht Kasse"), S("Büro"))
	if err != nil || len(changes) != 0 {
		t.Errorf("a move to where it is: %v, %v", changes, err)
	}
}

func TestMoveAFolder(t *testing.T) {
	f := fresh(t)
	r, to := S("Versicherungen"), S("Büro")

	refs, err := f.FolderMoveChanges(r, to)
	ok(t, err)
	// Nordlicht Kasse takes the color of Büro; Own sets its own.
	if want := []Ref{S("Versicherungen", "Nordlicht Kasse")}; !reflect.DeepEqual(refs, want) {
		t.Errorf("the presets that change are %v, want %v", refs, want)
	}
	changes, err := f.MoveChanges(r, to)
	ok(t, err)
	if len(changes) != 1 || changes[0].Key != "color" || string(changes[0].To) != `"bw"` {
		t.Errorf("the folder passes down %+v", changes)
	}

	before := own(t, f, r)
	ok(t, f.Move(r, to))
	if got := own(t, f, S("Büro", "Versicherungen")); got != before {
		t.Errorf("the folder holds %s, held %s", got, before)
	}
	if got := own(t, f, S("Büro", "Versicherungen", "Own")); !strings.Contains(got, `"gray"`) {
		t.Errorf("the preset holds %s", got)
	}
	if _, err := f.Resolve(r); !errors.Is(err, ErrNoEntry) {
		t.Errorf("the old place resolves: %v", err)
	}
	// To the top, which has no settings of its own: nothing changes for it.
	refs, err = f.FolderMoveChanges(S("Büro", "Versicherungen"), S())
	ok(t, err)
	if len(refs) != 1 {
		t.Errorf("the presets that change are %v", refs)
	}
}

func TestMoveRefusals(t *testing.T) {
	f := fresh(t)
	// Into itself and below itself.
	ok(t, f.NewFolder(S("Versicherungen"), "Sub"))
	ok(t, f.NewFolder(S("Versicherungen", "Sub"), "Subsub"))
	for _, to := range []Ref{S("Versicherungen"), S("Versicherungen", "Sub"), S("Versicherungen", "Sub", "Subsub")} {
		refuses(t, f, ErrIntoItself, func() error { return f.Move(S("Versicherungen"), to) })
		_, err := f.MoveChanges(S("Versicherungen"), to)
		if !errors.Is(err, ErrIntoItself) {
			t.Errorf("MoveChanges into %s: %v", to, err)
		}
		_, err = f.FolderMoveChanges(S("Versicherungen"), to)
		if !errors.Is(err, ErrIntoItself) {
			t.Errorf("FolderMoveChanges into %s: %v", to, err)
		}
	}
	// A folder of the same start of name is not below it.
	ok(t, f.NewFolder(S(), "Versicherungen2"))
	ok(t, f.Move(S("Versicherungen"), S("Versicherungen2")))

	ok(t, f.Save(S("Büro"), "Plain", nil, false))
	refuses(t, f, ErrNameTaken, func() error { return f.Move(S("Plain"), S("Büro")) })
	ok(t, f.Rename(S("Büro", "Plain"), "plain2"))
	ok(t, f.Save(S("Büro"), "PLAIN", nil, false))
	refuses(t, f, ErrNameTaken, func() error { return f.Move(S("Plain"), S("Büro")) })
	refuses(t, f, ErrNoEntry, func() error { return f.Move(S("Nope"), S("Büro")) })
	refuses(t, f, ErrNoEntry, func() error { return f.Move(S("Plain"), S("Nope")) })
	refuses(t, f, ErrNoEntry, func() error { return f.Move(S("Plain"), S("Büro", "PLAIN")) })
	refuses(t, f, ErrTop, func() error { return f.Move(S(), S("Büro")) })
	refuses(t, f, ErrNoFolders, func() error { return f.Move(P("Draft"), Ref{Tree: Print}) })
	refuses(t, f, ErrNoFolders, func() error { return f.Move(S("Plain"), Ref{Tree: Print}) })

	// Into a folder that does not read.
	g, _ := load(t, put(t, `{"scan": {"presets": {"A": {}}, "folders": {"F": {"settings": {"resolution": "x"}}}}}`))
	refuses(t, g, ErrUnreadableEntry, func() error { return g.Move(S("A"), S("F")) })
}

func TestMoveRefusesToPassEightLevels(t *testing.T) {
	f := fresh(t)
	d7 := deep(t, f, 7)
	// "Empty" has no folder below it, so it fits as the eighth level.
	// "Versicherungen" with one folder below would be the ninth.
	ok(t, f.NewFolder(S("Versicherungen"), "Sub"))
	refuses(t, f, ErrTooDeep, func() error { return f.Move(S("Versicherungen"), d7) })
	refuses(t, f, ErrTooDeep, func() error { return f.Duplicate(S("Versicherungen"), d7, "Copy") })
	if _, err := f.MoveChanges(S("Versicherungen"), d7); !errors.Is(err, ErrTooDeep) {
		t.Errorf("MoveChanges: %v", err)
	}
	if _, err := f.FolderMoveChanges(S("Versicherungen"), d7); !errors.Is(err, ErrTooDeep) {
		t.Errorf("FolderMoveChanges: %v", err)
	}
	ok(t, f.Duplicate(S("Empty"), d7, "Copy"))
	ok(t, f.Move(S("Empty"), d7))
	// Presets are not a level.
	ok(t, f.Move(S("Plain"), d7.child("Empty")))
	resolve(t, f, d7.child("Empty").child("Plain"))
	// One level up it fits.
	ok(t, f.Move(S("Versicherungen"), S("d1", "d2", "d3", "d4", "d5", "d6")))
}

func TestAmbiguousNamesAreRefused(t *testing.T) {
	f, _ := load(t, put(t, `{"scan": {
  "presets": {"Twin": {"color": "gray"}, "Other": {}},
  "folders": {"Twin": {"presets": {"In": {}}}, "F": {}}}}`))
	twin := S("Twin")
	refuses(t, f, ErrUnreadableEntry, func() error { return f.Rename(twin, "Else") })
	refuses(t, f, ErrUnreadableEntry, func() error { _, _, err := f.Delete(twin); return err })
	refuses(t, f, ErrUnreadableEntry, func() error { return f.Move(twin, S("F")) })
	refuses(t, f, ErrUnreadableEntry, func() error { return f.Duplicate(twin, S("F"), "Copy") })
	refuses(t, f, ErrUnreadableEntry, func() error { return f.Update(twin, vals("color", `"bw"`)) })
	refuses(t, f, ErrUnreadableEntry, func() error { return f.Set(twin, vals("color", `"bw"`), nil) })
	refuses(t, f, ErrUnreadableEntry, func() error { return f.Move(S("Other"), twin) })
	refuses(t, f, ErrUnreadableEntry, func() error { return f.Save(twin, "x", nil, false) })
	refuses(t, f, ErrUnreadableEntry, func() error { return f.NewFolder(twin, "x") })
	refuses(t, f, ErrUnreadableEntry, func() error { return f.Import(twin, "x", []byte(`{}`), false) })
	refuses(t, f, ErrUnreadableEntry, func() error { _, err := f.Export(twin); return err })
	refuses(t, f, ErrUnreadableEntry, func() error { _, err := f.MoveChanges(twin, S("F")); return err })

	// A path through the folder is clear, as only the last name can be both.
	ok(t, f.Rename(S("Twin", "In"), "Out"))
	ok(t, f.Move(S("Twin", "Out"), S("F")))
}

func TestRename(t *testing.T) {
	f := fresh(t)
	refuses(t, f, ErrCaseOnly, func() error { return f.Rename(S("Versicherungen", "Nordlicht Kasse"), "nordlicht Kasse") })
	refuses(t, f, ErrCaseOnly, func() error { return f.Rename(S("Büro"), "BÜRO") })
	refuses(t, f, ErrNameTaken, func() error { return f.Rename(S("Plain"), "büro") })
	refuses(t, f, ErrNameTaken, func() error { return f.Rename(S("Versicherungen", "Own"), "Nordlicht Kasse") })
	refuses(t, f, nil, func() error { return f.Rename(S("Plain"), "a▸b") })
	refuses(t, f, nil, func() error { return f.Rename(S("Plain"), "") })
	refuses(t, f, ErrNoEntry, func() error { return f.Rename(S("Nope"), "x") })
	refuses(t, f, ErrTop, func() error { return f.Rename(S(), "x") })
	ok(t, f.Rename(S("Plain"), "Plain")) // the same name is no change

	ok(t, f.Rename(S("Plain"), "Schlicht 📎"))
	ok(t, f.Rename(S("Büro"), "Office"))
	ok(t, f.Rename(P("Draft"), "Rough"))
	if got := own(t, f, S("Schlicht 📎")); got != `{"format":"png"}` {
		t.Errorf("the preset holds %s", got)
	}
	if got := own(t, f, S("Office")); got != `{"color":"bw","source":"glass"}` {
		t.Errorf("the folder holds %s", got)
	}
	if got := own(t, f, P("Rough")); got != `{"quality":"draft"}` {
		t.Errorf("the print preset holds %s", got)
	}
	for _, r := range []Ref{S("Plain"), S("Büro"), P("Draft")} {
		if _, err := f.Resolve(r); !errors.Is(err, ErrNoEntry) {
			t.Errorf("%s still resolves: %v", r, err)
		}
	}
}

func TestDeleteCounts(t *testing.T) {
	f := fresh(t)
	ok(t, f.NewFolder(S("Versicherungen"), "Sub"))
	ok(t, f.Save(S("Versicherungen", "Sub"), "Deep", nil, false))
	// Versicherungen: 2 presets, and Sub with 1.
	p, d, err := f.Delete(S("Versicherungen"))
	if err != nil || p != 3 || d != 1 {
		t.Errorf("Delete of a folder: %d presets, %d folders, %v", p, d, err)
	}
	if _, err := f.Resolve(S("Versicherungen", "Own")); !errors.Is(err, ErrNoEntry) {
		t.Errorf("the folder is still there: %v", err)
	}
	p, d, err = f.Delete(S("Plain"))
	if err != nil || p != 1 || d != 0 {
		t.Errorf("Delete of a preset: %d, %d, %v", p, d, err)
	}
	p, d, err = f.Delete(P("Draft"))
	if err != nil || p != 1 || d != 0 {
		t.Errorf("Delete of a print preset: %d, %d, %v", p, d, err)
	}
	p, d, err = f.Delete(S("Empty"))
	if err != nil || p != 0 || d != 0 {
		t.Errorf("Delete of an empty folder: %d, %d, %v", p, d, err)
	}

	refuses(t, f, ErrNoEntry, func() error { _, _, err := f.Delete(S("Nope")); return err })
	refuses(t, f, ErrNoEntry, func() error { _, _, err := f.Delete(Ref{Tree: Print}); return err })
	refuses(t, f, ErrTop, func() error { _, _, err := f.Delete(S()); return err })
}

// Nothing that is copied or moved is shared, so an edit to the one never shows
// in the other.
func TestDuplicateSharesNothing(t *testing.T) {
	f := fresh(t)
	ok(t, f.Duplicate(S("Versicherungen", "Nordlicht Kasse"), S("Büro"), "Copy"))
	ok(t, f.Duplicate(S("Versicherungen"), S("Empty"), "Versicherungen"))
	ok(t, f.Duplicate(P("Draft"), Ref{Tree: Print}, "Draft 2"))
	ok(t, f.Duplicate(S("Plain"), S(), "Plain 2"))
	want := own(t, f, S("Versicherungen", "Nordlicht Kasse"))
	if got := own(t, f, S("Büro", "Copy")); got != want {
		t.Errorf("the copy holds %s, want %s", got, want)
	}
	if got := own(t, f, S("Empty", "Versicherungen")); got != own(t, f, S("Versicherungen")) {
		t.Errorf("the folder copy holds %s", got)
	}

	// Change every copy; the originals stay.
	snapshot := f.clone()
	e, _ := f.lookup(S("Büro", "Copy"))
	e.preset["correspondent"][1] = 'X' // the bytes of a value
	ok(t, f.Update(S("Büro", "Copy"), vals("correspondent", `"Other"`)))
	ok(t, f.Set(S("Empty", "Versicherungen"), vals("source", `"glass"`), []string{"resolution"}))
	ok(t, f.Update(S("Empty", "Versicherungen", "Own"), vals("color", `"bw"`)))
	ok(t, f.Update(P("Draft 2"), vals("quality", `"high"`)))
	ok(t, f.Update(S("Plain 2"), vals("format", `"pdf"`)))
	for _, r := range []Ref{S("Versicherungen", "Nordlicht Kasse"), S("Versicherungen"), S("Versicherungen", "Own"), P("Draft"), S("Plain")} {
		a, b := own(t, f, r), own(t, snapshot, r)
		if a != b {
			t.Errorf("%s changed from %s to %s", r, b, a)
		}
	}

	// A folder goes into itself as a copy of what it was.
	ok(t, f.Duplicate(S("Versicherungen"), S("Versicherungen"), "Self"))
	if _, err := f.Resolve(S("Versicherungen", "Self", "Own")); err != nil {
		t.Error(err)
	}
	if _, err := f.Resolve(S("Versicherungen", "Self", "Self")); !errors.Is(err, ErrNoEntry) {
		t.Errorf("the copy holds itself: %v", err)
	}

	refuses(t, f, ErrNameTaken, func() error { return f.Duplicate(S("Plain"), S(), "plain 2") })
	refuses(t, f, nil, func() error { return f.Duplicate(S("Plain"), S(), "a▸b") })
	refuses(t, f, ErrNoEntry, func() error { return f.Duplicate(S("Nope"), S(), "x") })
	refuses(t, f, ErrNoEntry, func() error { return f.Duplicate(S("Plain"), S("Nope"), "x") })
	refuses(t, f, ErrTop, func() error { return f.Duplicate(S(), S("Empty"), "x") })
	refuses(t, f, ErrOtherTree, func() error { return f.Duplicate(P("Draft"), S(), "x") })
	refuses(t, f, ErrOtherTree, func() error { return f.Duplicate(S("Plain"), Ref{Tree: Print}, "x") })
}

func TestMoveSharesNothing(t *testing.T) {
	f := fresh(t)
	ok(t, f.Move(S("Versicherungen"), S("Empty")))
	ok(t, f.Move(S("Plain"), S("Empty")))
	ok(t, f.Update(S("Empty", "Plain"), vals("format", `"pdf"`)))
	ok(t, f.Set(S("Empty", "Versicherungen"), vals("color", `"bw"`), nil))
	ok(t, f.Set(S("Empty"), vals("size", `"A3"`), nil))
	if got := own(t, f, S("Empty", "Versicherungen")); !strings.Contains(got, `"color":"bw"`) || strings.Contains(got, "A3") {
		t.Errorf("the moved folder holds %s", got)
	}
}

func TestTwoWritersOneWins(t *testing.T) {
	path := put(t, fixture)
	first, s1 := load(t, path)
	second, s2 := load(t, path)
	ok(t, first.Save(S("Büro"), "From the first", vals("color", `"gray"`), false))
	ok(t, second.NewFolder(S(), "From the second"))
	if _, err := Write(path, first, s1); err != nil {
		t.Fatal(err)
	}
	want := content(t, path)
	if _, err := Write(path, second, s2); !errors.Is(err, ErrChanged) {
		t.Fatalf("the second Write: %v, want ErrChanged", err)
	}
	if got := content(t, path); got != want {
		t.Errorf("the file became %s", got)
	}
	f, _ := load(t, path)
	if _, err := f.Resolve(S("Büro", "From the first")); err != nil {
		t.Error(err)
	}
	if _, err := f.Resolve(S("From the second")); !errors.Is(err, ErrNoEntry) {
		t.Errorf("the second one's folder: %v", err)
	}
	if !strings.Contains(want, `"future": 1`) {
		t.Error("an unknown key was lost")
	}
}
