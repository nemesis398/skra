// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nemesis398/skra/internal/scan"
)

// editImage is a gray picture drawn from fill, encoded as the JPEG a scanner
// would have sent.
func editImage(t *testing.T, w, h int, fill func(x, y int) uint8) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Pix[y*img.Stride+x] = fill(x, y)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// addImagePage puts a page drawn by fill into sess and returns it.
func addImagePage(t *testing.T, sess *scan.Session, w, h int, fill func(x, y int) uint8) scan.Page {
	t.Helper()
	p, err := sess.AddPage(bytes.NewReader(editImage(t, w, h, fill)))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// fetchImage decodes a JPEG from a GET route and fails the test otherwise.
func fetchImage(t *testing.T, h http.Handler, path string) image.Image {
	t.Helper()
	rec := get(h, path)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d: %s", path, rec.Code, rec.Body.String())
	}
	img, err := jpeg.Decode(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return img
}

// shade is the gray level of img at fraction fx, fy of its bounds.
func shade(img image.Image, fx, fy float64) uint8 {
	b := img.Bounds()
	x := min(b.Dx()-1, max(0, int(fx*float64(b.Dx()))))
	y := min(b.Dy()-1, max(0, int(fy*float64(b.Dy()))))
	r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
	return uint8(((r >> 8) + (g >> 8) + (bl >> 8)) / 3)
}

func nearShade(img image.Image, fx, fy float64, want uint8, slack int) bool {
	got := int(shade(img, fx, fy))
	return got >= int(want)-slack && got <= int(want)+slack
}

func isDark(img image.Image, fx, fy float64) bool { return shade(img, fx, fy) < 40 }

// unrotate maps a shown point back before the quarter turn, as the page's
// served picture is drawn.
func unrotate(v scan.Point, deg int) scan.Point {
	switch deg {
	case 90:
		return scan.Point{X: v.Y, Y: 1 - v.X}
	case 180:
		return scan.Point{X: 1 - v.X, Y: 1 - v.Y}
	case 270:
		return scan.Point{X: 1 - v.Y, Y: v.X}
	}
	return v
}

type editPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type editBox [4]editPoint

type editRect struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type editsJSON struct {
	Straighten float64   `json:"straighten"`
	Crop       *editRect `json:"crop"`
	Boxes      []editBox `json:"boxes"`
	Keys       []string  `json:"keys"`
}

func getEdits(t *testing.T, h http.Handler, id string, n int) editsJSON {
	t.Helper()
	rec := get(h, fmt.Sprintf("/scan/%s/page/%d/edits", id, n))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET edits: status %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("GET edits: Content-Type %q, want JSON", ct)
	}
	var got editsJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("GET edits: %v: %s", err, rec.Body.String())
	}
	return got
}

// viewOf is the view of page n, as the strip gives it to the browser.
func viewOf(sess *scan.Session, n int) string { return sess.PageList()[n-1].ViewKey() }

// TestAnOutdatedPictureTakesNoBox: a box or a crop drawn on a picture that has
// changed since would land beside its text, so it is refused.
func TestAnOutdatedPictureTakesNoBox(t *testing.T) {
	area := url.Values{"x": {"0.2"}, "y": {"0.2"}, "w": {"0.2"}, "h": {"0.2"}}
	for name, change := range map[string]func(*scan.Page) error{
		"turn":       func(p *scan.Page) error { p.Rotate = 90; return nil },
		"mirror":     func(p *scan.Page) error { p.MirrorX = true; return nil },
		"straighten": func(p *scan.Page) error { p.Straighten = 6; return nil },
		"crop":       func(p *scan.Page) error { p.Crop = &scan.Rect{X: 0.1, Y: 0.1, W: 0.5, H: 0.5}; return nil },
	} {
		rig := newScanRig(t, 1, nil)
		sess := rig.session(t, 1)
		file, seen := sess.PageList()[0].File, viewOf(sess, 1)
		if err := sess.Update(1, file, change); err != nil {
			t.Fatal(err)
		}
		before := sess.PageList()[0]
		for _, what := range []string{"black", "crop"} {
			for _, view := range []string{seen, ""} {
				form := url.Values{"file": {file}, "view": {view}}
				maps.Copy(form, area)
				rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/"+what, form)
				if rec.Code != http.StatusConflict || rec.Body.String() != changedPageText {
					t.Errorf("%s after a %s, view %q: %d %q", what, name, view, rec.Code, rec.Body.String())
				}
			}
		}
		if got := sess.PageList()[0]; !reflect.DeepEqual(got, before) {
			t.Errorf("after a %s the refused edits changed the page: %+v", name, got)
		}
	}
}

