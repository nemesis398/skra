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

// sampleClamped samples a packed plane bilinearly at an edge coordinate,
// extending its outermost pixels.
func sampleClamped(pix []byte, w, h int, u, v float64) uint8 {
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
	top := float64(pix[y0*w+x0])*(1-tx) + float64(pix[y0*w+x1])*tx
	bot := float64(pix[y1*w+x0])*(1-tx) + float64(pix[y1*w+x1])*tx
	return uint8(math.Round(top*(1-ty) + bot*ty))
}

// sampleWhite samples a packed plane bilinearly at an edge coordinate, with
// bg as the color outside it.
func sampleWhite(pix []byte, w, h int, u, v float64, bg uint8) uint8 {
	x, y := u-0.5, v-0.5
	x0, y0 := int(math.Floor(x)), int(math.Floor(y))
	tx, ty := x-float64(x0), y-float64(y0)
	get := func(x, y int) float64 {
		if x < 0 || x >= w || y < 0 || y >= h {
			return float64(bg)
		}
		return float64(pix[y*w+x])
	}
	top := get(x0, y0)*(1-tx) + get(x0+1, y0)*tx
	bot := get(x0, y0+1)*(1-tx) + get(x0+1, y0+1)*tx
	return uint8(math.Round(top*(1-ty) + bot*ty))
}

// straightenPlane turns a packed plane clockwise by deg around the center of
// a fullW by fullH picture, on a same-size canvas with bg behind. The plane
// may be smaller than the picture, as a chroma plane is, and its samples
// then cover the whole picture.
func straightenPlane(pix []byte, pw, ph, fullW, fullH int, deg float64, bg uint8) []byte {
	if deg == 0 {
		return pix
	}
	out := make([]byte, pw*ph)
	rad := deg * math.Pi / 180
	c, s := math.Cos(rad), math.Sin(rad)
	cx, cy := float64(fullW)/2, float64(fullH)/2
	fw, fh := float64(fullW), float64(fullH)
	for y := range ph {
		dy := (float64(y)+0.5)/float64(ph)*fh - cy
		for x := range pw {
			dx := (float64(x)+0.5)/float64(pw)*fw - cx
			// Inverse of the clockwise turn in screen coordinates.
			ux := cx + c*dx + s*dy
			uy := cy - s*dx + c*dy
			out[y*pw+x] = sampleWhite(pix, pw, ph,
				ux/fw*float64(pw), uy/fh*float64(ph), bg)
		}
	}
	return out
}

// cutPlane cuts dw by dh pixels out of a packed plane, starting at the pixel
// nearest to the corner of crop, so that no pixel is mixed with its neighbors
// and text stays as sharp as it was scanned.
func cutPlane(pix []byte, pw, ph int, crop Rect, dw, dh int) []byte {
	x0 := max(0, min(int(math.Round(crop.X*float64(pw))), pw-dw))
	y0 := max(0, min(int(math.Round(crop.Y*float64(ph))), ph-dh))
	return copyPlane(pix[y0*pw+x0:], pw, dw, dh)
}

