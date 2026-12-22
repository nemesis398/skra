// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// splitQuadsJPEG is a gray picture whose four quarters each have their own
// shade, so a split can be told apart by what each half shows.
func splitQuadsJPEG(t *testing.T, w, h int, base uint8) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			v := base
			switch {
			case x >= w/2 && y < h/2:
				v = base + 60
			case x < w/2 && y >= h/2:
				v = base + 120
			case x >= w/2 && y >= h/2:
				v = base + 180
			}
			img.Pix[y*img.Stride+x] = v
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func splitShade(img image.Image, fx, fy float64) uint8 {
	b := img.Bounds()
	x := min(b.Dx()-1, max(0, int(fx*float64(b.Dx()))))
	y := min(b.Dy()-1, max(0, int(fy*float64(b.Dy()))))
	r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
	return uint8(((r >> 8) + (g >> 8) + (bl >> 8)) / 3)
}

// splitOnPage reports whether a point of the scanned picture lies in the page.
func splitOnPage(p Page, src Point) (Point, bool) {
	v := p.FromSource(src)
	return v, v.X >= 0 && v.X <= 1 && v.Y >= 0 && v.Y <= 1
}

// TestSplitHalves cuts a page into its first and second half for every
// quarter turn, and also with a mirror, looked at through marks drawn into
// the four quarters: each half shows exactly the marks of its side of the page
// as it is shown.
func TestSplitHalves(t *testing.T) {
	const w, h = 80, 120
	marks := []struct {
		src   Point
		shade uint8
	}{
		{Point{X: 0.25, Y: 0.25}, 40},
		{Point{X: 0.75, Y: 0.25}, 100},
		{Point{X: 0.25, Y: 0.75}, 160},
		{Point{X: 0.75, Y: 0.75}, 220},
	}
	for _, turn := range []int{0, 90, 180, 270} {
		for _, mirror := range []bool{false, true} {
			name := "turn " + itoa(turn)
			if mirror {
				name += " mirror"
			}
			t.Run(name, func(t *testing.T) {
				st, _ := newStore(t)
				s := newSession(t, st)
				orig := splitQuadsJPEG(t, w, h, 40)
				if _, err := s.AddPage(bytes.NewReader(orig)); err != nil {
					t.Fatal(err)
				}
				file := s.PageList()[0].File
				for range turn / 90 {
					if err := s.Rotate(1, 90); err != nil {
						t.Fatal(err)
					}
				}
				if mirror {
					if err := s.Mirror(1, file, true); err != nil {
						t.Fatal(err)
					}
				}
				whole := s.PageList()[0]
				if err := s.Split(1, whole.File, false); err != nil {
					t.Fatalf("Split: %v", err)
				}
				pages := s.PageList()
				if len(pages) != 2 {
					t.Fatalf("after the split the scan holds %d pages, want 2", len(pages))
				}
				if pages[0].File != whole.File || pages[1].File == whole.File {
					t.Errorf("files after the split = %q, %q; want the first kept and a new file for the second",
						pages[0].File, pages[1].File)
				}
				for i, p := range pages {
					if p.Rotate != whole.Rotate || p.MirrorX != whole.MirrorX || p.MirrorY != whole.MirrorY {
						t.Errorf("page %d lost its view: %+v, want the turn and mirrors of %+v", i+1, p, whole)
					}
					b, err := os.ReadFile(filepath.Join(s.dir, p.File))
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(b, orig) {
						t.Errorf("page %d holds a changed picture file", i+1)
					}
				}
				folder := t.TempDir()
				paths, err := Save(s, folder, "Split", "png", [][]Page{s.OutPages()}, nil, saveNow)
				if err != nil {
					t.Fatal(err)
				}
				imgs := make([]image.Image, 2)
				for i, path := range paths {
					f, err := os.Open(path)
					if err != nil {
						t.Fatal(err)
					}
					imgs[i], err = png.Decode(f)
					f.Close()
					if err != nil {
						t.Fatal(err)
					}
				}
				sw, sh := whole.Size()
				if whole.Rotate == 90 || whole.Rotate == 270 {
					sw, sh = sh, sw
				}
				landscape := sw >= sh
				for _, m := range marks {
					shown := whole.FromSource(m.src)
					first := shown.Y < 0.5
					if landscape {
						first = shown.X < 0.5
					}
					wantPage := 2
					if first {
						wantPage = 1
					}
					for i, p := range pages {
						local, inside := splitOnPage(p, m.src)
						if inside != (i+1 == wantPage) {
							t.Errorf("mark at %+v lies in page %d = %v, want page %d", m.src, i+1, inside, wantPage)
						}
						if inside {
							if got := splitShade(imgs[i], local.X, local.Y); math.Abs(float64(got)-float64(m.shade)) > 35 {
								t.Errorf("page %d at %+v is %d, want about %d", i+1, local, got, m.shade)
							}
						}
					}
				}
			})
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [3]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// TestSplitFolded splits the outside and the inside of a folded sheet and
// puts the four pages in the order 1, 2, 3, 4: outside 4 and 1, inside 2 and
// 3. A folded split without an inside page is refused and changes nothing.
func TestSplitFolded(t *testing.T) {
	const w, h = 80, 120
	st, dir := newStore(t)
	s := newSession(t, st)
	if _, err := s.AddPage(bytes.NewReader(jpegBytes(t, 8, 6))); err != nil {
		t.Fatal(err)
	}
	outsideBytes := splitQuadsJPEG(t, w, h, 30)
	insideBytes := splitQuadsJPEG(t, w, h, 35)
	if _, err := s.AddPage(bytes.NewReader(outsideBytes)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddPage(bytes.NewReader(insideBytes)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddPage(bytes.NewReader(jpegBytes(t, 8, 6))); err != nil {
		t.Fatal(err)
	}
	before := s.PageList()
	outside, inside := before[1], before[2]
	if err := s.Split(2, outside.File, true); err != nil {
		t.Fatalf("folded Split: %v", err)
	}
	got := s.PageList()
	if len(got) != 6 {
		t.Fatalf("pages after the folded split = %d, want 6", len(got))
	}
	if !reflect.DeepEqual(got[0], before[0]) || !reflect.DeepEqual(got[5], before[3]) {
		t.Errorf("the pages around the folded sheet changed: %+v and %+v", got[0], got[5])
	}
	res := got[1:5]
	// The outside gives page 4 (first half) and page 1 (second half); the
	// inside gives page 2 (first half) and page 3 (second half).
	wants := []struct {
		name  string
		page  Page
		first bool
	}{
		{"page 1 (outside second half)", res[0], false},
		{"page 2 (inside first half)", res[1], true},
		{"page 3 (inside second half)", res[2], false},
		{"page 4 (outside first half)", res[3], true},
	}
	for _, w := range wants {
		p := w.page
		if p.Crop == nil {
			t.Errorf("%s has no crop", w.name)
			continue
		}
		top, bottom := Point{X: 0.25, Y: 0.25}, Point{X: 0.25, Y: 0.75}
		_, inTop := splitOnPage(p, top)
		_, inBottom := splitOnPage(p, bottom)
		if inTop != w.first || inBottom == w.first {
			t.Errorf("%s holds top=%v bottom=%v, want first=%v", w.name, inTop, inBottom, w.first)
		}
	}
	if res[3].File != outside.File {
		t.Errorf("outside first half has file %q, want the kept %q", res[3].File, outside.File)
	}
	if res[1].File != inside.File {
		t.Errorf("inside first half has file %q, want the kept %q", res[1].File, inside.File)
	}
	if res[0].File == outside.File || res[0].File == inside.File || res[0].File == res[3].File {
		t.Errorf("outside second half has file %q, want a copy under a new number", res[0].File)
	}
	if res[2].File == inside.File || res[2].File == outside.File || res[2].File == res[1].File || res[2].File == res[0].File {
		t.Errorf("inside second half has file %q, want a copy under a new number", res[2].File)
	}
	for _, c := range []struct {
		file string
		want []byte
	}{
		{res[0].File, outsideBytes},
		{res[3].File, outsideBytes},
		{res[2].File, insideBytes},
		{res[1].File, insideBytes},
	} {
		b, err := os.ReadFile(filepath.Join(dir, "scans", s.ID, c.file))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(b, c.want) {
			t.Errorf("file %s is not a copy of its picture", c.file)
		}
	}

	// Without a page n+1 a folded split is refused with its sentence, and
	// nothing changes.
	st2, dir2 := newStore(t)
	s2 := newSession(t, st2)
	addPages(t, s2, 1)
	only := s2.PageList()
	mf := filepath.Join(dir2, "scans", s2.ID, manifestName)
	mBefore, err := os.ReadFile(mf)
	if err != nil {
		t.Fatal(err)
	}
	err = s2.Split(1, only[0].File, true)
	const wantRefusal = "A folded sheet needs its inside too. Scan both sides, or split this page alone."
	if err == nil || err.Error() != wantRefusal {
		t.Errorf("folded split of the last page = %v, want %q", err, wantRefusal)
	}
	if after := s2.PageList(); !reflect.DeepEqual(after, only) {
		t.Errorf("the refused folded split changed the pages to %+v", after)
	}
	if mAfter, _ := os.ReadFile(mf); !bytes.Equal(mBefore, mAfter) {
		t.Error("the refused folded split changed the manifest")
	}
}

// TestSplitKeepsBoxes: the straightening, boxes, mirror and turn stay on both
// halves, each half's crop lies on top of the crop that was there, and the
// codes are forgotten because a half is another picture.
func TestSplitKeepsBoxes(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	if _, err := s.AddPage(bytes.NewReader(grayJPEG(t, 80, 120))); err != nil {
		t.Fatal(err)
	}
	box := Quad{{0.3, 0.3}, {0.6, 0.3}, {0.6, 0.6}, {0.3, 0.6}}
	file := s.PageList()[0].File
	if err := s.Update(1, file, func(p *Page) error {
		p.Straighten = 3.5
		p.Crop = &Rect{X: 0.1, Y: 0.1, W: 0.8, H: 0.8}
		p.Boxes = []Quad{box}
		p.MirrorX = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Rotate(1, 90); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(1, file, func(p *Page) error {
		p.ASN = 7
		p.CodeBroken = true
		p.Separator = true
		p.CodesRead = true
		p.Sheet = "found"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	orig := s.PageList()[0]
	if orig.ASN != 7 || !orig.CodesRead || orig.Sheet == "" {
		t.Fatalf("test setup did not keep the codes: %+v", orig)
	}
	if err := s.Split(1, file, false); err != nil {
		t.Fatalf("Split: %v", err)
	}
	pages := s.PageList()
	if len(pages) != 2 {
		t.Fatalf("pages after split = %d, want 2", len(pages))
	}
	for i, p := range pages {
		if p.Straighten != orig.Straighten || p.Rotate != orig.Rotate ||
			p.MirrorX != orig.MirrorX || p.MirrorY != orig.MirrorY {
			t.Errorf("page %d changed its view: %+v, want %+v", i+1, p, orig)
		}
		if !reflect.DeepEqual(p.Boxes, orig.Boxes) {
			t.Errorf("page %d boxes = %+v, want %+v", i+1, p.Boxes, orig.Boxes)
		}
		if p.Crop == nil {
			t.Fatalf("page %d has no crop", i+1)
		}
		if p.Crop.X < orig.Crop.X-1e-9 || p.Crop.Y < orig.Crop.Y-1e-9 ||
			p.Crop.X+p.Crop.W > orig.Crop.X+orig.Crop.W+1e-9 ||
			p.Crop.Y+p.Crop.H > orig.Crop.Y+orig.Crop.H+1e-9 {
			t.Errorf("page %d crop %+v is not on top of the old crop %+v", i+1, *p.Crop, *orig.Crop)
		}
		if p.ASN != 0 || p.CodeBroken || p.Separator || p.CodesRead || p.Sheet != "" {
			t.Errorf("page %d kept its codes: ASN %d, broken %v, separator %v, read %v, sheet %q",
				i+1, p.ASN, p.CodeBroken, p.Separator, p.CodesRead, p.Sheet)
		}
	}
	// The chosen view makes the shown page wider than tall. Its first half is
	// the left one, which in the stored, unturned picture is the bottom half.
	old := *orig.Crop
	wantFirst := Rect{X: old.X, Y: old.Y + old.H/2, W: old.W, H: old.H / 2}
	wantSecond := Rect{X: old.X, Y: old.Y, W: old.W, H: old.H / 2}
	for i, want := range []Rect{wantFirst, wantSecond} {
		got := *pages[i].Crop
		if math.Abs(got.X-want.X) > 1e-9 || math.Abs(got.Y-want.Y) > 1e-9 ||
			math.Abs(got.W-want.W) > 1e-9 || math.Abs(got.H-want.H) > 1e-9 {
			t.Errorf("page %d crop = %+v, want %+v", i+1, got, want)
		}
	}
}

// TestSplitRollsBack: a failed split leaves the pages, the next page number
// and the manifest as they were, without a copied picture left behind. The
// page limits refuse a split before anything changes.
func TestSplitRollsBack(t *testing.T) {
	t.Run("copy fails", func(t *testing.T) {
		st, dir := newStore(t)
		s := newSession(t, st)
		addPages(t, s, 1)
		before := s.PageList()
		next := s.next
		sdir := filepath.Join(dir, "scans", s.ID)
		mf := filepath.Join(sdir, manifestName)
		mBefore, _ := os.ReadFile(mf)
		// A directory where the copy must go makes opening it fail.
		if err := os.Mkdir(filepath.Join(sdir, "002.jpg"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := s.Split(1, before[0].File, false); err == nil {
			t.Fatal("a split whose copy failed was taken")
		}
		if after := s.PageList(); !reflect.DeepEqual(after, before) {
			t.Errorf("pages changed after a failed copy: %+v", after)
		}
		if s.next != next {
			t.Errorf("next page number = %d, want %d", s.next, next)
		}
		if mAfter, _ := os.ReadFile(mf); !bytes.Equal(mBefore, mAfter) {
			t.Error("the manifest changed after a failed copy")
		}
	})

	t.Run("save fails", func(t *testing.T) {
		st, dir := newStore(t)
		s := newSession(t, st)
		addPages(t, s, 1)
		before := s.PageList()
		next := s.next
		sdir := filepath.Join(dir, "scans", s.ID)
		mf := filepath.Join(sdir, manifestName)
		mBefore, _ := os.ReadFile(mf)
		if err := os.Rename(mf, mf+".bak"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(mf, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := s.Split(1, before[0].File, false); err == nil {
			t.Fatal("a split whose manifest save failed was taken")
		}
		if after := s.PageList(); !reflect.DeepEqual(after, before) {
			t.Errorf("pages changed after a failed save: %+v", after)
		}
		if s.next != next {
			t.Errorf("next page number = %d, want %d", s.next, next)
		}
		if _, err := os.Stat(filepath.Join(sdir, "002.jpg")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the copied picture was left behind: %v", err)
		}
		if mAfter, _ := os.ReadFile(mf + ".bak"); !bytes.Equal(mBefore, mAfter) {
			t.Error("the manifest changed after a failed save")
		}
	})

	t.Run("moved page", func(t *testing.T) {
		st, _ := newStore(t)
		s := newSession(t, st)
		addPages(t, s, 1)
		before := s.PageList()
		if err := s.Split(1, "999.jpg", false); !errors.Is(err, ErrMoved) {
			t.Errorf("Split of a moved page = %v, want ErrMoved", err)
		}
		if after := s.PageList(); !reflect.DeepEqual(after, before) {
			t.Errorf("pages changed after a moved split: %+v", after)
		}
	})

	t.Run("200 pages", func(t *testing.T) {
		st, _ := newStore(t)
		s := newSession(t, st)
		addPages(t, s, maxPages)
		before := s.PageList()
		if err := s.Split(1, before[0].File, false); !errors.Is(err, ErrTooManyPages) {
			t.Errorf("split of a full scan = %v, want ErrTooManyPages", err)
		}
		if after := s.PageList(); len(after) != maxPages {
			t.Errorf("pages after the refused split = %d, want %d", len(after), maxPages)
		}
	})

	t.Run("number 999", func(t *testing.T) {
		st, dir := newStore(t)
		s := newSession(t, st)
		addPages(t, s, 2)
		before := s.PageList()
		s.next = maxPageNumber
		if err := s.Split(1, before[0].File, true); !errors.Is(err, ErrTooManyPages) {
			t.Errorf("folded split at the last page number = %v, want ErrTooManyPages", err)
		}
		if after := s.PageList(); !reflect.DeepEqual(after, before) || s.next != maxPageNumber {
			t.Errorf("a refused split at the last page number changed the scan")
		}
		for _, name := range []string{"999.jpg", "1000.jpg"} {
			if _, err := os.Stat(filepath.Join(dir, "scans", s.ID, name)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s was made by the refused split", name)
			}
		}
		// One new page at number 999 still fits.
		if err := s.Split(1, before[0].File, false); err != nil {
			t.Fatalf("split at page number 999: %v", err)
		}
		got := s.PageList()
		if len(got) != 3 || got[1].File != "999.jpg" || s.next != maxPageNumber+1 {
			t.Errorf("split at 999 gave %+v, next %d", got, s.next)
		}
	})
}
