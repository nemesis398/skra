// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"fmt"
	"image"
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// sketch is a page the tests draw on, either in gray or in color.
type sketch struct {
	w, h int
	gray *image.Gray
	ycc  *image.YCbCr
}

func clampByte(v int) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func newGraySketch(w, h int, base uint8, noise int, seed uint64) *sketch {
	img := image.NewGray(image.Rect(0, 0, w, h))
	rng := rand.New(rand.NewPCG(seed, seed+1))
	for i := range img.Pix {
		img.Pix[i] = clampByte(int(base) + rng.IntN(2*noise+1) - noise)
	}
	return &sketch{w: w, h: h, gray: img}
}

func newColorSketch(w, h int, y, cb, cr uint8, lumaNoise, chromaNoise int, seed uint64) *sketch {
	img := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	rng := rand.New(rand.NewPCG(seed, seed+1))
	for i := range img.Y {
		img.Y[i] = clampByte(int(y) + rng.IntN(2*lumaNoise+1) - lumaNoise)
	}
	for i := range img.Cb {
		img.Cb[i] = clampByte(int(cb) + rng.IntN(2*chromaNoise+1) - chromaNoise)
		img.Cr[i] = clampByte(int(cr) + rng.IntN(2*chromaNoise+1) - chromaNoise)
	}
	return &sketch{w: w, h: h, ycc: img}
}

func (s *sketch) image() image.Image {
	if s.gray != nil {
		return s.gray
	}
	return s.ycc
}

func (s *sketch) plot(x, y int, v uint8) {
	if x < 0 || y < 0 || x >= s.w || y >= s.h {
		return
	}
	if s.gray != nil {
		s.gray.Pix[y*s.gray.Stride+x] = v
		return
	}
	s.ycc.Y[y*s.ycc.YStride+x] = v
}

func (s *sketch) plotColor(x, y int, yv, cb, cr uint8) {
	if x < 0 || y < 0 || x >= s.w || y >= s.h {
		return
	}
	if s.ycc != nil {
		s.ycc.Y[y*s.ycc.YStride+x] = yv
		ci := s.ycc.COffset(x, y)
		s.ycc.Cb[ci] = cb
		s.ycc.Cr[ci] = cr
		return
	}
	s.plot(x, y, yv)
}

func mm(dpi int, v float64) int {
	return int(math.Round(v * float64(dpi) / 25.4))
}

func a4(dpi int) (int, int) {
	return mm(dpi, 210), mm(dpi, 297)
}

// box fills a rectangle given in millimeters. Its ends are rounded the same
// way, so neighboring boxes meet without a gap.
func (s *sketch) box(dpi int, x0, y0, x1, y1 float64, v uint8) {
	rx0, rx1 := mm(dpi, x0), mm(dpi, x1)
	ry0, ry1 := mm(dpi, y0), mm(dpi, y1)
	if rx1 <= rx0 {
		rx1 = rx0 + 1
	}
	if ry1 <= ry0 {
		ry1 = ry0 + 1
	}
	for y := ry0; y < ry1; y++ {
		for x := rx0; x < rx1; x++ {
			s.plot(x, y, v)
		}
	}
}

func (s *sketch) boxColor(dpi int, x0, y0, x1, y1 float64, yv, cb, cr uint8) {
	rx0, rx1 := mm(dpi, x0), mm(dpi, x1)
	ry0, ry1 := mm(dpi, y0), mm(dpi, y1)
	if rx1 <= rx0 {
		rx1 = rx0 + 1
	}
	if ry1 <= ry0 {
		ry1 = ry0 + 1
	}
	for y := ry0; y < ry1; y++ {
		for x := rx0; x < rx1; x++ {
			s.plotColor(x, y, yv, cb, cr)
		}
	}
}

// line draws a straight line with a thickness in millimeters.
func (s *sketch) line(dpi int, x0, y0, x1, y1, widthMM float64, v uint8) {
	s.lineWith(dpi, x0, y0, x1, y1, widthMM, func(x, y int) { s.plot(x, y, v) })
}

