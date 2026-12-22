// SPDX-License-Identifier: AGPL-3.0-or-later

package helper_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/helper"
)

// need skips a test when a program it drives is not installed, and names the
// program so a skip says why.
func need(t *testing.T, program string) {
	t.Helper()
	if _, err := exec.LookPath(program); err != nil {
		t.Skipf("%s is not installed; skipping", program)
	}
}

// pdfTextPage builds the content stream of one page with lines of text in
// Helvetica.
func pdfTextPage(lines []string, size int) string {
	var b strings.Builder
	for i, line := range lines {
		y := 700 - i*80
		fmt.Fprintf(&b, "BT /F1 %d Tf 72 %d Td (%s) Tj ET\n", size, y, line)
	}
	return b.String()
}

// writePDF writes a small PDF with one page per content stream and returns
// its path.
func writePDF(t *testing.T, pages []string) string {
	t.Helper()
	return writePDFSized(t, 612, 792, pages)
}

// writePDFSized is writePDF for pages of another size, in points.
func writePDFSized(t *testing.T, width, height int, pages []string) string {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	var offsets []int
	obj := func(s string) {
		offsets = append(offsets, b.Len())
		b.WriteString(s)
	}
	obj("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	kids := make([]string, len(pages))
	for i := range pages {
		kids[i] = fmt.Sprintf("%d 0 R", 4+2*i)
	}
	obj(fmt.Sprintf("2 0 obj\n<< /Type /Pages /Kids [%s] /Count %d >>\nendobj\n",
		strings.Join(kids, " "), len(pages)))
	obj("3 0 obj\n<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>\nendobj\n")
	for i, content := range pages {
		pageID := 4 + 2*i
		contentID := pageID + 1
		obj(fmt.Sprintf("%d 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %d %d] "+
			"/Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>\nendobj\n", pageID, width, height, contentID))
		obj(fmt.Sprintf("%d 0 obj\n<< /Length %d >>\nstream\n%sendstream\nendobj\n", contentID, len(content), content))
	}
	xref := b.Len()
	n := len(offsets) + 1
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", n)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", n, xref)
	path := filepath.Join(t.TempDir(), "page.pdf")
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// renderPDF makes a JPEG of the first page of pdf with pdftoppm, independently
// of the package under test.
func renderPDF(t *testing.T, pdf string, dpi int) string {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "page")
	cmd := exec.Command("pdftoppm", "-f", "1", "-l", "1", "-r", strconv.Itoa(dpi),
		"-cropbox", "-jpeg", "-singlefile", pdf, out)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pdftoppm: %v: %s", err, b)
	}
	return out + ".jpg"
}

