// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestAutoPageKeepsItsSheetToFind: a page of an automatic scan waits for its
// edge to be found, also after the session is read back from disk. Adding it
// is not an edit, so the picture address stays the same.
func TestAutoPageKeepsItsSheetToFind(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	p, err := s.AddPageFor(bytes.NewReader(jpegBytes(t, 8, 6)), Wants{Edge: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Sheet != "want" {
		t.Errorf("a page that wants its edge has Sheet = %q, want want", p.Sheet)
	}
	if p.Edited() || p.EditKey() != "" {
		t.Errorf("an automatic page is edited=%v key=%q", p.Edited(), p.EditKey())
	}
	plain, err := s.AddPage(bytes.NewReader(jpegBytes(t, 8, 6)))
	if err != nil {
		t.Fatal(err)
	}
	if plain.Sheet != "" {
		t.Errorf("AddPage left Sheet = %q, want empty", plain.Sheet)
	}
	key := p.EditKey()
	if err := s.Update(1, p.File, func(q *Page) error {
		q.Crop = &Rect{X: 0.1, Y: 0.1, W: 0.8, H: 0.8}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	found := s.PageList()[0]
	if err := s.Update(1, p.File, func(q *Page) error {
		q.Sheet = "found"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	after := s.PageList()[0]
	if after.EditKey() != found.EditKey() || after.EditKey() == key {
		t.Errorf("EditKey changed with Sheet: before %q, after %q", found.EditKey(), after.EditKey())
	}
	if after.Sheet != "found" {
		t.Errorf("Sheet = %q, want found", after.Sheet)
	}

	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := st2.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pages := got.PageList(); len(pages) != 2 || !reflect.DeepEqual(pages, s.PageList()) {
		t.Errorf("after reload pages = %+v, want %+v", pages, s.PageList())
	}
	// An old manifest without the field loads with nothing to do.
	mf := filepath.Join(dir, "scans", s.ID, manifestName)
	if err := os.WriteFile(mf, []byte(`{"ID":"`+s.ID+`","Pages":[{"File":"001.jpg","Width":8,"Height":6}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st3, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	old, err := st3.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if old.PageList()[0].Sheet != "" {
		t.Errorf("old manifest loaded Sheet = %q, want empty", old.PageList()[0].Sheet)
	}
}
