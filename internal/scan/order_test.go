// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"errors"
	"image"
	"reflect"
	"testing"
	"time"
)

// shownGray reads a pixel of an upright 4 by 4 rendered page as the page is
// shown after a clockwise quarter turn rot.
func shownGray(img *image.Gray, rot, x, y int) uint8 {
	var ux, uy int
	switch rot {
	case 0:
		ux, uy = x, y
	case 90:
		ux, uy = y, 3-x
	case 180:
		ux, uy = 3-x, 3-y
	case 270:
		ux, uy = 3-y, x
	}
	return img.GrayAt(ux, uy).Y
}

// TestMirrorAsShown: a mirror flips the page the person sees, at every quarter
// turn, and a second mirror takes the first one back.
func TestMirrorAsShown(t *testing.T) {
	src := image.NewGray(image.Rect(0, 0, 4, 4))
	for i := range src.Pix {
		src.Pix[i] = uint8(i)
	}
	for _, rot := range []int{0, 90, 180, 270} {
		for _, sideways := range []bool{false, true} {
			name := "top-bottom"
			if sideways {
				name = "left-right"
			}
			t.Run(name, func(t *testing.T) {
				st, _ := newStore(t)
				s := newSession(t, st)
				addPages(t, s, 1)
				file := s.PageList()[0].File
				if err := s.Update(1, file, func(p *Page) error {
					p.Rotate = rot
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				base := Render(src, s.PageList()[0]).(*image.Gray)
				var orig [4][4]uint8
				for y := range 4 {
					for x := range 4 {
						orig[y][x] = shownGray(base, rot, x, y)
					}
				}
				if err := s.Mirror(1, file, sideways); err != nil {
					t.Fatal(err)
				}
				got := s.PageList()[0]
				wantX := sideways == (rot == 0 || rot == 180)
				if got.MirrorX != wantX || got.MirrorY == wantX {
					t.Errorf("Mirror at turn %d sideways %t stored MirrorX=%t MirrorY=%t",
						rot, sideways, got.MirrorX, got.MirrorY)
				}
				shown := Render(src, got).(*image.Gray)
				for y := range 4 {
					for x := range 4 {
						want := orig[y][3-x]
						if !sideways {
							want = orig[3-y][x]
						}
						if v := shownGray(shown, rot, x, y); v != want {
							t.Errorf("shown pixel %d,%d = %d, want %d", x, y, v, want)
						}
					}
				}
				if err := s.Mirror(1, got.File, sideways); err != nil {
					t.Fatal(err)
				}
				got = s.PageList()[0]
				if got.MirrorX || got.MirrorY {
					t.Errorf("a second mirror left MirrorX=%t MirrorY=%t", got.MirrorX, got.MirrorY)
				}
				shown = Render(src, got).(*image.Gray)
				for y := range 4 {
					for x := range 4 {
						if v := shownGray(shown, rot, x, y); v != orig[y][x] {
							t.Errorf("after two mirrors shown pixel %d,%d = %d, want %d", x, y, v, orig[y][x])
						}
					}
				}
				if err := s.Mirror(1, "999.jpg", true); !errors.Is(err, ErrMoved) {
					t.Errorf("Mirror with another file = %v, want ErrMoved", err)
				}
			})
		}
	}
}

// TestReorder: Reorder puts the pages in the given order, keeps their names
// and edits, and does not mark a partial send changed; a send on its way
// refuses it.
func TestReorder(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 4)
	if err := s.Rotate(2, 90); err != nil {
		t.Fatal(err)
	}
	before := s.PageList()
	if _, err := s.BeginSend("Invoice", 1, 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.Partial(1, 2); err != nil {
		t.Fatal(err)
	}
	files := []string{"004.jpg", "002.jpg", "001.jpg", "003.jpg"}
	if err := s.Reorder(files); err != nil {
		t.Fatal(err)
	}
	got := s.PageList()
	for i, want := range files {
		if got[i].File != want {
			t.Errorf("page %d is %s, want %s", i+1, got[i].File, want)
		}
	}
	if got[1].Rotate != 90 || got[1].Width != before[1].Width || got[1].Height != before[1].Height {
		t.Errorf("page 2 is %+v, want its turn and size kept", got[1])
	}
	if send, _ := s.Send(); send.Changed {
		t.Error("a reorder marked the partial send changed")
	}
	if _, err := s.BeginSend("Invoice", 1, 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.Reorder([]string{"001.jpg", "002.jpg", "003.jpg", "004.jpg"}); !errors.Is(err, ErrSending) {
		t.Errorf("Reorder during a send = %v, want ErrSending", err)
	}
	for i, want := range files {
		if p := s.PageList()[i]; p.File != want {
			t.Errorf("after a refused reorder page %d is %s, want %s", i+1, p.File, want)
		}
	}
}

// TestReorderRefusesAnotherSet: a list that misses a page, repeats one or
// names another file is ErrMoved and leaves the pages as they were.
func TestReorderRefusesAnotherSet(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 4)
	orig := s.PageList()
	for _, files := range [][]string{
		nil,
		{"001.jpg", "002.jpg", "003.jpg"},
		{"001.jpg", "002.jpg", "003.jpg", "004.jpg", "005.jpg"},
		{"001.jpg", "002.jpg", "003.jpg", "999.jpg"},
		{"001.jpg", "001.jpg", "002.jpg", "003.jpg"},
		{"001.jpg", "002.jpg", "003.jpg", "003.jpg"},
		{"001.jpg", "", "003.jpg", "004.jpg"},
	} {
		if err := s.Reorder(files); !errors.Is(err, ErrMoved) {
			t.Errorf("Reorder(%v) = %v, want ErrMoved", files, err)
		}
		if got := s.PageList(); !reflect.DeepEqual(got, orig) {
			t.Errorf("Reorder(%v) changed pages to %+v", files, got)
		}
	}
}

// TestReorderSurvivesAReload: the new order is in the manifest and comes back
// after the store is opened again.
func TestReorderSurvivesAReload(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 4)
	want := []string{"003.jpg", "001.jpg", "004.jpg", "002.jpg"}
	if err := s.Reorder(want); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := st2.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	pages := got.PageList()
	if len(pages) != len(want) {
		t.Fatalf("reloaded %d pages, want %d", len(pages), len(want))
	}
	for i, file := range want {
		if pages[i].File != file {
			t.Errorf("reloaded page %d is %s, want %s", i+1, pages[i].File, file)
		}
	}
}