func (s *sketch) lineColor(dpi int, x0, y0, x1, y1, widthMM float64, yv, cb, cr uint8) {
	s.lineWith(dpi, x0, y0, x1, y1, widthMM, func(x, y int) { s.plotColor(x, y, yv, cb, cr) })
}

func (s *sketch) lineWith(dpi int, x0, y0, x1, y1, widthMM float64, put func(x, y int)) {
	ax, ay := mm(dpi, x0), mm(dpi, y0)
	bx, by := mm(dpi, x1), mm(dpi, y1)
	width := mm(dpi, widthMM)
	if width < 1 {
		width = 1
	}
	lo := -(width - 1) / 2
	hi := width / 2
	stamp := func(cx, cy int) {
		for dy := lo; dy <= hi; dy++ {
			for dx := lo; dx <= hi; dx++ {
				put(cx+dx, cy+dy)
			}
		}
	}
	dx := bx - ax
	if dx < 0 {
		dx = -dx
	}
	dy := by - ay
	if dy < 0 {
		dy = -dy
	}
	sx, sy := 1, 1
	if ax > bx {
		sx = -1
	}
	if ay > by {
		sy = -1
	}
	err := dx - dy
	dy = -dy
	for {
		stamp(ax, ay)
		if ax == bx && ay == by {
			break
		}
		e2 := 2 * err
		if e2 >= dy {
			err += dy
			ax += sx
		}
		if e2 <= dx {
			err += dx
			ay += sy
		}
	}
}

func (s *sketch) disk(cx, cy, r int, v uint8) {
	for y := cy - r; y <= cy+r; y++ {
		for x := cx - r; x <= cx+r; x++ {
			dx, dy := x-cx, y-cy
			if dx*dx+dy*dy <= r*r {
				s.plot(x, y, v)
			}
		}
	}
}

func (s *sketch) rectOutline(dpi int, x0, y0, x1, y1, thickMM float64, v uint8) {
	s.box(dpi, x0, y0, x1, y0+thickMM, v)
	s.box(dpi, x0, y1-thickMM, x1, y1, v)
	s.box(dpi, x0, y0, x0+thickMM, y1, v)
	s.box(dpi, x1-thickMM, y0, x1, y1, v)
}

const paperWhite = 250

// drawShineThrough paints print from the back that is weaker than any pencil
// mark, in broad strokes that are larger than a speck.
func drawShineThrough(s *sketch, dpi int) {
	v := uint8(paperWhite - 8)
	for row := 0; row < 8; row++ {
		y := 45.0 + float64(row)*26
		for i := 0; i < 10; i++ {
			x := 25.0 + float64(i)*16
			width := 8.0 + float64((i*3+row)%5)
			s.box(dpi, x, y, x+width, y+4, v)
			s.box(dpi, x, y+6, x+width*0.4, y+10, v)
		}
	}
}

func drawDust(s *sketch, dpi int, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, seed+1))
	maxR := int(math.Round(0.25 * float64(dpi) / 25.4))
	if maxR < 1 {
		maxR = 1
	}
	for i := 0; i < 30; i++ {
		gx, gy := i%5, i/5
		x := mm(dpi, 25+float64(gx)*40+rng.Float64()*22)
		y := mm(dpi, 25+float64(gy)*42+rng.Float64()*22)
		r := 1 + rng.IntN(maxR)
		s.disk(x, y, r, 40)
	}
}

// drawHoles punches holes as ISO 838 has them, 12 mm from the left edge and
// 80 mm apart: dark ones, as a feeder shows them, or rings with a lid behind.
func drawHoles(s *sketch, dpi int, ring bool, ys ...float64) {
	for _, y := range ys {
		s.disk(mm(dpi, 12), mm(dpi, y), mm(dpi, 3), 25)
		if ring {
			s.disk(mm(dpi, 12), mm(dpi, y), mm(dpi, 3)-max(1, mm(dpi, 0.3)), paperWhite)
		}
	}
}

func drawGradient(s *sketch, dpi int) {
	// The lid does not close fully, so the page gets darker toward one edge.
	for y := 0; y < s.h; y++ {
		row := y * s.gray.Stride
		for x := 0; x < s.w; x++ {
			drop := int(math.Round(22 * float64(s.w-1-x) / float64(s.w-1)))
			s.gray.Pix[row+x] = clampByte(int(s.gray.Pix[row+x]) - drop)
		}
	}
}

