// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"image"
	"image/color"
	"math"
)

const (
	// detectMaxSide is the longer side of the copy the detector works on.
	detectMaxSide = 1000
	// detectGlassLongMM is the long side of an A4 glass, used to turn the
	// 0.5 mm margin into fractions without knowing the scan's resolution.
	detectGlassLongMM = 297.0
	// detectMarginMM is how much of the glass a crop keeps around the sheet.
	detectMarginMM = 0.5
	// detectMinArea is the smallest part of the glass a sheet may cover.
	detectMinArea = 0.01
	// detectSpeckMM is the largest speck that may lie outside the crop.
	detectSpeckMM = 3.5
	// detectRimStepMM is the length of the pieces in which the rim of a sheet
	// is looked at.
	detectRimStepMM = 2.0
	// detectMaxTilt is the steepest angle Render can straighten.
	detectMaxTilt = 15.0
	// detectChromaWeight turns Cb/Cr differences into luma-like units.
	detectChromaWeight = 1.5
)

// workPlanes is a reduced copy of a scan: luma and, for color, the two chroma
// planes. Gray scans leave cb and cr nil.
type workPlanes struct {
	w, h   int
	scale  float64 // source pixels per working pixel on the longer side
	y      []float32
	cb, cr []float32
}

// FindSheet looks for one sheet or picture on a scan. sure is false when
// its edges cannot be told from what lies behind it.
func FindSheet(img image.Image) (straighten float64, crop Rect, sure bool) {
	whole := Rect{X: 0, Y: 0, W: 1, H: 1}
	if img == nil {
		return 0, whole, false
	}
	w, ok := reduceImage(img)
	if !ok {
		return 0, whole, false
	}
	bgY, bgCb, bgCr, ok := lidColor(w)
	if !ok {
		return 0, whole, false
	}

	fine, signed := w.smoothedSigned(bgY, bgCb, bgCr)
	diff := signed.magnitude()

	threshold := float32(2.2)
	if noise := cornerRoughness(diff, w.w, w.h); noise > 0 {
		if t := 3.5 * noise * 1.25; t > float64(threshold) {
			threshold = float32(t)
		}
	}
	mask := make([]bool, len(diff))
	for i, v := range diff {
		mask[i] = v > threshold
	}

	comp, area, ok := largestComponent(mask, w.w, w.h)
	if !ok {
		return 0, whole, false
	}
	if float64(area)/float64(w.w*w.h) < detectMinArea {
		return 0, whole, false
	}
	fillHoles(comp, w.w, w.h)

	// A sheet that runs off three or more edges of the glass has no shape to
	// fit. Count a side as touched only over a real stretch, so a line or a
	// dusty speck touching an edge does not count.
	if touchedSides(comp, w.w, w.h) >= 3 {
		return 0, whole, false
	}

	allBoundary, fitPts := boundaryPoints(comp, w.w, w.h)
	if len(fitPts) < 8 {
		return 0, whole, false
	}

	phi := roughAngle(fitPts)
	var sides [4]sideFit
	for iter := 0; iter < 2; iter++ {
		sides = fitSides(fitPts, phi)
		next, ok := agreeAngle(sides)
		if !ok {
			return 0, whole, false
		}
		phi = next
	}
	if math.Abs(phi) > detectMaxTilt+1e-9 {
		return 0, whole, false
	}

	// Rotate the outline into the straightened picture and take its box.
	b := img.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	rad := (-phi) * math.Pi / 180
	cos, sin := math.Cos(rad), math.Sin(rad)
	transform := func(p fpt) Point {
		fx := (p.x + 0.5) / float64(w.w)
		fy := (p.y + 0.5) / float64(w.h)
		dx := (fx - 0.5) * float64(srcW)
		dy := (fy - 0.5) * float64(srcH)
		return Point{
			X: 0.5 + (cos*dx-sin*dy)/float64(srcW),
			Y: 0.5 + (sin*dx+cos*dy)/float64(srcH),
		}
	}
	minX, maxX := math.Inf(1), math.Inf(-1)
	minY, maxY := math.Inf(1), math.Inf(-1)
	qs := make([]Point, len(allBoundary))
	for i, p := range allBoundary {
		q := transform(p)
		qs[i] = q
		// Turning the page must not push its content off the canvas.
		if q.X < -1.0/float64(w.w) || q.X > 1+1.0/float64(w.w) ||
			q.Y < -1.0/float64(w.h) || q.Y > 1+1.0/float64(w.h) {
			return 0, whole, false
		}
		minX, maxX = math.Min(minX, q.X), math.Max(maxX, q.X)
		minY, maxY = math.Min(minY, q.Y), math.Max(maxY, q.Y)
	}
	// The blurred mask reaches a pixel or two past a strong edge. Move each
	// side of the box to the steepest rise of the signed difference, where the
	// sheet itself begins, so shadow and blur do not widen the crop.
	minX += edgeShift(signed, allBoundary, qs, minX, 1, 0, cos, sin) / float64(w.w)
	maxX -= edgeShift(signed, allBoundary, qs, maxX, 2, 0, cos, sin) / float64(w.w)
	minY += edgeShift(signed, allBoundary, qs, minY, 3, 1, cos, sin) / float64(w.h)
	maxY -= edgeShift(signed, allBoundary, qs, maxY, 4, 1, cos, sin) / float64(w.h)
	if maxX < minX || maxY < minY {
		return 0, whole, false
	}

	// 0.5 mm around the sheet, at least half a working pixel so a thin margin
	// survives rounding at small sizes.
	mmPerWorkPx := detectGlassLongMM / float64(max(w.w, w.h))
	marginPx := math.Max(detectMarginMM/mmPerWorkPx, 0.5)
	marginX := marginPx / float64(w.w)
	marginY := marginPx / float64(w.h)
	x0 := math.Max(0, minX-marginX)
	y0 := math.Max(0, minY-marginY)
	x1 := math.Min(1, maxX+marginX)
	y1 := math.Min(1, maxY+marginY)
	if !(x1-x0 >= 0.01 && y1-y0 >= 0.01) {
		return 0, whole, false
	}
	crop = Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
	place := func(x, y int) Point { return transform(fpt{float64(x), float64(y)}) }
	if leavesOut(mask, comp, w.w, w.h, crop, place, mmPerWorkPx) ||
		!isPaper(fine.magnitude(), threshold, w.w, w.h, crop, place, mmPerWorkPx) {
		return 0, whole, false
	}
	return -phi, crop, true
}