// TestABoxGoesOnce: a box is taken away by what it is and not by its number,
// so a second click takes no other box with it.
func TestABoxGoesOnce(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := rig.session(t, 1)
	file := sess.PageList()[0].File
	for _, x := range []string{"0.1", "0.4", "0.7"} {
		if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/black", url.Values{"view": {viewOf(sess, 1)},
			"file": {file}, "x": {x}, "y": {"0.2"}, "w": {"0.1"}, "h": {"0.1"}}); rec.Code != http.StatusOK {
			t.Fatalf("black: %d %s", rec.Code, rec.Body.String())
		}
	}
	keys := getEdits(t, rig.h, sess.ID, 1).Keys
	if len(keys) != 3 {
		t.Fatalf("keys = %q, want one for each box", keys)
	}
	form := url.Values{"file": {file}, "remove": {keys[0]}}
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/black", form); rec.Code != http.StatusOK {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/black", form); rec.Code != http.StatusBadRequest {
		t.Errorf("the second remove: %d %s", rec.Code, rec.Body.String())
	}
	if got := getEdits(t, rig.h, sess.ID, 1).Keys; !slices.Equal(got, keys[1:]) {
		t.Errorf("boxes left = %q, want %q", got, keys[1:])
	}
}

// TestCropRoute crops the same corner of the shown page at each quarter turn
// and checks the served picture holds the marked corner, and that the crop
// reads back in the coordinates it was drawn in.
func TestCropRoute(t *testing.T) {
	// Four quadrants, each a shade of gray far apart: top-left, top-right,
	// bottom-left, bottom-right.
	quadrant := func(x, y int) uint8 {
		switch {
		case x < 40 && y < 60:
			return 230
		case x >= 40 && y < 60:
			return 180
		case x < 40:
			return 130
		default:
			return 80
		}
	}
	for _, turn := range []int{0, 90, 180, 270} {
		t.Run(fmt.Sprintf("turn %d", turn), func(t *testing.T) {
			rig := newScanRig(t, 1, nil)
			sess := rig.session(t, 0)
			p := addImagePage(t, sess, 80, 120, quadrant)
			file := p.File
			for range turn / 90 {
				rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/rotate",
					url.Values{"file": {file}, "by": {"90"}})
				if rec.Code != http.StatusOK {
					t.Fatalf("rotate: status %d: %s", rec.Code, rec.Body.String())
				}
			}
			rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/crop",
				url.Values{"view": {viewOf(sess, 1)}, "file": {file}, "x": {"0"}, "y": {"0"}, "w": {"0.5"}, "h": {"0.5"}})
			if rec.Code != http.StatusOK || rec.Header().Get("X-Skra-Class") != "" {
				t.Fatalf("crop at turn %d: status %d, %q, class %q", turn, rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"))
			}
			// The shown top-left corner came from this source quadrant.
			want := map[int]uint8{0: 230, 90: 130, 180: 80, 270: 180}[turn]
			served := fetchImage(t, rig.h, "/scan/"+sess.ID+"/page/1?f="+url.QueryEscape(file))
			if served.Bounds().Dx() != 40 || served.Bounds().Dy() != 60 {
				t.Errorf("turn %d: served picture is %v, want 40x60", turn, served.Bounds())
			}
			if !nearShade(served, 0.5, 0.5, want, 20) {
				t.Errorf("turn %d: served picture centre is %d, want about %d", turn, shade(served, 0.5, 0.5), want)
			}
			// The crop comes back in the fractions it was drawn in.
			ed := getEdits(t, rig.h, sess.ID, 1)
			if ed.Crop == nil || math.Abs(ed.Crop.X) > 1e-9 || math.Abs(ed.Crop.Y) > 1e-9 ||
				math.Abs(ed.Crop.W-0.5) > 1e-9 || math.Abs(ed.Crop.H-0.5) > 1e-9 {
				t.Errorf("turn %d: edits crop = %+v, want 0 0 0.5 0.5", turn, ed.Crop)
			}
			// The crop tool draws on the straightened, uncropped picture.
			raw := fetchImage(t, rig.h, "/scan/"+sess.ID+"/page/1?raw=1&straighten=1")
			if raw.Bounds().Dx() != 80 || raw.Bounds().Dy() != 120 {
				t.Errorf("turn %d: straightened raw picture is %v, want 80x120", turn, raw.Bounds())
			}
			if !nearShade(raw, 0.25, 0.25, 230, 20) {
				t.Errorf("turn %d: raw top-left quadrant is %d, want 230", turn, shade(raw, 0.25, 0.25))
			}
		})
	}
}

