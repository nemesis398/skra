// SPDX-License-Identifier: AGPL-3.0-or-later

package fakescanner_test

import (
	"image"
	"math"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nemesis398/skra/internal/escl/fakescanner"
)

// pixelAt returns the gray value of the pixel containing x, y in pixels.
func pixelAt(img image.Image, x, y int) int {
	r, _, _, _ := img.At(x, y).RGBA()
	return int(r >> 8)
}

// patchMean averages a 3 by 3 patch around x, y.
func patchMean(img image.Image, x, y int) float64 {
	b := img.Bounds()
	sum := 0
	n := 0
	for dy := -1; dy <= 1; dy++ {
		for dx := -1; dx <= 1; dx++ {
			px, py := x+dx, y+dy
			if px < b.Min.X || px >= b.Max.X || py < b.Min.Y || py >= b.Max.Y {
				continue
			}
			sum += pixelAt(img, px, py)
			n++
		}
	}
	return float64(sum) / float64(n)
}

// TestSheetOptionDrawsSheet checks that Options.Sheet lays a white sheet of
// the requested size and angle on a lid of the requested shade, with a soft
// shadow, noise and dust.
func TestSheetOptionDrawsSheet(t *testing.T) {
	sheet := &fakescanner.Sheet{Width: 80, Height: 200, Angle: 10, Lid: 60}
	s := fakescanner.New(fakescanner.Options{Sheet: sheet})
	srv := httptest.NewServer(s)
	defer srv.Close()

	body := strings.Replace(settings("Platen", false), "<scan:XResolution>300<", "<scan:XResolution>100<", 1)
	body = strings.Replace(body, "<scan:YResolution>300<", "<scan:YResolution>100<", 1)
	resp := post(t, srv, body)
	if resp.StatusCode != 201 {
		t.Fatalf("POST status = %d, want 201", resp.StatusCode)
	}
	status, img := nextPage(t, srv, resp.Header.Get("Location"))
	if status != 200 {
		t.Fatalf("NextDocument status = %d", status)
	}

	b := img.Bounds()
	const ppm = 100.0 / 25.4
	cx, cy := float64(b.Dx())/2, float64(b.Dy())/2
	rad := 10 * math.Pi / 180
	c, sn := math.Cos(rad), math.Sin(rad)
	// screenPixel maps a point in the sheet's own coordinates, in mm, to a
	// pixel of the scan.
	screenPixel := func(u, v float64) (int, int) {
		dx := c*u - sn*v
		dy := sn*u + c*v
		return int(cx + dx*ppm), int(cy + dy*ppm)
	}

	// Two points well inside the sheet, one of which would be outside a sheet
	// drawn without the angle.
	for _, uv := range [][2]float64{{20, 60}, {38, 98}, {-38, -98}} {
		x, y := screenPixel(uv[0], uv[1])
		if m := patchMean(img, x, y); m < 245 {
			t.Errorf("inside the sheet at local %v, pixel %d,%d has mean %.1f, want white", uv, x, y, m)
		}
	}
	// A point 20 mm to the right of the sheet is on the bare lid.
	x, y := screenPixel(60, 0)
	lidMean := patchMean(img, x, y)
	if lidMean < 50 || lidMean > 70 {
		t.Errorf("lid mean = %.1f, want about 60", lidMean)
	}
	// The soft shadow just right of the sheet is darker than the far lid.
	xs, ys := screenPixel(40.7, 0)
	shadowMean := patchMean(img, xs, ys)
	if shadowMean >= lidMean-1 {
		t.Errorf("shadow mean = %.1f, want darker than the far lid %.1f", shadowMean, lidMean)
	}
	// Sensor noise makes the lid patch vary.
	differs := false
	base := pixelAt(img, x, y)
	for dy := -2; dy <= 2 && !differs; dy++ {
		for dx := -2; dx <= 2; dx++ {
			if pixelAt(img, x+dx, y+dy) != base {
				differs = true
				break
			}
		}
	}
	if !differs {
		t.Error("the lid patch is flat, want sensor noise")
	}
	// Dust leaves dark specks somewhere on the picture.
	dust := 0
	for py := b.Min.Y; py < b.Max.Y; py++ {
		for px := b.Min.X; px < b.Max.X; px++ {
			if pixelAt(img, px, py) < 25 {
				dust++
			}
		}
	}
	if dust == 0 {
		t.Error("no dark dust specks were drawn")
	}
}
