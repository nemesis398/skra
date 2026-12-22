// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"cmp"
	"fmt"
	"image"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// sceneDPI is the resolution of a drawn scan unless its spec says another.
const sceneDPI = 64

// sceneSpec describes a sheet drawn on the glass for the detector tests.
type sceneSpec struct {
	widthMM, heightMM float64 // sheet size
	angle             float64 // clockwise degrees
	lid               uint8   // gray shade of the lid
	sheet             uint8   // gray shade of the sheet, zero means white
	offsetX, offsetY  float64 // sheet center from the glass center, mm
	shadow            bool    // soft shadow along two sides
	text              bool    // dark dashes near the sheet's edges
	photoLines        bool    // strong lines inside the sheet
	pastel            bool    // color sheet that differs from the lid in chroma
	color             bool    // draw YCbCr instead of Gray
	dust              bool
	streak            bool
	noise             int  // plus or minus levels of sensor noise
	marks             bool // four dark marks near the edge midpoints
	seed              uint64
	ppm               float64 // pixels per millimeter, zero means 2.5
	a3                bool    // on a glass of A3 instead of A4
	frameMM           float64 // a black frame this far inside the edges
}

// scene is a drawn scan and the geometry of the sheet in it.
type scene struct {
	img      image.Image
	ppm      float64 // pixels per millimeter
	glassW   float64 // glass width in mm
	glassH   float64 // glass height in mm
	widthMM  float64
	heightMM float64
	angle    float64
	cx, cy   float64 // sheet center in mm
}

// sheetCorner returns the source fraction of a sheet-local corner u, v in mm.
func (s scene) sheetCorner(u, v float64) Point {
	rad := s.angle * math.Pi / 180
	c, sn := math.Cos(rad), math.Sin(rad)
	xMM := s.cx + c*u - sn*v
	yMM := s.cy + sn*u + c*v
	return Point{X: xMM / s.glassW, Y: yMM / s.glassH}
}

// sheetCorners returns the four source corners of the sheet, clockwise from
// the top left.
func (s scene) sheetCorners() [4]Point {
	hw, hh := s.widthMM/2, s.heightMM/2
	return [4]Point{
		s.sheetCorner(-hw, -hh),
		s.sheetCorner(hw, -hh),
		s.sheetCorner(hw, hh),
		s.sheetCorner(-hw, hh),
	}
}

