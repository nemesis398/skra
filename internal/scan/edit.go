// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/draw"
	"math"
)

// Point is a position in a picture as fractions of its width and height,
// from 0 to 1.
type Point struct{ X, Y float64 }

// Rect is a rectangle in a picture as fractions of its width and height.
type Rect struct{ X, Y, W, H float64 }

// Quad is four corners of an area in a picture, each in fractions of its
// width and height.
type Quad [4]Point

// boxReach is how far a corner of a box may lie outside the picture, in
// fractions of it. A box drawn over the edge of a straightened page has corners
// out there; pulled in to the edge they would bend its sides and uncover part
// of what it hides.
const boxReach = 10

// maxBoxes is how many boxes one page may carry.
const maxBoxes = 200

// Edited reports whether the page has an edit other than a quarter turn and
// being skipped.
func (p Page) Edited() bool {
	return p.MirrorX || p.MirrorY || p.Straighten != 0 || p.Crop != nil || len(p.Boxes) > 0
}

// ViewKey tells how the page lies in its picture: its turn, mirror, angle and
// crop. An area drawn on the picture only means what it says while this is the
// same, so whoever sends one sends the key it was drawn under.
func (p Page) ViewKey() string {
	return hashKey(struct {
		Rotate           int
		MirrorX, MirrorY bool
		Straighten       float64
		Crop             *Rect
	}{p.Rotate, p.MirrorX, p.MirrorY, p.Straighten, p.Crop})
}

// Key names a box by its corners.
func (q Quad) Key() string { return hashKey(q) }

// EditKey is the empty string for a page without edits. Otherwise it is
// twelve hex digits of a hash of the edits, so a page's picture address
// changes when its edits do and stays the same when only its turn or skip
// changes.
func (p Page) EditKey() string {
	if !p.Edited() {
		return ""
	}
	edits := struct {
		MirrorX, MirrorY bool
		Straighten       float64
		Crop             *Rect
		Boxes            []Quad
	}{p.MirrorX, p.MirrorY, p.Straighten, p.Crop, p.Boxes}
	return hashKey(edits)
}

// hashKey is twelve hex digits of a hash of v.
func hashKey(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		// A page that passed the checks never reaches this, but a key must
		// still tell such pages apart.
		data = []byte(err.Error())
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:6])
}

// Size is the width and height of the page after the crop, before the
// quarter turn.
func (p Page) Size() (w, h int) {
	w, h = p.Width, p.Height
	if p.Crop != nil {
		if w > 0 {
			w = max(1, int(math.Round(float64(w)*p.Crop.W)))
		}
		if h > 0 {
			h = max(1, int(math.Round(float64(h)*p.Crop.H)))
		}
	}
	return w, h
}

// withoutEdits returns the page as it is after Render: the same page with a
// new size and nothing left to render.
func (p Page) withoutEdits(w, h int) Page {
	p.Width, p.Height = w, h
	p.MirrorX, p.MirrorY = false, false
	p.Straighten = 0
	p.Crop = nil
	p.Boxes = nil
	return p
}

// cropRect is the crop of p, or the whole picture when there is none.
func (p Page) cropRect() Rect {
	if p.Crop == nil {
		return Rect{X: 0, Y: 0, W: 1, H: 1}
	}
	return *p.Crop
}

// straightenPoint turns v by Straighten around the center, either from the
// source to the straightened picture or back.
func (p Page) straightenPoint(v Point, forward bool) Point {
	if p.Straighten == 0 {
		return v
	}
	w, h := float64(p.Width), float64(p.Height)
	if w <= 0 {
		w = 1
	}
	if h <= 0 {
		h = 1
	}
	cx, cy := w/2, h/2
	x, y := v.X*w-cx, v.Y*h-cy
	rad := p.Straighten * math.Pi / 180
	c, s := math.Cos(rad), math.Sin(rad)
	if forward {
		x, y = c*x-s*y, s*x+c*y
	} else {
		x, y = c*x+s*y, -s*x+c*y
	}
	return Point{X: (cx + x) / w, Y: (cy + y) / h}
}

