// SPDX-License-Identifier: AGPL-3.0-or-later

package card

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"io"
	"testing"
)

var cream = color.RGBA{244, 240, 231, 255}

// drawPage draws a card page as pdftoppm does at 600 dpi: paint gives the color
// of a point in mm, or false for the ground.
func drawPage(ground color.RGBA, paint func(x, y float64) (color.RGBA, bool)) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, px(210), px(99)))
	b := img.Bounds()
	parallel(b.Dy(), func(y int) {
		for x := range b.Dx() {
			c := ground
			if v, ok := paint(float64(x)*25.4/dpi, float64(y)*25.4/dpi); ok {
				c = v
			}
			img.SetRGBA(x, y, c)
		}
	})
	return img
}

func inBox(x, y, x0, y0, x1, y1 float64) bool { return x >= x0 && x < x1 && y >= y0 && y < y1 }

// overlaid counts the pixels of the card by how often they are printed, and
// those where the print differs from want by more than a shade.
func overlaid(want *pic, left, right *pic, from, to int) (none, twice, wrong int) {
	for y := px(bleed); y < canvasH-px(bleed); y++ {
		for x := from; x < to; x++ {
			i := 3 * (y*canvasW + x)
			l, r, w := left.pix[i:i+3], right.pix[i:i+3], want.pix[i:i+3]
			inL, inR := !bytes.Equal(l, white[:]), !bytes.Equal(r, white[:])
			got := l
			switch {
			case inL && inR:
				twice++
				if absInt(int(l[1])-int(w[1])) > absInt(int(r[1])-int(w[1])) {
					got = r
				}
			case inR:
				got = r
			case !inL:
				none++
			}
			if absInt(int(got[1])-int(w[1])) > 1 {
				wrong++
			}
		}
	}
	return none, twice, wrong
}

func TestFor(t *testing.T) {
	for _, name := range []string{"Brother MFC-J6975DW", "Brother MFC-J6975DW series, driverless", "brother mfc-j6975dw CUPS"} {
		if _, ok := For(name); !ok {
			t.Errorf("For(%q) knows no measurements", name)
		}
	}
	for _, name := range []string{"", "Brother MFC-J6930DW", "Epson ET-2850"} {
		if _, ok := For(name); ok {
			t.Errorf("For(%q) gives measurements of another printer", name)
		}
	}
}

func TestFits(t *testing.T) {
	const pt = 72 / 25.4
	for _, c := range []struct {
		w, h float64
		want bool
	}{{210, 99, true}, {208.5, 99, true}, {210, 98.98, true}, {99, 210, false}, {210, 297, false}, {297, 210, false}, {220, 110, false}, {0, 0, false}} {
		if got := Fits(c.w*pt, c.h*pt); got != c.want {
			t.Errorf("Fits(%v x %v mm) = %v", c.w, c.h, got)
		}
	}
}