// drawScene draws a scan at 2.5 pixels per millimeter on an A4 glass, unless
// spec says otherwise. It deliberately includes the things that make finding a sheet hard: soft
// shadows, sensor noise, dust, a streak, text near the edge and strong lines
// inside a photo.
func drawScene(spec sceneSpec) (scene, image.Image) {
	ppm := cmp.Or(spec.ppm, 2.5)
	glassW, glassH := 210.0, 297.0
	if spec.a3 {
		glassW, glassH = 297, 420
	}
	w := int(math.Round(glassW * ppm))
	h := int(math.Round(glassH * ppm))
	glassW, glassH = float64(w)/ppm, float64(h)/ppm
	sc := scene{
		ppm:      ppm,
		glassW:   glassW,
		glassH:   glassH,
		widthMM:  spec.widthMM,
		heightMM: spec.heightMM,
		angle:    spec.angle,
		cx:       glassW/2 + spec.offsetX,
		cy:       glassH/2 + spec.offsetY,
	}
	sheetShade := int(spec.sheet)
	if sheetShade == 0 {
		sheetShade = 255
	}
	lidShade := int(spec.lid)
	rad := spec.angle * math.Pi / 180
	c, sn := math.Cos(rad), math.Sin(rad)
	hw, hh := spec.widthMM/2, spec.heightMM/2
	const shadowDepth, shadowTau = 5.0, 0.5

	var img image.Image
	var yPix, cbPix, crPix []uint8
	if spec.color {
		yc := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio444)
		img = yc
		yPix, cbPix, crPix = yc.Y, yc.Cb, yc.Cr
	} else {
		g := image.NewGray(image.Rect(0, 0, w, h))
		img = g
		yPix = g.Pix
	}
	at := func(x, y int) int { return y*w + x }

	for py := 0; py < h; py++ {
		yMM := (float64(py) + 0.5) / ppm
		dy := yMM - sc.cy
		for px := 0; px < w; px++ {
			xMM := (float64(px) + 0.5) / ppm
			dx := xMM - sc.cx
			u := c*dx + sn*dy
			v := -sn*dx + c*dy
			inside := math.Abs(u) <= hw && math.Abs(v) <= hh
			val, cb, cr := lidShade, 128, 128
			if inside {
				val, cb, cr = sheetShade, 128, 128
				if spec.color && spec.pastel {
					val, cb, cr = 249, 121, 133
				}
				if spec.text {
					nearTop := v >= -hh+1.1 && v <= -hh+1.7 && math.Abs(u) < hw-2
					nearBottom := v >= hh-1.7 && v <= hh-1.1 && math.Abs(u) < hw-2
					nearLeft := u >= -hw+1.1 && u <= -hw+1.7 && math.Abs(v) < hh-2
					nearRight := u >= hw-1.7 && u <= hw-1.1 && math.Abs(v) < hh-2
					if nearTop || nearBottom || nearLeft || nearRight {
						k := int(math.Floor((u + v + 500) / 2.2))
						if k%2 == 0 {
							val, cb, cr = 30, 128, 128
						}
					}
				}
				if spec.photoLines {
					if math.Abs(v-8) < 1.0 || math.Abs(u+6) < 1.0 || math.Abs(u-v) < 1.2 {
						val, cb, cr = 25, 128, 128
					}
				}
				if d := min(hw-math.Abs(u), hh-math.Abs(v)); spec.frameMM > 0 && d >= spec.frameMM && d < spec.frameMM+0.5 {
					val, cb, cr = 10, 128, 128
				}
				if spec.marks {
					const inset, size = 0.8, 1.2
					inX := math.Abs(u) < size/2 && math.Abs(v) > hh-inset-size && math.Abs(v) < hh-inset
					inY := math.Abs(v) < size/2 && math.Abs(u) > hw-inset-size && math.Abs(u) < hw-inset
					if inX || inY {
						val, cb, cr = 10, 128, 128
					}
				}
			} else if spec.shadow {
				shade := 0.0
				if u > hw && v > -hh-1 && v < hh+1 {
					d := (u - hw) / shadowTau
					shade = math.Max(shade, shadowDepth/(1+d*d))
				}
				if v > hh && u > -hw-1 && u < hw+1 {
					d := (v - hh) / shadowTau
					shade = math.Max(shade, shadowDepth/(1+d*d))
				}
				val -= int(math.Round(shade))
				if val < 0 {
					val = 0
				}
			}
			i := at(px, py)
			yPix[i] = uint8(val)
			if spec.color {
				cbPix[i], crPix[i] = uint8(cb), uint8(cr)
			}
		}
	}

	rng := rand.New(rand.NewPCG(spec.seed+1, 7))
	if spec.noise > 0 {
		for i := range yPix {
			n := rng.IntN(2*spec.noise+1) - spec.noise
			v := int(yPix[i]) + n
			if v < 0 {
				v = 0
			} else if v > 255 {
				v = 255
			}
			yPix[i] = uint8(v)
		}
	}
	if spec.streak {
		x := w * 37 / 100
		for py := 0; py < h; py++ {
			yPix[at(x, py)] = 15
		}
	}
	if spec.dust {
		for range 25 {
			xMM := rng.Float64() * glassW
			yMM := rng.Float64() * glassH
			rMM := 0.15 + rng.Float64()*0.2
			cx, cy := xMM*ppm, yMM*ppm
			r := rMM * ppm
			for py := max(0, int(cy-r-1)); py <= min(h-1, int(cy+r+1)); py++ {
				for px := max(0, int(cx-r-1)); px <= min(w-1, int(cx+r+1)); px++ {
					dx := float64(px) + 0.5 - cx
					dy := float64(py) + 0.5 - cy
					if dx*dx+dy*dy <= r*r {
						yPix[at(px, py)] = 45
					}
				}
			}
		}
	}
	sc.img = img
	return sc, img
}

func approx(t *testing.T, name string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s = %.4f, want %.4f within %.4f", name, got, want, tol)
	}
}