// leavesOut reports whether something larger than a speck lies outside the
// crop. What was found is then only a part of the sheet, such as a picture on
// a page as white as the lid, and the rest would be cut away.
func leavesOut(mask, comp []bool, w, h int, crop Rect, place func(x, y int) Point, mmPerPx float64) bool {
	rest := make([]bool, len(mask))
	for y := range h {
		for x := range w {
			i := y*w + x
			if !mask[i] || comp[i] {
				continue
			}
			p := place(x, y)
			rest[i] = p.X < crop.X || p.X > crop.X+crop.W || p.Y < crop.Y || p.Y > crop.Y+crop.H
		}
	}
	speck := detectSpeckMM / mmPerPx
	stack := make([]int, 0, 64)
	for i := range rest {
		if !rest[i] {
			continue
		}
		rest[i] = false
		stack = append(stack[:0], i)
		box := image.Rect(i%w, i/w, i%w+1, i/w+1)
		for len(stack) > 0 {
			x, y := stack[len(stack)-1]%w, stack[len(stack)-1]/w
			stack = stack[:len(stack)-1]
			box = box.Union(image.Rect(x, y, x+1, y+1))
			if float64(max(box.Dx(), box.Dy())) > speck {
				return true
			}
			for ny := max(0, y-1); ny <= min(h-1, y+1); ny++ {
				for nx := max(0, x-1); nx <= min(w-1, x+1); nx++ {
					if j := ny*w + nx; rest[j] {
						rest[j] = false
						stack = append(stack, j)
					}
				}
			}
		}
	}
	return false
}