func decodeJPEG(t *testing.T, path string) image.Image {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := jpeg.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func writeJPEG(t *testing.T, img image.Image, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 95}); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// rotateCW turns a picture clockwise by deg, which is 0, 90, 180 or 270.
func rotateCW(src image.Image, deg int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	switch deg {
	case 0:
		return src
	case 90:
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(h-1-y, x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 180:
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(w-1-x, h-1-y, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 270:
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(y, w-1-x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	}
	panic("bad turn")
}

func TestWordsFindsTextAndPlace(t *testing.T) {
	need(t, "tesseract")
	need(t, "pdftoppm")
	set := helper.Find()
	pdf := writePDF(t, []string{pdfTextPage([]string{"Hello World", "Second line here"}, 44)})
	pic := renderPDF(t, pdf, 150)
	words, err := set.Words(context.Background(), pic, 150)
	if err != nil {
		t.Fatalf("Words: %v", err)
	}
	byText := make(map[string]helper.Word)
	for _, w := range words {
		byText[strings.TrimSpace(w.Text)] = w
	}
	hello, ok := byText["Hello"]
	if !ok {
		t.Fatalf("Words found no Hello in %v", words)
	}
	world, ok := byText["World"]
	if !ok {
		t.Fatalf("Words found no World in %v", words)
	}
	second, ok := byText["Second"]
	if !ok {
		t.Fatalf("Words found no Second in %v", words)
	}
	if hello.Conf < 30 || hello.Conf > 100 {
		t.Errorf("Hello confidence is %v, want 30 to 100", hello.Conf)
	}
	bounds := decodeJPEG(t, pic).Bounds()
	if hello.Box.Dx() <= 0 || hello.Box.Dy() <= 0 || !hello.Box.In(bounds) {
		t.Errorf("Hello box %v is not inside the picture %v", hello.Box, bounds)
	}
	if world.Line != hello.Line {
		t.Errorf("World is on line %d, Hello on line %d, want the same line", world.Line, hello.Line)
	}
	if world.Box.Min.X <= hello.Box.Min.X {
		t.Errorf("World box %v is not right of Hello box %v", world.Box, hello.Box)
	}
	if second.Line <= hello.Line {
		t.Errorf("Second is on line %d, Hello on line %d, want a later line", second.Line, hello.Line)
	}
	if second.Box.Min.Y <= hello.Box.Min.Y {
		t.Errorf("Second box %v is not below Hello box %v", second.Box, hello.Box)
	}
}

func TestUprightFindsEachTurn(t *testing.T) {
	need(t, "tesseract")
	need(t, "pdftoppm")
	set := helper.Find()
	pdf := writePDF(t, []string{pdfTextPage([]string{
		"The quick brown fox jumps over the lazy dog",
		"Pack my box with five dozen liquor jugs",
		"How vexingly quick daft zebras jump",
		"Sphinx of black quartz judge my vow",
		"The five boxing wizards jump quickly",
	}, 28)})
	base := renderPDF(t, pdf, 150)
	baseImg := decodeJPEG(t, base)
	cases := []struct {
		turned int
		want   int
	}{
		{0, 0},
		{90, 270},
		{180, 180},
		{270, 90},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("turned%d", c.turned), func(t *testing.T) {
			pic := base
			if c.turned != 0 {
				pic = writeJPEG(t, rotateCW(baseImg, c.turned), fmt.Sprintf("turn%d.jpg", c.turned))
			}
			turn, sure, err := set.Upright(context.Background(), pic)
			if err != nil {
				t.Fatalf("Upright: %v", err)
			}
			if !sure {
				t.Errorf("Upright is not sure for a page turned %d", c.turned)
			}
			if turn != c.want {
				t.Errorf("Upright = %d for a page turned %d, want %d", turn, c.turned, c.want)
			}
		})
	}
	t.Run("no text", func(t *testing.T) {
		blank := image.NewRGBA(image.Rect(0, 0, 600, 800))
		for y := 0; y < 800; y++ {
			for x := 0; x < 600; x++ {
				blank.Set(x, y, color.White)
			}
		}
		pic := writeJPEG(t, blank, "blank.jpg")
		turn, sure, err := set.Upright(context.Background(), pic)
		if err != nil || turn != 0 || sure {
			t.Fatalf("Upright on blank = %d, %v, %v; want 0, false, nil", turn, sure, err)
		}
	})
}

func writeBarcode(t *testing.T, dir, format, text, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	cmd := exec.Command("ZXingWriter", "-scale", "4", format, text, path)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ZXingWriter %s: %v: %s", format, err, b)
	}
	return path
}

func TestCodesFindsSeveralAndBroken(t *testing.T) {
	need(t, "ZXingReader")
	need(t, "ZXingWriter")
	set := helper.Find()
	dir := t.TempDir()
	qr := writeBarcode(t, dir, "QRCode", "hello code", "qr.png")
	one := writeBarcode(t, dir, "Code128", "ABC-123", "one.png")
	qrImg := decodeImage(t, qr)
	oneImg := decodeImage(t, one)
	gap := 40
	w := qrImg.Bounds().Dx() + gap + oneImg.Bounds().Dx()
	h := max(qrImg.Bounds().Dy(), oneImg.Bounds().Dy())
	both := image.NewRGBA(image.Rect(0, 0, w, h))
	drawWhite(both)
	drawAt(both, image.Pt(0, 0), qrImg)
	offset := qrImg.Bounds().Dx() + gap
	drawAt(both, image.Pt(offset, 0), oneImg)
	bothPath := filepath.Join(dir, "both.png")
	writePNG(t, bothPath, both)

	codes, err := set.Codes(context.Background(), bothPath)
	if err != nil {
		t.Fatalf("Codes: %v", err)
	}
	if len(codes) != 2 {
		t.Fatalf("Codes found %d codes, want 2: %v", len(codes), codes)
	}
	byText := make(map[string]helper.Code)
	for _, c := range codes {
		byText[c.Text] = c
	}
	qc, ok := byText["hello code"]
	if !ok {
		t.Fatalf("Codes found no QR text in %v", codes)
	}
	if qc.Format == "" || qc.Broken {
		t.Errorf("QR code = %+v, want a format and not broken", qc)
	}
	if !qc.Box.Overlaps(image.Rect(0, 0, qrImg.Bounds().Dx(), h)) {
		t.Errorf("QR box %v is away from its place", qc.Box)
	}
	cc, ok := byText["ABC-123"]
	if !ok {
		t.Fatalf("Codes found no Code 128 text in %v", codes)
	}
	if cc.Format == "" || cc.Broken {
		t.Errorf("Code 128 = %+v, want a format and not broken", cc)
	}
	if !cc.Box.Overlaps(image.Rect(offset, 0, w, h)) {
		t.Errorf("Code 128 box %v is away from its place", cc.Box)
	}

	// An EAN-13 whose checksum no longer matches is seen but not readable;
	// ZXingReader reports it only because the call asks for errors.
	ean := writeBarcode(t, dir, "EAN-13", "5901234123457", "ean.png")
	brokenPath := breakEANChecksum(t, ean, filepath.Join(dir, "eanbroken.png"))
	broken, err := set.Codes(context.Background(), brokenPath)
	if err != nil {
		t.Fatalf("Codes on broken EAN: %v", err)
	}
	if len(broken) != 1 {
		t.Fatalf("Codes found %d codes for a broken EAN, want 1: %v", len(broken), broken)
	}
	if !broken[0].Broken {
		t.Errorf("broken EAN = %+v, want Broken", broken[0])
	}
	if broken[0].Format != "EAN-13" {
		t.Errorf("broken EAN format = %q, want EAN-13", broken[0].Format)
	}

	blank := image.NewRGBA(image.Rect(0, 0, 200, 200))
	drawWhite(blank)
	blankPath := filepath.Join(dir, "blank.png")
	writePNG(t, blankPath, blank)
	none, err := set.Codes(context.Background(), blankPath)
	if err != nil || len(none) != 0 {
		t.Fatalf("Codes on blank = %v, %v; want none and no error", none, err)
	}
}

func decodeImage(t *testing.T, path string) image.Image {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func drawWhite(dst *image.RGBA) {
	for y := dst.Rect.Min.Y; y < dst.Rect.Max.Y; y++ {
		for x := dst.Rect.Min.X; x < dst.Rect.Max.X; x++ {
			dst.Set(x, y, color.White)
		}
	}
}

func drawAt(dst *image.RGBA, at image.Point, src image.Image) {
	b := src.Bounds()
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			dst.Set(at.X+x, at.Y+y, src.At(b.Min.X+x, b.Min.Y+y))
		}
	}
}