// TestSplitShared: on a plain ground the passes share it in fine spots, every
// pixel is printed, and print comes whole out of one pass.
func TestSplitShared(t *testing.T) {
	ink := color.RGBA{0, 66, 62, 255}
	page := drawPage(cream, func(x, y float64) (color.RGBA, bool) {
		return ink, inBox(x, y, 5, 70, 60, 74) || // begins left of the shared zone
			inBox(x, y, 80, 40, 130, 50) || // inside it
			inBox(x, y, 140, 20, 170, 30) // runs out of it to the right
	})
	want := canvasOf(page)
	left, right := split(canvasOf(page))
	none, _, wrong := overlaid(want, left, right, px(bleed), canvasW-px(bleed))
	if none != 0 || wrong != 0 {
		t.Errorf("%d pixels are printed by no pass, %d in a wrong color", none, wrong)
	}
	isInk := func(p *pic, x, y float64) bool {
		return p.pix[3*(px(y+bleed)*canvasW+px(x+bleed))] < 20
	}
	for _, c := range []struct {
		x, y float64
		left bool
	}{{10, 72, true}, {53, 72, true}, {57, 72, true}, {82, 45, false}, {128, 45, false}, {142, 25, false}, {165, 25, false}} {
		if isInk(left, c.x, c.y) != c.left || isInk(right, c.x, c.y) == c.left {
			t.Errorf("print at %v, %v mm: from the left %v, from the right %v", c.x, c.y, isInk(left, c.x, c.y), isInk(right, c.x, c.y))
		}
	}
	// The share of the left pass falls evenly, and nowhere in a step.
	share := func(p *pic, x float64) float64 {
		n, all := 0, 0
		for y := px(80); y < px(95); y++ {
			for i := range px(2) {
				all++
				if p.pix[3*(y*canvasW+px(x+bleed)+i)] != 255 {
					n++
				}
			}
		}
		return float64(n) / float64(all)
	}
	before := 1.0
	for x := 56.0; x < 150; x += 4 {
		now := share(left, x)
		if now > before+0.03 || before-now > 0.09 {
			t.Errorf("at %v mm the left pass prints %.2f, 4 mm before %.2f", x, now, before)
		}
		if sum := now + share(right, x); sum < 0.999 || sum > 1.001 {
			t.Errorf("at %v mm the passes print %.3f of the ground", x, sum)
		}
		before = now
	}
}

// TestSplitPanel: a dark panel at the left end comes from the left pass alone,
// although its text has the color of the ground, and the light part reaches into it.
func TestSplitPanel(t *testing.T) {
	green, ink := color.RGBA{0, 48, 46, 255}, color.RGBA{0, 66, 62, 255}
	const end = 66.0
	page := drawPage(cream, func(x, y float64) (color.RGBA, bool) {
		if x < end {
			return green, !(inBox(x, y, 6, 20, 60, 50) && int(y)%5 < 3)
		}
		return ink, inBox(x, y, 80, 30, 180, 33)
	})
	left, right := split(canvasOf(page))
	at := func(p *pic, x float64) [3]uint8 {
		i := 3 * (px(80+bleed)*canvasW + px(x+bleed))
		return [3]uint8(p.pix[i : i+3])
	}
	// The page is 0.75 mm longer than the card at either end.
	edge := end - 0.75
	ground := [3]uint8{cream.R, cream.G, cream.B}
	for _, c := range []struct {
		x           float64
		left, right [3]uint8
	}{
		{20, [3]uint8{0, 48, 46}, white},
		{edge - 5.3, [3]uint8{0, 48, 46}, white},
		{edge - 4.7, [3]uint8{0, 48, 46}, ground},
		{edge - 0.2, [3]uint8{0, 48, 46}, ground},
		{edge + 0.2, white, ground},
		{120, white, ground},
	} {
		if l, r := at(left, c.x), at(right, c.x); l != c.left || r != c.right {
			t.Errorf("at %.1f mm: left %v right %v, want %v and %v", c.x, l, r, c.left, c.right)
		}
	}
}

// TestSplitPicture: a page without a ground is shared as a whole.
func TestSplitPicture(t *testing.T) {
	page := drawPage(cream, func(x, y float64) (color.RGBA, bool) {
		return color.RGBA{uint8(40 + x), uint8(200 - y), uint8(int(x*7+y*3) % 200), 255}, true
	})
	want := canvasOf(page)
	left, right := split(canvasOf(page))
	if none, twice, wrong := overlaid(want, left, right, px(bleed), canvasW-px(bleed)); none+twice+wrong != 0 {
		t.Errorf("%d pixels by no pass, %d by both, %d wrong", none, twice, wrong)
	}
}