// TestWholePageBringsItBack removes the crop and the straightening, and leaves
// the black boxes where they were.
func TestWholePageBringsItBack(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := rig.session(t, 0)
	p := addImagePage(t, sess, 60, 80, func(int, int) uint8 { return 220 })
	file := p.File
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/straighten",
		url.Values{"file": {file}, "by": {"4.5"}}); rec.Code != http.StatusOK {
		t.Fatalf("straighten: status %d: %s", rec.Code, rec.Body.String())
	}
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/crop",
		url.Values{"view": {viewOf(sess, 1)}, "file": {file}, "x": {"0.1"}, "y": {"0.2"}, "w": {"0.5"}, "h": {"0.6"}}); rec.Code != http.StatusOK {
		t.Fatalf("crop: status %d: %s", rec.Code, rec.Body.String())
	}
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/black",
		url.Values{"view": {viewOf(sess, 1)}, "file": {file}, "x": {"0.25"}, "y": {"0.25"}, "w": {"0.2"}, "h": {"0.2"}}); rec.Code != http.StatusOK {
		t.Fatalf("black: status %d: %s", rec.Code, rec.Body.String())
	}
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/crop",
		url.Values{"file": {file}, "whole": {"true"}})
	if rec.Code != http.StatusOK || rec.Header().Get("X-Skra-Class") != "" {
		t.Fatalf("whole: status %d, %q, class %q", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"))
	}
	got := sess.PageList()[0]
	if got.Crop != nil || got.Straighten != 0 {
		t.Errorf("after whole: crop %+v, straighten %v, want none", got.Crop, got.Straighten)
	}
	if len(got.Boxes) != 1 {
		t.Errorf("after whole: %d boxes, want the one kept", len(got.Boxes))
	}
	ed := getEdits(t, rig.h, sess.ID, 1)
	if ed.Crop != nil || ed.Straighten != 0 || len(ed.Boxes) != 1 || len(ed.Boxes[0]) != 4 {
		t.Errorf("edits after whole = %+v, want no crop, no angle, one box of four points", ed)
	}
}