// TestFindSheet checks the table of drawn scans. The crop must keep the whole
// sheet, its corners within 1.5 mm, and the angle within 0.2 degrees.
func TestFindSheet(t *testing.T) {
	type size struct {
		name       string
		w, h       float64
		text       bool
		photoLines bool
	}
	sizes := []size{
		{"receipt", 80, 200, true, false},
		{"photo", 100, 150, false, true},
		{"strip", 99, 210, true, false},
		{"A5", 148, 210, true, false},
	}
	angles := []float64{0, 0.6, -3, 12}

	type tc struct {
		name string
		spec sceneSpec
	}
	var cases []tc
	seed := uint64(10)
	for _, sz := range sizes {
		for _, a := range angles {
			seed++
			cases = append(cases, tc{
				name: fmt.Sprintf("%s white lid at %.1f deg", sz.name, a),
				spec: sceneSpec{
					widthMM: sz.w, heightMM: sz.h, angle: a, lid: 250,
					text: sz.text, photoLines: sz.photoLines, shadow: true,
					dust: true, noise: 3, seed: seed,
				},
			})
		}
		seed++
		cases = append(cases, tc{
			name: sz.name + " gray lid",
			spec: sceneSpec{
				widthMM: sz.w, heightMM: sz.h, angle: -3, lid: 128,
				text: sz.text, photoLines: sz.photoLines, shadow: true,
				dust: true, noise: 3, seed: seed,
			},
		})
		seed++
		cases = append(cases, tc{
			name: sz.name + " black lid",
			spec: sceneSpec{
				widthMM: sz.w, heightMM: sz.h, angle: 12, lid: 35,
				text: sz.text, photoLines: sz.photoLines, shadow: true,
				dust: true, noise: 3, seed: seed,
			},
		})
	}
	for i, a := range []float64{0.6, -3, 12} {
		cases = append(cases, tc{
			name: fmt.Sprintf("receipt with streak at %.1f deg", a),
			spec: sceneSpec{
				widthMM: 80, heightMM: 200, angle: a, lid: 250,
				text: true, shadow: true, dust: true, streak: true,
				noise: 3, seed: 100 + uint64(i),
			},
		})
	}
	cases = append(cases, tc{
		name: "pastel color photo",
		spec: sceneSpec{
			widthMM: 100, heightMM: 150, angle: -3, lid: 250,
			color: true, pastel: true, photoLines: true, shadow: true,
			dust: true, noise: 2, seed: 120,
		},
	})
	cases = append(cases,
		tc{
			name: "sheet touching left side",
			spec: sceneSpec{
				widthMM: 150, heightMM: 200, angle: 0, lid: 60,
				offsetX: -30, shadow: true, text: true, noise: 2, seed: 130,
			},
		},
		tc{
			name: "sheet touching two sides",
			spec: sceneSpec{
				widthMM: 210, heightMM: 150, angle: 0, lid: 60,
				shadow: true, text: true, noise: 2, seed: 131,
			},
		},
	)

	for _, lid := range []uint8{250, 128, 35} {
		for i, inset := range []float64{0.2, 0.3, 0.4} {
			for _, ppm := range []float64{2.5, 200 / 25.4} {
				cases = append(cases, tc{
					name: fmt.Sprintf("frame %.1f mm inside on a lid of %d at %.0f dpi", inset, lid, ppm*25.4),
					spec: sceneSpec{
						widthMM: 100, heightMM: 150, angle: []float64{0, 0.6, -3}[i], lid: lid,
						frameMM: inset, ppm: ppm, shadow: true, dust: true,
						noise: 3, seed: 140 + uint64(i),
					},
				})
			}
		}
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sc, img := drawScene(c.spec)
			straighten, crop, sure := FindSheet(img, int(math.Round(sc.ppm*25.4)))
			if !sure {
				t.Fatalf("FindSheet = %.3f, %+v, sure=false, want sure", straighten, crop)
			}
			approx(t, "straighten", straighten, -c.spec.angle, 0.2)
			checkCropGeometry(t, sc, straighten, crop)
		})
	}
}

// checkCropGeometry maps the true sheet corners through the returned
// straighten and checks that the crop keeps the sheet and leaves a margin
// near 0.5 mm, within the 1.5 mm and 0.5 mm bounds of the step.
func checkCropGeometry(t *testing.T, sc scene, straighten float64, crop Rect) {
	t.Helper()
	b := sc.img.Bounds()
	p := Page{Width: b.Dx(), Height: b.Dy(), Straighten: straighten,
		Crop: &Rect{X: crop.X, Y: crop.Y, W: crop.W, H: crop.H}}
	minX, maxX := math.Inf(1), math.Inf(-1)
	minY, maxY := math.Inf(1), math.Inf(-1)
	for _, corner := range sc.sheetCorners() {
		q := p.straightenPoint(corner, true)
		if q.X < -1e-6 || q.X > 1+1e-6 || q.Y < -1e-6 || q.Y > 1+1e-6 {
			t.Errorf("sheet corner maps outside the picture: %+v", q)
		}
		minX, maxX = math.Min(minX, q.X), math.Max(maxX, q.X)
		minY, maxY = math.Min(minY, q.Y), math.Max(maxY, q.Y)
	}
	for _, d := range []struct {
		name  string
		gapMM float64
	}{
		{"left", (minX - crop.X) * sc.glassW},
		{"right", (crop.X + crop.W - maxX) * sc.glassW},
		{"top", (minY - crop.Y) * sc.glassH},
		{"bottom", (crop.Y + crop.H - maxY) * sc.glassH},
	} {
		if d.gapMM < -0.5 {
			t.Errorf("%s crop edge cuts %.2f mm into the sheet", d.name, -d.gapMM)
		}
		if d.gapMM > 1.5 {
			t.Errorf("%s crop edge is %.2f mm beyond the sheet, want within 1.5 mm", d.name, d.gapMM)
		}
	}
	if crop.X < -1e-9 || crop.Y < -1e-9 || crop.X+crop.W > 1+1e-9 || crop.Y+crop.H > 1+1e-9 {
		t.Errorf("crop %+v lies outside the picture", crop)
	}
}