// TestEvenGround: a picture whose own ground is a shade off leaves no edge.
func TestEvenGround(t *testing.T) {
	page := drawPage(cream, func(x, y float64) (color.RGBA, bool) {
		if inBox(x, y, 10, 60, 25, 90) {
			return color.RGBA{60, 90, 70, 255}, true
		}
		return color.RGBA{243, 239, 229, 255}, x < 62 && y > 15
	})
	p := canvasOf(page)
	c, ok := ground(p)
	if !ok || c != [3]uint8{244, 240, 231} {
		t.Fatalf("ground = %v, %v", c, ok)
	}
	evenGround(p, c)
	for _, x := range []float64{40, 60, 61, 62, 70} {
		i := 3 * (px(50)*canvasW + px(x))
		if got := [3]uint8(p.pix[i : i+3]); got != c {
			t.Errorf("at %v mm the ground is %v", x, got)
		}
	}
	if i := 3 * (px(77)*canvasW + px(18)); p.pix[i] != 60 {
		t.Errorf("the picture itself is changed to %v", p.pix[i:i+3])
	}
}

// TestPasses: an empty side is not printed, and a white card with print at one
// end needs one pass.
func TestPasses(t *testing.T) {
	paper := color.RGBA{255, 255, 255, 255}
	none := func(x, y float64) (color.RGBA, bool) { return paper, false }
	if got := Passes(drawPage(paper, none), true); len(got) != 0 {
		t.Errorf("an empty side takes %d passes", len(got))
	}
	got := Passes(drawPage(paper, func(x, y float64) (color.RGBA, bool) {
		return color.RGBA{0, 0, 0, 255}, inBox(x, y, 160, 40, 190, 50)
	}), true)
	if len(got) != 1 || !got[0].Right || !got[0].Back {
		t.Errorf("print at the right end alone takes %+v", got)
	}
}

// readPWG reads a file as a printer does.
func readPWG(t *testing.T, r io.Reader) (*pic, []byte) {
	t.Helper()
	b := bufio.NewReader(r)
	head := make([]byte, 4+1796)
	if _, err := io.ReadFull(b, head); err != nil || string(head[:4]) != "RaS2" {
		t.Fatalf("head: %v %q", err, head[:4])
	}
	head = head[4:]
	p := newPic(int(binary.BigEndian.Uint32(head[372:])), int(binary.BigEndian.Uint32(head[376:])), white)
	for y := 0; y < p.h; {
		same, _ := b.ReadByte()
		row := p.pix[3*y*p.w : 3*(y+1)*p.w]
		for x := 0; x < p.w; {
			c, err := b.ReadByte()
			if err != nil {
				t.Fatal(err)
			}
			if c < 128 {
				var one [3]byte
				io.ReadFull(b, one[:])
				for range int(c) + 1 {
					copy(row[3*x:3*x+3], one[:])
					x++
				}
				continue
			}
			n := 257 - int(c)
			io.ReadFull(b, row[3*x:3*(x+n)])
			x += n
		}
		for k := range int(same) {
			copy(p.pix[3*(y+k+1)*p.w:], row)
		}
		y += int(same) + 1
	}
	if _, err := b.ReadByte(); err != io.EOF {
		t.Error("the file goes on after its last row")
	}
	return p, head
}

