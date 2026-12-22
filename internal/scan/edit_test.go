// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// solidColorJPEG is a w by h 4:2:0 color picture whose planes are constant.
func solidColorJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	for i := range img.Y {
		img.Y[i] = 200
	}
	for i := range img.Cb {
		img.Cb[i], img.Cr[i] = 90, 160
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func wholeQuad() Quad {
	return Quad{{0, 0}, {1, 0}, {1, 1}, {0, 1}}
}

func isBlack(t *testing.T, img image.Image, x, y int) bool {
	t.Helper()
	r, g, b, _ := img.At(x, y).RGBA()
	return r>>8 < 24 && g>>8 < 24 && b>>8 < 24
}

// TestRenderBoxIsBlack: a box painted over the whole picture stays black
// through straightening, in gray and color, and in PDF, PNG and JPEG files.
func TestRenderBoxIsBlack(t *testing.T) {
	const w, h = 64, 48
	p := Page{Width: w, Height: h, Straighten: 7, Boxes: []Quad{wholeQuad()}}
	inside := func(visit func(x, y int)) {
		for y := 12; y < 36; y++ {
			for x := 16; x < 48; x++ {
				visit(x, y)
			}
		}
	}

	gray := image.NewGray(image.Rect(0, 0, w, h))
	for i := range gray.Pix {
		gray.Pix[i] = 200
	}
	got := Render(gray, p)
	g, ok := got.(*image.Gray)
	if !ok {
		t.Fatalf("Render of gray gave %T, want *image.Gray", got)
	}
	inside(func(x, y int) {
		if v := g.GrayAt(x, y).Y; v != 0 {
			t.Errorf("gray pixel %d,%d is %d, want 0", x, y, v)
		}
	})

	ycc := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	for i := range ycc.Y {
		ycc.Y[i] = 200
	}
	for i := range ycc.Cb {
		ycc.Cb[i], ycc.Cr[i] = 90, 160
	}
	got = Render(ycc, p)
	c, ok := got.(*image.YCbCr)
	if !ok {
		t.Fatalf("Render of color gave %T, want *image.YCbCr", got)
	}
	if c.SubsampleRatio != ycc.SubsampleRatio {
		t.Errorf("subsampling is %v, want %v", c.SubsampleRatio, ycc.SubsampleRatio)
	}
	inside(func(x, y int) {
		ycbcr := c.YCbCrAt(x, y)
		if ycbcr.Y != 0 || ycbcr.Cb != 128 || ycbcr.Cr != 128 {
			t.Errorf("color pixel %d,%d is %+v, want black", x, y, ycbcr)
		}
	})

	// Through a session: OpenPage, Save and WritePDFOf all carry the edit.
	st, dir := newStore(t)
	s := newSession(t, st)
	scanned := solidColorJPEG(t, w, h)
	if _, err := s.AddPage(bytes.NewReader(scanned)); err != nil {
		t.Fatal(err)
	}
	first := s.PageList()[0]
	if err := s.Update(1, first.File, func(q *Page) error {
		q.Straighten, q.Boxes = 7, []Quad{wholeQuad()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	edited := s.PageList()[0]
	key := edited.EditKey()
	if len(key) != 12 {
		t.Fatalf("EditKey = %q, want 12 hex digits", key)
	}
	if _, err := hex.DecodeString(key); err != nil {
		t.Errorf("EditKey %q is not hex: %v", key, err)
	}

	rc, ep, err := s.OpenPage(edited)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	if ep.Edited() || ep.Width != w || ep.Height != h || ep.Rotate != edited.Rotate {
		t.Errorf("OpenPage returned %+v, want size %dx%d and no edits", ep, w, h)
	}
	renderName := fmt.Sprintf("%s.render-%s-%s.tmp", manifestName, edited.File, key)
	if _, err := os.Stat(filepath.Join(dir, "scans", s.ID, renderName)); err != nil {
		t.Errorf("render is not kept as %s: %v", renderName, err)
	}
	img, err := jpeg.Decode(bytes.NewReader(rendered))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != w || img.Bounds().Dy() != h {
		t.Errorf("rendered picture is %v, want %dx%d", img.Bounds(), w, h)
	}
	inside(func(x, y int) {
		if !isBlack(t, img, x, y) {
			t.Errorf("rendered JPEG pixel %d,%d is %v, want black", x, y, img.At(x, y))
		}
	})

	folder := t.TempDir()
	paths, err := Save(s, folder, "Box", "png", [][]Page{s.OutPages()}, nil, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	pngImg, err := png.Decode(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	inside(func(x, y int) {
		if !isBlack(t, pngImg, x, y) {
			t.Errorf("PNG pixel %d,%d is %v, want black", x, y, pngImg.At(x, y))
		}
	})

	paths, err = Save(s, folder, "Box", "jpeg", [][]Page{s.OutPages()}, nil, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	jpegFile, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(jpegFile, scanned) {
		t.Error("the saved JPEG is still the scanned picture")
	}
	jpegImg, err := jpeg.Decode(bytes.NewReader(jpegFile))
	if err != nil {
		t.Fatal(err)
	}
	inside(func(x, y int) {
		if !isBlack(t, jpegImg, x, y) {
			t.Errorf("saved JPEG pixel %d,%d is %v, want black", x, y, jpegImg.At(x, y))
		}
	})

	var pdf bytes.Buffer
	if err := WritePDFOf(s, &pdf); err != nil {
		t.Fatal(err)
	}
	doc := pdf.Bytes()
	if bytes.Contains(doc, scanned) {
		t.Error("the PDF holds the scanned JPEG bytes")
	}
	offsets := pdfXref(t, doc)
	po := regexpMust(t, `<< /Type /Page /Parent[^\n]*>>`, doc)
	imgNum := regexpNum(t, `/Im0 (\d+) 0 R`, po)
	obj := pdfObject(t, doc, offsets, imgNum)
	_, after, ok := bytes.Cut(obj, []byte("stream\n"))
	if !ok {
		t.Fatal("image object has no stream")
	}
	stream := after[:len(after)-len("\nendstream\n")]
	pdfImg, err := jpeg.Decode(bytes.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	inside(func(x, y int) {
		if !isBlack(t, pdfImg, x, y) {
			t.Errorf("PDF pixel %d,%d is %v, want black", x, y, pdfImg.At(x, y))
		}
	})

	// A new edit removes the older picture of the page.
	if err := s.Update(1, edited.File, func(q *Page) error {
		q.MirrorX = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	edited = s.PageList()[0]
	rc, _, err = s.OpenPage(edited)
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if _, err := os.Stat(filepath.Join(dir, "scans", s.ID, renderName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the older render is still there: %v", err)
	}
	newName := fmt.Sprintf("%s.render-%s-%s.tmp", manifestName, edited.File, edited.EditKey())
	if _, err := os.Stat(filepath.Join(dir, "scans", s.ID, newName)); err != nil {
		t.Errorf("the new render is not there: %v", err)
	}
}

// TestRenderHidesWhatIsUnder: with boxes at random places and every other edit
// on top, nothing that lay under a box shows, and what the page maps into a box
// is black. The picture is dark outside the boxes and white inside them, so a
// pixel of what was covered stands out.
func TestRenderHidesWhatIsUnder(t *testing.T) {
	const w, h = 211, 157
	rng := rand.New(rand.NewPCG(3, 4))
	// inside says how deep v lies in the box, in pixels, negative outside.
	inside := func(q Quad, v Point) float64 {
		return min((v.X-q[0].X)*w, (q[1].X-v.X)*w, (v.Y-q[0].Y)*h, (q[2].Y-v.Y)*h)
	}
	for i := range 60 {
		x, y := rng.Float64()*0.7, rng.Float64()*0.7
		bw, bh := 0.05+rng.Float64()*0.25, 0.05+rng.Float64()*0.25
		q := Quad{{x, y}, {x + bw, y}, {x + bw, y + bh}, {x, y + bh}}
		p := Page{Width: w, Height: h, Boxes: []Quad{q}, MirrorX: i%2 == 0, MirrorY: i%3 == 0}
		if i%4 != 0 {
			p.Straighten = rng.Float64()*30 - 15
		}
		if i%5 != 0 {
			p.Crop = &Rect{X: rng.Float64() * 0.3, Y: rng.Float64() * 0.3, W: 0.7, H: 0.7}
		}
		ratio := []image.YCbCrSubsampleRatio{image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio444}[i%3]
		gray, ycc := image.NewGray(image.Rect(0, 0, w, h)), image.NewYCbCr(image.Rect(0, 0, w, h), ratio)
		for py := range h {
			for px := range w {
				// Every pixel the box touches is part of the secret.
				secret := inside(q, Point{(float64(px) + 0.5) / w, (float64(py) + 0.5) / h}) > -0.5
				v := uint8(40)
				if secret {
					v = 250
				}
				gray.Pix[py*gray.Stride+px] = v
				ycc.Y[ycc.YOffset(px, py)] = v
			}
		}
		for j := range ycc.Cb {
			ycc.Cb[j], ycc.Cr[j] = 90, 170
		}
		for _, src := range []image.Image{gray, ycc} {
			out := Render(src, p)
			ow, oh := p.Size()
			if out.Bounds() != image.Rect(0, 0, ow, oh) {
				t.Fatalf("case %d: the picture is %v, want %dx%d", i, out.Bounds(), ow, oh)
			}
			for py := range oh {
				for px := range ow {
					at := p.ToSource(Point{(float64(px) + 0.5) / float64(ow), (float64(py) + 0.5) / float64(oh)})
					var yy, cb, cr uint8
					switch o := out.(type) {
					case *image.Gray:
						yy, cb, cr = o.GrayAt(px, py).Y, 128, 128
					case *image.YCbCr:
						c := o.YCbCrAt(px, py)
						yy, cb, cr = c.Y, c.Cb, c.Cr
					}
					if d := inside(q, at); d > 1.5 && yy != 0 {
						t.Fatalf("case %d, %T: %d,%d lies in the box and is %d", i, src, px, py, yy)
					} else if d > 4 && (cb != 128 || cr != 128) {
						t.Fatalf("case %d, %T: %d,%d lies in the box and has the color %d %d", i, src, px, py, cb, cr)
					}
					onPage := min(at.X*w, (1-at.X)*w, at.Y*h, (1-at.Y)*h)
					if onPage > 2 && yy > 40 {
						t.Fatalf("case %d, %T: %d,%d shows %d, more than the page has outside the box", i, src, px, py, yy)
					}
					if onPage > 2 && inside(q, at) < -2 && yy != 40 {
						t.Fatalf("case %d, %T: %d,%d lies outside the box and is %d, want 40", i, src, px, py, yy)
					}
				}
			}
		}
	}
}

// BenchmarkRender is a page of 600 dpi with every edit.
func BenchmarkRender(b *testing.B) {
	src := image.NewYCbCr(image.Rect(0, 0, 4960, 7016), image.YCbCrSubsampleRatio420)
	p := Page{Width: 4960, Height: 7016, Straighten: 1.3, Crop: &Rect{0.01, 0.01, 0.9, 0.9}, MirrorX: true, Boxes: []Quad{{{0.1, 0.1}, {0.5, 0.11}, {0.5, 0.2}, {0.1, 0.19}}}}
	for b.Loop() {
		Render(src, p)
	}
}

func regexpMust(t *testing.T, pattern string, b []byte) []byte {
	t.Helper()
	m := regexp.MustCompile(pattern).Find(b)
	if m == nil {
		t.Fatalf("no %s in %q", pattern, b)
	}
	return m
}

func regexpNum(t *testing.T, pattern string, b []byte) int {
	t.Helper()
	m := regexp.MustCompile(pattern).FindSubmatch(b)
	if m == nil {
		t.Fatalf("no %s in %q", pattern, b)
	}
	var n int
	if _, err := fmt.Sscanf(string(m[1]), "%d", &n); err != nil {
		t.Fatalf("bad number %q: %v", m[1], err)
	}
	return n
}

// TestUneditedPageIsUntouched: a page without edits is served as the scanner's
// own JPEG, and the PDF holds those bytes.
func TestUneditedPageIsUntouched(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	scanned := twoHalves(t, 32, 16)
	if _, err := s.AddPage(bytes.NewReader(scanned)); err != nil {
		t.Fatal(err)
	}
	p := s.PageList()[0]
	if p.Edited() || p.EditKey() != "" {
		t.Errorf("a fresh page is edited=%v key=%q", p.Edited(), p.EditKey())
	}
	rc, got, err := s.OpenPage(p)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, scanned) {
		t.Error("OpenPage changed an unedited page")
	}
	if !reflect.DeepEqual(got, p) {
		t.Errorf("OpenPage returned %+v, want %+v", got, p)
	}

	var doc bytes.Buffer
	if err := WritePDFOf(s, &doc); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(doc.Bytes(), scanned) {
		t.Error("the PDF does not hold the scanner's JPEG bytes")
	}

	folder := t.TempDir()
	paths, err := Save(s, folder, "Raw", "jpeg", [][]Page{s.OutPages()}, nil, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	if saved, err := os.ReadFile(paths[0]); err != nil || !bytes.Equal(saved, scanned) {
		t.Errorf("the saved JPEG is not the scanner's bytes: %v", err)
	}
}

// TestToSourceAndBack: the mapping between the shown page and the scanned
// picture inverts in both directions, with the quarter turn included.
func TestToSourceAndBack(t *testing.T) {
	rng := rand.New(rand.NewPCG(11, 12))
	rots := []int{0, 90, 180, 270}
	for i := 0; i < 200; i++ {
		p := Page{
			Width:      100 + rng.IntN(900),
			Height:     100 + rng.IntN(900),
			Rotate:     rots[rng.IntN(len(rots))],
			MirrorX:    rng.IntN(2) == 0,
			MirrorY:    rng.IntN(2) == 0,
			Straighten: rng.Float64()*30 - 15,
		}
		if rng.IntN(2) == 0 {
			w := 0.01 + rng.Float64()*0.99
			h := 0.01 + rng.Float64()*0.99
			p.Crop = &Rect{X: rng.Float64() * (1 - w), Y: rng.Float64() * (1 - h), W: w, H: h}
		}
		for _, v := range []Point{{rng.Float64(), rng.Float64()}, {0, 0}, {1, 1}, {0.5, 0.5}} {
			src := p.ToSource(v)
			back := p.FromSource(src)
			if math.Abs(back.X-v.X) > 1e-9 || math.Abs(back.Y-v.Y) > 1e-9 {
				t.Fatalf("page %+v: ToSource(%+v)=%+v, back=%+v", p, v, src, back)
			}
			shown := p.FromSource(v)
			back = p.ToSource(shown)
			if math.Abs(back.X-v.X) > 1e-9 || math.Abs(back.Y-v.Y) > 1e-9 {
				t.Fatalf("page %+v: FromSource(%+v)=%+v, back=%+v", p, v, shown, back)
			}
		}
	}
}

// TestRenderCropMirror: a small picture crops and mirrors pixel by pixel.
func TestRenderCropMirror(t *testing.T) {
	src := image.NewGray(image.Rect(0, 0, 4, 4))
	for i := range src.Pix {
		src.Pix[i] = uint8(i)
	}
	cases := []struct {
		name string
		page Page
		w    int
		pix  []uint8
	}{
		{"crop", Page{Crop: &Rect{X: 0.25, Y: 0.25, W: 0.5, H: 0.5}}, 2, []uint8{5, 6, 9, 10}},
		{"crop and mirror x", Page{Crop: &Rect{X: 0.25, Y: 0.25, W: 0.5, H: 0.5}, MirrorX: true}, 2, []uint8{6, 5, 10, 9}},
		{"crop and mirror y", Page{Crop: &Rect{X: 0.25, Y: 0.25, W: 0.5, H: 0.5}, MirrorY: true}, 2, []uint8{9, 10, 5, 6}},
		{"crop and mirror both", Page{Crop: &Rect{X: 0.25, Y: 0.25, W: 0.5, H: 0.5}, MirrorX: true, MirrorY: true}, 2, []uint8{10, 9, 6, 5}},
		{"mirror x", Page{MirrorX: true}, 4, []uint8{
			3, 2, 1, 0,
			7, 6, 5, 4,
			11, 10, 9, 8,
			15, 14, 13, 12,
		}},
		{"mirror y", Page{MirrorY: true}, 4, []uint8{
			12, 13, 14, 15,
			8, 9, 10, 11,
			4, 5, 6, 7,
			0, 1, 2, 3,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.page
			p.Width, p.Height = 4, 4
			w, h := p.Size()
			if w != tc.w || h != tc.w {
				t.Fatalf("Size = %dx%d, want %dx%d", w, h, tc.w, tc.w)
			}
			img, ok := Render(src, p).(*image.Gray)
			if !ok {
				t.Fatalf("Render gave %T, want *image.Gray", Render(src, p))
			}
			if img.Rect.Dx() != tc.w || img.Rect.Dy() != tc.w {
				t.Fatalf("picture is %v, want %dx%d", img.Rect, tc.w, tc.w)
			}
			for y := range tc.w {
				for x := range tc.w {
					if got, want := img.Pix[y*img.Stride+x], tc.pix[y*tc.w+x]; got != want {
						t.Errorf("pixel %d,%d = %d, want %d", x, y, got, want)
					}
				}
			}
		})
	}

	// An unedited page renders as a copy of the same color model.
	if got, ok := Render(src, Page{Width: 4, Height: 4}).(*image.Gray); !ok || !bytes.Equal(got.Pix, src.Pix) {
		t.Errorf("Render of an unedited page gave %v", got)
	}
}

// TestUpdateRefusesNonsense: bad edits are refused without changing the page,
// a moved page is told apart, and a send locks the pages.
func TestUpdateRefusesNonsense(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)
	orig := s.PageList()[0]
	mf := filepath.Join(dir, "scans", s.ID, manifestName)
	before, err := os.ReadFile(mf)
	if err != nil {
		t.Fatal(err)
	}

	quad := func(x, y float64) Quad {
		return Quad{{x, y}, {x, y}, {x, y}, {x, y}}
	}
	bad := []struct {
		name string
		fn   func(*Page)
	}{
		{"NaN straighten", func(p *Page) { p.Straighten = math.NaN() }},
		{"infinite straighten", func(p *Page) { p.Straighten = math.Inf(1) }},
		{"negative infinite straighten", func(p *Page) { p.Straighten = math.Inf(-1) }},
		{"straighten past 15", func(p *Page) { p.Straighten = 15.1 }},
		{"straighten below -15", func(p *Page) { p.Straighten = -15.1 }},
		{"crop NaN", func(p *Page) { p.Crop = &Rect{X: math.NaN(), W: 0.5, H: 0.5} }},
		{"crop infinite", func(p *Page) { p.Crop = &Rect{Y: math.Inf(1), W: 0.5, H: 0.5} }},
		{"crop starts before", func(p *Page) { p.Crop = &Rect{X: -0.1, W: 0.5, H: 0.5} }},
		{"crop ends after", func(p *Page) { p.Crop = &Rect{X: 0.8, Y: 0.1, W: 0.3, H: 0.5} }},
		{"crop too narrow", func(p *Page) { p.Crop = &Rect{X: 0.1, Y: 0.1, W: 0.005, H: 0.5} }},
		{"crop too low", func(p *Page) { p.Crop = &Rect{X: 0.1, Y: 0.1, W: 0.5, H: 0.009} }},
		{"box point before", func(p *Page) { p.Boxes = []Quad{quad(-10.01, 0.5)} }},
		{"box point after", func(p *Page) { p.Boxes = []Quad{quad(0.5, 11.01)} }},
		{"box point NaN", func(p *Page) { p.Boxes = []Quad{quad(math.NaN(), 0.5)} }},
		{"box point infinite", func(p *Page) { p.Boxes = []Quad{quad(0.5, math.Inf(1))} }},
		{"too many boxes", func(p *Page) {
			p.Boxes = make([]Quad, 201)
			for i := range p.Boxes {
				p.Boxes[i] = wholeQuad()
			}
		}},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			err := s.Update(1, orig.File, func(p *Page) error { tc.fn(p); return nil })
			if err == nil {
				t.Fatal("a bad edit was taken")
			}
			if got := s.PageList()[0]; !reflect.DeepEqual(got, orig) {
				t.Errorf("page changed to %+v, want %+v", got, orig)
			}
		})
	}
	if after, _ := os.ReadFile(mf); !bytes.Equal(before, after) {
		t.Error("a refused edit changed the manifest")
	}

	// A function that fails leaves the page as it was.
	boom := errors.New("no")
	if err := s.Update(1, orig.File, func(p *Page) error { p.Straighten = 4; return boom }); !errors.Is(err, boom) {
		t.Errorf("Update with a failing function = %v, want %v", err, boom)
	}
	if got := s.PageList()[0]; !reflect.DeepEqual(got, orig) {
		t.Errorf("page changed after a failed function to %+v", got)
	}

	called := false
	if err := s.Update(1, "999.jpg", func(p *Page) error { called = true; p.Straighten = 4; return nil }); !errors.Is(err, ErrMoved) {
		t.Errorf("Update of a moved page = %v, want ErrMoved", err)
	}
	if called {
		t.Error("Update of a moved page called the function")
	}
	if got := s.PageList()[0]; !reflect.DeepEqual(got, orig) {
		t.Errorf("page changed after a moved update to %+v", got)
	}

	// An empty file skips the check, and the edit is kept on disk.
	if err := s.Update(1, "", func(p *Page) error {
		p.MirrorX, p.Straighten = true, 3.5
		p.Crop = &Rect{X: 0.1, Y: 0.2, W: 0.5, H: 0.6}
		p.Boxes = []Quad{wholeQuad()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	edited := s.PageList()[0]
	if !edited.Edited() || len(edited.EditKey()) != 12 {
		t.Errorf("edited page = %+v, key %q", edited, edited.EditKey())
	}
	if w, h := edited.Size(); w != 4 || h != 4 {
		t.Errorf("Size = %dx%d, want 4x4", w, h)
	}
	key := edited.EditKey()
	if err := s.Rotate(1, 90); err != nil {
		t.Fatal(err)
	}
	if got := s.PageList()[0]; got.EditKey() != key {
		t.Error("a turn changed the edit key")
	}
	if err := s.Update(1, edited.File, func(p *Page) error { p.Skip = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := s.PageList()[0]; got.EditKey() != key || !got.Skip {
		t.Errorf("skip changed the edits: key %q, skip %v", got.EditKey(), got.Skip)
	}

	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := st2.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.PageList()[0]; !reflect.DeepEqual(got, s.PageList()[0]) {
		t.Errorf("reloaded page = %+v, want %+v", got, s.PageList()[0])
	}

	// A send holds the scan against edits.
	if _, err := s.BeginSend("Invoice", 1, 1, sendNow); err != nil {
		t.Fatal(err)
	}
	called = false
	if err := s.Update(1, "", func(p *Page) error { called = true; p.Straighten = 1; return nil }); !errors.Is(err, ErrSending) {
		t.Errorf("Update during a send = %v, want ErrSending", err)
	}
	if called {
		t.Error("Update during a send called the function")
	}
}

// TestSkippedPagesStayOut: skipped pages are left out of what is saved, sent
// or copied, and a scan of only skipped pages is refused like an empty one.
func TestSkippedPagesStayOut(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	for _, size := range [][2]int{{8, 6}, {9, 6}, {10, 6}} {
		if _, err := s.AddPage(bytes.NewReader(grayJPEG(t, size[0], size[1]))); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Update(2, s.PageList()[1].File, func(p *Page) error { p.Skip = true; return nil }); err != nil {
		t.Fatal(err)
	}
	pages := s.OutPages()
	if len(pages) != 2 || pages[0].File != "001.jpg" || pages[1].File != "003.jpg" {
		t.Fatalf("OutPages = %+v, want pages 1 and 3", pages)
	}
	if n := len(s.PageList()); n != 3 {
		t.Errorf("PageList holds %d pages, want 3", n)
	}
	if s.PageList()[1].Edited() || s.PageList()[1].EditKey() != "" {
		t.Error("skip counts as an edit")
	}

	folder := t.TempDir()
	paths, err := Save(s, folder, "Skip", "jpeg", [][]Page{s.OutPages()}, nil, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 {
		t.Fatalf("Save wrote %d pictures, want 2", len(paths))
	}
	for i, want := range []image.Point{{8, 6}, {10, 6}} {
		f, err := os.Open(paths[i])
		if err != nil {
			t.Fatal(err)
		}
		img, err := jpeg.DecodeConfig(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		if img.Width != want.X || img.Height != want.Y {
			t.Errorf("picture %d is %dx%d, want %dx%d", i+1, img.Width, img.Height, want.X, want.Y)
		}
	}

	paths, err = Save(s, folder, "Skip", "pdf", [][]Page{s.OutPages()}, nil, saveNow)
	if err != nil {
		t.Fatal(err)
	}
	pdf, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(pdf, []byte("/Subtype /Image")); n != 2 {
		t.Errorf("the PDF holds %d images, want 2", n)
	}
	if bytes.Contains(pdf, []byte("/Width 9")) {
		t.Error("the PDF holds the skipped page")
	}

	var doc bytes.Buffer
	if err := WritePDFOf(s, &doc); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(doc.Bytes(), []byte("/Width 9")) {
		t.Error("WritePDFOf holds the skipped page")
	}
	f, _, err := s.SendPDF()
	if err != nil {
		t.Fatal(err)
	}
	sent, err := io.ReadAll(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sent, []byte("/Width 9")) {
		t.Error("SendPDF holds the skipped page")
	}

	for _, n := range []int{1, 3} {
		if err := s.Update(n, s.PageList()[n-1].File, func(p *Page) error { p.Skip = true; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.OutPages()) != 0 {
		t.Error("OutPages holds pages that are all skipped")
	}
	if _, err := Save(s, t.TempDir(), "None", "pdf", [][]Page{s.OutPages()}, nil, saveNow); err == nil {
		t.Error("a scan of only skipped pages was saved")
	}
	if err := WritePDFOf(s, io.Discard); err == nil {
		t.Error("a PDF of only skipped pages was written")
	}
	if _, _, err := s.SendPDF(); err == nil {
		t.Error("a scan of only skipped pages was sent")
	}
}

// TestOldSessionLoads: a session.json from before edits were known loads with
// no edits.
func TestOldSessionLoads(t *testing.T) {
	_, dir := newStore(t)
	id := "0123456789abcdef0123456789abcdef"
	sdir := filepath.Join(dir, "scans", id)
	if err := os.Mkdir(sdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sdir, "001.jpg"), grayJPEG(t, 8, 6), 0o600); err != nil {
		t.Fatal(err)
	}
	old := `{
  "ID": "0123456789abcdef0123456789abcdef",
  "Scanner": {"Name": "Office", "URL": "http://192.0.2.7:80/eSCL", "UUID": "u-1", "Declared": true},
  "Settings": {"Source": "Feeder", "Duplex": true, "Color": "RGB24", "Resolution": 300, "Width": 2480, "Height": 3508},
  "Pages": [{"File": "001.jpg", "Rotate": 90, "Width": 8, "Height": 6, "DPI": 300}],
  "Created": "2026-11-14T09:41:07Z",
  "Next": 2
}`
	if err := os.WriteFile(filepath.Join(sdir, manifestName), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := st2.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	p := s.PageList()[0]
	if p.MirrorX || p.MirrorY || p.Straighten != 0 || p.Crop != nil || p.Boxes != nil || p.Skip {
		t.Errorf("old page loaded with edits: %+v", p)
	}
	if p.Edited() || p.EditKey() != "" {
		t.Errorf("old page Edited=%v key=%q", p.Edited(), p.EditKey())
	}
	if len(s.OutPages()) != 1 {
		t.Errorf("OutPages = %d pages, want 1", len(s.OutPages()))
	}
	if w, h := p.Size(); w != 8 || h != 6 {
		t.Errorf("Size = %dx%d, want 8x6", w, h)
	}
	if got, want := p.ToSource(Point{X: 0.25, Y: 0.5}), (Point{X: 0.5, Y: 0.75}); math.Abs(got.X-want.X) > 1e-9 || math.Abs(got.Y-want.Y) > 1e-9 {
		t.Errorf("ToSource = %+v, want %+v", got, want)
	}
	if err := s.Rotate(1, -90); err != nil {
		t.Errorf("Rotate on an old page = %v", err)
	}

	// The loader sweeps a rendered picture left by a crash.
	stray := fmt.Sprintf("%s.render-001.jpg-deadbeef0000.tmp", manifestName)
	if err := os.WriteFile(filepath.Join(sdir, stray), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	st3, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st3.Get(id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sdir, stray)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the stray render is still there: %v", err)
	}
}

// The JSON of a page leaves out edits that are empty, so an old reader sees
// the page as before.
func TestPageJSONOmitsNoEdits(t *testing.T) {
	b, err := json.Marshal(Page{File: "001.jpg", Width: 8, Height: 6, DPI: 300})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"MirrorX", "MirrorY", "Straighten", "Crop", "Boxes", "Skip"} {
		if strings.Contains(string(b), field) {
			t.Errorf("page JSON %s holds %s", b, field)
		}
	}
}
