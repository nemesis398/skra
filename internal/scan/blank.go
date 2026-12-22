// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"image"
	"image/color"
	"math"
	"slices"
)

const (
	// blankRimMM is the rim along the edges that is ignored, as the paper
	// shelf and a lid that does not close fully can darken it.
	blankRimMM = 5.0
	// blankBlockMM is the side of a cell in which the paper's own shade is
	// measured. It is well above a stamp and small enough to follow a lid
	// shadow that darkens one edge of the page.
	blankBlockMM = 10.0
	// blankSpeckMM is the largest side of a mark that counts as a speck, such
	// as dust. Print strokes, lines and stamps are larger than this.
	blankSpeckMM = 1.0
	// blankLumaDiff is the smallest difference from the paper's shade that
	// counts as a mark in gray levels. It is above the faint print that shines
	// through from the back and below what the lightest pencil leaves.
	blankLumaDiff = 16
	// blankChromaDiff is the smallest color difference from the paper's shade
	// that counts as a mark. A light marker can barely change the brightness.
	blankChromaDiff = 10
	// blankSpecks is how many specks a blank page may have. More of them are
	// print that is too small or too broken to hold together.
	blankSpecks = 60
	// blankDarkest and blankTint are the darkest shade and the strongest
	// color that paper has. A sheet beyond them is printed all over.
	blankDarkest, blankTint = 140, 28
	// blankShade is how far the shade of a cell may be from that of the page,
	// as a lid that stands open or a soft shadow makes it.
	blankShade = 40
	// The holes of ISO 838: 6 mm wide, 12 mm from the edge, 80 mm apart.
	holeMinMM, holeMaxMM, holeEdgeMM, holeApartMM = 4.5, 7.5, 12.0, 80.0
	holeSlackMM                                   = 2.5
)

// Blank reports whether a scanned page is blank: away from a rim of 5 mm,
// nothing stands out from the paper's own shade except specks. The page is
// taken as the scanner sent it, in gray or in color, at dpi.
//
// When in doubt it says not blank, as one blank page too many is better than
// a faint page that is lost.
func Blank(img image.Image, dpi int) bool {
	if img == nil {
		return false
	}
	if dpi <= 0 {
		dpi = defaultDPI
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return true
	}
	rim := int(math.Round(blankRimMM * float64(dpi) / 25.4))
	if rim < 1 {
		rim = 1
	}
	x0, x1 := rim, w-rim
	y0, y1 := rim, h-rim
	if x1 <= x0 || y1 <= y0 {
		return true
	}

	grid := newPaperGrid(w, h, dpi, paperGetter(img))
	if grid.printed(rim, w, h) {
		return false
	}
	colCell := make([]int32, w)
	for x := 0; x < w; x++ {
		colCell[x] = int32(x / grid.block)
	}
	mask := make([]uint64, (w*h+63)/64)

	switch p := img.(type) {
	case *image.Gray:
		markGray(p, grid, w, colCell, mask, x0, x1, y0, y1)
	case *image.YCbCr:
		markYCbCr(p, grid, w, colCell, mask, x0, x1, y0, y1)
	default:
		markOther(img, grid, w, colCell, mask, x0, x1, y0, y1)
	}

	return !hasContent(mask, w, x0, x1, y0, y1, w, h, float64(dpi)/25.4)
}

// printed reports whether the shades of the paper itself, away from the rim,
// are none that paper has: too dark, too colorful or too uneven.
func (g *paperGrid) printed(rim, w, h int) bool {
	var ls []int16
	var cells []int
	for i, l := range g.luma {
		x, y := i%g.cols*g.block, i/g.cols*g.block
		if x < rim || y < rim || x+g.block > w-rim || y+g.block > h-rim {
			continue
		}
		ls = append(ls, l)
		cells = append(cells, i)
	}
	if len(ls) == 0 {
		return false
	}
	slices.Sort(ls)
	mid := int(ls[len(ls)/2])
	if mid < blankDarkest {
		return true
	}
	for _, i := range cells {
		dcb, dcr := int(g.cb[i])-128, int(g.cr[i])-128
		if d := int(g.luma[i]) - mid; d > blankShade || d < -blankShade ||
			dcb*dcb+dcr*dcr > blankTint*blankTint {
			return true
		}
	}
	return false
}

type paperSample struct {
	l, cb, cr uint8
}

// paperGrid holds the paper's shade in cells across the page.
type paperGrid struct {
	block  int
	cols   int
	luma   []int16
	cb, cr []int16
}