// isPaper reports whether the rim just inside the crop is paper all along
// every side. Where the sheet is as white as the lid, only its print stands
// out: the lid's shade shows between the lines of a text and inside the frame
// of a table, and the edge that was found is not that of the sheet.
func isPaper(diff []float32, threshold float32, w, h int, crop Rect, place func(x, y int) Point, mmPerPx float64) bool {
	wmm, hmm := float64(w)*mmPerPx, float64(h)*mmPerPx
	cw, ch := crop.W*wmm, crop.H*hmm
	type count struct{ paper, all int }
	along := func(mm float64) []count { return make([]count, int(mm/detectRimStepMM)+1) }
	sides := [4][]count{along(ch), along(ch), along(cw), along(cw)} // left, right, top, bottom
	const inner, outer = detectMarginMM + 0.8, detectMarginMM + 3.3
	for y := range h {
		for x := range w {
			p := place(x, y)
			u, v := (p.X-crop.X)*wmm, (p.Y-crop.Y)*hmm
			if u < inner || v < inner || u > cw-inner || v > ch-inner {
				continue
			}
			for i, side := range [4]struct{ depth, at float64 }{{u, v}, {cw - u, v}, {v, u}, {ch - v, u}} {
				if side.depth > outer {
					continue
				}
				c := &sides[i][int(side.at/detectRimStepMM)]
				c.all++
				if diff[y*w+x] > threshold {
					c.paper++
				}
			}
		}
	}
	for _, side := range sides {
		good, all := 0, 0
		for _, c := range side {
			if c.all < 4 {
				continue
			}
			all++
			if float64(c.paper) >= 0.7*float64(c.all) {
				good++
			}
		}
		if all == 0 || float64(good) < 0.85*float64(all) {
			return false
		}
	}
	return true
}

// reduceImage makes a working copy of img of at most detectMaxSide pixels on
// its longer side, averaging blocks when it shrinks.
func reduceImage(img image.Image) (*workPlanes, bool) {
	b := img.Bounds()
	w0, h0 := b.Dx(), b.Dy()
	if w0 <= 0 || h0 <= 0 {
		return nil, false
	}
	ww, wh := w0, h0
	scale := 1.0
	if long := max(w0, h0); long > detectMaxSide {
		scale = float64(long) / detectMaxSide
		ww = max(1, int(math.Round(float64(w0)/scale)))
		wh = max(1, int(math.Round(float64(h0)/scale)))
	}
	wp := &workPlanes{w: ww, h: wh, scale: scale}
	wp.y = make([]float32, ww*wh)

	xs := make([]int, ww+1)
	for i := range xs {
		xs[i] = i * w0 / ww
	}
	ys := make([]int, wh+1)
	for i := range ys {
		ys[i] = i * h0 / wh
	}

	switch s := img.(type) {
	case *image.Gray:
		for wy := 0; wy < wh; wy++ {
			y0, y1 := ys[wy], ys[wy+1]
			if y1 <= y0 {
				y1 = min(h0, y0+1)
			}
			for wx := 0; wx < ww; wx++ {
				x0, x1 := xs[wx], xs[wx+1]
				if x1 <= x0 {
					x1 = min(w0, x0+1)
				}
				sum := 0
				for sy := y0; sy < y1; sy++ {
					row := s.PixOffset(b.Min.X+x0, b.Min.Y+sy)
					for sx := x0; sx < x1; sx++ {
						sum += int(s.Pix[row+sx-x0])
					}
				}
				wp.y[wy*ww+wx] = float32(sum) / float32((y1-y0)*(x1-x0))
			}
		}
		return wp, true
	case *image.YCbCr:
		wp.cb = make([]float32, ww*wh)
		wp.cr = make([]float32, ww*wh)
		for wy := 0; wy < wh; wy++ {
			y0, y1 := ys[wy], ys[wy+1]
			if y1 <= y0 {
				y1 = min(h0, y0+1)
			}
			for wx := 0; wx < ww; wx++ {
				x0, x1 := xs[wx], xs[wx+1]
				if x1 <= x0 {
					x1 = min(w0, x0+1)
				}
				var sumY, sumCb, sumCr int
				for sy := y0; sy < y1; sy++ {
					yRow := s.YOffset(b.Min.X, b.Min.Y+sy)
					for sx := x0; sx < x1; sx++ {
						sumY += int(s.Y[yRow+sx])
						off := s.COffset(b.Min.X+sx, b.Min.Y+sy)
						sumCb += int(s.Cb[off])
						sumCr += int(s.Cr[off])
					}
				}
				n := float32((y1 - y0) * (x1 - x0))
				i := wy*ww + wx
				wp.y[i] = float32(sumY) / n
				wp.cb[i] = float32(sumCb) / n
				wp.cr[i] = float32(sumCr) / n
			}
		}
		return wp, true
	}

	// Anything else is turned into gray through the standard color model.
	for wy := 0; wy < wh; wy++ {
		y0, y1 := ys[wy], ys[wy+1]
		if y1 <= y0 {
			y1 = min(h0, y0+1)
		}
		for wx := 0; wx < ww; wx++ {
			x0, x1 := xs[wx], xs[wx+1]
			if x1 <= x0 {
				x1 = min(w0, x0+1)
			}
			sum := 0
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					g := color.GrayModel.Convert(img.At(b.Min.X+sx, b.Min.Y+sy)).(color.Gray)
					sum += int(g.Y)
				}
			}
			wp.y[wy*ww+wx] = float32(sum) / float32((y1-y0)*(x1-x0))
		}
	}
	return wp, true
}