// TestFindSheetRim measures what a crop leaves of the lid and takes of the
// sheet. Beside a gray lid it goes along the edge, beside a white one the margin
// stays.
func TestFindSheetRim(t *testing.T) {
	for _, lid := range []uint8{90, 160, 250} {
		for _, angle := range []float64{0, 3} {
			for _, a3 := range []bool{false, true} {
				t.Run(fmt.Sprintf("lid %d at %.0f degrees, A3 %v", lid, angle, a3), func(t *testing.T) {
					t.Parallel()
					sc, img := drawScene(sceneSpec{
						widthMM: 99, heightMM: 210, angle: angle, lid: lid, shadow: true, dust: true,
						noise: 3, seed: 500, ppm: 300 / 25.4, a3: a3,
					})
					straighten, crop, sure := FindSheet(img, 300)
					if !sure {
						t.Fatal("the sheet was not found")
					}
					p := Page{Width: img.Bounds().Dx(), Height: img.Bounds().Dy(), Straighten: straighten}
					var q [4]Point
					for i, corner := range sc.sheetCorners() {
						q[i] = p.straightenPoint(corner, true)
					}
					// How far the crop lies outside the sheet at both ends of each side.
					left, right, top, bottom := crop.X, crop.X+crop.W, crop.Y, crop.Y+crop.H
					gaps := []float64{
						(q[0].X - left) * sc.glassW, (q[3].X - left) * sc.glassW,
						(right - q[1].X) * sc.glassW, (right - q[2].X) * sc.glassW,
						(q[0].Y - top) * sc.glassH, (q[1].Y - top) * sc.glassH,
						(bottom - q[2].Y) * sc.glassH, (bottom - q[3].Y) * sc.glassH,
					}
					low, high := slices.Min(gaps), slices.Max(gaps)
					t.Logf("from %.2f to %.2f mm of lid", low, high)
					wantLow, wantHigh := -0.3, 0.2
					if lid == 250 {
						wantLow, wantHigh = 0, 1
					}
					if low < wantLow || high > wantHigh {
						t.Errorf("the crop leaves %.2f to %.2f mm of lid, want %.1f to %.1f", low, high, wantLow, wantHigh)
					}
				})
			}
		}
	}
}

// darkClusters returns the centroids of the connected dark areas in img.
func darkClusters(img image.Image) [][2]float64 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	dark := make([]bool, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			if r>>8 < 100 && g>>8 < 100 && bl>>8 < 100 {
				dark[y*w+x] = true
			}
		}
	}
	seen := make([]bool, w*h)
	var out [][2]float64
	stack := []int{}
	for i := range dark {
		if !dark[i] || seen[i] {
			continue
		}
		seen[i] = true
		stack = append(stack[:0], i)
		var sx, sy float64
		n := 0
		for len(stack) > 0 {
			j := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			x, y := j%w, j/w
			sx, sy = sx+float64(x), sy+float64(y)
			n++
			for _, d := range [][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}} {
				nx, ny := x+d[0], y+d[1]
				if nx < 0 || nx >= w || ny < 0 || ny >= h {
					continue
				}
				k := ny*w + nx
				if dark[k] && !seen[k] {
					seen[k] = true
					stack = append(stack, k)
				}
			}
		}
		if n >= 3 {
			out = append(out, [2]float64{sx / float64(n), sy / float64(n)})
		}
	}
	return out
}

// TestFindSheetThroughRender: after Render with the returned straighten and
// crop, the four dark marks near the middle of the sheet's edges stand
// upright and are all kept. A wrong sign puts the top and bottom marks far
// apart sideways.
func TestFindSheetThroughRender(t *testing.T) {
	for _, a := range []float64{0, 0.6, -3, 12} {
		t.Run(fmt.Sprintf("%.1f deg", a), func(t *testing.T) {
			_, img := drawScene(sceneSpec{
				widthMM: 99, heightMM: 210, angle: a, lid: 250,
				marks: true, noise: 1, seed: 200,
			})
			straighten, crop, sure := FindSheet(img, sceneDPI)
			if !sure {
				t.Fatal("FindSheet was not sure")
			}
			p := Page{Width: img.Bounds().Dx(), Height: img.Bounds().Dy(),
				Straighten: straighten, Crop: &crop}
			rendered := Render(img, p)
			clusters := darkClusters(rendered)
			if len(clusters) != 4 {
				t.Fatalf("found %d dark marks after Render, want 4: %v", len(clusters), clusters)
			}
			best := -1.0
			ti, bi := 0, 1
			for i := 0; i < 4; i++ {
				for j := i + 1; j < 4; j++ {
					dy := math.Abs(clusters[i][1] - clusters[j][1])
					if dy > best {
						best, ti, bi = dy, i, j
					}
				}
			}
			top, bottom := clusters[ti], clusters[bi]
			if top[1] > bottom[1] {
				top, bottom = bottom, top
			}
			var rest [][2]float64
			for i, c := range clusters {
				if i != ti && i != bi {
					rest = append(rest, c)
				}
			}
			left, right := rest[0], rest[1]
			if left[0] > right[0] {
				left, right = right, left
			}
			const tol = 1.2 * 2.5
			if math.Abs(top[0]-bottom[0]) > tol {
				t.Errorf("top and bottom marks are %.2f px apart sideways, want within %.2f (straighten %.3f)", math.Abs(top[0]-bottom[0]), tol, straighten)
			}
			if math.Abs(left[1]-right[1]) > tol {
				t.Errorf("left and right marks are %.2f px apart vertically, want within %.2f (straighten %.3f)", math.Abs(left[1]-right[1]), tol, straighten)
			}
			if !(top[1] < bottom[1] && left[0] < right[0]) {
				t.Errorf("marks are out of order: top %v bottom %v left %v right %v", top, bottom, left, right)
			}
			b := rendered.Bounds()
			for _, c := range clusters {
				if c[0] < 2 || c[1] < 2 || c[0] > float64(b.Dx())-2 || c[1] > float64(b.Dy())-2 {
					t.Errorf("mark %v touches the edge of the rendered picture %v", c, b)
				}
			}
		})
	}
}