// paperGetter returns the brightness and color of a page pixel. Gray pages
// have no color, so their chroma is neutral.
func paperGetter(img image.Image) func(x, y int) (l, cb, cr uint8) {
	switch p := img.(type) {
	case *image.Gray:
		return func(x, y int) (uint8, uint8, uint8) {
			return p.Pix[y*p.Stride+x], 128, 128
		}
	case *image.YCbCr:
		minX, minY := p.Rect.Min.X, p.Rect.Min.Y
		return func(x, y int) (uint8, uint8, uint8) {
			ci := p.COffset(minX+x, minY+y)
			return p.Y[y*p.YStride+x], p.Cb[ci], p.Cr[ci]
		}
	default:
		min := img.Bounds().Min
		return func(x, y int) (uint8, uint8, uint8) {
			c := color.YCbCrModel.Convert(img.At(min.X+x, min.Y+y)).(color.YCbCr)
			return c.Y, c.Cb, c.Cr
		}
	}
}

// newPaperGrid samples each cell and takes the median brightness, which is the
// paper unless most of the cell is covered with ink. The chroma is averaged
// over the samples near that brightness, so ink does not tint the paper.
func newPaperGrid(w, h, dpi int, get func(x, y int) (l, cb, cr uint8)) *paperGrid {
	block := int(math.Round(blankBlockMM * float64(dpi) / 25.4))
	if block < 1 {
		block = 1
	}
	step := block / 8
	if step < 1 {
		step = 1
	}
	cols := (w + block - 1) / block
	rows := (h + block - 1) / block
	samples := make([][]paperSample, cols*rows)
	for by := 0; by < rows; by++ {
		yStart := by * block
		yEnd := min(yStart+block, h)
		for bx := 0; bx < cols; bx++ {
			xStart := bx * block
			xEnd := min(xStart+block, w)
			var ss []paperSample
			for y := yStart; y < yEnd; y += step {
				for x := xStart; x < xEnd; x += step {
					l, cb, cr := get(x, y)
					ss = append(ss, paperSample{l, cb, cr})
				}
			}
			samples[by*cols+bx] = ss
		}
	}

	g := &paperGrid{
		block: block,
		cols:  cols,
		luma:  make([]int16, len(samples)),
		cb:    make([]int16, len(samples)),
		cr:    make([]int16, len(samples)),
	}
	for i, ss := range samples {
		if len(ss) == 0 {
			continue
		}
		var hist [256]int
		for _, p := range ss {
			hist[p.l]++
		}
		want := (len(ss) + 1) / 2
		total, med := 0, 0
		for v, n := range hist {
			total += n
			if total >= want {
				med = v
				break
			}
		}
		var sumCb, sumCr, n int
		for _, p := range ss {
			if int(p.l) >= med-10 {
				sumCb += int(p.cb)
				sumCr += int(p.cr)
				n++
			}
		}
		if n == 0 {
			n = 1
		}
		g.luma[i] = int16(med)
		g.cb[i] = int16((sumCb + n/2) / n)
		g.cr[i] = int16((sumCr + n/2) / n)
	}
	return g
}

func setBit(mask []uint64, i int) {
	mask[i>>6] |= uint64(1) << (uint(i) & 63)
}

func markGray(p *image.Gray, g *paperGrid, w int, colCell []int32, mask []uint64, x0, x1, y0, y1 int) {
	for y := y0; y < y1; y++ {
		row := p.Pix[y*p.Stride:]
		bg := (y / g.block) * g.cols
		base := y * w
		for x := x0; x < x1; x++ {
			d := int(row[x]) - int(g.luma[bg+int(colCell[x])])
			if d >= blankLumaDiff || d <= -blankLumaDiff {
				setBit(mask, base+x)
			}
		}
	}
}

func markYCbCr(p *image.YCbCr, g *paperGrid, w int, colCell []int32, mask []uint64, x0, x1, y0, y1 int) {
	var sx, sy uint
	switch p.SubsampleRatio {
	case image.YCbCrSubsampleRatio422:
		sx = 1
	case image.YCbCrSubsampleRatio420:
		sx, sy = 1, 1
	case image.YCbCrSubsampleRatio440:
		sy = 1
	case image.YCbCrSubsampleRatio411:
		sx = 2
	case image.YCbCrSubsampleRatio410:
		sx, sy = 2, 1
	}
	minX, minY := p.Rect.Min.X, p.Rect.Min.Y
	cxOf := make([]int, w)
	for x := 0; x < w; x++ {
		cxOf[x] = ((minX + x) >> sx) - (minX >> sx)
	}
	chromaDiff := blankChromaDiff * blankChromaDiff
	for y := y0; y < y1; y++ {
		yRow := p.Y[y*p.YStride:]
		cy := ((minY + y) >> sy) - (minY >> sy)
		chromaRow := cy * p.CStride
		bg := (y / g.block) * g.cols
		base := y * w
		for x := x0; x < x1; x++ {
			cell := bg + int(colCell[x])
			d := int(yRow[x]) - int(g.luma[cell])
			if d >= blankLumaDiff || d <= -blankLumaDiff {
				setBit(mask, base+x)
				continue
			}
			ci := chromaRow + cxOf[x]
			dcb := int(p.Cb[ci]) - int(g.cb[cell])
			dcr := int(p.Cr[ci]) - int(g.cr[cell])
			if dcb*dcb+dcr*dcr >= chromaDiff {
				setBit(mask, base+x)
			}
		}
	}
}

