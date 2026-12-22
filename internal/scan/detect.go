// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"cmp"
	"image"
	"image/color"
	"math"
	"slices"
)

const (
	// detectMaxSide is the longer side of the copy the detector works on.
	detectMaxSide = 1000
	// detectGlassLongMM is the long side of an A4 glass, which a scan is taken
	// for when its resolution is not known.
	detectGlassLongMM = 297.0
	// detectMarginMM is how much of the glass a crop keeps around the sheet.
	detectMarginMM = 0.5
	// detectMinArea is the smallest part of the glass a sheet may cover.
	detectMinArea = 0.01
	// detectSpeckMM is the largest speck that may lie outside the crop in the
	// smoothed picture, where even dust is this wide.
	detectSpeckMM = 3.5
	// detectDustMM is the largest speck that may lie outside the crop in the
	// picture before smoothing. A digit of small print is larger than this.
	detectDustMM = 1.75
	// detectFaint is the strongest difference from the lid that a hair or a
	// scratch on the glass makes, and detectHairMM how wide one is at most in the
	// smoothed picture. Measured on a flatbed in use: up to 19 levels.
	detectFaint, detectHairMM = 22.0, 3.0
	// detectBorderMM is the strip along the borders of a scan that is not looked
	// at. Scanners draw a black line there where no sheet covers the glass.
	detectBorderMM = 1.0
	// detectShadowMM is how far beside a white sheet its shadow reaches.
	detectShadowMM = 2.0
	// Dust lies about. Specks of which detectRow lie within detectNearMM of the
	// next are a dotted line or tiny print.
	detectRow, detectNearMM = 4, 4.0
	// detectMark is the smallest difference from the lid that counts as a mark
	// outside the crop. It is above the soft shadow beside a sheet.
	detectMark = 8.0
	// detectRinging is the part of a strong mark that a JPEG scatters over the
	// jpegBlock pixels around it.
	detectRinging, jpegBlock = 0.3, 8
	// detectRimStepMM is the length of the pieces in which the rim of a sheet
	// is looked at.
	detectRimStepMM = 2.0
	// detectPeak is the part of the strongest change of color along a side
	// that a change further out needs to be taken for the edge.
	detectPeak = 0.5
	// detectWhiteLid is the shade from which a lid passes for white paper, so
	// that a rim of it around the sheet is not seen.
	detectWhiteLid = 230.0
	// detectStep is the smallest change of shade that is taken for the edge of
	// a sheet on the scan itself. A soft shadow changes more slowly.
	detectStep = 12.0
	// detectStepOutMM and detectStepInMM say how far to each side of the edge
	// on the working copy the edge is looked for on the scan itself.
	detectStepOutMM, detectStepInMM = 1.5, 3.0
	// detectMaxTilt is the steepest angle Render can straighten.
	detectMaxTilt = 15.0
	// detectLongSide is the length from which two sides alone are trusted, in
	// working pixels.
	detectLongSide = 100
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

// FindSheet looks for one sheet or picture on a scan of dpi dots per inch. The
// crop goes along its edges where the lid would be seen beside them, and keeps a
// margin where the lid is white.
// sure is false when its edges cannot be told from what lies behind it, or
// when something that may belong to the page lies beside it.
func FindSheet(img image.Image, dpi int) (straighten float64, crop Rect, sure bool) {
	whole := Rect{X: 0, Y: 0, W: 1, H: 1}
	if img == nil {
		return 0, whole, false
	}
	w, ok := reduceImage(img)
	if !ok {
		return 0, whole, false
	}
	mmPerWorkPx := detectGlassLongMM / float64(max(w.w, w.h))
	if dpi > 0 {
		mmPerWorkPx = 25.4 / float64(dpi) * w.scale
	}
	w.cleanBorder(int(math.Ceil(detectBorderMM / mmPerWorkPx)))
	bgY, bgCb, bgCr, ok := lidColor(w)
	if !ok {
		return 0, whole, false
	}

	raw, fine, signed := w.smoothedSigned(bgY, bgCb, bgCr)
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

	// A white sheet on a white lid shows by its shadow alone. That comes first, as
	// the print on it could pass for a sheet of its own.
	if shadow, ok := newShadowScan(img, mmPerWorkPx/w.scale); ok && bgY >= detectWhiteLid {
		none, marks := make([]bool, len(mask)), raw.magnitude()
		// A line of a table looks the same, but has the rest of the page beside it.
		for from, tries := 0.0, 0; tries < 6; tries++ {
			phi, crop, at, ok := shadow.whiteSheet(from)
			if !ok {
				break
			}
			turn := straightened(phi, w.w, w.h, img.Bounds().Dx(), img.Bounds().Dy())
			place := func(x, y int) Point { return turn(fpt{float64(x), float64(y)}) }
			// The line of shadow itself is no mark beside the sheet.
			// Left of the glass and above it there is nothing to leave out.
			rim := Rect{X: -1, Y: -1,
				W: 1 + crop.W + detectShadowMM/mmPerWorkPx/float64(w.w),
				H: 1 + crop.H + detectShadowMM/mmPerWorkPx/float64(w.h)}
			if !leavesOut(mask, diff, none, w.w, w.h, rim, place, mmPerWorkPx) &&
				!leavesMarks(marks, none, w.w, w.h, rim, place, mmPerWorkPx, w.scale) {
				return -phi, crop, true
			}
			from = at + 2*w.scale/mmPerWorkPx
		}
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

	phi, ok := sheetAngle(fitPts, roughAngle(fitPts))
	if !ok {
		// Two sides of a sheet in the corner of the glass are no box to guess the
		// tilt from. The whole outline is.
		if phi, ok = sheetAngle(fitPts, roughAngle(allBoundary)); !ok {
			return 0, whole, false
		}
	}
	if math.Abs(phi) > detectMaxTilt+1e-9 {
		return 0, whole, false
	}

	b := img.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	x0, y0, x1, y1, ok := sheetBox(signed, allBoundary, phi, srcW, srcH, mmPerWorkPx)
	if !ok {
		return 0, whole, false
	}
	// Half a millimeter around the sheet, at least half a working pixel so a
	// thin margin survives rounding at small sizes.
	marginPx := math.Max(detectMarginMM/mmPerWorkPx, 0.5)
	margins := [4]float64{marginPx, marginPx, marginPx, marginPx} // left, right, top, bottom
	// On the working copy an edge is blurred, so a little of the sheet shows
	// beyond a crop that goes along it. That is nothing left out.
	reach := margins
	if bgY < detectWhiteLid {
		// A rim of this lid would be seen, so the crop goes along the edge
		// itself, which the scan shows more exactly than the working copy.
		var clear [4]bool
		phi, x0, y0, x1, y1, clear = exactBox(img, phi, x0, y0, x1, y1, mmPerWorkPx/w.scale)
		for i := range clear {
			if clear[i] {
				margins[i], reach[i] = 0, marginPx+1
			}
		}
	}
	grow := func(by [4]float64) Rect {
		left, right := math.Max(0, x0-by[0]/float64(w.w)), math.Min(1, x1+by[1]/float64(w.w))
		top, bottom := math.Max(0, y0-by[2]/float64(w.h)), math.Min(1, y1+by[3]/float64(w.h))
		return Rect{X: left, Y: top, W: right - left, H: bottom - top}
	}
	crop = grow(margins)
	if !(crop.W >= 0.01 && crop.H >= 0.01) {
		return 0, whole, false
	}
	rim := grow(reach)
	turn := straightened(phi, w.w, w.h, srcW, srcH)
	place := func(x, y int) Point { return turn(fpt{float64(x), float64(y)}) }
	if leavesOut(mask, diff, comp, w.w, w.h, rim, place, mmPerWorkPx) ||
		leavesMarks(raw.magnitude(), comp, w.w, w.h, rim, place, mmPerWorkPx, w.scale) ||
		!isPaper(fine.magnitude(), threshold, w.w, w.h, crop, place, mmPerWorkPx) {
		return 0, whole, false
	}
	return -phi, crop, true
}

// straightened returns where a working pixel lies, as a fraction of the picture,
// once a tilt of phi degrees is taken out of it.
func straightened(phi float64, w, h, srcW, srcH int) func(fpt) Point {
	rad := (-phi) * math.Pi / 180
	cos, sin := math.Cos(rad), math.Sin(rad)
	return func(p fpt) Point {
		dx := ((p.x+0.5)/float64(w) - 0.5) * float64(srcW)
		dy := ((p.y+0.5)/float64(h) - 0.5) * float64(srcH)
		return Point{
			X: 0.5 + (cos*dx-sin*dy)/float64(srcW),
			Y: 0.5 + (sin*dx+cos*dy)/float64(srcH),
		}
	}
}

// sheetBox returns the box around the outline of a sheet in the straightened
// picture. ok is false when turning the page would push the sheet off it.
func sheetBox(s *signedPlanes, outline []fpt, phi float64, srcW, srcH int, mmPerPx float64) (x0, y0, x1, y1 float64, ok bool) {
	rad := (-phi) * math.Pi / 180
	cos, sin := math.Cos(rad), math.Sin(rad)
	turn := straightened(phi, s.w, s.h, srcW, srcH)
	qs := make([]Point, len(outline))
	for i, p := range outline {
		q := turn(p)
		qs[i] = q
		if q.X < -1.0/float64(s.w) || q.X > 1+1.0/float64(s.w) ||
			q.Y < -1.0/float64(s.h) || q.Y > 1+1.0/float64(s.h) {
			return 0, 0, 0, 0, false
		}
	}
	// The blurred mask reaches a pixel or two past a strong edge. Move each
	// side of the box to the steepest rise of the signed difference, where the
	// sheet itself begins, so shadow and blur do not widen the crop.
	speck := detectSpeckMM / mmPerPx
	fw, fh := float64(s.w), float64(s.h)
	x0 = -outermost(qs, func(q Point) (float64, float64) { return -q.X * fw, q.Y * fh }, speck) / fw
	x1 = outermost(qs, func(q Point) (float64, float64) { return q.X * fw, q.Y * fh }, speck) / fw
	y0 = -outermost(qs, func(q Point) (float64, float64) { return -q.Y * fh, q.X * fw }, speck) / fh
	y1 = outermost(qs, func(q Point) (float64, float64) { return q.Y * fh, q.X * fw }, speck) / fh
	x0 += edgeShift(s, outline, qs, x0, 1, 0, cos, sin) / fw
	x1 -= edgeShift(s, outline, qs, x1, 2, 0, cos, sin) / fw
	y0 += edgeShift(s, outline, qs, y0, 3, 1, cos, sin) / fh
	y1 -= edgeShift(s, outline, qs, y1, 4, 1, cos, sin) / fh
	return x0, y0, x1, y1, x0 <= x1 && y0 <= y1
}

// outermost returns how far out the outline reaches on one side. at gives the
// place of a point outward and along the side, in pixels. A bump no wider than
// speck is dust that touches the sheet and does not count.
func outermost(qs []Point, at func(Point) (out, along float64), speck float64) float64 {
	type place struct{ out, along float64 }
	places := make([]place, len(qs))
	for i, q := range qs {
		places[i].out, places[i].along = at(q)
	}
	slices.SortFunc(places, func(a, b place) int { return cmp.Compare(b.out, a.out) })
	lo, hi := math.Inf(1), math.Inf(-1)
	first := 0
	for _, p := range places {
		if lo, hi = math.Min(lo, p.along), math.Max(hi, p.along); hi-lo > speck {
			// Two specks far apart reach this width too, so what counts is the
			// part of the side that lies within a pixel and a half.
			for places[first].out > p.out+1.5 {
				first++
			}
			return places[first].out
		}
	}
	return places[0].out
}

// exactBox moves the sides of a box in the straightened picture to the edges of
// the sheet on the scan itself, and corrects the tilt phi after them. clear says
// for left, right, top and bottom whether the edge was found there; where it was
// not, the side stays. The box is in fractions of the picture.
func exactBox(img image.Image, phi, x0, y0, x1, y1, mmPerPx float64) (tilt, nx0, ny0, nx1, ny1 float64, clear [4]bool) {
	b := img.Bounds()
	fw, fh := float64(b.Dx()), float64(b.Dy())
	shade := shadeOf(img)
	box := [4]float64{(x0 - 0.5) * fw, (x1 - 0.5) * fw, (y0 - 0.5) * fh, (y1 - 0.5) * fh}
	size := [4]float64{fw / 2, fw / 2, fh / 2, fh / 2}
	tilt = phi
	// The second round measures along the corrected tilt.
	for range 2 {
		rad := tilt * math.Pi / 180
		c, s := math.Cos(rad), math.Sin(rad)
		var turn, weight float64
		next := box
		for i := range box {
			// A side at the border of the glass is no edge of the sheet.
			clear[i] = false
			if math.Abs(box[i]) > size[i]-2 {
				continue
			}
			sign := float64(2*(i%2) - 1) // outward
			lo, hi := box[2], box[3]
			at := func(along, across float64) (x, y float64) { return c*across - s*along, s*across + c*along }
			if i >= 2 {
				lo, hi = box[0], box[1]
				at = func(along, across float64) (x, y float64) { return c*along - s*across, s*along + c*across }
			}
			slope, middle, ok := exactSide(func(along, out float64) (float64, bool) {
				x, y := at(along, box[i]+sign*out)
				return shade(int(math.Floor(x+fw/2)), int(math.Floor(y+fh/2)))
			}, lo, hi, mmPerPx)
			if !ok {
				continue
			}
			clear[i] = true
			next[i] = box[i] + sign*middle
			// Outward and along turn the other way round on two of the sides.
			deg := math.Atan(slope) * 180 / math.Pi * sign
			if i < 2 {
				deg = -deg
			}
			turn += deg * (hi - lo)
			weight += hi - lo
		}
		if weight > 0 {
			tilt += turn / weight
		}
		box = next
	}
	return tilt, box[0]/fw + 0.5, box[2]/fh + 0.5, box[1]/fw + 0.5, box[3]/fh + 0.5, clear
}

// shadeOf returns a reader of the luma of img, which says false off the picture.
func shadeOf(img image.Image) func(x, y int) (float64, bool) {
	b := img.Bounds()
	read := func(x, y int) uint8 { return color.GrayModel.Convert(img.At(x, y)).(color.Gray).Y }
	switch s := img.(type) {
	case *image.Gray:
		read = func(x, y int) uint8 { return s.Pix[s.PixOffset(x, y)] }
	case *image.YCbCr:
		read = func(x, y int) uint8 { return s.Y[s.YOffset(x, y)] }
	}
	return func(x, y int) (float64, bool) {
		if x < 0 || y < 0 || x >= b.Dx() || y >= b.Dy() {
			return 0, false
		}
		return float64(read(b.Min.X+x, b.Min.Y+y)), true
	}
}

// exactSide looks for the edge of a sheet along one side from lo to hi. shade
// reads the scan at a place along the side and so many pixels out from where the
// edge is expected. It returns the line the edge follows: its slope outward and
// how far out it is in the middle of the side.
func exactSide(shade func(along, out float64) (float64, bool), lo, hi, mmPerPx float64) (slope, middle float64, ok bool) {
	// The ends are left to the other two sides and to round corners.
	inset := 0.05*(hi-lo) + 2/mmPerPx
	lo, hi = lo+inset, hi-inset
	piece := math.Max(1/mmPerPx, 3)
	n := int((hi - lo) / piece)
	if n < 8 {
		return 0, 0, false
	}
	reads := min(int(piece), 8)
	from, to := int(math.Ceil(detectStepOutMM/mmPerPx)), int(math.Ceil(detectStepInMM/mmPerPx))
	var xs, ys []float64
	profile := make([]float64, 0, from+to+1)
	for k := range n {
		// The mean shade of the piece at every pixel from outside to inside.
		profile = profile[:0]
		start := from
		for out := from; out >= -to; out-- {
			sum, inside := 0.0, true
			for r := range reads {
				v, on := shade(lo+piece*(float64(k)+(float64(r)+0.5)/float64(reads)), float64(out))
				sum, inside = sum+v, inside && on
			}
			if !inside {
				if len(profile) > 0 {
					break
				}
				start = out - 1
				continue
			}
			profile = append(profile, sum/float64(reads))
		}
		if j, found := firstStep(profile); found {
			xs = append(xs, lo+piece*(float64(k)+0.5)-(lo+hi)/2)
			ys = append(ys, float64(start)-j)
		}
	}
	if len(xs) < max(5, n*6/10) {
		return 0, 0, false
	}
	slope, middle, span, ok := robustLine(xs, ys)
	near := 0
	for i := range xs {
		if math.Abs(ys[i]-slope*xs[i]-middle) <= math.Max(0.2/mmPerPx, 1) {
			near++
		}
	}
	// An edge that is found all over the place is none.
	return slope, middle, ok && span > (hi-lo)/2 && near >= n/2
}

// firstStep returns where the shade of profile first changes at once, as an
// index between its values.
func firstStep(profile []float64) (at float64, ok bool) {
	change := func(i int) float64 { return math.Abs(profile[i+1] - profile[i-1]) }
	for i := 1; i < len(profile)-1; i++ {
		if change(i) < detectStep {
			continue
		}
		// The middle of the change is that of its two or three steps.
		for i+2 < len(profile) && change(i+1) > change(i) {
			i++
		}
		var sum, weight float64
		for j := max(1, i-1); j <= min(len(profile)-2, i+1); j++ {
			sum, weight = sum+float64(j)*change(j), weight+change(j)
		}
		return sum / weight, true
	}
	return 0, false
}

// outside marks the pixels of mask that lie outside the crop and are no part
// of the sheet comp, such as its shadow.
func outside(mask, comp []bool, w, h int, crop Rect, place func(x, y int) Point) []bool {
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
	return rest
}

// eachSpeck calls yield with the box around every connected area of mask, until
// it returns false. It clears mask.
func eachSpeck(mask []bool, w, h int, yield func(image.Rectangle) bool) {
	stack := make([]int, 0, 64)
	for i := range mask {
		if !mask[i] {
			continue
		}
		mask[i] = false
		stack = append(stack[:0], i)
		box := image.Rect(i%w, i/w, i%w+1, i/w+1)
		for len(stack) > 0 {
			x, y := stack[len(stack)-1]%w, stack[len(stack)-1]/w
			stack = stack[:len(stack)-1]
			box = box.Union(image.Rect(x, y, x+1, y+1))
			for ny := max(0, y-1); ny <= min(h-1, y+1); ny++ {
				for nx := max(0, x-1); nx <= min(w-1, x+1); nx++ {
					if j := ny*w + nx; mask[j] {
						mask[j] = false
						stack = append(stack, j)
					}
				}
			}
		}
		if !yield(box) {
			return
		}
	}
}

// leavesOut reports whether something larger than a speck lies outside the
// crop. What was found is then only a part of the sheet, such as a picture on
// a page as white as the lid, and the rest would be cut away. mask is of the
// smoothed picture, in which a wide and very faint area shows.
func leavesOut(mask []bool, diff []float32, comp []bool, w, h int, crop Rect, place func(x, y int) Point, mmPerPx float64) bool {
	found := false
	rest := outside(mask, comp, w, h, crop, place)
	eachSpeck(slices.Clone(rest), w, h, func(box image.Rectangle) bool {
		if float64(max(box.Dx(), box.Dy()))*mmPerPx <= detectSpeckMM {
			return true
		}
		// A hair or a scratch on the glass is long, but thin and faint.
		area, peak := 0, float32(0)
		for y := box.Min.Y; y < box.Max.Y; y++ {
			for x := box.Min.X; x < box.Max.X; x++ {
				if i := y*w + x; rest[i] {
					area, peak = area+1, max(peak, diff[i])
				}
			}
		}
		thin := float64(area)*mmPerPx <= detectHairMM*float64(max(box.Dx(), box.Dy()))
		found = !thin || peak > detectFaint
		return !found
	})
	return found
}

// leavesMarks reports whether small print lies outside the crop: a mark larger
// than dust, or specks in a row. Smoothing takes thin strokes away, so diff is
// the difference from the lid before it.
// scale is the number of source pixels in a working pixel.
func leavesMarks(diff []float32, comp []bool, w, h int, crop Rect, place func(x, y int) Point, mmPerPx, scale float64) bool {
	// Nine times the median of the noise is six times its standard deviation.
	level := float32(max(detectMark, 9*cornerMedian(diff, w, h)))
	mask := make([]bool, len(diff))
	// What touches the sheet is mostly its shadow, but may be print as well.
	touching := make([]bool, len(diff))
	rim := max(detectMarginMM/mmPerPx, 1.5)
	near := Rect{X: crop.X - rim/float64(w), Y: crop.Y - rim/float64(h), W: crop.W + 2*rim/float64(w), H: crop.H + 2*rim/float64(h)}
	strongest := maxAround(diff, w, h, int(math.Ceil(jpegBlock/scale)))
	for i, v := range diff {
		mask[i] = v > max(level, detectRinging*strongest[i])
		touching[i] = mask[i] && comp[i] && v > 4*level
	}
	clearStreaks(mask, diff, comp, w, h, level/2)

	var specks []image.Rectangle
	found, faint := false, 0
	rest := outside(mask, comp, w, h, crop, place)
	for i, v := range outside(touching, make([]bool, len(diff)), w, h, near, place) {
		rest[i] = rest[i] || v
	}
	eachSpeck(rest, w, h, func(box image.Rectangle) bool {
		peak := float32(0)
		for y := box.Min.Y; y < box.Max.Y; y++ {
			peak = max(peak, slices.Max(diff[y*w+box.Min.X:y*w+box.Max.X]))
		}
		// Print is dark. What is faint is a hair or a scratch on the glass, or the
		// soft end of the shadow, unless there is much of it.
		if peak <= detectFaint {
			faint++
			found = faint > 3*blankSpecks
			return !found
		}
		specks = append(specks, box)
		// So many specks are print that fell apart, as in Blank.
		found = float64(max(box.Dx(), box.Dy()))*mmPerPx > detectDustMM || len(specks) > blankSpecks
		return !found
	})
	return found || inRow(specks, detectNearMM/mmPerPx)
}

// maxAround returns the largest value in the square of radius r around each.
func maxAround(in []float32, w, h, r int) []float32 {
	tmp, out := make([]float32, len(in)), make([]float32, len(in))
	for y := range h {
		row := in[y*w : y*w+w]
		for x := range w {
			tmp[y*w+x] = slices.Max(row[max(0, x-r):min(w, x+r+1)])
		}
	}
	for y := range h {
		line := out[y*w : y*w+w]
		for ny := max(0, y-r); ny <= min(h-1, y+r); ny++ {
			for x, v := range tmp[ny*w : ny*w+w] {
				line[x] = max(line[x], v)
			}
		}
	}
	return out
}

// clearStreaks takes the lines out of mask that dirt on the glass of a feeder
// draws from the first row of a scan to the last. Print never reaches both. The
// rows of the sheet comp are not asked, as all of them differ from the lid.
func clearStreaks(mask []bool, diff []float32, comp []bool, w, h int, level float32) {
	for x := range w {
		marked, all := 0, 0
		for i := x; i < len(diff); i += w {
			if comp[i] {
				continue
			}
			all++
			if diff[i] > level {
				marked++
			}
		}
		if float64(all) < 0.1*float64(h) || float64(marked) < 0.98*float64(all) {
			continue
		}
		// The columns beside it hold a rest of its shade.
		for y := range h {
			for nx := max(0, x-1); nx <= min(w-1, x+1); nx++ {
				mask[y*w+nx] = false
			}
		}
	}
}

// inRow reports whether detectRow of the specks hang together in steps of at
// most near pixels.
func inRow(specks []image.Rectangle, near float64) bool {
	left := slices.Clone(specks)
	for len(left) > 0 {
		row := []image.Rectangle{left[0]}
		left = left[1:]
		for i := 0; i < len(row); i++ {
			left = slices.DeleteFunc(left, func(s image.Rectangle) bool {
				d := s.Min.Add(s.Max).Sub(row[i].Min.Add(row[i].Max)) // twice the way between the centers
				if math.Hypot(float64(d.X), float64(d.Y)) > 2*near {
					return false
				}
				row = append(row, s)
				return true
			})
		}
		if len(row) >= detectRow {
			return true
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
	// Where the sheet begins at the border of the glass, nothing can be cut off.
	atBorder := [4]bool{crop.X*wmm < inner, (1-crop.X-crop.W)*wmm < inner, crop.Y*hmm < inner, (1-crop.Y-crop.H)*hmm < inner}
	for i, side := range sides {
		if atBorder[i] {
			continue
		}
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

// cleanBorder gives the outermost n pixels the shade that lies inside of them. It
// is the median of a few pixels inwards: a speck of dust there does not grow, and
// a streak that runs to the border stays whole.
func (w *workPlanes) cleanBorder(n int) {
	const depth = 5
	if n <= 0 || 4*(n+depth) >= min(w.w, w.h) {
		return
	}
	for _, p := range [][]float32{w.y, w.cb, w.cr} {
		if p == nil {
			continue
		}
		// clean writes the n pixels from i on, which step leads inwards.
		clean := func(i, step int) {
			var v [depth]float32
			for k := range v {
				v[k] = p[i+(n+k)*step]
			}
			slices.Sort(v[:])
			for k := range n {
				p[i+k*step] = v[depth/2]
			}
		}
		for y := range w.h {
			clean(y*w.w, 1)
			clean(y*w.w+w.w-1, -1)
		}
		for x := range w.w {
			clean(x, w.w)
			clean((w.h-1)*w.w+x, -w.w)
		}
	}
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
// between two lines of small print is still there, and raw is not smoothed.
func (w *workPlanes) smoothedSigned(bgY, bgCb, bgCr float32) (raw, fine, out *signedPlanes) {
	radius := 2
	if w.scale >= 2 {
		radius = 1
	}
	raw, fine, out = &signedPlanes{w: w.w, h: w.h}, &signedPlanes{w: w.w, h: w.h}, &signedPlanes{w: w.w, h: w.h}
	smooth := func(in []float32, sub, weight float32) (raw, fine, out []float32) {
		raw = make([]float32, len(in))
		for i, v := range in {
			raw[i] = (v - sub) * weight
		}
		fine = median3(raw, w.w, w.h)
		return raw, fine, boxBlur(fine, w.w, w.h, radius)
	}
	raw.y, fine.y, out.y = smooth(w.y, bgY, 1)
	if w.cb != nil {
		raw.cb, fine.cb, out.cb = smooth(w.cb, bgCb, detectChromaWeight)
		raw.cr, fine.cr, out.cr = smooth(w.cr, bgCr, detectChromaWeight)
	}
	return raw, fine, out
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
		// The strength at every quarter pixel, from outside to inside.
		const from, step = 2.0, 0.25
		var strength [29]float64
		strongest := 0.0
		for k := range strength {
			t := from - step*float64(k)
			strength[k] = s.edgeStrength(p.x+nx*t, p.y+ny*t, nx, ny)
			strongest = max(strongest, strength[k])
		}
		if strongest < 0.25 {
			continue
		}
		// The outermost strong peak is the edge. A line printed just inside it
		// has two sides, and the inner one can be the strongest of all. A peak
		// on the search boundary is not a real edge inside the mask.
		for k := 1; k < len(strength)-1; k++ {
			if e := strength[k]; e >= detectPeak*strongest && e > strength[k-1] && e >= strength[k+1] {
				peaks = append(peaks, step*float64(k)-from)
				break
			}
		}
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

// quietCorner returns the second lowest of what of says of the four corner
// patches. A sheet in a corner of the glass, or in two, is then not taken for
// noise of the lid.
func quietCorner(w, h int, of func(patch []int) float64) float64 {
	p := cornerPatch(w, h)
	var v []float64
	for _, c := range [4][2]int{{0, 0}, {w - p, 0}, {0, h - p}, {w - p, h - p}} {
		patch := make([]int, 0, p*p)
		for y := c[1]; y < c[1]+p; y++ {
			for x := c[0]; x < c[0]+p; x++ {
				patch = append(patch, y*w+x)
			}
		}
		v = append(v, of(patch))
	}
	slices.Sort(v)
	return v[1]
}

// cornerRoughness estimates the smoothed noise level on the lid from the
// corner patches, so a noisy scan can raise the threshold.
func cornerRoughness(diff []float32, w, h int) float64 {
	return quietCorner(w, h, func(patch []int) float64 {
		var sum float64
		for _, i := range patch {
			sum += float64(diff[i])
		}
		return sum / float64(len(patch))
	})
}

// cornerMedian is the median of diff in a corner patch, which a speck of dust
// there does not change.
func cornerMedian(diff []float32, w, h int) float64 {
	return quietCorner(w, h, func(patch []int) float64 {
		v := make([]float32, len(patch))
		for k, i := range patch {
			v[k] = diff[i]
		}
		slices.Sort(v)
		return float64(v[len(v)/2])
	})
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

// sheetAngle fits the sides of the sheet from a first guess of its tilt and
// returns the tilt that they agree on.
func sheetAngle(pts []fpt, phi float64) (float64, bool) {
	for range 2 {
		next, ok := agreeAngle(fitSides(pts, phi))
		if !ok {
			return 0, false
		}
		phi = next
	}
	return phi, true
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
	// Four sides outvote one that is wrong. A sheet in the corner of the glass
	// shows two, and may be cut a little out of square.
	apart := 0.3
	if len(list) == 2 && min(list[0].span, list[1].span) > detectLongSide {
		apart = 0.8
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
		for j := i; j < len(list) && list[j].angle-list[i].angle <= apart+1e-9; j++ {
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
