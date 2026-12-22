// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"image"
	"math"
)

const (
	// shadowBandMM is the height of the pieces in which the scan is searched for
	// the line of shadow, and shadowStepMM how exactly the line is placed.
	shadowBandMM, shadowStepMM = 2.0, 0.15
	// shadowLift is how much darker than the white on both of its sides the line
	// is at least, and shadowWhite the shade from which that is white.
	shadowLift, shadowWhite = 1.6, 236.0
	// shadowStep is how much darker print is that runs to the edge of the sheet.
	shadowStep = 6.0
	// shadowStart is the number of pieces at the start of the line that show it.
	shadowStart = 10
	// shadowMaxTilt is the steepest line that is looked for, in degrees.
	shadowMaxTilt = 1.5
	// shadowMinMM is the shortest line that is taken for the edge of a sheet, and
	// shadowTopMM how far from the top of the glass it begins at most.
	shadowMinMM, shadowTopMM = 40.0, 6.0
)

// shadowScan holds what a scan shows of the thin line of shadow that a white
// sheet throws on a white lid along its right side. It is all that shows of such
// a sheet when it lies in the corner of the glass. The line runs from the top of
// the glass to the foot of the sheet.
type shadowScan struct {
	shade      func(x, y int) (float64, bool)
	w, h, band int
	near, far  int
	mmPerPx    float64
	hits       [][]int  // per band, the columns darker than the white on both sides
	open       [][]bool // per band, whether both sides of a column are white
	step       [][]bool // per band, whether print ends there and white begins
}

func newShadowScan(img image.Image, mmPerPx float64) (*shadowScan, bool) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	band := max(1, int(math.Round(shadowBandMM/mmPerPx)))
	bands := h / band
	if bands < 10 || w < 50 {
		return nil, false
	}
	s := &shadowScan{
		shade: shadeOf(img), w: w, h: h, band: band, mmPerPx: mmPerPx,
		near: max(1, int(math.Ceil(0.35/mmPerPx))), far: max(2, int(math.Ceil(0.8/mmPerPx))),
		hits: make([][]int, bands), open: make([][]bool, bands), step: make([][]bool, bands),
	}
	mean, sum := make([]float64, w), make([]float64, w+1)
	every := max(1, band/12)
	for k := range bands {
		clear(mean)
		n := 0
		for y := k * band; y < (k+1)*band; y += every {
			for x := range w {
				v, _ := s.shade(x, y)
				mean[x] += v
			}
			n++
		}
		for x := range mean {
			mean[x] /= float64(n)
			sum[x+1] = sum[x] + mean[x]
		}
		s.open[k], s.step[k] = make([]bool, w), make([]bool, w)
		avg := func(lo, hi int) float64 { return (sum[hi] - sum[lo]) / float64(hi-lo) }
		for x := s.far; x < w-s.far; x++ {
			left, right := avg(x-s.far, x-s.near+1), avg(x+s.near, x+s.far+1)
			if right < shadowWhite {
				continue
			}
			s.step[k][x] = right-left > shadowStep
			if left < shadowWhite {
				continue
			}
			s.open[k][x] = true
			if math.Min(left, right)-mean[x] > shadowLift {
				s.hits[k] = append(s.hits[k], x)
			}
		}
	}
	return s, true
}