func drawPencilLine(s *sketch, dpi int) {
	// A light pencil line, thin enough to be one pixel at 100 dpi.
	s.line(dpi, 35, 110, 155, 145, 0.25, paperWhite-28)
}

func drawPageNumber(s *sketch, dpi int) {
	// "- 7 -" at the foot of the page, inside the rim.
	v := uint8(40)
	y := 272.0
	s.box(dpi, 40, y, 48, y+0.9, v)
	s.box(dpi, 55, y-2, 65, y-1.1, v)
	s.line(dpi, 64.0, y-1.5, 56.5, y+3, 0.9, v)
	s.box(dpi, 72, y, 80, y+0.9, v)
}

func drawStamp(s *sketch, dpi int) {
	// A 5 mm stamp in light gray.
	s.rectOutline(dpi, 120, 180, 125, 185, 0.5, paperWhite-45)
}

var smallGlyphs = [][5]uint8{
	{0b111, 0b100, 0b111, 0b001, 0b111},
	{0b101, 0b101, 0b111, 0b101, 0b101},
	{0b110, 0b101, 0b110, 0b101, 0b101},
	{0b010, 0b101, 0b111, 0b101, 0b101},
}

func drawSmallPrint(s *sketch, dpi int) {
	// One line of small print, about 6 pt, made of 3 by 5 cells.
	const cell = 0.44
	v := uint8(50)
	for i := 0; i < 14; i++ {
		glyph := smallGlyphs[i%len(smallGlyphs)]
		ox := 30.0 + float64(i)*1.67
		oy := 90.0
		for row := 0; row < 5; row++ {
			for col := 0; col < 3; col++ {
				if glyph[row]&(1<<(2-col)) == 0 {
					continue
				}
				s.box(dpi, ox+float64(col)*cell, oy+float64(row)*cell,
					ox+float64(col+1)*cell, oy+float64(row+1)*cell, v)
			}
		}
	}
}

func drawMarkerLine(s *sketch, dpi int, cb, cr uint8) {
	// The marker barely changes the shade of the paper and is caught only by
	// its color.
	s.lineColor(dpi, 40, 100, 160, 130, 0.6, 246, cb, cr)
}

type pageCase struct {
	name  string
	blank bool
	dpis  []int
	make  func(w, h, dpi int) *sketch
}

var bothDPIs = []int{100, 300}