// pdfImage decodes the one JPEG image embedded in a PDF.
func pdfImage(t *testing.T, path string) image.Image {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(data, []byte("/Subtype /Image"))
	if at < 0 {
		t.Fatal("the PDF holds no image")
	}
	start := bytes.Index(data[at:], []byte("stream\n"))
	if start < 0 {
		t.Fatal("the image object has no stream")
	}
	start += at + len("stream\n")
	end := bytes.Index(data[start:], []byte("\nendstream"))
	if end < 0 {
		t.Fatal("the image stream does not end")
	}
	img, err := jpeg.Decode(bytes.NewReader(data[start : start+end]))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// TestBlackRoute blackens an area drawn on a turned, straightened and cropped
// page, and checks the served picture, the saved PDF and the saved PNG are
// black at that place.
func TestBlackRoute(t *testing.T) {
	rig, folder := newSaveRig(t, nil)
	edited := func() (*scan.Session, string, scan.Page) {
		t.Helper()
		sess := rig.session(t, 0)
		p := addImagePage(t, sess, 160, 220, func(int, int) uint8 { return 220 })
		file := p.File
		post := func(what string, form url.Values) {
			t.Helper()
			form.Set("file", file)
			form.Set("view", viewOf(sess, 1))
			rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/"+what, form)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: status %d: %s", what, rec.Code, rec.Body.String())
			}
		}
		post("rotate", url.Values{"by": {"90"}})
		post("straighten", url.Values{"by": {"3.4"}})
		post("crop", url.Values{"x": {"0.12"}, "y": {"0.1"}, "w": {"0.7"}, "h": {"0.75"}})
		post("black", url.Values{"x": {"0.35"}, "y": {"0.45"}, "w": {"0.2"}, "h": {"0.15"}})
		return sess, file, sess.PageList()[0]
	}
	sess, file, got := edited()
	if len(got.Boxes) != 1 {
		t.Fatalf("boxes = %d, want 1", len(got.Boxes))
	}
	// The box centre as drawn on the shown page, and where it lies in the
	// served picture before its quarter turn.
	shown := scan.Point{X: 0.45, Y: 0.525}
	servedAt := unrotate(shown, got.Rotate)

	served := fetchImage(t, rig.h, "/scan/"+sess.ID+"/page/1?f="+url.QueryEscape(file))
	if !isDark(served, servedAt.X, servedAt.Y) {
		t.Errorf("served picture at %+v is %d, want black", servedAt, shade(served, servedAt.X, servedAt.Y))
	}
	if got := shade(served, servedAt.X, math.Mod(servedAt.Y+0.4, 1)); got < 120 {
		t.Errorf("served picture outside the box is %d, want the light page", got)
	}

	// The PNG save is turned as shown, so the box sits at the shown point.
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{"title": {"Black"}, "format": {"png"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("save PNG: status %d: %s", rec.Code, rec.Body.String())
	}
	pngFile := filepath.Join(folder, "2026-11-14 Black.png")
	f, err := os.Open(pngFile)
	if err != nil {
		t.Fatal(err)
	}
	pngImg, err := png.Decode(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !isDark(pngImg, shown.X, shown.Y) {
		t.Errorf("PNG at %+v is %d, want black", shown, shade(pngImg, shown.X, shown.Y))
	}

	// The PDF holds the unturned picture with /Rotate, alone.
	sess, _, _ = edited()
	rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{"title": {"BlackPdf"}, "format": {"pdf"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("save PDF: status %d: %s", rec.Code, rec.Body.String())
	}
	pdfImg := pdfImage(t, filepath.Join(folder, "2026-11-14 BlackPdf.pdf"))
	if !isDark(pdfImg, servedAt.X, servedAt.Y) {
		t.Errorf("PDF picture at %+v is %d, want black", servedAt, shade(pdfImg, servedAt.X, servedAt.Y))
	}
}

// TestBlackAtTheEdge draws a box over a corner of a straightened page, where
// corners of the box lie outside the scanned picture. No pixel under the box
// may keep what the scanner saw there.
func TestBlackAtTheEdge(t *testing.T) {
	const w, h = 300, 420
	for _, by := range []string{"12", "-12"} {
		for _, at := range []scan.Point{{X: 0, Y: 0}, {X: 0.6, Y: 0}, {X: 0, Y: 0.6}, {X: 0.6, Y: 0.6}} {
			rig := newScanRig(t, 1, nil)
			sess := rig.session(t, 0)
			file := addImagePage(t, sess, w, h, func(int, int) uint8 { return 150 }).File
			for _, step := range []struct {
				what string
				form url.Values
			}{
				{"straighten", url.Values{"by": {by}}},
				{"black", url.Values{"x": {fmt.Sprint(at.X)}, "y": {fmt.Sprint(at.Y)}, "w": {"0.4"}, "h": {"0.4"}}},
			} {
				step.form.Set("file", file)
				step.form.Set("view", viewOf(sess, 1))
				if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/"+step.what, step.form); rec.Code != http.StatusOK {
					t.Fatalf("%s: status %d: %s", step.what, rec.Code, rec.Body.String())
				}
			}
			served := fetchImage(t, rig.h, "/scan/"+sess.ID+"/page/1?f="+url.QueryEscape(file))
			open := 0
			for y := int(at.Y*h) + 2; y < int((at.Y+0.4)*h)-2; y++ {
				for x := int(at.X*w) + 2; x < int((at.X+0.4)*w)-2; x++ {
					// 150 is the paper, 255 the canvas beside the turned picture.
					if v := served.(*image.Gray).GrayAt(x, y).Y; v > 140 && v < 160 {
						open++
					}
				}
			}
			// The seam between black and white passes through every gray: 6 to
			// 14 pixels. A corner pulled in to the picture's edge left 139.
			if open > 40 {
				t.Errorf("turned by %s, box at %v: %d pixels of the page show under it", by, at, open)
			}
		}
	}
}

// TestBlackStaysOnItsText puts a box on a mark, then changes the angle and
// the crop: the box is still over the same mark in the served picture.
func TestBlackStaysOnItsText(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := rig.session(t, 0)
	// A light page with a dark gray mark near its centre.
	p := addImagePage(t, sess, 200, 280, func(x, y int) uint8 {
		if x >= 80 && x < 120 && y >= 98 && y < 154 {
			return 120
		}
		return 200
	})
	file := p.File
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/black",
		url.Values{"view": {viewOf(sess, 1)}, "file": {file}, "x": {"0.38"}, "y": {"0.33"}, "w": {"0.24"}, "h": {"0.24"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("black: status %d: %s", rec.Code, rec.Body.String())
	}
	box := sess.PageList()[0].Boxes[0]
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/straighten",
		url.Values{"file": {file}, "by": {"-6.5"}}); rec.Code != http.StatusOK {
		t.Fatalf("straighten: status %d: %s", rec.Code, rec.Body.String())
	}
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/crop",
		url.Values{"view": {viewOf(sess, 1)}, "file": {file}, "x": {"0.15"}, "y": {"0.1"}, "w": {"0.7"}, "h": {"0.8"}}); rec.Code != http.StatusOK {
		t.Fatalf("crop: status %d: %s", rec.Code, rec.Body.String())
	}
	got := sess.PageList()[0]
	if len(got.Boxes) != 1 || !reflect.DeepEqual(got.Boxes[0], box) {
		t.Errorf("boxes = %+v, want the first box %+v unchanged", got.Boxes, box)
	}
	// The mark centre stays at the same source point, mapped into the shown
	// page and back before the quarter turn.
	mark := got.FromSource(scan.Point{X: 0.5, Y: 99.0 / 280.0})
	servedAt := unrotate(mark, got.Rotate)
	served := fetchImage(t, rig.h, "/scan/"+sess.ID+"/page/1?f="+url.QueryEscape(file))
	if !isDark(served, servedAt.X, servedAt.Y) {
		t.Errorf("served picture over the mark at %+v is %d, want black", servedAt, shade(served, servedAt.X, servedAt.Y))
	}
}