func writePNG(t *testing.T, path string, img image.Image) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// breakEANChecksum changes the first digit right of the middle guard of an
// EAN-13 picture from 1 to 2 while keeping its bars valid, so the scanner
// sees a symbol whose check digit is wrong.
func breakEANChecksum(t *testing.T, srcPath, dstPath string) string {
	t.Helper()
	src := decodeImage(t, srcPath)
	b := src.Bounds()
	minX, maxX := b.Max.X, b.Min.X
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, _, _, _ := src.At(x, y).RGBA()
			if r < 0x8000 {
				if x < minX {
					minX = x
				}
				if x > maxX {
					maxX = x
				}
			}
		}
	}
	module := (maxX - minX + 1) / 95
	dst := image.NewRGBA(b)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			dst.Set(x, y, src.At(x, y))
		}
	}
	const rightDigit2 = "1101100" // the R-code of 2
	start := minX + 50*module
	for i, bit := range rightDigit2 {
		c := color.White
		if bit == '1' {
			c = color.Black
		}
		for x := start + i*module; x < start+(i+1)*module; x++ {
			for y := b.Min.Y; y < b.Max.Y; y++ {
				dst.Set(x, y, c)
			}
		}
	}
	writePNG(t, dstPath, dst)
	return dstPath
}

func TestDrawPDF(t *testing.T) {
	need(t, "pdftoppm")
	need(t, "pdfinfo")
	set := helper.Find()
	pdf := writePDF(t, []string{
		pdfTextPage([]string{"Page one"}, 36),
		pdfTextPage([]string{"Page two"}, 36),
	})
	pages, err := set.PDFPages(context.Background(), pdf)
	if err != nil {
		t.Fatalf("PDFPages: %v", err)
	}
	if pages != 2 {
		t.Fatalf("PDFPages = %d, want 2", pages)
	}
	var shown [2][]byte
	for page := 1; page <= 2; page++ {
		rc, err := set.DrawPDF(context.Background(), pdf, page, 100)
		if err != nil {
			t.Fatalf("DrawPDF page %d: %v", page, err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("reading page %d: %v", page, err)
		}
		img, format, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("page %d is not a picture: %v", page, err)
		}
		if format != "jpeg" {
			t.Errorf("page %d format = %q, want jpeg", page, format)
		}
		if img.Bounds().Dx() < 700 || img.Bounds().Dx() > 1000 {
			t.Errorf("page %d width = %d at 100 dpi, want about 850", page, img.Bounds().Dx())
		}
		shown[page-1] = data
	}
	if bytes.Equal(shown[0], shown[1]) {
		t.Errorf("page 1 and page 2 draw the same way")
	}

	rc, err := set.DrawPDFExact(context.Background(), pdf, 2, 100)
	if err != nil {
		t.Fatalf("DrawPDFExact: %v", err)
	}
	defer rc.Close()
	if _, format, err := image.Decode(rc); err != nil || format != "png" {
		t.Errorf("DrawPDFExact gives %q, %v, want png", format, err)
	}
}

