// SPDX-License-Identifier: AGPL-3.0-or-later

package card

import (
	"image"
	"image/color"
	"math"
	"math/rand/v2"
	"slices"
)

// pic is a picture of 8-bit RGB.
type pic struct {
	w, h int
	pix  []uint8
}

func newPic(w, h int, c [3]uint8) *pic {
	p := &pic{w, h, make([]uint8, 3*w*h)}
	for i := 0; i < len(p.pix); i += 3 {
		p.pix[i], p.pix[i+1], p.pix[i+2] = c[0], c[1], c[2]
	}
	return p
}

var white = [3]uint8{255, 255, 255}

// canvasOf lays a page drawn at 600 dpi onto the canvas, the middle of its picture
// on the middle. The color at its edges goes on to the edges of the canvas. The
// outermost pixels of a drawn page are often half white, so they are left out.
func canvasOf(img image.Image) *pic {
	const rim = 4
	b := inked(img)
	out := newPic(canvasW, canvasH, white)
	parallel(canvasH, func(y int) {
		sy := b.Min.Y + min(b.Dy()-1-rim, max(rim, y+(b.Dy()-canvasH)/2))
		for x := range canvasW {
			sx := b.Min.X + min(b.Dx()-1-rim, max(rim, x+(b.Dx()-canvasW)/2))
			r, g, bl, _ := img.At(sx, sy).RGBA()
			i := 3 * (y*canvasW + x)
			out.pix[i], out.pix[i+1], out.pix[i+2] = uint8(r>>8), uint8(g>>8), uint8(bl>>8)
		}
	})
	return out
}

// inked returns the part of a page that its picture covers. A page is often a hair
// larger than what is on it, and the white lines that leaves at the edge would print
// as a white border. White of up to 2 mm is taken for that when the picture begins
// behind it with a whole edge; print that only comes close to the edge of a white
// card does not.
func inked(img image.Image) image.Rectangle {
	b := img.Bounds()
	// skip counts the white lines of one side, and up to mixed lines behind them
	// that are only partly the picture's. at gives pixel i of line n.
	const mixed = 3
	skip := func(size int, at func(n, i int) color.Color) int {
		partly := 0
		for n := range px(bleed) {
			full := 0
			for i := range size {
				if r, g, bl, _ := at(n, i).RGBA(); min(r, g, bl)>>8 < 253 {
					full++
				}
			}
			if full >= size/5 {
				return n
			}
			if full > 0 {
				partly++
			}
			if partly > mixed {
				return 0
			}
		}
		return 0
	}
	return image.Rect(
		b.Min.X+skip(b.Dy(), func(n, i int) color.Color { return img.At(b.Min.X+n, b.Min.Y+i) }),
		b.Min.Y+skip(b.Dx(), func(n, i int) color.Color { return img.At(b.Min.X+i, b.Min.Y+n) }),
		b.Max.X-skip(b.Dy(), func(n, i int) color.Color { return img.At(b.Max.X-1-n, b.Min.Y+i) }),
		b.Max.Y-skip(b.Dx(), func(n, i int) color.Color { return img.At(b.Min.X+i, b.Max.Y-1-n) }))
}

const (
	// A shade that is off the ground by less than groundNear is meant to be the
	// ground, and from groundFar on it is print.
	groundNear, groundFar = 4.0, 14.0
	// printFrom is how far a pixel is off the ground to be print that is not to
	// be shared.
	printFrom = 7.6
	// groundShare is the least part of the shared zone that has one color, for
	// that to be the ground of the card.
	groundShare = 0.25
	// overlapMM is how far the light part reaches into a dark panel.
	overlapMM = 5.0
	// spotSigma is how soft the noise is of which the shared spots are made, in
	// pixels. It makes spots of about 0.07 mm: a printer drops a light color at
	// half strength, and larger spots can be seen.
	spotSigma = 0.42
)

// ground returns the color that most of the shared zone has.
func ground(p *pic) (c [3]uint8, ok bool) {
	count, all := map[[3]uint8]int{}, 0
	for y := px(bleed + 2); y < canvasH-px(bleed+2); y += 3 {
		for x := sharedFrom; x < sharedTo; x += 3 {
			i := 3 * (y*p.w + x)
			count[[3]uint8{p.pix[i], p.pix[i+1], p.pix[i+2]}]++
			all++
		}
	}
	best := 0
	for k, n := range count {
		if n > best || n == best && slices.Compare(k[:], c[:]) < 0 {
			c, best = k, n
		}
	}
	return c, float64(best) >= groundShare*float64(all)
}