// cornerPatch is the size of the patches at the four corners used to find
// the lid's color.
func cornerPatch(w, h int) int {
	p := min(w, h) / 30
	if p < 2 {
		p = 2
	}
	if p*2 > min(w, h) {
		p = max(1, min(w, h)/2)
	}
	return p
}

// lidColor estimates the lid's color from patches at the four corners of the
// glass. Corners stay on the lid even when a centered sheet runs off one or
// two sides.
func lidColor(w *workPlanes) (y, cb, cr float32, ok bool) {
	p := cornerPatch(w.w, w.h)
	if p <= 0 {
		return 0, 0, 0, false
	}
	// A histogram of luma finds the lid even with color noise, and using the
	// corner patches keeps a sheet that touches two sides out of the vote.
	var bins [64]int
	visit := func(fn func(i int)) {
		for _, c := range [4][2]int{{0, 0}, {w.w - p, 0}, {0, w.h - p}, {w.w - p, w.h - p}} {
			for yy := c[1]; yy < c[1]+p; yy++ {
				base := yy * w.w
				for xx := c[0]; xx < c[0]+p; xx++ {
					fn(base + xx)
				}
			}
		}
	}
	binOf := func(i int) int {
		b := int(w.y[i]) / 4
		if b < 0 {
			b = 0
		} else if b > 63 {
			b = 63
		}
		return b
	}
	visit(func(i int) { bins[binOf(i)]++ })
	best := 0
	for b := 1; b < len(bins); b++ {
		if bins[b] > bins[best] {
			best = b
		}
	}
	if bins[best] == 0 {
		return 0, 0, 0, false
	}
	var sumY, sumCb, sumCr float32
	var n float32
	lo, hi := max(0, best-1), min(63, best+1)
	visit(func(i int) {
		b := binOf(i)
		if b < lo || b > hi {
			return
		}
		sumY += w.y[i]
		if w.cb != nil {
			sumCb += w.cb[i]
			sumCr += w.cr[i]
		} else {
			sumCb += 128
			sumCr += 128
		}
		n++
	})
	if n == 0 {
		return 0, 0, 0, false
	}
	return sumY / n, sumCb / n, sumCr / n, true
}

// signedPlanes is the smoothed difference from the lid color, kept with its
// sign per channel so the steepest rise marks the sheet's own edge rather than
// the outer edge of a shadow or of the blur.
type signedPlanes struct {
	w, h   int
	y      []float32
	cb, cr []float32
}

// smoothedSigned returns the signed difference from the lid color, smoothed
// so noise cancels before its size is taken and a faint shadow or a very
// light sheet stands out. fine has only its specks taken out, so that a gap
// between two lines of small print is still there.
func (w *workPlanes) smoothedSigned(bgY, bgCb, bgCr float32) (fine, out *signedPlanes) {
	radius := 2
	if w.scale >= 2 {
		radius = 1
	}
	smooth := func(in []float32, sub float32) (fine, out []float32) {
		for i := range in {
			in[i] -= sub
		}
		fine = median3(in, w.w, w.h)
		return fine, boxBlur(fine, w.w, w.h, radius)
	}
	dy := make([]float32, len(w.y))
	copy(dy, w.y)
	fine, out = &signedPlanes{w: w.w, h: w.h}, &signedPlanes{w: w.w, h: w.h}
	fine.y, out.y = smooth(dy, bgY)
	if w.cb == nil {
		return fine, out
	}
	dcb := make([]float32, len(w.cb))
	dcr := make([]float32, len(w.cr))
	for i := range dcb {
		dcb[i] = (w.cb[i] - bgCb) * detectChromaWeight
		dcr[i] = (w.cr[i] - bgCr) * detectChromaWeight
	}
	fine.cb, out.cb = smooth(dcb, 0)
	fine.cr, out.cr = smooth(dcr, 0)
	return fine, out
}

// magnitude is how far every working pixel lies from the lid color.
func (s *signedPlanes) magnitude() []float32 {
	out := make([]float32, len(s.y))
	if s.cb == nil {
		for i, v := range s.y {
			out[i] = float32(math.Abs(float64(v)))
		}
		return out
	}
	for i := range out {
		out[i] = float32(math.Sqrt(float64(s.y[i]*s.y[i] + s.cb[i]*s.cb[i] + s.cr[i]*s.cr[i])))
	}
	return out
}