func TestMissingProgramSaysSo(t *testing.T) {
	ctx := context.Background()
	empty := helper.Set{}
	cases := []struct {
		name    string
		program string
		call    func() error
	}{
		{"Words", "tesseract", func() error {
			_, err := empty.Words(ctx, "/tmp/x.jpg", 150)
			return err
		}},
		{"Upright", "tesseract", func() error {
			_, _, err := empty.Upright(ctx, "/tmp/x.jpg")
			return err
		}},
		{"Codes", "ZXingReader", func() error {
			_, err := empty.Codes(ctx, "/tmp/x.png")
			return err
		}},
		{"PDFPages", "pdfinfo", func() error {
			_, err := empty.PDFPages(ctx, "/tmp/x.pdf")
			return err
		}},
		{"DrawPDF", "pdftoppm", func() error {
			_, err := empty.DrawPDF(ctx, "/tmp/x.pdf", 1, 100)
			return err
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.call()
			var m *helper.Missing
			if !errors.As(err, &m) {
				t.Fatalf("error = %v, want *helper.Missing", err)
			}
			if m.Program != c.program {
				t.Errorf("Missing.Program = %q, want %q", m.Program, c.program)
			}
			want := "skrá needs the program " + c.program + " for this. Install it and try again."
			if err.Error() != want {
				t.Errorf("error = %q, want %q", err.Error(), want)
			}
		})
	}
}

func writeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func waitFile(t *testing.T, path string, limit time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				return pid
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s did not appear", path)
	return 0
}

// gone reports whether pid has ended. A zombie counts as ended because its
// parent is gone and it no longer runs.
func gone(pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return true
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	fields := strings.Fields(string(stat))
	return len(fields) > 2 && fields[2] == "Z"
}

func waitGone(t *testing.T, pid int, limit time.Duration) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if gone(pid) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("process %d is still running", pid)
}