// offGround is how far every pixel is from the color c, in its channel that is
// farthest.
func offGround(p *pic, c [3]uint8) []float32 {
	out := make([]float32, p.w*p.h)
	parallel(p.h, func(y int) {
		for x := range p.w {
			i, d := y*p.w+x, 0
			for k := range 3 {
				d = max(d, absInt(int(p.pix[3*i+k])-int(c[k])))
			}
			out[i] = float32(d)
		}
	})
	return out
}

// evenGround pulls what is almost the ground onto it. A picture often brings its
// own ground, one shade off, and the printer makes a line of its end.
func evenGround(p *pic, c [3]uint8) {
	off := blur(offGround(p, c), p.w, p.h, 2)
	parallel(p.h, func(y int) {
		for i := y * p.w; i < (y+1)*p.w; i++ {
			t := min(1, max(0, (off[i]-groundNear)/(groundFar-groundNear)))
			for k := range 3 {
				g := float32(c[k])
				p.pix[3*i+k] = uint8(g + (float32(p.pix[3*i+k])-g)*t + 0.5)
			}
		}
	})
}

// panelEnd finds a panel of another color that fills the card from its left end
// to a straight edge, and returns the first column behind it. Text on the panel
// may have the color of the ground, so a column of it is not all print.
func panelEnd(off []float32, w, h int) (x int, ok bool) {
	top, bottom := px(bleed+1), h-px(bleed+1)
	share := func(x int) float64 {
		n := 0
		for y := top; y < bottom; y += 2 {
			if off[y*w+x] > printFrom {
				n++
			}
		}
		return float64(n) / float64((bottom-top+1)/2)
	}
	for x = px(bleed); x < sharedTo; x++ {
		if share(x) < 0.6 {
			break
		}
	}
	// The edge is a step: right behind it lies the ground.
	if x <= px(bleed+15) || x >= sharedTo-px(5) || share(x+2) > 0.2 {
		return 0, false
	}
	return x, true
}

// split makes the two passes of a side. left holds what is printed from the left
// end of the card, right what is printed from its right end; both lie as the
// canvas does, and white is not printed.
func split(p *pic) (left, right *pic) {
	c, plain := ground(p)
	mask := shares(p.w, p.h)
	left, right = newPic(p.w, p.h, white), newPic(p.w, p.h, white)
	put := func(to *pic, i int, c []uint8) { copy(to.pix[3*i:3*i+3], c) }

	if !plain {
		// No ground to share: all of it is shared.
		parallel(p.h, func(y int) {
			for i := y * p.w; i < (y+1)*p.w; i++ {
				to := right
				if mask[i] {
					to = left
				}
				put(to, i, p.pix[3*i:3*i+3])
			}
		})
		return left, right
	}

	evenGround(p, c)
	off := offGround(p, c)
	if end, ok := panelEnd(off, p.w, p.h); ok {
		under := end - px(overlapMM)
		parallel(p.h, func(y int) {
			for x := range p.w {
				i := y*p.w + x
				if x >= end {
					put(right, i, p.pix[3*i:3*i+3])
					continue
				}
				put(left, i, p.pix[3*i:3*i+3])
				if x >= under {
					put(right, i, c[:])
				}
			}
		})
		return left, right
	}

	owner := owners(off, p.w, p.h)
	parallel(p.h, func(y int) {
		for x := range p.w {
			i := y*p.w + x
			own := p.pix[3*i : 3*i+3]
			switch o := owner[i]; {
			case x < sharedFrom || o == ownLeft:
				put(left, i, own)
			case x >= sharedTo || o == ownRight:
				put(right, i, own)
				// Under print the ground of the other pass closes the rim.
				if x < sharedTo && mask[i] {
					put(left, i, c[:])
				}
			case mask[i]:
				put(left, i, own)
			default:
				put(right, i, own)
			}
		}
	})
	return left, right
}

type own uint8

const (
	ownNone  own = iota // ground, or print that runs through the whole zone
	ownLeft             // print that begins left of the shared zone
	ownRight            // all other print
)