// whole checks that FindSheet declined to touch the picture.
func whole(t *testing.T, name string, img image.Image) {
	t.Helper()
	straighten, crop, sure := FindSheet(img, sceneDPI)
	if sure {
		t.Errorf("%s: sure = true, want false", name)
	}
	if straighten != 0 {
		t.Errorf("%s: straighten = %.3f, want 0", name, straighten)
	}
	if crop != (Rect{X: 0, Y: 0, W: 1, H: 1}) {
		t.Errorf("%s: crop = %+v, want the whole picture", name, crop)
	}
}

// TestFindSheetNotSure: a blank scan, a full page, noise, a tiny sheet, a
// sheet turned past 15 degrees and one touching three sides leave the picture
// whole.
func TestFindSheetNotSure(t *testing.T) {
	t.Run("blank", func(t *testing.T) {
		img := image.NewGray(image.Rect(0, 0, 420, 594))
		for i := range img.Pix {
			img.Pix[i] = 252
		}
		whole(t, "blank", img)
	})
	t.Run("full page", func(t *testing.T) {
		_, img := drawScene(sceneSpec{
			widthMM: 210, heightMM: 297, angle: 0, lid: 50, noise: 2, seed: 301,
		})
		whole(t, "full page", img)
	})
	t.Run("noise", func(t *testing.T) {
		img := image.NewGray(image.Rect(0, 0, 420, 594))
		rng := rand.New(rand.NewPCG(302, 9))
		for i := range img.Pix {
			img.Pix[i] = uint8(100 + rng.IntN(57))
		}
		whole(t, "noise", img)
	})
	t.Run("tiny sheet", func(t *testing.T) {
		_, img := drawScene(sceneSpec{
			widthMM: 15, heightMM: 15, angle: 0, lid: 60, noise: 2, seed: 303,
		})
		whole(t, "tiny sheet", img)
	})
	t.Run("past 15 degrees", func(t *testing.T) {
		_, img := drawScene(sceneSpec{
			widthMM: 80, heightMM: 200, angle: 20, lid: 60, noise: 2, seed: 304,
		})
		whole(t, "past 15 degrees", img)
	})
	t.Run("three sides", func(t *testing.T) {
		_, img := drawScene(sceneSpec{
			widthMM: 210, heightMM: 280, angle: 0, lid: 60,
			offsetY: -10, noise: 2, seed: 305,
		})
		whole(t, "three sides", img)
	})
}

// TestFindSheetIsFast: an A4 page at 600 dpi in gray is examined under a
// second.
func TestFindSheetIsFast(t *testing.T) {
	const w, h = 4960, 7016
	img := image.NewGray(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 235
	}
	for y := 2000; y < 5000; y++ {
		row := img.Pix[y*img.Stride+1500 : y*img.Stride+3500]
		for i := range row {
			row[i] = 255
		}
	}
	start := time.Now()
	_, _, sure := FindSheet(img, 600)
	elapsed := time.Since(start)
	if !sure {
		t.Fatal("FindSheet was not sure of the plain sheet")
	}
	limit := time.Second
	if raceOn {
		limit = 10 * time.Second
	}
	if elapsed > limit {
		t.Errorf("FindSheet took %v, want under %v", elapsed, limit)
	}
}

// TestFindSheetColorChromaOnly: a pastel sheet that matches the lid in luma
// is still found through its chroma.
func TestFindSheetColorChromaOnly(t *testing.T) {
	const w, h = 420, 594
	img := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	for i := range img.Y {
		img.Y[i] = 250
	}
	for i := range img.Cb {
		img.Cb[i], img.Cr[i] = 128, 128
	}
	for y := 200; y < 360; y++ {
		for x := 130; x < 250; x++ {
			img.Y[img.YOffset(x, y)] = 250
		}
	}
	for y := 200; y < 360; y += 2 {
		for x := 130; x < 250; x += 2 {
			off := img.COffset(x, y)
			img.Cb[off], img.Cr[off] = 120, 134
		}
	}
	straighten, crop, sure := FindSheet(img, sceneDPI)
	if !sure {
		t.Fatal("FindSheet missed a sheet visible only in chroma")
	}
	approx(t, "straighten", straighten, 0, 0.2)
	approx(t, "crop X", crop.X, 130.0/420-0.0024, 0.02)
	approx(t, "crop W", crop.W, 120.0/420+0.0048, 0.03)
}

