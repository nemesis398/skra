// SPDX-License-Identifier: AGPL-3.0-or-later

package labels

import (
	"bufio"
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMatrixKnown checks the encoder against known ECC 200 symbols, including
// the ISO example and the two label texts.
func TestMatrixKnown(t *testing.T) {
	tests := []struct {
		text string
		want []string
	}{
		{"123456", []string{
			"#.#.#.#.#.",
			"##..#.##.#",
			"##.....#..",
			"##...###.#",
			"##....#...",
			"#.....####",
			"###.##....",
			"####.##..#",
			"#..###.#..",
			"##########",
		}},
		{"ASN00001", []string{
			"#.#.#.#.#.#.#.",
			"#.####....####",
			"#.#.#..#......",
			"##.......#.#.#",
			"#....#...##...",
			"#.##..#.###..#",
			"#..#...#......",
			"#....#....#.##",
			"#.##..####....",
			"#......#..#.##",
			"#......#.##.#.",
			"###.##..#.##.#",
			"#..#..#..##...",
			"##############",
		}},
		{"ASN12345", []string{
			"#.#.#.#.#.#.#.",
			"#.####..######",
			"#.#.#.##..#...",
			"##..#........#",
			"#...#...##.#..",
			"#.##.#####..##",
			"#.##..#...#...",
			"#....##.##..##",
			"#.#..#..#.#...",
			"#...#..##...##",
			"#....#.#.#.##.",
			"###...#.#....#",
			"#..#.#...##...",
			"##############",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			got, err := Matrix(tt.text)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %d rows, want %d", len(got), len(tt.want))
			}
			for y, row := range got {
				if len(row) != len(tt.want[y]) {
					t.Fatalf("row %d: got %d columns, want %d", y, len(row), len(tt.want[y]))
				}
				for x, black := range row {
					want := tt.want[y][x] == '#'
					if black != want {
						t.Errorf("module (%d, %d) = %v, want %v", x, y, black, want)
					}
				}
			}
		})
	}
}

// TestSheetReads writes a whole sheet, draws it at 600 dpi, lets its ink run
// by 0.08 mm as on an inkjet print, shrinks it to the 250 dpi that Paperless
// reads at, and asks ZXingReader to read every label.
func TestSheetReads(t *testing.T) {
	zxing, err := exec.LookPath("ZXingReader")
	if err != nil {
		t.Skip("ZXingReader is not installed")
	}
	pdftoppm, err := exec.LookPath("pdftoppm")
	if err != nil {
		t.Skip("pdftoppm is not installed")
	}

	var pdf bytes.Buffer
	if err := Sheet(&pdf, 1); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pdfPath := filepath.Join(dir, "sheet.pdf")
	if err := os.WriteFile(pdfPath, pdf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	prefix := filepath.Join(dir, "sheet600")
	cmd := exec.Command(pdftoppm, "-r", "600", "-png", "-singlefile", pdfPath, prefix)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pdftoppm: %v\n%s", err, out)
	}
	big, err := os.ReadFile(prefix + ".png")
	if err != nil {
		t.Fatal(err)
	}
	src, err := png.Decode(bytes.NewReader(big))
	if err != nil {
		t.Fatal(err)
	}
	gray := image.NewGray(src.Bounds())
	draw.Draw(gray, gray.Bounds(), src, src.Bounds().Min, draw.Src)
	smallPath := filepath.Join(dir, "sheet250.png")
	if err := writePNG(smallPath, shrink(spread(gray, 2), 250, 600)); err != nil {
		t.Fatal(err)
	}

	out, err := exec.Command(zxing, "-1", "-formats", "DataMatrix", smallPath).CombinedOutput()
	if err != nil {
		t.Fatalf("ZXingReader: %v\n%s", err, out)
	}
	got := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		// The -1 mode prints the file name, format and quoted content on one line.
		const prefix = `Data Matrix "`
		i := strings.LastIndex(line, prefix)
		if i < 0 {
			if strings.HasSuffix(line, " None") {
				continue
			}
			t.Fatalf("unexpected ZXingReader line: %q", line)
		}
		got[strings.TrimSuffix(line[i+len(prefix):], `"`)] = true
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 189 {
		t.Errorf("read %d labels, want 189", len(got))
	}
	for n := 1; n <= 189; n++ {
		text := "ASN" + fiveDigits(n)
		if !got[text] {
			t.Errorf("label %s was not read", text)
		}
	}
}

func fiveDigits(n int) string {
	b := []byte("00000")
	for i := 4; i >= 0; i-- {
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b)
}

// spread returns src with everything dark grown by r pixels on each side.
func spread(src *image.Gray, r int) *image.Gray {
	b := src.Bounds()
	dst := image.NewGray(b)
	copy(dst.Pix, src.Pix)
	for dy := -r; dy <= r; dy++ {
		for dx := -r; dx <= r; dx++ {
			if dx*dx+dy*dy > r*r {
				continue
			}
			for y := r; y < b.Dy()-r; y++ {
				from, to := src.Pix[(y+dy)*src.Stride:], dst.Pix[y*dst.Stride:]
				for x := r; x < b.Dx()-r; x++ {
					to[x] = min(to[x], from[x+dx])
				}
			}
		}
	}
	return dst
}

// shrink returns src drawn at the smaller resolution, averaging the source
// pixels that fall into each target pixel.
func shrink(src image.Image, toDPI, fromDPI int) image.Image {
	b := src.Bounds()
	w := (b.Dx()*toDPI + fromDPI/2) / fromDPI
	h := (b.Dy()*toDPI + fromDPI/2) / fromDPI
	dst := image.NewGray(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		y0 := float64(y) * float64(fromDPI) / float64(toDPI)
		y1 := float64(y+1) * float64(fromDPI) / float64(toDPI)
		for x := 0; x < w; x++ {
			x0 := float64(x) * float64(fromDPI) / float64(toDPI)
			x1 := float64(x+1) * float64(fromDPI) / float64(toDPI)
			var sum, area float64
			for sy := int(y0); sy < int(y1+0.999); sy++ {
				if sy >= b.Dy() {
					break
				}
				top := float64(sy)
				if y0 > top {
					top = y0
				}
				bottom := float64(sy + 1)
				if y1 < bottom {
					bottom = y1
				}
				for sx := int(x0); sx < int(x1+0.999); sx++ {
					if sx >= b.Dx() {
						break
					}
					left := float64(sx)
					if x0 > left {
						left = x0
					}
					right := float64(sx + 1)
					if x1 < right {
						right = x1
					}
					a := (bottom - top) * (right - left)
					if a <= 0 {
						continue
					}
					g := color.GrayModel.Convert(src.At(b.Min.X+sx, b.Min.Y+sy)).(color.Gray)
					sum += float64(g.Y) * a
					area += a
				}
			}
			if area > 0 {
				dst.SetGray(x, y, color.Gray{Y: uint8(sum/area + 0.5)})
			}
		}
	}
	return dst
}

func writePNG(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := png.Encode(f, img); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