// owners says for every pixel of print by which pass it is printed whole, so that
// no letter is put together from both.
func owners(off []float32, w, h int) []own {
	// Worked out on a quarter of the size, with a rim around all print.
	const cell = 4
	cw, ch := (w+cell-1)/cell, (h+cell-1)/cell
	ink := make([]bool, cw*ch)
	for y := range h {
		for x := range w {
			if off[y*w+x] > printFrom {
				ink[y/cell*cw+x/cell] = true
			}
		}
	}
	wide := slices.Clone(ink)
	for y := range ch {
		for x := range cw {
			if !ink[y*cw+x] {
				continue
			}
			for ny := max(0, y-1); ny <= min(ch-1, y+1); ny++ {
				for nx := max(0, x-1); nx <= min(cw-1, x+1); nx++ {
					wide[ny*cw+nx] = true
				}
			}
		}
	}
	of := make([]own, cw*ch)
	seen := make([]bool, cw*ch)
	var part []int // the cells of one connected piece of print
	for start := range wide {
		if !wide[start] || seen[start] {
			continue
		}
		from, to := cw, 0
		part = append(part[:0], start)
		seen[start] = true
		for next := 0; next < len(part); next++ {
			i := part[next]
			x, y := i%cw, i/cw
			from, to = min(from, x), max(to, x)
			for _, n := range [4]struct{ x, y int }{{x - 1, y}, {x + 1, y}, {x, y - 1}, {x, y + 1}} {
				if n.x < 0 || n.x >= cw || n.y < 0 || n.y >= ch {
					continue
				}
				if j := n.y*cw + n.x; wide[j] && !seen[j] {
					seen[j] = true
					part = append(part, j)
				}
			}
		}
		o := ownRight
		if from*cell < sharedFrom {
			o = ownLeft
			if (to+1)*cell >= sharedTo {
				o = ownNone
			}
		}
		for _, i := range part {
			of[i] = o
		}
	}
	out := make([]own, w*h)
	parallel(h, func(y int) {
		for x := range w {
			out[y*w+x] = of[y/cell*cw+x/cell]
		}
	})
	return out
}

// shares says for every pixel whether the pass from the left prints it. Left of
// the shared zone that is all of them, right of it none, and in between fine
// random spots whose number falls so slowly that no line shows.
func shares(w, h int) []bool {
	zone := sharedTo - sharedFrom
	rnd := rand.New(rand.NewPCG(99, 210)) // the same spots every time
	noise := make([]float32, zone*h)
	for i := range noise {
		noise[i] = rnd.Float32()
	}
	noise = blur(noise, zone, h, spotSigma)
	// Make the noise even: as many pixels below 0.2 as between 0.2 and 0.4.
	const steps = 1 << 16
	var count [steps + 1]int
	level := func(v float32) int { return min(steps-1, max(0, int(v*steps))) }
	for _, v := range noise {
		count[level(v)+1]++
	}
	for i := 1; i <= steps; i++ {
		count[i] += count[i-1]
	}
	out := make([]bool, w*h)
	parallel(h, func(y int) {
		for x := range w {
			switch {
			case x < sharedFrom:
				out[y*w+x] = true
			case x < sharedTo:
				t := (float64(x-sharedFrom) + 0.5) / float64(zone)
				part := 1 - t*t*(3-2*t)
				rank := float64(count[level(noise[y*zone+x-sharedFrom])]) / float64(len(noise))
				out[y*w+x] = rank < part
			}
		}
	})
	return out
}

// blur is a Gaussian blur of a picture of one channel.
func blur(in []float32, w, h int, sigma float64) []float32 {
	r := max(1, int(math.Ceil(3*sigma)))
	gauss := func(i int) float64 { return math.Exp(-float64((i-r)*(i-r)) / (2 * sigma * sigma)) }
	k, sum := make([]float32, 2*r+1), 0.0
	for i := range k {
		sum += gauss(i)
	}
	for i := range k {
		k[i] = float32(gauss(i) / sum)
	}
	mid, out := make([]float32, len(in)), make([]float32, len(in))
	parallel(h, func(y int) {
		row := in[y*w : (y+1)*w]
		for x := range w {
			var v float32
			for i, f := range k {
				v += f * row[min(w-1, max(0, x+i-r))]
			}
			mid[y*w+x] = v
		}
	})
	parallel(h, func(y int) {
		for i, f := range k {
			row := mid[min(h-1, max(0, y+i-r))*w:]
			for x := range w {
				out[y*w+x] += f * row[x]
			}
		}
	})
	return out
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