// drawDigit draws a digit of heightMM with strokes of 0.25 mm, its middle at
// xMM, yMM.
func drawDigit(g *image.Gray, ppm float64, digit rune, xMM, yMM, heightMM float64, ink uint8) {
	hw, hh := heightMM*0.3, heightMM/2
	type stroke struct{ x0, y0, x1, y1 float64 }
	strokes := map[rune][]stroke{
		'1': {{0, -hh, 0, hh}},
		'7': {{-hw, -hh, hw, -hh}, {hw, -hh, 0, hh}},
		'4': {{-hw, -hh, -hw, 0}, {-hw, 0, hw, 0}, {hw, -hh, hw, hh}},
	}[digit]
	for y := int((yMM - heightMM) * ppm); y < int((yMM+heightMM)*ppm); y++ {
		for x := int((xMM - heightMM) * ppm); x < int((xMM+heightMM)*ppm); x++ {
			u, v := (float64(x)+0.5)/ppm-xMM, (float64(y)+0.5)/ppm-yMM
			for _, s := range strokes {
				dx, dy := s.x1-s.x0, s.y1-s.y0
				k := max(0, min(1, ((u-s.x0)*dx+(v-s.y0)*dy)/(dx*dx+dy*dy)))
				if math.Hypot(u-s.x0-k*dx, v-s.y0-k*dy) <= 0.125 {
					g.Pix[y*g.Stride+x] = ink
				}
			}
		}
	}
}

// drawDots draws a dotted line of n dots of 0.4 mm, stepMM apart.
func drawDots(g *image.Gray, ppm, xMM, yMM, stepMM float64, n int) {
	for i := range n {
		cx := xMM + float64(i)*stepMM
		for y := int((yMM - 1) * ppm); y < int((yMM+1)*ppm); y++ {
			for x := int((cx - 1) * ppm); x < int((cx+1)*ppm); x++ {
				if math.Hypot((float64(x)+0.5)/ppm-cx, (float64(y)+0.5)/ppm-yMM) <= 0.2 {
					g.Pix[y*g.Stride+x] = 40
				}
			}
		}
	}
}

// TestFindSheetKeepsSmallPrint: on a page as white as the lid a photo looks
// like a sheet of its own. When there is as much as a page number or a dotted
// line beside it, the page is left whole. Dust alone does not hold it back.
func TestFindSheetKeepsSmallPrint(t *testing.T) {
	for _, glass := range []struct {
		name string
		a3   bool
		dpi  int
	}{{"A4 at 100", false, 100}, {"A4 at 200", false, 200}, {"A3 at 150", true, 150}, {"A3 at 300", true, 300}} {
		t.Run(glass.name, func(t *testing.T) {
			t.Parallel()
			ppm := float64(glass.dpi) / 25.4
			sc, img := drawScene(sceneSpec{
				widthMM: 100, heightMM: 150, lid: 250, sheet: 120, photoLines: true, offsetY: -20,
				dust: true, noise: 3, seed: 400, ppm: ppm, a3: glass.a3,
			})
			page := img.(*image.Gray)
			straighten, crop, sure := FindSheet(page, glass.dpi)
			if !sure {
				t.Fatal("the photo alone was not found")
			}
			checkCropGeometry(t, sc, straighten, crop)
			foot := sc.glassH - 12
			for _, c := range []struct {
				name string
				draw func(*image.Gray)
			}{
				{"a 1 of 2.0 mm", func(g *image.Gray) { drawDigit(g, ppm, '1', sc.cx, foot, 2.0, 40) }},
				{"a 7 of 2.0 mm", func(g *image.Gray) { drawDigit(g, ppm, '7', sc.cx, foot, 2.0, 40) }},
				{"a 4 of 2.5 mm", func(g *image.Gray) { drawDigit(g, ppm, '4', sc.glassW-15, foot, 2.5, 40) }},
				{"a gray 4 of 2.5 mm", func(g *image.Gray) { drawDigit(g, ppm, '4', 15, 15, 2.5, 130) }},
				{"a 1 close to the photo", func(g *image.Gray) { drawDigit(g, ppm, '1', sc.cx, sc.cy+75+4, 2.0, 40) }},
				{"a dotted line", func(g *image.Gray) { drawDots(g, ppm, 20, foot, 1.5, 60) }},
				{"a line of far dots", func(g *image.Gray) { drawDots(g, ppm, 20, foot, 3.5, 6) }},
			} {
				g := &image.Gray{Pix: slices.Clone(page.Pix), Stride: page.Stride, Rect: page.Rect}
				c.draw(g)
				if _, crop, sure := FindSheet(g, glass.dpi); sure {
					t.Errorf("%s: cut away with the crop %+v", c.name, crop)
				}
			}
		})
	}
}