// sample reads a plane bilinearly at pixel index coordinates, where integer
// coordinates are pixel centers, clamping at the edges.
func samplePlane(p []float32, w, h int, x, y float64) float64 {
	x = math.Max(0, math.Min(float64(w-1), x))
	y = math.Max(0, math.Min(float64(h-1), y))
	x0, y0 := int(math.Floor(x)), int(math.Floor(y))
	x1, y1 := min(w-1, x0+1), min(h-1, y0+1)
	tx, ty := x-float64(x0), y-float64(y0)
	top := float64(p[y0*w+x0])*(1-tx) + float64(p[y0*w+x1])*tx
	bot := float64(p[y1*w+x0])*(1-tx) + float64(p[y1*w+x1])*tx
	return top*(1-ty) + bot*ty
}

// edgeStrength is the size of the signed color change across a point along
// the unit normal nx, ny.
func (s *signedPlanes) edgeStrength(x, y, nx, ny float64) float64 {
	const half = 1.0
	dx, dy := nx*half, ny*half
	gy := samplePlane(s.y, s.w, s.h, x+dx, y+dy) - samplePlane(s.y, s.w, s.h, x-dx, y-dy)
	sum := gy * gy
	if s.cb != nil {
		gcb := samplePlane(s.cb, s.w, s.h, x+dx, y+dy) - samplePlane(s.cb, s.w, s.h, x-dx, y-dy)
		gcr := samplePlane(s.cr, s.w, s.h, x+dx, y+dy) - samplePlane(s.cr, s.w, s.h, x-dx, y-dy)
		sum += gcb*gcb + gcr*gcr
	}
	return math.Sqrt(sum)
}

// edgeShift finds how far inside the mask boundary the sheet's own edge lies
// along one side of the straightened box. side is 1 left, 2 right, 3 top and
// 4 bottom; axis is 0 for x and 1 for y. The result is in working pixels,
// positive inward.
func edgeShift(s *signedPlanes, pts []fpt, qs []Point, extreme float64, side, axis int, cos, sin float64) float64 {
	// A sheet that runs off the glass has its side at the picture border,
	// where there is no gradient to find.
	if axis == 0 {
		if side == 1 && extreme < 1.0/float64(s.w) || side == 2 && extreme > 1-1.0/float64(s.w) {
			return 0
		}
	} else if side == 3 && extreme < 1.0/float64(s.h) || side == 4 && extreme > 1-1.0/float64(s.h) {
		return 0
	}
	// Outward normal in the working picture.
	var nx, ny float64
	switch side {
	case 1: // left, outward -x in the straightened picture
		nx, ny = -cos, sin
	case 2:
		nx, ny = cos, -sin
	case 3: // top, outward -y
		nx, ny = -sin, -cos
	default:
		nx, ny = sin, cos
	}
	var tol float64
	if axis == 0 {
		tol = 1.5 / float64(s.w)
	} else {
		tol = 1.5 / float64(s.h)
	}
	var peaks []float64
	for i, p := range pts {
		var coord float64
		if axis == 0 {
			coord = qs[i].X
		} else {
			coord = qs[i].Y
		}
		if math.Abs(coord-extreme) > tol {
			continue
		}
		bestT, bestStrength := 0.0, 0.0
		for t := -5.0; t <= 2.0; t += 0.25 {
			e := s.edgeStrength(p.x+nx*t, p.y+ny*t, nx, ny)
			if e > bestStrength {
				bestStrength, bestT = e, t
			}
		}
		if bestStrength < 0.25 {
			continue
		}
		// A peak on the search boundary is not a real edge inside the mask.
		if bestT <= -5.0 || bestT >= 2.0 {
			continue
		}
		peaks = append(peaks, -bestT)
	}
	if len(peaks) < 3 {
		return 0
	}
	return medianOf(peaks)
}

// median3 removes isolated specks and a one pixel streak while keeping a
// sheet's edges.
func median3(in []float32, w, h int) []float32 {
	out := make([]float32, len(in))
	var buf [9]float32
	for y := 0; y < h; y++ {
		y0, y1 := max(0, y-1), min(h-1, y+1)
		for x := 0; x < w; x++ {
			x0, x1 := max(0, x-1), min(w-1, x+1)
			n := 0
			for sy := y0; sy <= y1; sy++ {
				base := sy * w
				for sx := x0; sx <= x1; sx++ {
					buf[n] = in[base+sx]
					n++
				}
			}
			for i := 1; i < n; i++ {
				v := buf[i]
				j := i - 1
				for j >= 0 && buf[j] > v {
					buf[j+1] = buf[j]
					j--
				}
				buf[j+1] = v
			}
			out[y*w+x] = buf[(n-1)/2]
		}
	}
	return out
}