// TestWritePWG: the file reads back as the page, and a mark of the card lies where
// the printer's enlargement and its lost lead bring it to its true place.
func TestWritePWG(t *testing.T) {
	pr, _ := For("MFC-J6975DW")
	mark := color.RGBA{0, 0, 0, 255}
	// Marks 20 mm from both ends and 10 mm from the top edge of the card.
	page := drawPage(cream, func(x, y float64) (color.RGBA, bool) {
		return mark, inBox(x-0.75, y, 20, 10, 21, 11) || inBox(x-0.75, y, 187.5, 10, 188.5, 11)
	})
	passes := Passes(page, false)
	if len(passes) != 2 || passes[0].Right || !passes[1].Right {
		t.Fatalf("passes = %+v", passes)
	}
	for _, p := range passes {
		var file bytes.Buffer
		if err := p.WritePWG(&file, pr); err != nil {
			t.Fatal(err)
		}
		got, head := readPWG(t, &file)
		if want := p.page(pr); got.w != want.w || got.h != want.h || !bytes.Equal(got.pix, want.pix) {
			t.Error("the file does not read back as the page")
		}
		if name := string(bytes.TrimRight(head[1732:], "\x00")); name != pr.PageName {
			t.Errorf("the paper is called %q", name)
		}
		if w, h := binary.BigEndian.Uint32(head[352:]), binary.BigEndian.Uint32(head[356:]); w != 288 || h != 432 {
			t.Errorf("the paper is %d x %d points", w, h)
		}
		// Where the mark comes out on the card, in mm from the end that goes in
		// first and from the left as the card is fed.
		var sx, sy, n float64
		for y := range got.h {
			for x := range got.w {
				if got.pix[3*(y*got.w+x)] < 60 {
					sx, sy, n = sx+float64(x)+0.5, sy+float64(y)+0.5, n+1
				}
			}
		}
		if n == 0 {
			t.Fatal("the mark is not on the page")
		}
		along := sy/n*25.4/dpi*pr.along - pr.lead
		across := (sx/n*25.4/dpi-pr.PageWidth/2)*pr.across - pr.left + Width/2
		wantAcross := Width - 10.5 // the top of the card lies on the right
		if p.Right {
			wantAcross = 10.5
		}
		if absInt(int(100*(along-20.5))) > 12 || absInt(int(100*(across-wantAcross))) > 12 {
			t.Errorf("right end %v: the mark comes out at %.2f along and %.2f across, want 20.5 and %.1f", p.Right, along, across, wantAcross)
		}
		// Color runs over every edge that the pass reaches.
		for _, at := range [][2]int{{0, 0}, {got.w - 1, 0}, {got.w / 2, 0}, {0, got.h / 4}, {got.w - 1, got.h / 4}} {
			if c := got.pix[3*(at[1]*got.w+at[0])]; c == 255 {
				t.Errorf("right end %v: no color at %v", p.Right, at)
			}
		}
	}
}

// TestPageLargerThanItsPicture: the white lines that a page has beyond its picture
// do not become a white border, whatever side they are on.
func TestPageLargerThanItsPicture(t *testing.T) {
	const w, h = 4961, 2339
	green, cream := color.RGBA{2, 68, 62, 255}, color.RGBA{244, 240, 231, 255}
	for _, white := range [][4]int{{0, 0, 0, 4}, {0, 0, 0, 5}, {0, 0, 1, 6}, {0, 0, 24, 24}, {5, 5, 0, 0}, {0, 0, 0, 0}} {
		page := image.NewRGBA(image.Rect(0, 0, w+white[0]+white[2], h+white[1]+white[3]))
		draw.Draw(page, page.Bounds(), image.White, image.Point{}, draw.Src)
		at := image.Rect(white[0], white[1], white[0]+w, white[1]+h)
		draw.Draw(page, at, image.NewUniform(cream), image.Point{}, draw.Src)
		at.Max.X = at.Min.X + 1500
		draw.Draw(page, at, image.NewUniform(green), image.Point{}, draw.Src)
		// A line that only a part of the picture reaches into.
		draw.Draw(page, image.Rect(4000, at.Max.Y, 4300, at.Max.Y+1), image.NewUniform(green), image.Point{}, draw.Src)
		c := canvasOf(page)
		for i := 0; i < len(c.pix); i += 3 {
			if c.pix[i] == 255 {
				t.Errorf("with %v white lines, pixel %d, %d of the canvas is white", white, i/3%c.w, i/3/c.w)
				break
			}
		}
	}

	// Print near the edge of a white card is no edge of a picture.
	page := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(page, page.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(page, image.Rect(2000, h-60, 2300, h-30), image.Black, image.Point{}, draw.Src)
	if got := inked(page); got != page.Bounds() {
		t.Errorf("a white card with print at 1.3 mm from its edge is cut to %v", got)
	}
}