// rotateForward maps a point of the upright picture into the shown page
// after the quarter turn.
func rotateForward(v Point, deg int) Point {
	switch deg {
	case 90:
		return Point{X: 1 - v.Y, Y: v.X}
	case 180:
		return Point{X: 1 - v.X, Y: 1 - v.Y}
	case 270:
		return Point{X: v.Y, Y: 1 - v.X}
	}
	return v
}

// rotateBack maps a point of the shown page into the upright picture before
// the quarter turn.
func rotateBack(v Point, deg int) Point {
	switch deg {
	case 90:
		return Point{X: v.Y, Y: 1 - v.X}
	case 180:
		return Point{X: 1 - v.X, Y: 1 - v.Y}
	case 270:
		return Point{X: 1 - v.Y, Y: v.X}
	}
	return v
}

// ToSource maps a point of the page as shown, quarter turn included, to the
// picture as scanned.
func (p Page) ToSource(v Point) Point {
	v = rotateBack(v, p.Rotate)
	x, y := v.X, v.Y
	if p.MirrorX {
		x = 1 - x
	}
	if p.MirrorY {
		y = 1 - y
	}
	crop := p.cropRect()
	x = crop.X + x*crop.W
	y = crop.Y + y*crop.H
	return p.straightenPoint(Point{X: x, Y: y}, false)
}

// FromSource maps a point of the picture as scanned to the page as shown,
// quarter turn included.
func (p Page) FromSource(v Point) Point {
	v = p.straightenPoint(v, true)
	crop := p.cropRect()
	x := (v.X - crop.X) / crop.W
	y := (v.Y - crop.Y) / crop.H
	if p.MirrorX {
		x = 1 - x
	}
	if p.MirrorY {
		y = 1 - y
	}
	return rotateForward(Point{X: x, Y: y}, p.Rotate)
}

// checkPage checks the edits of a page: every number is finite, the crop lies
// inside the picture and keeps at least one percent in each direction, and a
// page carries at most maxBoxes boxes, none more than boxReach outside.
func checkPage(p Page) error {
	if p.Mark != "" && p.Mark != "start" && p.Mark != "join" {
		return errors.New("scan: a page is marked start, join or nothing")
	}
	if !finite(p.Straighten) {
		return errors.New("scan: the straighten angle is not a number")
	}
	if p.Straighten < -15 || p.Straighten > 15 {
		return errors.New("scan: a page straightens by -15 to 15 degrees")
	}
	if p.Crop != nil {
		c := p.Crop
		if !finite(c.X) || !finite(c.Y) || !finite(c.W) || !finite(c.H) {
			return errors.New("scan: the crop is not a number")
		}
		const eps = 1e-9
		if c.X < 0 || c.Y < 0 || c.W < 0.01 || c.H < 0.01 ||
			c.X+c.W > 1+eps || c.Y+c.H > 1+eps {
			return errors.New("scan: the crop must lie inside the picture and keep at least one percent in each direction")
		}
	}
	if len(p.Boxes) > maxBoxes {
		return errors.New("scan: a page holds at most 200 boxes")
	}
	for _, q := range p.Boxes {
		for _, pt := range q {
			if !finite(pt.X) || !finite(pt.Y) {
				return errors.New("scan: a box corner is not a number")
			}
			if pt.X < -boxReach || pt.X > 1+boxReach || pt.Y < -boxReach || pt.Y > 1+boxReach {
				return errors.New("scan: a box lies too far outside the picture")
			}
		}
	}
	return nil
}

func finite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// copyPlane copies the top left w by h area of a byte plane into a packed
// plane.
func copyPlane(pix []byte, stride, w, h int) []byte {
	out := make([]byte, w*h)
	for y := range h {
		copy(out[y*w:(y+1)*w], pix[y*stride:y*stride+w])
	}
	return out
}

// sampleClamped samples a w by h plane, of which pix holds the packed part in
// area, bilinearly at an edge coordinate, extending its outermost pixels.
func sampleClamped(pix []byte, area image.Rectangle, w, h int, u, v float64) uint8 {
	x, y := u-0.5, v-0.5
	x0, y0 := int(math.Floor(x)), int(math.Floor(y))
	tx, ty := x-float64(x0), y-float64(y0)
	clampX := func(i int) int {
		if i < 0 {
			return 0
		}
		if i >= w {
			return w - 1
		}
		return i
	}
	clampY := func(i int) int {
		if i < 0 {
			return 0
		}
		if i >= h {
			return h - 1
		}
		return i
	}
	x0, x1 := clampX(x0), clampX(x0+1)
	y0, y1 := clampY(y0), clampY(y0+1)
	at := func(x, y int) float64 {
		return float64(pix[(y-area.Min.Y)*area.Dx()+x-area.Min.X])
	}
	top := at(x0, y0)*(1-tx) + at(x1, y0)*tx
	bot := at(x0, y1)*(1-tx) + at(x1, y1)*tx
	return uint8(math.Round(top*(1-ty) + bot*ty))
}