// edge returns the longest line of shadow right of the column from: x = at +
// slope*y in pixels, down to end.
func (s *shadowScan) edge(from float64) (at, slope, end float64, ok bool) {
	// Every hit votes for the lines through it.
	band := float64(s.band)
	bin := max(1, shadowStepMM/s.mmPerPx)
	maxSlope := math.Tan(shadowMaxTilt * math.Pi / 180)
	slopes := 2*int(math.Ceil(maxSlope*float64(s.h)/(2*bin))) + 1
	pad := int(maxSlope*float64(s.h)/bin) + 2
	width := int(float64(s.w)/bin) + 2*pad + 2
	votes, last := make([]int32, width), make([]int32, width)
	best, bestAt, bestSlope, bestEnd := 0, 0.0, 0.0, 0
	for i := range slopes {
		m := maxSlope * (2*float64(i)/float64(slopes-1) - 1)
		clear(votes)
		clear(last)
		for k, xs := range s.hits {
			shift := m * (float64(k) + 0.5) * band
			for _, x := range xs {
				if float64(x) <= from {
					continue
				}
				// Two hits of a band in one bin are one vote.
				if i := int((float64(x)-shift)/bin) + pad; last[i] != int32(k+1) {
					last[i] = int32(k + 1)
					votes[i]++
				}
			}
		}
		for i, v := range votes {
			if float64(v)*shadowBandMM < shadowMinMM/2 {
				continue
			}
			x0 := (float64(i-pad) + 0.5) * bin
			if n, foot := s.follow(x0, m, bin); n > best {
				best, bestAt, bestSlope, bestEnd = n, x0, m, foot
			}
		}
	}
	// A line down the whole scan is a streak of dirt, not the edge of a sheet.
	if float64(bestEnd)*shadowBandMM < shadowMinMM || bestEnd >= len(s.hits)-1 {
		return 0, 0, 0, false
	}

	// The exact place is that of the hits along the line, the exact foot that of
	// the last row that is darker than the white beside it.
	var xs, ys []float64
	for k := range bestEnd {
		y := (float64(k) + 0.5) * band
		for _, x := range s.hits[k] {
			if math.Abs(float64(x)-bestAt-bestSlope*y) <= 1.5*bin {
				xs, ys = append(xs, y), append(ys, float64(x))
			}
		}
	}
	a, c, _, fits := robustLine(xs, ys)
	if !fits {
		return 0, 0, 0, false
	}
	foot := bestEnd * s.band
	for y, miss := (bestEnd-1)*s.band, 0; y < min(s.h, (bestEnd+1)*s.band); y++ {
		x := int(math.Round(c + a*float64(y)))
		v, _ := s.shade(x, y)
		l, _ := s.shade(x-s.far, y)
		r, on := s.shade(x+s.far, y)
		if on && (math.Min(l, r)-v > shadowLift || r-l > shadowStep) {
			foot, miss = y+1, 0
		} else if miss++; float64(miss)*s.mmPerPx > 1 {
			break
		}
	}
	return c, a, float64(foot), true
}

// follow walks down a line and returns in how many bands it shows and the band
// behind its last one. It gives up where the line is gone.
func (s *shadowScan) follow(at, slope, tol float64) (n, end int) {
	seen, miss, first, early := 0, 0, 0, 0
	for k := range s.hits {
		x := at + slope*(float64(k)+0.5)*float64(s.band)
		i := int(math.Round(x))
		if i < 0 || i >= s.w {
			break
		}
		found := s.step[k][i]
		for _, hit := range s.hits[k] {
			found = found || math.Abs(float64(hit)-x) <= tol+0.5
		}
		switch {
		case found:
			if n == 0 {
				first = k
			}
			n, miss = n+1, 0
			seen, end = seen+1, k+1
			if k < first+shadowStart {
				early++
			}
		case !s.open[k][i]:
			// Print at the very edge hides the line.
		case n > 0:
			seen++
			miss++
		}
		if miss > 4 {
			break
		}
	}
	// Noise makes lines as well, but none that shows from its very start.
	if float64(n) < 0.6*float64(seen-miss) || early < shadowStart*7/10 {
		return 0, 0
	}
	if float64(first)*shadowBandMM > shadowTopMM {
		// A flat sheet throws no shadow for a part of its side. Of one line alone
		// only the most common sheet is told, A4 in the corner of the glass, which
		// hides up to a millimeter of it.
		foot := float64(end * s.band)
		right := (at + slope*foot) * s.mmPerPx
		if foot *= s.mmPerPx; float64(n)*shadowBandMM > 120 && right > 208 && right < 211 && foot > 293 && foot < 300 {
			return n, end
		}
		return 0, 0
	}
	return n, end
}

// whiteSheet returns the crop of a white sheet in the corner of a white glass,
// from the line of shadow on its right, and the column of that line. The sheet
// begins at the borders of the glass, so nothing but its lower right corner is
// cut free. Lines up to the column from are left out.
func (s *shadowScan) whiteSheet(from float64) (phi float64, crop Rect, at float64, ok bool) {
	at, slope, end, ok := s.edge(from)
	if !ok {
		return 0, Rect{}, 0, false
	}
	w, h := float64(s.w), float64(s.h)
	phi = -math.Atan(slope) * 180 / math.Pi
	if math.Abs(phi) < 0.05 {
		phi = 0
	}
	rad := phi * math.Pi / 180
	cos, sin := math.Cos(rad), math.Sin(rad)
	// Where a point lies once the picture is turned straight about its middle.
	turn := func(x, y float64) (float64, float64) {
		x, y = x-w/2, y-h/2
		return cos*x + sin*y + w/2, -sin*x + cos*y + h/2
	}
	xt, _ := turn(at, 0)
	xe, ye := turn(at+slope*end, end)
	right := math.Max(xt, xe) - 0.1/s.mmPerPx // without the line itself
	if !(right > 0.02*w && ye > 0.02*h) {
		return 0, Rect{}, 0, false
	}
	return phi, Rect{W: math.Min(1, right/w), H: math.Min(1, ye/h)}, at, true
}