// scalePlane cuts crop out of a packed plane and scales it to dw by dh. It is
// for the chroma planes, whose samples seldom fall on the edge of a crop.
func scalePlane(pix []byte, pw, ph int, crop Rect, dw, dh int) []byte {
	out := make([]byte, dw*dh)
	for y := range dh {
		qy := crop.Y + (float64(y)+0.5)/float64(dh)*crop.H
		v := qy * float64(ph)
		for x := range dw {
			qx := crop.X + (float64(x)+0.5)/float64(dw)*crop.W
			out[y*dw+x] = sampleClamped(pix, pw, ph, qx*float64(pw), v)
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

// Render applies every edit of p but the quarter turn to src: it paints the
// boxes black, turns the picture by Straighten around its center on a white
// canvas, cuts out Crop and mirrors the result. A gray page stays gray and a
// subsampled color page keeps its subsampling.
func Render(src image.Image, p Page) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	switch s := src.(type) {
	case *image.Gray:
		pix := copyPlane(s.Pix, s.Stride, w, h)
		for _, q := range p.Boxes {
			fillQuadPlane(pix, w, w, h, q, float64(w), float64(h), 0)
		}
		if p.Straighten != 0 {
			pix = straightenPlane(pix, w, h, w, h, p.Straighten, 255)
		}
		dw, dh := cropSize(p, w, h)
		if p.Crop != nil {
			pix = cutPlane(pix, w, h, *p.Crop, dw, dh)
		}
		mirrorPlane(pix, dw, dh, p.MirrorX, p.MirrorY)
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
	fx, fy, ok := subsampling(src.SubsampleRatio)
	ratio := src.SubsampleRatio
	if !ok {
		fx, fy = 1, 1
		ratio = image.YCbCrSubsampleRatio444
	}
	cw, ch := (w+fx-1)/fx, (h+fy-1)/fy
	yPix := copyPlane(src.Y, src.YStride, w, h)
	cbPix := make([]byte, cw*ch)
	crPix := make([]byte, cw*ch)
	for cy := range ch {
		for cx := range cw {
			off := src.COffset(b.Min.X+cx*fx, b.Min.Y+cy*fy)
			cbPix[cy*cw+cx] = src.Cb[off]
			crPix[cy*cw+cx] = src.Cr[off]
		}
	}
	gridW, gridH := float64(w)/float64(fx), float64(h)/float64(fy)
	for _, q := range p.Boxes {
		fillQuadPlane(yPix, w, w, h, q, float64(w), float64(h), 0)
		fillQuadPlane(cbPix, cw, cw, ch, q, gridW, gridH, 128)
		fillQuadPlane(crPix, cw, cw, ch, q, gridW, gridH, 128)
	}
	if p.Straighten != 0 {
		yPix = straightenPlane(yPix, w, h, w, h, p.Straighten, 255)
		cbPix = straightenPlane(cbPix, cw, ch, w, h, p.Straighten, 128)
		crPix = straightenPlane(crPix, cw, ch, w, h, p.Straighten, 128)
	}
	dw, dh := cropSize(p, w, h)
	dcw, dch := cw, ch
	if p.Crop != nil {
		dcw, dch = (dw+fx-1)/fx, (dh+fy-1)/fy
		yPix = cutPlane(yPix, w, h, *p.Crop, dw, dh)
		cbPix = scalePlane(cbPix, cw, ch, *p.Crop, dcw, dch)
		crPix = scalePlane(crPix, cw, ch, *p.Crop, dcw, dch)
	}
	mirrorPlane(yPix, dw, dh, p.MirrorX, p.MirrorY)
	mirrorPlane(cbPix, dcw, dch, p.MirrorX, p.MirrorY)
	mirrorPlane(crPix, dcw, dch, p.MirrorX, p.MirrorY)
	return &image.YCbCr{
		Y:              yPix,
		Cb:             cbPix,
		Cr:             crPix,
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
	planes := [4][]byte{}
	for c := range planes {
		plane := make([]byte, w*h)
		for i := range plane {
			plane[i] = src.Pix[i*4+c]
		}
		planes[c] = plane
	}
	for _, q := range p.Boxes {
		for c := range 3 {
			fillQuadPlane(planes[c], w, w, h, q, float64(w), float64(h), 0)
		}
		fillQuadPlane(planes[3], w, w, h, q, float64(w), float64(h), 255)
	}
	if p.Straighten != 0 {
		for c := range planes {
			planes[c] = straightenPlane(planes[c], w, h, w, h, p.Straighten, 255)
		}
	}
	dw, dh := cropSize(p, w, h)
	if p.Crop != nil {
		for c := range planes {
			planes[c] = cutPlane(planes[c], w, h, *p.Crop, dw, dh)
		}
	}
	for c := range planes {
		mirrorPlane(planes[c], dw, dh, p.MirrorX, p.MirrorY)
	}
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for i := range dw * dh {
		for c := range 4 {
			out.Pix[i*4+c] = planes[c][i]
		}
	}
	return out
}