func markOther(img image.Image, g *paperGrid, w int, colCell []int32, mask []uint64, x0, x1, y0, y1 int) {
	min := img.Bounds().Min
	chromaDiff := blankChromaDiff * blankChromaDiff
	for y := y0; y < y1; y++ {
		bg := (y / g.block) * g.cols
		base := y * w
		for x := x0; x < x1; x++ {
			c := color.YCbCrModel.Convert(img.At(min.X+x, min.Y+y)).(color.YCbCr)
			cell := bg + int(colCell[x])
			d := int(c.Y) - int(g.luma[cell])
			if d >= blankLumaDiff || d <= -blankLumaDiff {
				setBit(mask, base+x)
				continue
			}
			dcb := int(c.Cb) - int(g.cb[cell])
			dcr := int(c.Cr) - int(g.cr[cell])
			if dcb*dcb+dcr*dcr >= chromaDiff {
				setBit(mask, base+x)
			}
		}
	}
}

// hasContent walks the marks in the mask between x0, y0 and x1, y1. A mark is
// content unless it is a speck or a punched hole. pxMM is the pixels of a
// millimeter. The marks are taken out of the mask as they are visited.
func hasContent(mask []uint64, stride, x0, x1, y0, y1, w, h int, pxMM float64) bool {
	speck := max(1, int(math.Round(blankSpeckMM*pxMM)))
	holeMin, holeMax := int(holeMinMM*pxMM), int(math.Ceil(holeMaxMM*pxMM))
	specks := 0
	var holes []image.Rectangle
	stack := make([]int, 0, 128)
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			if mask[(y*stride+x)>>6] == 0 {
				continue
			}
			if !takeBit(mask, y*stride+x) {
				continue
			}
			stack = append(stack[:0], y*stride+x)
			box := image.Rect(x, y, x+1, y+1)
			for len(stack) > 0 {
				p := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				px, py := p%stride, p/stride
				box = box.Union(image.Rect(px, py, px+1, py+1))
				if box.Dx() > holeMax || box.Dy() > holeMax {
					return true
				}
				for ny := max(y0, py-1); ny <= min(y1-1, py+1); ny++ {
					for nx := max(x0, px-1); nx <= min(x1-1, px+1); nx++ {
						if takeBit(mask, ny*stride+nx) {
							stack = append(stack, ny*stride+nx)
						}
					}
				}
			}
			switch {
			case box.Dx() <= speck && box.Dy() <= speck:
				if specks++; specks > blankSpecks {
					return true
				}
			case box.Dx() >= holeMin && box.Dy() >= holeMin:
				holes = append(holes, box)
			case !insideHole(box, holes):
				return true
			}
		}
	}
	return !arePunched(holes, w, h, pxMM)
}

// insideHole reports whether box lies in one of the holes, as the lid seen
// through a hole may have marks of its own.
func insideHole(box image.Rectangle, holes []image.Rectangle) bool {
	return slices.ContainsFunc(holes, func(h image.Rectangle) bool { return box.In(h) })
}

// arePunched reports whether every one of the marks is a punched hole: it lies
// as far from an edge as a punch puts it, and has a second one beside it at
// the distance of a file's rings. A single round mark is content.
func arePunched(holes []image.Rectangle, w, h int, pxMM float64) bool {
	mid := func(r image.Rectangle) (x, y float64) {
		return float64(r.Min.X+r.Max.X) / 2 / pxMM, float64(r.Min.Y+r.Max.Y) / 2 / pxMM
	}
	near := func(a, b float64) bool { return math.Abs(a-b) <= holeSlackMM }
	wmm, hmm := float64(w)/pxMM, float64(h)/pxMM
	for i, a := range holes {
		ax, ay := mid(a)
		side := near(ax, holeEdgeMM) || near(wmm-ax, holeEdgeMM)
		foot := near(ay, holeEdgeMM) || near(hmm-ay, holeEdgeMM)
		paired := false
		for j, b := range holes {
			if i == j {
				continue
			}
			bx, by := mid(b)
			paired = paired || side && near(ax, bx) && near(math.Abs(ay-by), holeApartMM) ||
				foot && near(ay, by) && near(math.Abs(ax-bx), holeApartMM)
		}
		if !paired {
			return false
		}
	}
	return true
}

// takeBit clears a bit and reports whether it was set.
func takeBit(mask []uint64, i int) bool {
	bit := uint64(1) << (uint(i) & 63)
	was := mask[i>>6]&bit != 0
	mask[i>>6] &^= bit
	return was
}