func TestHelperIsStopped(t *testing.T) {
	dir := t.TempDir()
	parentFile := filepath.Join(dir, "parent.pid")
	childFile := filepath.Join(dir, "child.pid")
	script := writeScript(t, dir, "pdfinfo", fmt.Sprintf(
		"#!/bin/sh\necho $$ > %q\nsleep 30 &\necho $! > %q\nwait\n",
		parentFile, childFile))
	set := helper.Set{Info: script}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	errCh := make(chan error, 1)
	start := time.Now()
	go func() {
		_, err := set.PDFPages(ctx, "/tmp/skra-helper.pdf")
		errCh <- err
	}()
	parent := waitFile(t, parentFile, 2*time.Second)
	child := waitFile(t, childFile, 2*time.Second)
	err := <-errCh
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("PDFPages returned no error after its context ended")
	}
	if elapsed > 5*time.Second {
		t.Errorf("PDFPages took %v to stop, want well under 5s", elapsed)
	}
	waitGone(t, parent, 2*time.Second)
	waitGone(t, child, 2*time.Second)
}

func TestAtMostTwoRun(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "log")
	script := writeScript(t, dir, "pdfinfo", fmt.Sprintf(
		"#!/bin/sh\necho \"start $$\" >> %q\nsleep 0.5\necho \"end $$\" >> %q\necho 'Pages: 1'\n",
		logFile, logFile))
	set := helper.Set{Info: script}
	pdf := filepath.Join(dir, "x.pdf")
	if err := os.WriteFile(pdf, []byte("%PDF-1.4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := set.PDFPages(context.Background(), pdf)
			if err != nil {
				errs <- err
				return
			}
			if n != 1 {
				errs <- fmt.Errorf("PDFPages = %d, want 1", n)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	active, peak := 0, 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		switch {
		case strings.HasPrefix(line, "start "):
			active++
			if active > peak {
				peak = active
			}
		case strings.HasPrefix(line, "end "):
			active--
		}
	}
	if peak > 2 {
		t.Errorf("%d helpers ran at once, want at most 2", peak)
	}
	if peak != 2 {
		t.Errorf("peak concurrency = %d, want 2", peak)
	}
}

// A fake pdfinfo prints the size of the page asked for, and a locked file
// ends with the line Poppler writes for it.
func TestPDFPageSize(t *testing.T) {
	dir := t.TempDir()
	script := writeScript(t, dir, "pdfinfo", "#!/bin/sh\necho 'Pages: 2'\necho 'Page    1 size: 612 x 792 pts (letter)'\necho 'Page 2 size: 595.276 x 841.89 pts (A4)'\n")
	set := helper.Set{Info: script}
	w, h, err := set.PDFPageSize(context.Background(), "/tmp/skra-helper.pdf", 2)
	if err != nil {
		t.Fatalf("PDFPageSize: %v", err)
	}
	if w < 595 || w > 596 || h < 841 || h > 842 {
		t.Errorf("PDFPageSize(2) = %g x %g, want 595.276 x 841.89", w, h)
	}
	if _, _, err := set.PDFPageSize(context.Background(), "/tmp/skra-helper.pdf", 3); err == nil {
		t.Error("PDFPageSize of a page the program does not name was taken")
	}

	locked := writeScript(t, dir, "pdfinfo-locked", "#!/bin/sh\necho 'Command Line Error: Incorrect password' >&2\nexit 1\n")
	lset := helper.Set{Info: locked}
	if _, err := lset.PDFPages(context.Background(), "/tmp/skra-helper.pdf"); !errors.Is(err, helper.ErrLocked) {
		t.Errorf("PDFPages of a locked file = %v, want ErrLocked", err)
	}
	if _, _, err := lset.PDFPageSize(context.Background(), "/tmp/skra-helper.pdf", 1); !errors.Is(err, helper.ErrLocked) {
		t.Errorf("PDFPageSize of a locked file = %v, want ErrLocked", err)
	}
}

// A page whose picture would have more than MaxPixels is refused before
// pdftoppm runs, as the picture would fill the temp folder and memory.
func TestHugePageIsNotDrawn(t *testing.T) {
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	draw := writeScript(t, dir, "pdftoppm", fmt.Sprintf("#!/bin/sh\ntouch %q\nexit 1\n", ran))
	for _, c := range []struct {
		name, size string
		dpi, fits  int
	}{
		{"a square of 5 m", "14400 x 14400", 80, 38},
		{"a size no page has", "1e+09 x 1e+09", 80, 0},
		{"a hair as long as the road", "0.001 x 1e+09", 300, 4},
	} {
		info := writeScript(t, t.TempDir(), "pdfinfo", "#!/bin/sh\necho 'Page    1 size: "+c.size+" pts'\n")
		_, err := helper.Set{Draw: draw, Info: info}.DrawPDF(context.Background(), "/tmp/skra-helper.pdf", 1, c.dpi)
		var big *helper.PageTooLarge
		if !errors.As(err, &big) {
			t.Errorf("%s: err = %v, want PageTooLarge", c.name, err)
			continue
		}
		if big.Page != 1 || big.Fits != c.fits {
			t.Errorf("%s: %+v, want page 1 fitting at %d dpi", c.name, *big, c.fits)
		}
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("pdftoppm ran for a page that is too large")
	}
}

// The sizes people print still draw, and a page past the bound draws at the
// resolution the refusal names.
func TestDrawLargePages(t *testing.T) {
	need(t, "pdftoppm")
	need(t, "pdfinfo")
	set := helper.Find()
	draw := func(pdf string, dpi int) (int, int) {
		t.Helper()
		rc, err := set.DrawPDF(context.Background(), pdf, 1, dpi)
		if err != nil {
			t.Fatalf("DrawPDF at %d dpi: %v", dpi, err)
		}
		defer rc.Close()
		cfg, err := jpeg.DecodeConfig(rc)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Width, cfg.Height
	}
	a3 := writePDFSized(t, 842, 1191, []string{""})
	if w, h := draw(a3, 300); w < 3500 || h < 4950 {
		t.Errorf("A3 at 300 dpi = %d x %d", w, h)
	}
	a0 := writePDFSized(t, 2384, 3370, []string{""})
	if w, h := draw(a0, 80); w < 2600 || h < 3700 {
		t.Errorf("A0 at 80 dpi = %d x %d", w, h)
	}
	huge := writePDFSized(t, 14400, 14400, []string{""})
	_, err := set.DrawPDF(context.Background(), huge, 1, 80)
	var big *helper.PageTooLarge
	if !errors.As(err, &big) || big.Fits != 38 {
		t.Fatalf("a page of 5 m at 80 dpi: %v", err)
	}
	if w, h := draw(huge, big.Fits); w*h > helper.MaxPixels {
		t.Errorf("at %d dpi the picture is %d x %d, past the bound", big.Fits, w, h)
	}
}

// A program that hangs on the question every call asks first holds up no
// other caller past its context, and an answer that failed is asked again.
func TestAHangingProgramHoldsNoOtherCaller(t *testing.T) {
	for _, c := range []struct {
		name string
		call func(ctx context.Context, path string) error
	}{
		{"tesseract", func(ctx context.Context, path string) error {
			_, err := helper.Set{Tesseract: path}.Words(ctx, "/tmp/skra-helper.jpg", 300)
			return err
		}},
		{"ZXingReader", func(ctx context.Context, path string) error {
			_, err := helper.Set{Reader: path}.Codes(ctx, "/tmp/skra-helper.jpg")
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "pid")
			asked := filepath.Join(dir, "asked")
			script := writeScript(t, dir, c.name, fmt.Sprintf("#!/bin/sh\necho $$ > %q\nexec sleep 30\n", pidFile))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			first := make(chan error, 1)
			go func() { first <- c.call(ctx, script) }()
			waitFile(t, pidFile, 2*time.Second)

			short, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer stop()
			second := make(chan error, 1)
			go func() { second <- c.call(short, script) }()
			select {
			case err := <-second:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("the second caller: %v, want its deadline", err)
				}
			case <-time.After(2 * time.Second):
				t.Error("the second caller waits for the first one's program")
				cancel()
				<-second
			}
			cancel()
			if err := <-first; err == nil {
				t.Fatal("the first caller got no error")
			}

			writeScript(t, dir, c.name, fmt.Sprintf(
				"#!/bin/sh\ncase \"$*\" in *--list-langs*|*--help*) echo x >> %q;; esac\n", asked))
			for range 2 {
				if err := c.call(context.Background(), script); err != nil {
					t.Fatalf("after the program answers: %v", err)
				}
			}
			if data, _ := os.ReadFile(asked); string(data) != "x\n" {
				t.Errorf("the program was asked %q, want once", data)
			}
		})
	}
}