// TestSendWithBlackAsks: a send of a scan with a black box asks first, and
// goes through when sure=yes comes with the key of that question.
func TestSendWithBlackAsks(t *testing.T) {
	f := newFake(t)
	f.NeverFile()
	rig := newSendRig(t, f, "", "")
	sess := addPages(t, rig.scans, scannerURL, 2)
	pages := sess.PageList()
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/2/black",
		url.Values{"view": {viewOf(sess, 2)}, "file": {pages[1].File}, "x": {"0.2"}, "y": {"0.2"}, "w": {"0.2"}, "h": {"0.2"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("black: status %d: %s", rec.Code, rec.Body.String())
	}
	rec = rig.send(sess.ID, url.Values{"title": {"Brief"}})
	want := "Page 2 has blacked out areas. What is under them will be missing in Paperless. Send it anyway?"
	if rec.Code != http.StatusConflict || rec.Body.String() != want || rec.Header().Get("X-Skra-Class") != "need" {
		t.Errorf("send without sure: status %d, %q, class %q; want 409, %q, need",
			rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"), want)
	}
	if docs := f.Documents(); len(docs) != 0 {
		t.Errorf("the refused send uploaded %d documents", len(docs))
	}
	if _, ok := sess.Send(); ok {
		t.Error("the refused send began a send")
	}
	rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/black",
		url.Values{"view": {viewOf(sess, 1)}, "file": {pages[0].File}, "x": {"0.2"}, "y": {"0.2"}, "w": {"0.2"}, "h": {"0.2"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("black: status %d: %s", rec.Code, rec.Body.String())
	}
	rec = rig.send(sess.ID, url.Values{"title": {"Brief"}})
	if want := "Pages 1 and 2 have blacked out areas. What is under them will be missing in Paperless. Send it anyway?"; rec.Body.String() != want {
		t.Errorf("send with two such pages: %q, want %q", rec.Body.String(), want)
	}
	rec = rig.send(sess.ID, url.Values{"title": {"Brief"}, "sure": {"yes"}, "sure_key": {rec.Header().Get("X-Skra-Question")}})
	if rec.Code != http.StatusOK {
		t.Fatalf("send with sure: status %d: %s", rec.Code, rec.Body.String())
	}
	if docs := f.Documents(); len(docs) != 1 {
		t.Errorf("documents = %d, want 1", len(docs))
	}
}

// TestEditsRefuseNonsense refuses every bad edit with a sentence, without
// changing the page, and checks the edits route's own answers.
func TestEditsRefuseNonsense(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := rig.session(t, 2)
	id := sess.ID
	pages := sess.PageList()
	before := sess.PageList()
	ed := getEdits(t, rig.h, id, 1)
	if ed.Straighten != 0 || ed.Crop != nil || len(ed.Boxes) != 0 {
		t.Fatalf("fresh edits = %+v, want 0, null and no boxes", ed)
	}
	if rec := get(rig.h, "/scan/"+id+"/page/3/edits"); rec.Code != http.StatusNotFound {
		t.Errorf("edits of page 3: status %d, want 404", rec.Code)
	}
	file := pages[0].File
	bad := []struct {
		name string
		what string
		form url.Values
		code int
		cls  string
	}{
		{"crop no x", "crop", url.Values{"y": {"0.1"}, "w": {"0.5"}, "h": {"0.5"}}, 400, "bad"},
		{"crop word", "crop", url.Values{"x": {"0.1"}, "y": {"no"}, "w": {"0.5"}, "h": {"0.5"}}, 400, "bad"},
		{"crop NaN", "crop", url.Values{"x": {"NaN"}, "y": {"0.1"}, "w": {"0.5"}, "h": {"0.5"}}, 400, "bad"},
		{"crop Inf", "crop", url.Values{"x": {"0.1"}, "y": {"0.1"}, "w": {"0.5"}, "h": {"+Inf"}}, 400, "bad"},
		{"crop after edge", "crop", url.Values{"x": {"0.8"}, "y": {"0.1"}, "w": {"0.3"}, "h": {"0.5"}}, 400, "bad"},
		{"crop before edge", "crop", url.Values{"x": {"-0.1"}, "y": {"0.1"}, "w": {"0.5"}, "h": {"0.5"}}, 400, "bad"},
		{"crop empty", "crop", url.Values{"x": {"0.1"}, "y": {"0.1"}, "w": {"0"}, "h": {"0.5"}}, 400, "bad"},
		{"crop too narrow", "crop", url.Values{"x": {"0.1"}, "y": {"0.1"}, "w": {"0.005"}, "h": {"0.5"}}, 400, "bad"},
		{"whole odd", "crop", url.Values{"whole": {"perhaps"}}, 400, "bad"},
		{"crop moved page", "crop", url.Values{"file": {"999.jpg"}, "x": {"0.1"}, "y": {"0.1"}, "w": {"0.5"}, "h": {"0.5"}}, 409, "need"},
		{"straighten word", "straighten", url.Values{"by": {"wide"}}, 400, "bad"},
		{"straighten NaN", "straighten", url.Values{"by": {"NaN"}}, 400, "bad"},
		{"straighten Inf", "straighten", url.Values{"by": {"+Inf"}}, 400, "bad"},
		{"straighten past", "straighten", url.Values{"by": {"15.1"}}, 400, "bad"},
		{"straighten below", "straighten", url.Values{"by": {"-15.1"}}, 400, "bad"},
		{"black no y", "black", url.Values{"x": {"0.2"}, "w": {"0.2"}, "h": {"0.2"}}, 400, "bad"},
		{"black word", "black", url.Values{"x": {"0.2"}, "y": {"NaN"}, "w": {"0.2"}, "h": {"0.2"}}, 400, "bad"},
		{"black after edge", "black", url.Values{"x": {"0.9"}, "y": {"0.2"}, "w": {"0.2"}, "h": {"0.2"}}, 400, "bad"},
		{"black empty", "black", url.Values{"x": {"0.2"}, "y": {"0.2"}, "w": {"0.2"}, "h": {"0"}}, 400, "bad"},
		{"black remove none", "black", url.Values{"remove": {"0"}}, 400, "bad"},
		{"black remove word", "black", url.Values{"remove": {"first"}}, 400, "bad"},
		{"black moved page", "black", url.Values{"file": {"999.jpg"}, "x": {"0.2"}, "y": {"0.2"}, "w": {"0.2"}, "h": {"0.2"}}, 409, "need"},
	}
	for _, c := range bad {
		t.Run(c.name, func(t *testing.T) {
			form := c.form
			if _, ok := form["file"]; !ok {
				form.Set("file", file)
			}
			form.Set("view", viewOf(sess, 1))
			rec := postTo(rig.s, rig.h, "/scan/"+id+"/page/1/"+c.what, form)
			if rec.Code != c.code || rec.Header().Get("X-Skra-Class") != c.cls {
				t.Errorf("%s: status %d, class %q, body %q; want %d %q",
					c.name, rec.Code, rec.Header().Get("X-Skra-Class"), rec.Body.String(), c.code, c.cls)
			}
			if strings.Contains(rec.Body.String(), "scan:") {
				t.Errorf("%s: the answer shows the Go error: %q", c.name, rec.Body.String())
			}
		})
	}
	for _, path := range []string{
		"/scan/" + id + "/page/3/crop",
		"/scan/" + id + "/page/3/straighten",
		"/scan/" + id + "/page/3/black",
	} {
		rec := postTo(rig.s, rig.h, path, url.Values{"file": {file}, "x": {"0.1"}, "y": {"0.1"}, "w": {"0.2"}, "h": {"0.2"}, "by": {"0"}})
		if rec.Code != http.StatusNotFound || rec.Header().Get("X-Skra-Class") != "need" {
			t.Errorf("%s: status %d, class %q; want 404 need", path, rec.Code, rec.Header().Get("X-Skra-Class"))
		}
	}
	if got := sess.PageList(); !reflect.DeepEqual(got, before) {
		t.Errorf("refused edits changed the pages:\n got %+v\nwant %+v", got, before)
	}

	// A page holds at most 200 boxes.
	if err := sess.Update(1, file, func(p *scan.Page) error {
		p.Boxes = make([]scan.Quad, 200)
		for i := range p.Boxes {
			p.Boxes[i] = scan.Quad{{X: 0.1, Y: 0.1}, {X: 0.2, Y: 0.1}, {X: 0.2, Y: 0.2}, {X: 0.1, Y: 0.2}}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rec := postTo(rig.s, rig.h, "/scan/"+id+"/page/1/black",
		url.Values{"view": {viewOf(sess, 1)}, "file": {file}, "x": {"0.3"}, "y": {"0.3"}, "w": {"0.1"}, "h": {"0.1"}})
	if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Skra-Class") != "bad" {
		t.Errorf("the 201st box: status %d, class %q, body %q; want 400 bad",
			rec.Code, rec.Header().Get("X-Skra-Class"), rec.Body.String())
	}
	if n := len(sess.PageList()[0].Boxes); n != 200 {
		t.Errorf("after the refused box the page holds %d boxes, want 200", n)
	}
}

// TestAnAreaNamesItsPicture: two pages that lie the same way have the same
// view, so a crop or a box without the file may land on the wrong one and is
// refused. Bringing the whole page back needs no picture.
func TestAnAreaNamesItsPicture(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := rig.session(t, 1)
	file := sess.PageList()[0].File
	area := url.Values{"view": {viewOf(sess, 1)}, "x": {"0.2"}, "y": {"0.2"}, "w": {"0.2"}, "h": {"0.2"}}
	form := maps.Clone(area)
	form.Set("file", file)
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/black", form); rec.Code != http.StatusOK {
		t.Fatalf("black: %d %s", rec.Code, rec.Body.String())
	}
	before := sess.PageList()[0]
	for name, c := range map[string]struct {
		what string
		form url.Values
	}{
		"a box":           {"black", area},
		"a box taken off": {"black", url.Values{"remove": {getEdits(t, rig.h, sess.ID, 1).Keys[0]}}},
		"a crop":          {"crop", area},
	} {
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/"+c.what, c.form)
		if rec.Code != http.StatusConflict || rec.Body.String() != changedPageText || rec.Header().Get("X-Skra-Class") != "need" {
			t.Errorf("%s without its file: %d %q class %q", name, rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"))
		}
	}
	if got := sess.PageList()[0]; !reflect.DeepEqual(got, before) {
		t.Errorf("the refused edits changed the page: %+v", got)
	}
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/crop", url.Values{"whole": {"true"}}); rec.Code != http.StatusOK {
		t.Errorf("the whole page without a file: %d %s", rec.Code, rec.Body.String())
	}
}

// TestPageImageIsOfTheFileAskedFor: after a drop another page has the number,
// and its picture is not served under the address of the one that is gone.
func TestPageImageIsOfTheFileAskedFor(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := rig.session(t, 2)
	first, second := sess.PageList()[0].File, sess.PageList()[1].File
	if err := sess.Drop(1); err != nil {
		t.Fatal(err)
	}
	for _, more := range []string{"", "&raw=1", "&raw=1&straighten=1", "&k=old"} {
		at := "/scan/" + sess.ID + "/page/1?f="
		rec := get(rig.h, at+url.QueryEscape(first)+more)
		if rec.Code != http.StatusNotFound || rec.Body.String() != noPageText || rec.Header().Get("X-Skra-Class") != "need" {
			t.Errorf("the dropped page%s: %d, %d bytes, class %q", more, rec.Code, rec.Body.Len(), rec.Header().Get("X-Skra-Class"))
		}
		if rec := get(rig.h, at+url.QueryEscape(second)+more); rec.Code != http.StatusOK {
			t.Errorf("the page that is there%s: %d %s", more, rec.Code, rec.Body.String())
		}
	}
	if rec := get(rig.h, "/scan/"+sess.ID+"/page/1"); rec.Code != http.StatusOK {
		t.Errorf("a page by its number alone: %d %s", rec.Code, rec.Body.String())
	}
}

// TestRawPictureKeepsItsBoxes: the picture the crop tool draws on is whole, but
// no address gives what a black box covers.
func TestRawPictureKeepsItsBoxes(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := rig.session(t, 0)
	addImagePage(t, sess, 80, 120, func(int, int) uint8 { return 230 })
	if err := sess.Update(1, "", func(p *scan.Page) error {
		p.Crop = &scan.Rect{X: 0, Y: 0, W: 0.5, H: 0.5}
		p.Boxes = []scan.Quad{{{X: 0.5, Y: 0.5}, {X: 1, Y: 0.5}, {X: 1, Y: 1}, {X: 0.5, Y: 1}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"?raw=1", "?raw=1&straighten=1", "?raw=1&straighten=0"} {
		img := fetchImage(t, rig.h, "/scan/"+sess.ID+"/page/1"+query)
		if b := img.Bounds(); b.Dx() != 80 || b.Dy() != 120 {
			t.Errorf("%s: %v, want the whole 80x120", query, b)
		}
		if !isDark(img, 0.75, 0.75) || !nearShade(img, 0.25, 0.25, 230, 20) {
			t.Errorf("%s: %d under the box and %d beside it, want black and 230", query, shade(img, 0.75, 0.75), shade(img, 0.25, 0.25))
		}
	}
}