// drawWhiteSheet draws a printed sheet whose shade is delta levels from that of
// a white lid, with a blank border of 5 mm or more.
func drawWhiteSheet(seed uint64, delta int, kind string, deg float64) (scene, *image.Gray) {
	rng := rand.New(rand.NewPCG(seed, 5))
	sizes := [][2]float64{{80, 200}, {100, 150}, {99, 210}, {148, 210}, {60, 90}}
	sz := sizes[rng.IntN(len(sizes))]
	sc, img := drawScene(sceneSpec{widthMM: sz[0], heightMM: sz[1], angle: deg, lid: 245, sheet: uint8(245 + delta), shadow: rng.IntN(3) > 0, noise: 2, dust: true, seed: seed})
	g := img.(*image.Gray)
	b := g.Bounds()
	rad := deg * math.Pi / 180
	c, sn := math.Cos(rad), math.Sin(rad)
	hw, hh := sz[0]/2, sz[1]/2
	for y := range b.Dy() {
		for x := range b.Dx() {
			dx, dy := (float64(x)+.5)/sc.ppm-sc.cx, (float64(y)+.5)/sc.ppm-sc.cy
			u, v := c*dx+sn*dy, -sn*dx+c*dy
			if math.Abs(u) > hw-5 || math.Abs(v) > hh-5 {
				continue
			}
			dark := false
			line := int(math.Floor((v + 500) / 4))
			text := math.Mod(v+500, 4) < 2 && int(math.Floor((u+500)/1.6)+float64(line))%4 != 0
			switch kind {
			case "dense":
				dark = math.Mod(v+500, 2.5) < 1.1 && math.Mod(u+500, 1.2) < 1.0
			case "text":
				dark = text
			case "picture": // a picture in the upper half, text below
				dark = v < -5 && math.Abs(u) < hw-12 || v > 5 && text
			case "frame": // a table with a frame
				dark = math.Abs(math.Abs(u)-(hw-6)) < .4 && math.Abs(v) < hh-20 || math.Abs(math.Abs(v)-(hh-20)) < .4 && math.Abs(u) < hw-6 || v > hh-12 && text
			case "faint":
				if text && rng.IntN(3) > 0 {
					g.Pix[y*g.Stride+x] -= 25
				}
			}
			if dark {
				g.Pix[y*g.Stride+x] = 40
			}
		}
	}
	return sc, g
}

// TestFindSheetLeavesPrintWhole: on a sheet as white as the lid only the print
// stands out, and it must not be taken for the sheet. When a sheet is found,
// nothing of it is cut away; when it differs enough from the lid, it is found.
func TestFindSheetLeavesPrintWhole(t *testing.T) {
	for _, kind := range []string{"text", "dense", "picture", "frame", "faint"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			clear, found := 0, 0
			for _, delta := range []int{0, 1, 2, 3, 5, -4} {
				for seed := range uint64(6) {
					deg := []float64{0, 0.4, -2, 5}[seed%4]
					sc, img := drawWhiteSheet(seed, delta, kind, deg)
					straighten, crop, sure := FindSheet(img, sceneDPI)
					if delta > 3 || delta < -3 {
						clear++
					}
					if !sure {
						if crop != (Rect{W: 1, H: 1}) || straighten != 0 {
							t.Errorf("%+d, seed %d: not sure, but %.2f %+v", delta, seed, straighten, crop)
						}
						continue
					}
					if delta > 3 || delta < -3 {
						found++
					}
					p := Page{Width: img.Rect.Dx(), Height: img.Rect.Dy(), Straighten: straighten}
					for _, corner := range sc.sheetCorners() {
						q := p.straightenPoint(corner, true)
						if cut := max((crop.X-q.X)*sc.glassW, (q.X-crop.X-crop.W)*sc.glassW,
							(crop.Y-q.Y)*sc.glassH, (q.Y-crop.Y-crop.H)*sc.glassH); cut > 0.5 {
							t.Errorf("%+d, seed %d: the crop cuts %.1f mm into the sheet", delta, seed, cut)
						}
					}
				}
			}
			if found < clear*3/4 {
				t.Errorf("found %d of %d sheets that differ from the lid", found, clear)
			}
		})
	}
}

// drawGlass draws what a flatbed of A3 sends at 150 dpi for a sheet put into the
// corner of the glass, 1 mm of which it does not see: a white lid, a black line
// along the top where no sheet covers the glass, and dirt on the glass. ink
// draws the sheet by the shade at a place on it in mm, or says that it is as
// white as the lid. Such a sheet shows by the thin line of shadow on its right.
func drawGlass(widthMM, heightMM, deg float64, ink func(u, v float64) (uint8, bool)) *image.Gray {
	const ppm = 150 / 25.4
	w, h := int(math.Round(295*ppm)), int(math.Round(430*ppm))
	g := image.NewGray(image.Rect(0, 0, w, h))
	rad := deg * math.Pi / 180
	c, sn := math.Cos(rad), math.Sin(rad)
	for y := range h {
		for x := range w {
			// The sheet turns about the corner of the glass.
			px, py := (float64(x)+.5)/ppm+1, (float64(y)+.5)/ppm+1
			u, v := c*px+sn*py, -sn*px+c*py
			shade := 255.0
			if u <= widthMM && v <= heightMM {
				if s, ok := ink(u, v); ok {
					shade = float64(s)
				}
			} else {
				if y < 4 {
					shade = 3 + 60*float64(y)
				}
				if d := u - widthMM; d < 0.25 && v < heightMM {
					shade -= 9
				}
			}
			g.Pix[y*g.Stride+x] = uint8(shade)
		}
	}
	dirt := func(xMM, yMM, wMM, hMM float64, by int) {
		for y := int(yMM * ppm); y < int((yMM+hMM)*ppm); y++ {
			for x := int(xMM * ppm); x < int((xMM+wMM)*ppm); x++ {
				g.Pix[y*g.Stride+x] = uint8(max(0, int(g.Pix[y*g.Stride+x])-by))
			}
		}
	}
	dirt(274, 33, 1, 0.4, 160)   // dust
	dirt(222, 249, 1.4, 1.1, 90) // a crumb
	dirt(290, 420, 0.8, 0.8, 100)
	for i := range 28 { // a hair, faint and long
		dirt(244+float64(i)*0.05, 400+float64(i)*0.5, 0.35, 0.5, 18)
	}
	return g
}

