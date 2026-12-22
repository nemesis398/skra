// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// setPageDoc changes page n of s with fn.
func setPageDoc(t *testing.T, s *Session, n int, fn func(*Page)) {
	t.Helper()
	if err := s.Update(n, "", func(p *Page) error {
		fn(p)
		return nil
	}); err != nil {
		t.Fatalf("page %d: %v", n, err)
	}
}

// docFiles names the pages of each document by their file, so the groups of
// Documents can be compared readably.
func docFiles(docs [][]Page) [][]string {
	out := make([][]string, len(docs))
	for i, doc := range docs {
		for _, p := range doc {
			out[i] = append(out[i], p.File)
		}
	}
	return out
}

func TestDocuments(t *testing.T) {
	newDocs := func(t *testing.T, n int) *Session {
		t.Helper()
		st, _ := newStore(t)
		s := newSession(t, st)
		addPages(t, s, n)
		return s
	}
	t.Run("stickers", func(t *testing.T) {
		s := newDocs(t, 4)
		setPageDoc(t, s, 2, func(p *Page) { p.ASN = 5 })
		setPageDoc(t, s, 4, func(p *Page) { p.ASN = 7 })
		got := docFiles(s.Documents())
		want := [][]string{{"001.jpg"}, {"002.jpg", "003.jpg"}, {"004.jpg"}}
		if !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("Documents = %v, want %v", got, want)
		}
	})
	t.Run("separators", func(t *testing.T) {
		s := newDocs(t, 4)
		setPageDoc(t, s, 2, func(p *Page) { p.Separator = true })
		got := docFiles(s.Documents())
		want := [][]string{{"001.jpg"}, {"003.jpg", "004.jpg"}}
		if !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("Documents = %v, want %v", got, want)
		}
	})
	t.Run("both", func(t *testing.T) {
		s := newDocs(t, 6)
		setPageDoc(t, s, 2, func(p *Page) { p.ASN = 5 })
		setPageDoc(t, s, 3, func(p *Page) { p.Separator = true })
		setPageDoc(t, s, 5, func(p *Page) { p.ASN = 9 })
		got := docFiles(s.Documents())
		want := [][]string{{"001.jpg"}, {"002.jpg"}, {"004.jpg"}, {"005.jpg", "006.jpg"}}
		if !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("Documents = %v, want %v", got, want)
		}
	})
	t.Run("blanks between them", func(t *testing.T) {
		s := newDocs(t, 4)
		setPageDoc(t, s, 2, func(p *Page) { p.Separator = true })
		setPageDoc(t, s, 3, func(p *Page) { p.Skip = true; p.Blank = true })
		got := docFiles(s.Documents())
		want := [][]string{{"001.jpg"}, {"004.jpg"}}
		if !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("Documents = %v, want %v", got, want)
		}
	})
	t.Run("a separator left out by hand", func(t *testing.T) {
		s := newDocs(t, 4)
		setPageDoc(t, s, 2, func(p *Page) { p.Separator = true; p.Skip = true })
		got := docFiles(s.Documents())
		want := [][]string{{"001.jpg", "003.jpg", "004.jpg"}}
		if !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("Documents = %v, want %v", got, want)
		}
	})
	t.Run("a separator kept by hand", func(t *testing.T) {
		s := newDocs(t, 3)
		setPageDoc(t, s, 2, func(p *Page) { p.Separator = true; p.KeepSeparator = true })
		got := docFiles(s.Documents())
		want := [][]string{{"001.jpg", "002.jpg", "003.jpg"}}
		if !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("Documents = %v, want %v", got, want)
		}
	})
	t.Run("a mark on page 1", func(t *testing.T) {
		s := newDocs(t, 2)
		setPageDoc(t, s, 1, func(p *Page) { p.Mark = "join" })
		got := docFiles(s.Documents())
		want := [][]string{{"001.jpg", "002.jpg"}}
		if !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("join on page 1: Documents = %v, want %v", got, want)
		}
		setPageDoc(t, s, 1, func(p *Page) { p.Mark = "start" })
		got = docFiles(s.Documents())
		want = [][]string{{"001.jpg", "002.jpg"}}
		if !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("start on page 1: Documents = %v, want %v", got, want)
		}
	})
	t.Run("marks override codes and separators", func(t *testing.T) {
		s := newDocs(t, 4)
		setPageDoc(t, s, 1, func(p *Page) { p.ASN = 1 })
		setPageDoc(t, s, 2, func(p *Page) { p.ASN = 2; p.Mark = "join" })
		setPageDoc(t, s, 3, func(p *Page) { p.Separator = true })
		setPageDoc(t, s, 4, func(p *Page) { p.Mark = "join" })
		got := docFiles(s.Documents())
		want := [][]string{{"001.jpg", "002.jpg"}, {"004.jpg"}}
		if !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("Documents = %v, want %v", got, want)
		}
		setPageDoc(t, s, 4, func(p *Page) { p.Mark = "start" })
		got = docFiles(s.Documents())
		want = [][]string{{"001.jpg", "002.jpg"}, {"004.jpg"}}
		if !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("start by hand: Documents = %v, want %v", got, want)
		}
	})
}