// sampleWhite samples a plane bilinearly at an edge coordinate, with bg as the
// color outside it.
func sampleWhite(pix []byte, stride, w, h int, u, v float64, bg uint8) uint8 {
	x, y := u-0.5, v-0.5
	x0, y0 := int(math.Floor(x)), int(math.Floor(y))
	tx, ty := x-float64(x0), y-float64(y0)
	get := func(x, y int) float64 {
		if x < 0 || x >= w || y < 0 || y >= h {
			return float64(bg)
		}
		return float64(pix[y*stride+x])
	}
	top := get(x0, y0)*(1-tx) + get(x0+1, y0)*tx
	bot := get(x0, y0+1)*(1-tx) + get(x0+1, y0+1)*tx
	return uint8(math.Round(top*(1-ty) + bot*ty))
}

// straightenPlane turns a plane clockwise by deg around the center of a fullW
// by fullH picture, on a same-size canvas with bg behind, and returns the part
// of it that lies in area, packed. The plane may be smaller than the picture,
// as a chroma plane is, and its samples then cover the whole picture.
func straightenPlane(pix []byte, stride, pw, ph, fullW, fullH int, deg float64, bg uint8, area image.Rectangle) []byte {
	out := make([]byte, 0, area.Dx()*area.Dy())
	rad := deg * math.Pi / 180
	c, s := math.Cos(rad), math.Sin(rad)
	cx, cy := float64(fullW)/2, float64(fullH)/2
	fw, fh := float64(fullW), float64(fullH)
	for y := area.Min.Y; y < area.Max.Y; y++ {
		dy := (float64(y)+0.5)/float64(ph)*fh - cy
		for x := area.Min.X; x < area.Max.X; x++ {
			dx := (float64(x)+0.5)/float64(pw)*fw - cx
			// Inverse of the clockwise turn in screen coordinates.
			ux := cx + c*dx + s*dy
			uy := cy - s*dx + c*dy
			out = append(out, sampleWhite(pix, stride, pw, ph,
				ux/fw*float64(pw), uy/fh*float64(ph), bg))
		}
	}
	return out
}

// cutArea is the dw by dh pixels that crop keeps of a pw by ph plane, starting
// at the pixel nearest to its corner, so that no pixel is mixed with its
// neighbors and text stays as sharp as it was scanned.
func cutArea(pw, ph int, crop Rect, dw, dh int) image.Rectangle {
	x0 := max(0, min(int(math.Round(crop.X*float64(pw))), pw-dw))
	y0 := max(0, min(int(math.Round(crop.Y*float64(ph))), ph-dh))
	return image.Rect(x0, y0, x0+dw, y0+dh)
}

// scaleArea is the part of a pw by ph plane that scalePlane reads for crop.
func scaleArea(pw, ph int, crop Rect) image.Rectangle {
	x0, y0 := int(math.Floor(crop.X*float64(pw))), int(math.Floor(crop.Y*float64(ph)))
	x1, y1 := int(math.Ceil((crop.X+crop.W)*float64(pw))), int(math.Ceil((crop.Y+crop.H)*float64(ph)))
	return image.Rect(x0-1, y0-1, x1+1, y1+1).Intersect(image.Rect(0, 0, pw, ph))
}

// scalePlane cuts crop out of a pw by ph plane, of which pix holds the packed
// part in area, and scales it to dw by dh. It is for the chroma planes, whose
// samples seldom fall on the edge of a crop.
func scalePlane(pix []byte, area image.Rectangle, pw, ph int, crop Rect, dw, dh int) []byte {
	out := make([]byte, dw*dh)
	for y := range dh {
		qy := crop.Y + (float64(y)+0.5)/float64(dh)*crop.H
		v := qy * float64(ph)
		for x := range dw {
			qx := crop.X + (float64(x)+0.5)/float64(dw)*crop.W
			out[y*dw+x] = sampleClamped(pix, area, pw, ph, qx*float64(pw), v)
		}
	}
	return out
}