// boxBlur smooths in two passes with a box of radius r, so sensor noise of a
// few levels falls below the edge threshold.
func boxBlur(in []float32, w, h, r int) []float32 {
	tmp := make([]float32, len(in))
	out := make([]float32, len(in))
	denom := float32(2*r + 1)
	for y := 0; y < h; y++ {
		base := y * w
		for x := 0; x < w; x++ {
			var sum float32
			for k := -r; k <= r; k++ {
				xx := min(w-1, max(0, x+k))
				sum += in[base+xx]
			}
			tmp[base+x] = sum / denom
		}
	}
	for x := 0; x < w; x++ {
		for y := 0; y < h; y++ {
			var sum float32
			for k := -r; k <= r; k++ {
				yy := min(h-1, max(0, y+k))
				sum += tmp[yy*w+x]
			}
			out[y*w+x] = sum / denom
		}
	}
	return out
}

// cornerRoughness estimates the smoothed noise level on the lid from the
// corner patches, so a noisy scan can raise the threshold.
func cornerRoughness(diff []float32, w, h int) float64 {
	p := cornerPatch(w, h)
	var sum float64
	n := 0
	for _, c := range [4][2]int{{0, 0}, {w - p, 0}, {0, h - p}, {w - p, h - p}} {
		for yy := c[1]; yy < c[1]+p; yy++ {
			for xx := c[0]; xx < c[0]+p; xx++ {
				sum += float64(diff[yy*w+xx])
				n++
			}
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

// largestComponent returns the largest four-connected area of mask.
func largestComponent(mask []bool, w, h int) (comp []bool, area int, ok bool) {
	seen := make([]bool, len(mask))
	stack := make([]int, 0, 256)
	var best []int
	for i := range mask {
		if !mask[i] || seen[i] {
			continue
		}
		seen[i] = true
		stack = append(stack[:0], i)
		var pixels []int
		for len(stack) > 0 {
			j := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			pixels = append(pixels, j)
			x, y := j%w, j/w
			if x > 0 && mask[j-1] && !seen[j-1] {
				seen[j-1] = true
				stack = append(stack, j-1)
			}
			if x < w-1 && mask[j+1] && !seen[j+1] {
				seen[j+1] = true
				stack = append(stack, j+1)
			}
			if y > 0 && mask[j-w] && !seen[j-w] {
				seen[j-w] = true
				stack = append(stack, j-w)
			}
			if y < h-1 && mask[j+w] && !seen[j+w] {
				seen[j+w] = true
				stack = append(stack, j+w)
			}
		}
		if len(pixels) > len(best) {
			best = pixels
		}
	}
	if len(best) == 0 {
		return nil, 0, false
	}
	comp = make([]bool, len(mask))
	for _, i := range best {
		comp[i] = true
	}
	return comp, len(best), true
}

// fillHoles fills background areas closed in by the sheet, such as a light
// patch inside a photo that matches the lid.
func fillHoles(mask []bool, w, h int) {
	outside := make([]bool, len(mask))
	stack := make([]int, 0, 256)
	push := func(i int) {
		if !mask[i] && !outside[i] {
			outside[i] = true
			stack = append(stack, i)
		}
	}
	for x := 0; x < w; x++ {
		push(x)
		push((h-1)*w + x)
	}
	for y := 0; y < h; y++ {
		push(y * w)
		push(y*w + w - 1)
	}
	for len(stack) > 0 {
		j := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		x, y := j%w, j/w
		if x > 0 {
			push(j - 1)
		}
		if x < w-1 {
			push(j + 1)
		}
		if y > 0 {
			push(j - w)
		}
		if y < h-1 {
			push(j + w)
		}
	}
	for i := range mask {
		if !mask[i] && !outside[i] {
			mask[i] = true
		}
	}
}

// touchedSides counts how many edges of the glass the sheet runs into. A
// short contact, as from a streak, does not count.
func touchedSides(mask []bool, w, h int) int {
	threshH := max(2, w/50)
	threshV := max(2, h/50)
	var top, bottom, left, right int
	for x := 0; x < w; x++ {
		if mask[x] {
			top++
		}
		if mask[(h-1)*w+x] {
			bottom++
		}
	}
	for y := 0; y < h; y++ {
		if mask[y*w] {
			left++
		}
		if mask[y*w+w-1] {
			right++
		}
	}
	n := 0
	if top >= threshH {
		n++
	}
	if bottom >= threshH {
		n++
	}
	if left >= threshV {
		n++
	}
	if right >= threshV {
		n++
	}
	return n
}

type fpt struct{ x, y float64 }

// boundaryPoints returns every outline pixel of mask and, for line fitting,
// the outline away from the glass borders. Points on a glass border belong to
// a clipped edge, not to the sheet's own side.
func boundaryPoints(mask []bool, w, h int) (all, fit []fpt) {
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*w + x
			if !mask[i] {
				continue
			}
			if x > 0 && x < w-1 && y > 0 && y < h-1 &&
				mask[i-1] && mask[i+1] && mask[i-w] && mask[i+w] {
				continue
			}
			p := fpt{float64(x), float64(y)}
			all = append(all, p)
			if x >= 1 && x <= w-2 && y >= 1 && y <= h-2 {
				fit = append(fit, p)
			}
		}
	}
	return all, fit
}

// roughAngle finds the sheet's tilt by minimizing the area of an upright box
// around its outline.
func roughAngle(pts []fpt) float64 {
	areaAt := func(deg float64) float64 {
		rad := deg * math.Pi / 180
		c, s := math.Cos(rad), math.Sin(rad)
		minU, maxU := math.Inf(1), math.Inf(-1)
		minV, maxV := math.Inf(1), math.Inf(-1)
		for _, p := range pts {
			u := c*p.x + s*p.y
			v := -s*p.x + c*p.y
			minU, maxU = math.Min(minU, u), math.Max(maxU, u)
			minV, maxV = math.Min(minV, v), math.Max(maxV, v)
		}
		return (maxU - minU) * (maxV - minV)
	}
	bestDeg := 0.0
	bestArea := math.Inf(1)
	for deg := -45.0; deg <= 45.0; deg += 2 {
		if a := areaAt(deg); a < bestArea {
			bestArea, bestDeg = a, deg
		}
	}
	for deg := bestDeg - 2; deg <= bestDeg+2; deg += 0.1 {
		if a := areaAt(deg); a < bestArea {
			bestArea, bestDeg = a, deg
		}
	}
	return bestDeg
}

type sideFit struct {
	ok    bool
	angle float64 // sheet tilt in degrees, clockwise positive
	span  float64
}

// fitSides assigns outline points to the four sides in the frame tilted by
// phi and fits a line to each.
func fitSides(pts []fpt, phi float64) [4]sideFit {
	var out [4]sideFit
	rad := phi * math.Pi / 180
	c, s := math.Cos(rad), math.Sin(rad)
	minU, maxU := math.Inf(1), math.Inf(-1)
	minV, maxV := math.Inf(1), math.Inf(-1)
	for _, p := range pts {
		u := c*p.x + s*p.y
		v := -s*p.x + c*p.y
		minU, maxU = math.Min(minU, u), math.Max(maxU, u)
		minV, maxV = math.Min(minV, v), math.Max(maxV, v)
	}
	spanU, spanV := maxU-minU, maxV-minV
	marginU := math.Max(0.05*spanU, 3)
	marginV := math.Max(0.05*spanV, 3)
	const tol = 3.0
	var xs, ys [4][]float64
	for _, p := range pts {
		u := c*p.x + s*p.y
		v := -s*p.x + c*p.y
		dT, dB := v-minV, maxV-v
		dL, dR := u-minU, maxU-u
		// 0 top, 1 bottom, 2 left, 3 right.
		switch {
		case dT <= dB && dT <= dL && dT <= dR:
			if dT <= tol && u > minU+marginU && u < maxU-marginU {
				xs[0] = append(xs[0], p.x)
				ys[0] = append(ys[0], p.y)
			}
		case dB <= dL && dB <= dR:
			if dB <= tol && u > minU+marginU && u < maxU-marginU {
				xs[1] = append(xs[1], p.x)
				ys[1] = append(ys[1], p.y)
			}
		case dL <= dR:
			if dL <= tol && v > minV+marginV && v < maxV-marginV {
				xs[2] = append(xs[2], p.y)
				ys[2] = append(ys[2], p.x)
			}
		default:
			if dR <= tol && v > minV+marginV && v < maxV-marginV {
				xs[3] = append(xs[3], p.y)
				ys[3] = append(ys[3], p.x)
			}
		}
	}
	for i := range out {
		if len(xs[i]) < 5 {
			continue
		}
		a, _, span, ok := robustLine(xs[i], ys[i])
		if !ok || span < 5 {
			continue
		}
		angle := math.Atan(a) * 180 / math.Pi
		if i >= 2 {
			// For left and right the line is x = a*y + b, where a = -tan(phi).
			angle = -angle
		}
		out[i] = sideFit{ok: true, angle: angle, span: span}
	}
	return out
}

// robustLine fits y = a*x + b and drops outliers over a few rounds.
func robustLine(xs, ys []float64) (a, b, span float64, ok bool) {
	n := len(xs)
	if n < 2 {
		return 0, 0, 0, false
	}
	use := make([]int, n)
	for i := range use {
		use[i] = i
	}
	a, b, ok = leastSquares(xs, ys, use)
	if !ok {
		return 0, 0, 0, false
	}
	res := make([]float64, len(use))
	abs := make([]float64, len(use))
	for round := 0; round < 4; round++ {
		for i, k := range use {
			res[i] = ys[k] - (a*xs[k] + b)
			abs[i] = math.Abs(res[i])
		}
		med := medianOf(abs[:len(use)])
		dev := make([]float64, len(use))
		for i := range use {
			dev[i] = math.Abs(res[i] - med)
		}
		sigma := 1.4826 * medianOf(dev)
		cut := math.Max(0.8, 2.5*sigma)
		next := make([]int, 0, len(use))
		for _, k := range use {
			if math.Abs(ys[k]-(a*xs[k]+b)) <= cut {
				next = append(next, k)
			}
		}
		if len(next) == len(use) || len(next) < 4 {
			break
		}
		use = next
		a, b, ok = leastSquares(xs, ys, use)
		if !ok {
			return 0, 0, 0, false
		}
	}
	minX, maxX := math.Inf(1), math.Inf(-1)
	for _, k := range use {
		minX, maxX = math.Min(minX, xs[k]), math.Max(maxX, xs[k])
	}
	return a, b, maxX - minX, true
}

func leastSquares(xs, ys []float64, use []int) (a, b float64, ok bool) {
	var n, sx, sy, sxx, sxy float64
	for _, k := range use {
		x, y := xs[k], ys[k]
		n++
		sx += x
		sy += y
		sxx += x * x
		sxy += x * y
	}
	if n < 2 {
		return 0, 0, false
	}
	den := n*sxx - sx*sx
	if math.Abs(den) < 1e-9 {
		return 0, 0, false
	}
	a = (n*sxy - sx*sy) / den
	b = (sy - a*sx) / n
	return a, b, true
}

func medianOf(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	tmp := append([]float64(nil), v...)
	// Small insertion sort; lists are outline point runs.
	for i := 1; i < len(tmp); i++ {
		x := tmp[i]
		j := i - 1
		for j >= 0 && tmp[j] > x {
			tmp[j+1] = tmp[j]
			j--
		}
		tmp[j+1] = x
	}
	return tmp[len(tmp)/2]
}

// agreeAngle returns the weighted tilt of the largest group of sides that
// agree within 0.3 degrees.
func agreeAngle(sides [4]sideFit) (float64, bool) {
	type entry struct {
		angle, span float64
	}
	var list []entry
	for _, s := range sides {
		if s.ok {
			list = append(list, entry{s.angle, s.span})
		}
	}
	if len(list) < 2 {
		return 0, false
	}
	// Sort by angle with a tiny insertion sort; at most four sides.
	for i := 1; i < len(list); i++ {
		e := list[i]
		j := i - 1
		for j >= 0 && list[j].angle > e.angle {
			list[j+1] = list[j]
			j--
		}
		list[j+1] = e
	}
	bestCount, bestSpan := 0, -1.0
	bestAngle := 0.0
	for i := range list {
		count := 0
		span := 0.0
		var sum float64
		for j := i; j < len(list) && list[j].angle-list[i].angle <= 0.3+1e-9; j++ {
			count++
			span += list[j].span
			sum += list[j].angle * list[j].span
		}
		if count > bestCount || (count == bestCount && span > bestSpan) {
			bestCount, bestSpan = count, span
			bestAngle = sum / span
		}
	}
	if bestCount < 2 {
		return 0, false
	}
	return bestAngle, true
}