// The pages a save writes are those that go out without the separator sheets,
// but a scan of nothing else is written whole.
func TestSavedPages(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 4)
	setPageDoc(t, s, 2, func(p *Page) { p.Separator = true })
	setPageDoc(t, s, 3, func(p *Page) { p.Skip = true })
	check := func(want ...string) {
		t.Helper()
		if got := docFiles([][]Page{s.SavedPages()})[0]; !slices.Equal(got, want) {
			t.Errorf("SavedPages = %v, want %v", got, want)
		}
	}
	check("001.jpg", "004.jpg")
	setPageDoc(t, s, 2, func(p *Page) { p.KeepSeparator = true })
	check("001.jpg", "002.jpg", "004.jpg")
	setPageDoc(t, s, 2, func(p *Page) { p.KeepSeparator = false })
	setPageDoc(t, s, 1, func(p *Page) { p.Skip = true })
	setPageDoc(t, s, 4, func(p *Page) { p.Separator = true })
	check("002.jpg", "004.jpg")
}

func TestSplitNames(t *testing.T) {
	docs := [][]Page{{{ASN: 12}}, {{}}}
	names, err := SplitNames("{title}", "Same", "pdf", [][]Page{{}, {}}, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"2026-11-14 Same 1", "2026-11-14 Same 2"}; !slices.Equal(names, want) {
		t.Errorf("equal names = %q, want %q", names, want)
	}
	names, err = SplitNames("{title} {asn}", "Rechnung für Müller", "pdf", docs, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"2026-11-14 Rechnung für Müller 00012", "2026-11-14 Rechnung für Müller"}
	if !slices.Equal(names, want) {
		t.Errorf("umlauts = %q, want %q", names, want)
	}
	names, err = SplitNames("", "", "pdf", [][]Page{{}, {}}, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"2026-11-14 Scan 09-41 1", "2026-11-14 Scan 09-41 2"}
	if !slices.Equal(names, want) {
		t.Errorf("empty title = %q, want %q", names, want)
	}
	names, err = SplitNames("{date} {title}", "Title", "pdf", [][]Page{{}}, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"2026-11-14 Title"}; !slices.Equal(names, want) {
		t.Errorf("date part = %q, want %q", names, want)
	}
	names, err = SplitNames("{title}/{n}", ".x", "pdf", [][]Page{{}, {}}, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"2026-11-14 x 1", "2026-11-14 x 2"}; !slices.Equal(names, want) {
		t.Errorf("cleaned = %q, want %q", names, want)
	}
	names, err = SplitNames("{title} {asn}", "X", "pdf", [][]Page{{}, {}}, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"2026-11-14 X 1", "2026-11-14 X 2"}; !slices.Equal(names, want) {
		t.Errorf("empty asn = %q, want %q", names, want)
	}
	names, err = SplitNames("", "2025-01-02 Brief.pdf", "pdf", [][]Page{{}, {}}, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"2025-01-02 Brief 1", "2025-01-02 Brief 2"}; !slices.Equal(names, want) {
		t.Errorf("a date and an ending of its own = %q, want %q", names, want)
	}
	_, err = SplitNames("{foo}", "X", "pdf", docs, saveNow)
	const unknown = "{foo} is not a part of a name. Use {title}, {date}, {n} or {asn}."
	if err == nil || err.Error() != unknown {
		t.Errorf("unknown part: %v, want %q", err, unknown)
	}
}