// mirrorPlane flips a packed plane left to right and top to bottom.
func mirrorPlane(pix []byte, w, h int, mirrorX, mirrorY bool) {
	if mirrorX {
		for y := range h {
			row := pix[y*w : (y+1)*w]
			for i, j := 0, w-1; i < j; i, j = i+1, j-1 {
				row[i], row[j] = row[j], row[i]
			}
		}
	}
	if mirrorY {
		for y := range h / 2 {
			top := pix[y*w : (y+1)*w]
			bot := pix[(h-1-y)*w : (h-y)*w]
			for i := range w {
				top[i], bot[i] = bot[i], top[i]
			}
		}
	}
}

// fillQuadPlane paints every cell that q touches with black. q is in
// fractions of a gridW by gridH area, which may be larger than w by h for
// the padded last chroma blocks. A quad whose corners are out of order is
// filled from its left edge to its right one in each row, so that it covers
// too much rather than too little.
func fillQuadPlane(pix []byte, stride, w, h int, q Quad, gridW, gridH float64, black byte) {
	minY, maxY := math.Inf(1), math.Inf(-1)
	for i := range q {
		q[i].X *= gridW
		q[i].Y *= gridH
		minY, maxY = min(minY, q[i].Y), max(maxY, q[i].Y)
	}
	for y := max(0, int(math.Floor(minY))); y < min(h, int(math.Ceil(maxY))); y++ {
		top, bottom := float64(y), float64(y+1)
		left, right := math.Inf(1), math.Inf(-1)
		for i, a := range q {
			b := q[(i+1)%len(q)]
			if a.Y > b.Y {
				a, b = b, a
			}
			if b.Y < top || a.Y > bottom {
				continue
			}
			// The part of the edge that lies in this row.
			x0, x1 := a.X, b.X
			if a.Y < top {
				x0 = a.X + (top-a.Y)/(b.Y-a.Y)*(b.X-a.X)
			}
			if b.Y > bottom {
				x1 = a.X + (bottom-a.Y)/(b.Y-a.Y)*(b.X-a.X)
			}
			left, right = min(left, x0, x1), max(right, x0, x1)
		}
		x0, x1 := max(0, int(math.Floor(left))), min(w, int(math.Ceil(right)))
		for x := x0; x < x1; x++ {
			pix[y*stride+x] = black
		}
	}
}

// cropSize is the size after the crop of a picture srcW by srcH.
func cropSize(p Page, srcW, srcH int) (int, int) {
	if p.Crop == nil {
		return srcW, srcH
	}
	dw, dh := p.Size()
	if p.Width != srcW || p.Width <= 0 {
		dw = max(1, int(math.Round(float64(srcW)*p.Crop.W)))
	}
	if p.Height != srcH || p.Height <= 0 {
		dh = max(1, int(math.Round(float64(srcH)*p.Crop.H)))
	}
	return dw, dh
}

// sourcePlane is one plane of a picture before its edits, with what its samples
// are under a black box and outside the picture.
type sourcePlane struct {
	pix          []byte
	stride, w, h int
	black, bg    byte
}

// render paints the boxes of p into the plane of a fullW by fullH picture,
// turns it by Straighten and returns what lies in area, packed. A box is in
// fractions of a gridW by gridH area. Only a plane with boxes is copied whole,
// as src must stay as it is.
func (s sourcePlane) render(p Page, fullW, fullH int, gridW, gridH float64, area image.Rectangle) []byte {
	pix, stride := s.pix, s.stride
	if len(p.Boxes) > 0 {
		pix, stride = copyPlane(pix, stride, s.w, s.h), s.w
		for _, q := range p.Boxes {
			fillQuadPlane(pix, stride, s.w, s.h, q, gridW, gridH, s.black)
		}
		if p.Straighten == 0 && area == image.Rect(0, 0, s.w, s.h) {
			return pix
		}
	}
	if p.Straighten != 0 {
		return straightenPlane(pix, stride, s.w, s.h, fullW, fullH, p.Straighten, s.bg, area)
	}
	return copyPlane(pix[area.Min.Y*stride+area.Min.X:], stride, area.Dx(), area.Dy())
}