func TestBlank(t *testing.T) {
	cases := []pageCase{
		{
			name:  "white",
			blank: true,
			dpis:  []int{100, 300, 600},
			make: func(w, h, dpi int) *sketch {
				return newGraySketch(w, h, paperWhite, 3, 1)
			},
		},
		{
			name:  "cream paper",
			blank: true,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				return newColorSketch(w, h, 244, 117, 132, 3, 2, 2)
			},
		},
		{
			name:  "gray paper with noise",
			blank: true,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				return newGraySketch(w, h, 190, 3, 3)
			},
		},
		{
			name:  "dust",
			blank: true,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newGraySketch(w, h, paperWhite, 3, 4)
				drawDust(s, dpi, 44)
				return s
			},
		},
		{
			name:  "hole punch",
			blank: true,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newGraySketch(w, h, paperWhite, 3, 5)
				drawHoles(s, dpi, false, 108.5, 188.5)
				return s
			},
		},
		{
			name:  "four holes with the lid behind them",
			blank: true,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newGraySketch(w, h, paperWhite, 3, 30)
				drawHoles(s, dpi, true, 28.5, 108.5, 188.5, 268.5)
				return s
			},
		},
		{
			name:  "one round mark at the edge",
			blank: false,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newGraySketch(w, h, paperWhite, 3, 30)
				drawHoles(s, dpi, false, 108.5)
				return s
			},
		},
		{
			name:  "two round marks too close",
			blank: false,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newGraySketch(w, h, paperWhite, 3, 30)
				drawHoles(s, dpi, false, 108.5, 150)
				return s
			},
		},
		{
			name:  "two dots in the middle",
			blank: false,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newGraySketch(w, h, paperWhite, 3, 30)
				s.disk(mm(dpi, 100), mm(dpi, 100), mm(dpi, 3), 25)
				s.disk(mm(dpi, 100), mm(dpi, 180), mm(dpi, 3), 25)
				return s
			},
		},
		{
			name:  "print too small to hold together",
			blank: false,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newGraySketch(w, h, paperWhite, 3, 30)
				for i := range 200 {
					s.box(dpi, 30+float64(i%50)*1.5, 90+float64(i/50)*3, 30.6+float64(i%50)*1.5, 90.6+float64(i/50)*3, 60)
				}
				return s
			},
		},
		{
			name:  "printed dark all over",
			blank: false,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newGraySketch(w, h, 90, 3, 31)
				return s
			},
		},
		{
			name:  "printed blue all over",
			blank: false,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newColorSketch(w, h, 190, 165, 100, 3, 2, 32)
				return s
			},
		},
		{
			name:  "a dark half that fades in",
			blank: false,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newGraySketch(w, h, paperWhite, 3, 30)
				for y := range s.h {
					for x := range s.w {
						s.plot(x, y, clampByte(250-max(0, (y-s.h/3)*300/s.h)))
					}
				}
				return s
			},
		},
		{
			name:  "shine-through",
			blank: true,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newGraySketch(w, h, paperWhite, 3, 6)
				drawShineThrough(s, dpi)
				return s
			},
		},
		{
			name:  "darker toward one edge",
			blank: true,
			dpis:  []int{100, 300, 600},
			make: func(w, h, dpi int) *sketch {
				s := newGraySketch(w, h, paperWhite, 3, 7)
				drawGradient(s, dpi)
				return s
			},
		},
		{
			name:  "thin pencil line",
			blank: false,
			dpis:  []int{100, 300, 600},
			make: func(w, h, dpi int) *sketch {
				s := newGraySketch(w, h, paperWhite, 3, 8)
				drawPencilLine(s, dpi)
				return s
			},
		},
		{
			name:  "page number at the foot",
			blank: false,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newGraySketch(w, h, paperWhite, 3, 9)
				drawPageNumber(s, dpi)
				return s
			},
		},
		{
			name:  "5 mm light gray stamp",
			blank: false,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newGraySketch(w, h, paperWhite, 3, 10)
				drawStamp(s, dpi)
				return s
			},
		},
		{
			name:  "one line of small print",
			blank: false,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newGraySketch(w, h, paperWhite, 3, 11)
				drawSmallPrint(s, dpi)
				return s
			},
		},
		{
			name:  "yellow marker line",
			blank: false,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newColorSketch(w, h, paperWhite, 128, 128, 3, 2, 12)
				drawMarkerLine(s, dpi, 95, 140)
				return s
			},
		},
		{
			name:  "pink marker line",
			blank: false,
			dpis:  bothDPIs,
			make: func(w, h, dpi int) *sketch {
				s := newColorSketch(w, h, paperWhite, 128, 128, 3, 2, 13)
				drawMarkerLine(s, dpi, 130, 152)
				return s
			},
		},
	}
	for _, tc := range cases {
		for _, dpi := range tc.dpis {
			t.Run(fmt.Sprintf("%s/%d", tc.name, dpi), func(t *testing.T) {
				w, h := a4(dpi)
				s := tc.make(w, h, dpi)
				if got := Blank(s.image(), dpi); got != tc.blank {
					t.Errorf("Blank = %v, want %v", got, tc.blank)
				}
			})
		}
	}
}

func TestBlankA4At600DPIIsQuick(t *testing.T) {
	w, h := a4(600)
	img := newGraySketch(w, h, paperWhite, 3, 21).image()
	start := time.Now()
	got := Blank(img, 600)
	elapsed := time.Since(start)
	if !got {
		t.Error("white A4 page is not blank")
	}
	if elapsed >= 500*time.Millisecond {
		t.Errorf("deciding white A4 at 600 dpi took %v, want under 0.5 s", elapsed)
	}
}