func TestSaveSplit(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 4)
	setPageDoc(t, s, 1, func(p *Page) { p.ASN = 10 })
	setPageDoc(t, s, 3, func(p *Page) { p.Separator = true })
	docs := s.Documents()
	if len(docs) != 2 || len(docs[0]) != 2 || len(docs[1]) != 1 {
		t.Fatalf("Documents = %v, want a document of 2 pages and one of 1", docFiles(docs))
	}
	names, err := SplitNames("", "Title", "pdf", docs, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	paths, err := Save(s, folder, "Title", "pdf", docs, names, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(folder, "2026-11-14 Title 1.pdf"),
		filepath.Join(folder, "2026-11-14 Title 2.pdf"),
	}
	if !slices.Equal(paths, want) {
		t.Fatalf("paths = %q, want %q", paths, want)
	}
	for i, wantPages := range []int{2, 1} {
		data, err := os.ReadFile(paths[i])
		if err != nil {
			t.Fatal(err)
		}
		if n := bytes.Count(data, []byte("/Type /Page ")); n != wantPages {
			t.Errorf("%s has %d pages, want %d", paths[i], n, wantPages)
		}
		if !bytes.Contains(data, []byte("/Count "+string(rune('0'+wantPages))+" ")) {
			t.Errorf("%s lacks /Count %d", paths[i], wantPages)
		}
	}
	// The separator sheet is in neither file.
	total := 0
	for _, p := range paths {
		data, _ := os.ReadFile(p)
		total += bytes.Count(data, []byte("/Type /Page "))
	}
	if total != 3 {
		t.Errorf("the documents hold %d pages, want 3 without the separator", total)
	}

	// Pictures of several documents each carry their document's name and
	// their page number after it.
	pics := t.TempDir()
	got, err := Save(s, pics, "Title", "jpeg", docs, names, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	wantPics := []string{
		filepath.Join(pics, "2026-11-14 Title 1 1.jpg"),
		filepath.Join(pics, "2026-11-14 Title 1 2.jpg"),
		filepath.Join(pics, "2026-11-14 Title 2.jpg"),
	}
	if !slices.Equal(got, wantPics) {
		t.Errorf("pictures = %q, want %q", got, wantPics)
	}
	for _, p := range got {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("missing %s: %v", p, err)
		}
	}
}

func TestSplitAllOrNone(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 4)
	setPageDoc(t, s, 1, func(p *Page) { p.ASN = 10 })
	setPageDoc(t, s, 3, func(p *Page) { p.ASN = 20 })
	docs := s.Documents()
	if len(docs) != 2 {
		t.Fatalf("%d documents, want 2", len(docs))
	}
	names, err := SplitNames("", "Title", "pdf", docs, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "keep.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := listing(t, folder)
	// The last page of the second document cannot be read, so the second PDF
	// fails after the first has been written to its temp file.
	p4, err := s.PagePath(4)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p4); err != nil {
		t.Fatal(err)
	}
	if got, err := Save(s, folder, "Title", "pdf", docs, names, saveNow); err == nil || got != nil {
		t.Fatalf("Save = %q, %v; want an error", got, err)
	}
	if after := listing(t, folder); !slices.Equal(before, after) {
		t.Errorf("a failed split changed the folder:\nbefore %q\nafter  %q", before, after)
	}
	// And the path preview names what Save would write.
	shown, err := Names(folder, "Title", "pdf", docs, names, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(shown, []string{
		filepath.Join(folder, "2026-11-14 Title 1.pdf"),
		filepath.Join(folder, "2026-11-14 Title 2.pdf"),
	}) {
		t.Errorf("Names = %q", shown)
	}
	if !strings.HasSuffix(shown[0], ".pdf") {
		t.Errorf("Name = %q", shown[0])
	}
}

// A title so long that the cut takes the number of the document still gives
// each document a file of its own.
func TestSplitLongTitle(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 3)
	setPageDoc(t, s, 2, func(p *Page) { p.Mark = "start" })
	title := strings.Repeat("lang ", 40)
	for _, format := range []string{"pdf", "png"} {
		folder := t.TempDir()
		docs := s.Documents()
		names, err := SplitNames("", title, "pdf", docs, saveNow)
		if err != nil {
			t.Fatal(err)
		}
		shown, err := Names(folder, title, format, docs, names, saveNow)
		if err != nil {
			t.Fatal(err)
		}
		paths, err := Save(s, folder, title, format, docs, names, saveNow)
		if err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		if !slices.Equal(shown, paths) {
			t.Errorf("%s: shown %q, written %q", format, shown, paths)
		}
	}
}

// The second half of a split page does not start a document of its own.
func TestSplitKeepsTheMarkOnce(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 2)
	setPageDoc(t, s, 2, func(p *Page) { p.Mark = "start" })
	if err := s.Split(2, "", false); err != nil {
		t.Fatal(err)
	}
	if docs := s.Documents(); len(docs) != 2 || len(docs[1]) != 2 {
		t.Errorf("Documents = %v, want the halves together", docFiles(docs))
	}
}
