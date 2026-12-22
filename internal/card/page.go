// SPDX-License-Identifier: AGPL-3.0-or-later

package card

import (
	"bufio"
	"encoding/binary"
	"image"
	"io"
	"math"
	"runtime"
	"sync"
)

// Pass is one run of a card through the printer.
type Pass struct {
	// Back is the side that lies up, and Right the end that goes in first.
	Back, Right bool
	layer       *pic
}

// Passes makes the runs of one side of a card from its page, drawn at 600 dpi: the
// one from the left end first, which holds the dark part of a card with a panel. A
// run that would print nothing is left out.
func Passes(page image.Image, back bool) []Pass {
	left, right := split(canvasOf(page))
	var out []Pass
	for _, p := range []Pass{{Back: back, layer: left}, {Back: back, Right: true, layer: right}} {
		if !p.layer.blank() {
			out = append(out, p)
		}
	}
	return out
}

func (p *pic) blank() bool {
	for _, v := range p.pix {
		if v != 255 {
			return false
		}
	}
	return true
}

// lying returns a pixel of the layer as the card lies in the tray: y counts from
// the end that goes in first, x across it from the left.
func (p Pass) lying(x, y int) []uint8 {
	cx, cy := y, p.layer.h-1-x
	if p.Right {
		cx, cy = p.layer.w-1-y, x
	}
	i := 3 * (cy*p.layer.w + cx)
	return p.layer.pix[i : i+3]
}

// page draws the pass onto the paper that the printer is told, so that it comes
// out in its true size and place on the card.
func (p Pass) page(pr Profile) *pic {
	w, h := px(pr.PageWidth), px(pr.PageLength)
	const k = dpi / 25.4
	// Where a point of the page lies on the layer, across and along.
	across := func(x float64) float64 {
		return ((x/k-pr.PageWidth/2)*pr.across - pr.left + Width/2 + bleed) * k
	}
	along := func(y float64) float64 { return (y/k*pr.along - pr.lead + bleed) * k }
	xs, ys := lanczos(w, p.layer.h, across, pr.across), lanczos(h, p.layer.w, along, pr.along)

	// First along the feed into rows of the page, then across.
	out := newPic(w, h, white)
	parallel(h, func(y int) {
		row := make([]float32, 3*p.layer.h)
		for _, t := range ys[y] {
			for x := range p.layer.h {
				c := p.lying(x, t.at)
				for i := range 3 {
					row[3*x+i] += t.weight * float32(c[i])
				}
			}
		}
		for x := range w {
			var v [3]float32
			for _, t := range xs[x] {
				for i := range 3 {
					v[i] += t.weight * row[3*t.at+i]
				}
			}
			for i := range 3 {
				out.pix[3*(y*w+x)+i] = uint8(min(255, max(0, v[i]+0.5)))
			}
		}
	})
	return out
}

type tap struct {
	at     int
	weight float32
}

// lanczos returns for each of n pixels the pixels of a line of size it is made of.
// at says where the pixel lies on that line, and scale how many it covers. Beyond
// its ends the line goes on with its last pixel.
func lanczos(n, size int, at func(float64) float64, scale float64) [][]tap {
	const lobes = 3
	sinc := func(x float64) float64 {
		if math.Abs(x) < 1e-9 {
			return 1
		}
		return math.Sin(math.Pi*x) / (math.Pi * x)
	}
	scale = max(1, scale)
	out := make([][]tap, n)
	for i := range out {
		mid := at(float64(i)+0.5) - 0.5
		var taps []tap
		sum := 0.0
		for j := int(math.Ceil(mid - lobes*scale)); float64(j) <= mid+lobes*scale; j++ {
			d := (float64(j) - mid) / scale
			f := sinc(d) * sinc(d/lobes)
			sum += f
			k := min(size-1, max(0, j))
			if len(taps) > 0 && taps[len(taps)-1].at == k {
				taps[len(taps)-1].weight += float32(f)
				continue
			}
			taps = append(taps, tap{k, float32(f)})
		}
		for j := range taps {
			taps[j].weight /= float32(sum)
		}
		out[i] = taps
	}
	return out
}

// WritePWG writes the pass as a PWG raster file, which every IPP Everywhere
// printer reads and prints as it is.
func (p Pass) WritePWG(to io.Writer, pr Profile) error {
	page := p.page(pr)
	w := bufio.NewWriterSize(to, 1<<16)
	head := make([]byte, 1796)
	put := func(at int, v uint32) { binary.BigEndian.PutUint32(head[at:], v) }
	points := func(mm float64) uint32 { return uint32(math.Round(mm * 72 / 25.4)) }
	copy(head, "PwgRaster")
	put(276, dpi)
	put(280, dpi)
	put(340, 1) // one copy
	put(352, points(pr.PageWidth))
	put(356, points(pr.PageLength))
	put(372, uint32(page.w))
	put(376, uint32(page.h))
	put(384, 8)  // bits of a color
	put(388, 24) // bits of a pixel
	put(392, uint32(3*page.w))
	put(400, 19) // sRGB
	put(420, 3)  // colors
	put(452, 1)  // pages
	put(456, 1)
	put(460, 1)
	put(480, 0xffffff)
	copy(head[1732:], pr.PageName)
	w.WriteString("RaS2")
	w.Write(head)
	row := func(y int) []uint8 { return page.pix[3*y*page.w : 3*(y+1)*page.w] }
	for y := 0; y < page.h; {
		same := 1
		for y+same < page.h && same < 256 && string(row(y+same)) == string(row(y)) {
			same++
		}
		w.WriteByte(byte(same - 1))
		packRow(w, row(y))
		y += same
	}
	return w.Flush()
}

// packRow writes a row in the compression of PWG raster: a run of equal pixels, or
// a number of different ones.
func packRow(w *bufio.Writer, row []uint8) {
	n := len(row) / 3
	at := func(i int) string { return string(row[3*i : 3*i+3]) }
	for i := 0; i < n; {
		j := i + 1
		for j < n && j-i < 128 && at(j) == at(i) {
			j++
		}
		if j-i > 1 || i == n-1 {
			w.WriteByte(byte(j - i - 1))
			w.Write(row[3*i : 3*i+3])
			i = j
			continue
		}
		for j < n && j-i < 128 && (j+1 >= n || at(j) != at(j+1)) {
			j++
		}
		if j-i == 1 {
			w.WriteByte(0)
		} else {
			w.WriteByte(byte(257 - (j - i)))
		}
		w.Write(row[3*i : 3*j])
		i = j
	}
}

// parallel runs do for 0 to n-1 on all processors.
func parallel(n int, do func(i int)) {
	workers := max(1, runtime.GOMAXPROCS(0))
	part := (n + workers - 1) / workers
	var wg sync.WaitGroup
	for from := 0; from < n; from += part {
		wg.Go(func() {
			for i := from; i < min(n, from+part); i++ {
				do(i)
			}
		})
	}
	wg.Wait()
}