func white(_, _ float64) (uint8, bool) { return 0, false }

// TestFindSheetInTheCorner: a sheet in the corner of the glass is found although
// the scanner draws a black line along the top and the glass is not clean.
func TestFindSheetInTheCorner(t *testing.T) {
	text := func(w, h float64) func(u, v float64) (uint8, bool) {
		return func(u, v float64) (uint8, bool) {
			on := u > 12 && u < w-12 && v > 15 && v < h-30 && math.Mod(v, 5) < 2 && math.Mod(u, 1.6) < 1
			return 40, on
		}
	}
	for _, c := range []struct {
		name string
		w, h float64
		deg  float64
		ink  func(u, v float64) (uint8, bool)
	}{
		{"a photo", 101, 151, 0, func(u, v float64) (uint8, bool) { return uint8(40 + int(u+v)%60), true }},
		{"a card", 149, 149, 0, func(u, v float64) (uint8, bool) { return 110, true }},
		{"a white A4", 210, 297, 0, white},
		{"a turned white A4", 210, 297, -0.4, white},
		{"a letter", 210, 297, 0, text(210, 297)},
		{"a turned letter", 210, 297, -0.5, text(210, 297)},
		{"a receipt", 80, 190, 0, text(80, 190)},
		{"a white card with a dark end", 99, 208, 0, func(u, v float64) (uint8, bool) { return 40, v > 145 }},
		{"a white card with a dark start", 99, 208, 0, func(u, v float64) (uint8, bool) { return 40, v < 64 }},
		{"a form with a line down its middle", 210, 297, 0, func(u, v float64) (uint8, bool) {
			row := u > 15 && u < 195 && v > 20 && v < 250 && math.Mod(v, 8) < 2 && math.Mod(u, 2) < 1.2
			return 90, row && math.Abs(u-103) > 4 || math.Abs(u-103) < 0.2 && v < 110
		}},
		{"a strip with a white rim", 99, 210, 0, func(u, v float64) (uint8, bool) {
			return 200, u > 3 && u < 95 && v > 2 && v < 206 && !(u > 13 && u < 85 && v > 12 && v < 196)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			straighten, crop, sure := FindSheet(drawGlass(c.w, c.h, c.deg, c.ink), 150)
			if !sure {
				t.Fatal("the sheet was not found")
			}
			approx(t, "straighten", straighten, -c.deg, 0.1)
			approx(t, "left", crop.X*295, 0, 0.7)
			approx(t, "top", crop.Y*430, 0, 0.7)
			// The sheet turns about the corner and the picture about its middle,
			// which moves a turned sheet by a few millimeters.
			tol := 1.2 + 4*math.Abs(c.deg)
			approx(t, "right", (crop.X+crop.W)*295, c.w-1, tol)
			approx(t, "bottom", (crop.Y+crop.H)*430, c.h-1, tol+0.8)
		})
	}
}

// TestFindSheetKeepsWhatLiesBeside: the line of shadow does not cut print away,
// and a streak down the whole scan is no edge.
func TestFindSheetKeepsWhatLiesBeside(t *testing.T) {
	const ppm = 150 / 25.4
	full := Rect{W: 1, H: 1}
	img := drawGlass(99, 210, 0, white)
	drawDigit(img, ppm, '7', 180, 300, 2.5, 40)
	if _, crop, sure := FindSheet(img, 150); sure || crop != full {
		t.Errorf("a digit beside the sheet was cut away: %+v", crop)
	}
	img = drawGlass(0, 0, 0, white)
	for y := range img.Rect.Dy() {
		img.Pix[y*img.Stride+900] = 235
	}
	if _, crop, sure := FindSheet(img, 150); sure || crop != full {
		t.Errorf("a streak was taken for an edge: %+v", crop)
	}
	if _, crop, sure := FindSheet(drawGlass(0, 0, 0, white), 150); sure || crop != full {
		t.Errorf("an empty glass was cropped: %+v", crop)
	}
}