// renderFull renders a plane with one sample for each pixel: it cuts out dw by
// dh pixels and mirrors them.
func (s sourcePlane) renderFull(p Page, dw, dh int) []byte {
	pix := s.render(p, s.w, s.h, float64(s.w), float64(s.h), cutArea(s.w, s.h, p.cropRect(), dw, dh))
	mirrorPlane(pix, dw, dh, p.MirrorX, p.MirrorY)
	return pix
}

// Render applies every edit of p but the quarter turn to src: it paints the
// boxes black, turns the picture by Straighten around its center on a white
// canvas, cuts out Crop and mirrors the result. A gray page stays gray and a
// subsampled color page keeps its subsampling.
//
// A page at 600 dpi takes a lot of memory, so the planes are rendered one after
// the other and nothing outside the crop is kept.
func Render(src image.Image, p Page) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	switch s := src.(type) {
	case *image.Gray:
		dw, dh := cropSize(p, w, h)
		pix := sourcePlane{s.Pix, s.Stride, w, h, 0, 255}.renderFull(p, dw, dh)
		return &image.Gray{Pix: pix, Stride: dw, Rect: image.Rect(0, 0, dw, dh)}
	case *image.YCbCr:
		return renderYCbCr(b, s, p)
	}
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(rgba, rgba.Bounds(), src, b.Min, draw.Src)
	return renderRGBA(rgba, p)
}

// renderYCbCr renders a YCbCr page plane by plane and keeps its subsampling.
func renderYCbCr(b image.Rectangle, src *image.YCbCr, p Page) *image.YCbCr {
	w, h := b.Dx(), b.Dy()
	cb, cr, cStride := src.Cb, src.Cr, src.CStride
	fx, fy, ok := subsampling(src.SubsampleRatio)
	ratio := src.SubsampleRatio
	if !ok {
		// One chroma sample for each pixel, as the rest has no word for it.
		fx, fy = 1, 1
		ratio = image.YCbCrSubsampleRatio444
		cb, cr, cStride = make([]byte, w*h), make([]byte, w*h), w
		for y := range h {
			for x := range w {
				off := src.COffset(b.Min.X+x, b.Min.Y+y)
				cb[y*w+x], cr[y*w+x] = src.Cb[off], src.Cr[off]
			}
		}
	}
	cw, ch := (w+fx-1)/fx, (h+fy-1)/fy
	dw, dh := cropSize(p, w, h)
	dcw, dch := (dw+fx-1)/fx, (dh+fy-1)/fy
	chroma := func(pix []byte) []byte {
		area := image.Rect(0, 0, cw, ch)
		if p.Crop != nil {
			area = scaleArea(cw, ch, *p.Crop)
		}
		pix = sourcePlane{pix, cStride, cw, ch, 128, 128}.render(p, w, h, float64(w)/float64(fx), float64(h)/float64(fy), area)
		if p.Crop != nil {
			pix = scalePlane(pix, area, cw, ch, *p.Crop, dcw, dch)
		}
		mirrorPlane(pix, dcw, dch, p.MirrorX, p.MirrorY)
		return pix
	}
	return &image.YCbCr{
		Cb:             chroma(cb),
		Cr:             chroma(cr),
		Y:              sourcePlane{src.Y, src.YStride, w, h, 0, 255}.renderFull(p, dw, dh),
		YStride:        dw,
		CStride:        dcw,
		SubsampleRatio: ratio,
		Rect:           image.Rect(0, 0, dw, dh),
	}
}

// renderRGBA renders the pages the decoder hands over in any other color
// model, such as CMYK, as RGBA.
func renderRGBA(src *image.RGBA, p Page) *image.RGBA {
	w, h := src.Rect.Dx(), src.Rect.Dy()
	dw, dh := cropSize(p, w, h)
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	plane := make([]byte, w*h)
	for c, black := range [4]byte{0, 0, 0, 255} {
		for i := range plane {
			plane[i] = src.Pix[i*4+c]
		}
		for i, v := range (sourcePlane{plane, w, w, h, black, 255}).renderFull(p, dw, dh) {
			out.Pix[i*4+c] = v
		}
	}
	return out
}
