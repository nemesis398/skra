// SPDX-License-Identifier: AGPL-3.0-or-later

// Package helper runs the small outside programs skrá reads pages with:
// Tesseract for words and page orientation, ZXingReader for codes, and
// Poppler for PDF pages. It runs them without a shell, caps what they may
// write, and lets no more than two run at once.
package helper

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// callTimeout bounds one helper program, on top of the caller's context,
	// so a stuck program cannot hold a slot forever.
	callTimeout = 60 * time.Second
	// maxText caps what a helper may write to its text outputs, and
	// maxPicture what one drawn PDF page may weigh.
	maxText    = 8 << 20
	maxPicture = 64 << 20
	// minConfidence leaves out words Tesseract is not sure of.
	minConfidence = 30
)

// MaxPixels caps the picture of one drawn PDF page at 60 megapixels. A larger
// one would fill the temp folder and memory before its size could be seen.
const MaxPixels = 60_000_000

// PageTooLarge says that a page would be drawn with more than MaxPixels. Fits
// is the highest resolution it can be drawn at, 0 when there is none.
type PageTooLarge struct{ Page, Fits int }

func (e *PageTooLarge) Error() string {
	return fmt.Sprintf("page %d of the PDF is too large to draw", e.Page)
}

// Set holds the paths of the helper programs; an empty one is not installed.
type Set struct{ Tesseract, Reader, Draw, Info string }

// Find looks the helper programs up in PATH.
func Find() Set {
	var s Set
	if p, err := exec.LookPath("tesseract"); err == nil {
		s.Tesseract = p
	}
	if p, err := exec.LookPath("ZXingReader"); err == nil {
		s.Reader = p
	}
	if p, err := exec.LookPath("pdftoppm"); err == nil {
		s.Draw = p
	}
	if p, err := exec.LookPath("pdfinfo"); err == nil {
		s.Info = p
	}
	return s
}

// Missing says which helper program skrá needs but cannot find.
type Missing struct{ Program string }

func (m *Missing) Error() string {
	return "skrá needs the program " + m.Program + " for this. Install it and try again."
}

// Word is one word Tesseract read from a picture.
type Word struct {
	Text string
	Box  image.Rectangle // pixels of the picture
	Line int             // counts up through the page
	Conf float64         // 0 to 100
}

// Code is one code ZXingReader saw in a picture. Broken marks a code it saw
// but could not read, such as one whose checksum does not match.
type Code struct {
	Text, Format string
	Box          image.Rectangle
	Broken       bool // seen, but not readable
}

// slots is the process-wide limit of two helper programs at once; the rest
// wait for a slot or for their context to end.
var slots = make(chan struct{}, 2)

// exitError is a helper program that ran and ended with a nonzero status. It
// keeps only the first line the program wrote so an error never carries a
// whole log into the page.
type exitError struct {
	name  string
	code  int
	first string
	err   error
}

func (e *exitError) Error() string {
	if e.first != "" {
		return e.name + ": " + e.first
	}
	return e.name + ": " + e.err.Error()
}

func (e *exitError) Unwrap() error { return e.err }

// run starts path with args in its own process group. It acquires a slot,
// kills the whole group when ctx or the time limit ends, and keeps stdout
// and stderr within maxText together.
func run(ctx context.Context, name, path string, extraEnv []string, args ...string) (stdout, stderr []byte, err error) {
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, fmt.Errorf("%s: %w", name, ctx.Err())
	}
	defer func() { <-slots }()

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	cmd := exec.Command(path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if len(extraEnv) > 0 {
		cmd.Env = withEnv(os.Environ(), extraEnv)
	}
	limit := &textLimit{left: maxText}
	outW := limit.writer()
	errW := limit.writer()
	cmd.Stdout = outW
	cmd.Stderr = errW
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", name, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr, killed error
	select {
	case waitErr = <-done:
	case <-ctx.Done():
		killed = ctx.Err()
		// The negative pid is the process group, so children the helper
		// started die with it.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		waitErr = <-done
	}
	stdout = outW.bytes()
	stderr = errW.bytes()
	if killed != nil {
		return stdout, stderr, fmt.Errorf("%s: %w", name, killed)
	}
	if limit.over {
		return stdout, stderr, fmt.Errorf("%s: wrote more than %d MB", name, maxText>>20)
	}
	if waitErr != nil {
		code := -1
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			code = ee.ExitCode()
		}
		return stdout, stderr, &exitError{
			name:  name,
			code:  code,
			first: firstLine(stderr, stdout),
			err:   waitErr,
		}
	}
	return stdout, stderr, nil
}

// withEnv returns env with the keys in extra replaced rather than repeated.
func withEnv(env, extra []string) []string {
	replace := make(map[string]bool)
	for _, kv := range extra {
		if i := strings.IndexByte(kv, '='); i >= 0 {
			replace[kv[:i]] = true
		}
	}
	out := make([]string, 0, len(env)+len(extra))
	for _, kv := range env {
		if i := strings.IndexByte(kv, '='); i >= 0 && replace[kv[:i]] {
			continue
		}
		out = append(out, kv)
	}
	return append(out, extra...)
}

// textLimit hands out the shared byte budget of one run's stdout and stderr.
type textLimit struct {
	mu   sync.Mutex
	left int
	over bool
}

func (l *textLimit) writer() *limitWriter { return &limitWriter{limit: l} }

type limitWriter struct {
	limit *textLimit
	buf   bytes.Buffer
}

func (w *limitWriter) Write(p []byte) (int, error) {
	w.limit.mu.Lock()
	defer w.limit.mu.Unlock()
	if w.limit.left <= 0 {
		if len(p) > 0 {
			w.limit.over = true
		}
		return len(p), nil
	}
	if len(p) > w.limit.left {
		w.buf.Write(p[:w.limit.left])
		w.limit.left = 0
		w.limit.over = true
		return len(p), nil
	}
	w.buf.Write(p)
	w.limit.left -= len(p)
	return len(p), nil
}

func (w *limitWriter) bytes() []byte { return w.buf.Bytes() }

// firstLine returns the first nonblank line any output holds, preferring
// stderr because that is where helpers put what went wrong.
func firstLine(stderr, stdout []byte) string {
	for _, data := range [][]byte{stderr, stdout} {
		sc := bufio.NewScanner(bytes.NewReader(data))
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line != "" {
				return line
			}
		}
	}
	return ""
}

// abs makes path absolute so a helper never reads it as an option.
func abs(path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	return filepath.Abs(path)
}

// answers keeps what a program said about itself, asked once per program
// path. A caller takes its turn over a channel and not a mutex, so one whose
// context ends stops waiting for a program that hangs.
type answers struct{ byPath sync.Map } // path to *answer

type answer struct {
	turn  chan struct{}
	known bool
	v     string
}

// get returns the answer of the program at path, from ask when there is none
// yet. A failed ask is not kept, so the next caller asks again.
func (a *answers) get(ctx context.Context, name, path string, ask func() (string, error)) (string, error) {
	e, _ := a.byPath.LoadOrStore(path, &answer{turn: make(chan struct{}, 1)})
	got := e.(*answer)
	select {
	case got.turn <- struct{}{}:
	case <-ctx.Done():
		return "", fmt.Errorf("%s: %w", name, ctx.Err())
	}
	defer func() { <-got.turn }()
	if !got.known {
		v, err := ask()
		if err != nil {
			return "", err
		}
		got.v, got.known = v, true
	}
	return got.v, nil
}

// langCache holds the language argument for Tesseract, from --list-langs.
var langCache answers

func (s Set) languages(ctx context.Context) (string, error) {
	return langCache.get(ctx, "tesseract", s.Tesseract, func() (string, error) {
		return s.listLanguages(ctx)
	})
}

func (s Set) listLanguages(ctx context.Context) (string, error) {
	out, _, err := run(ctx, "tesseract", s.Tesseract, nil, "--list-langs")
	if err != nil {
		return "", err
	}
	have := make(map[string]bool)
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "List of available languages") {
			continue
		}
		have[line] = true
	}
	var pick []string
	for _, lang := range []string{"deu", "eng"} {
		if have[lang] {
			pick = append(pick, lang)
		}
	}
	return strings.Join(pick, "+"), nil
}

func tesseractEnv() []string { return []string{"OMP_THREAD_LIMIT=1"} }

// Words reads the words of a picture with Tesseract at dpi. Words with a
// confidence under 30 are left out; Line numbers the lines from 1 through
// the page in reading order.
func (s Set) Words(ctx context.Context, picture string, dpi int) ([]Word, error) {
	if s.Tesseract == "" {
		return nil, &Missing{Program: "tesseract"}
	}
	picture, err := abs(picture)
	if err != nil {
		return nil, err
	}
	langs, err := s.languages(ctx)
	if err != nil {
		return nil, err
	}
	args := []string{picture, "stdout"}
	if langs != "" {
		args = append(args, "-l", langs)
	}
	if dpi > 0 {
		args = append(args, "--dpi", strconv.Itoa(dpi))
	}
	args = append(args, "tsv")
	out, _, err := run(ctx, "tesseract", s.Tesseract, tesseractEnv(), args...)
	if err != nil {
		return nil, err
	}
	return parseWords(out), nil
}

type lineKey struct{ block, par, line int }

func parseWords(tsv []byte) []Word {
	var words []Word
	lines := map[lineKey]int{}
	nextLine := 0
	for _, raw := range strings.Split(string(tsv), "\n") {
		raw = strings.TrimSuffix(raw, "\r")
		if raw == "" {
			continue
		}
		f := strings.SplitN(raw, "\t", 12)
		if len(f) < 12 || f[0] == "level" {
			continue
		}
		level, err := strconv.Atoi(f[0])
		if err != nil || level != 5 {
			continue
		}
		conf, err := strconv.ParseFloat(f[10], 64)
		if err != nil || conf < minConfidence {
			continue
		}
		text := f[11]
		if text == "" {
			continue
		}
		block, _ := strconv.Atoi(f[2])
		par, _ := strconv.Atoi(f[3])
		line, _ := strconv.Atoi(f[4])
		key := lineKey{block, par, line}
		n, ok := lines[key]
		if !ok {
			nextLine++
			n = nextLine
			lines[key] = n
		}
		left, _ := strconv.Atoi(f[6])
		top, _ := strconv.Atoi(f[7])
		width, _ := strconv.Atoi(f[8])
		height, _ := strconv.Atoi(f[9])
		words = append(words, Word{
			Text: text,
			Box:  image.Rect(left, top, left+width, top+height),
			Line: n,
			Conf: conf,
		})
	}
	return words
}

// Upright asks Tesseract which clockwise turn of 0, 90, 180 or 270 makes the
// picture upright. sure is true from an orientation confidence of 2 up. A
// page without enough text is 0, false, nil.
func (s Set) Upright(ctx context.Context, picture string) (turn int, sure bool, err error) {
	if s.Tesseract == "" {
		return 0, false, &Missing{Program: "tesseract"}
	}
	picture, err = abs(picture)
	if err != nil {
		return 0, false, err
	}
	out, errOut, err := run(ctx, "tesseract", s.Tesseract, tesseractEnv(),
		picture, "stdout", "--psm", "0")
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0, false, err
		}
		var ee *exitError
		if errors.As(err, &ee) && strings.Contains(string(errOut), "Too few characters") {
			return 0, false, nil
		}
		return 0, false, err
	}
	rotate, confidence, ok := parseUpright(out)
	if !ok {
		return 0, false, nil
	}
	return rotate, confidence >= 2, nil
}

func parseUpright(out []byte) (rotate int, confidence float64, ok bool) {
	confidence = -1
	for _, raw := range strings.Split(string(out), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if v, found := strings.CutPrefix(line, "Rotate:"); found {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				continue
			}
			n %= 360
			if n < 0 {
				n += 360
			}
			rotate = n
			ok = true
		} else if v, found := strings.CutPrefix(line, "Orientation confidence:"); found {
			if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
				confidence = f
			}
		}
	}
	return rotate, confidence, ok
}

// formatCache holds the -formats list of every format ZXingReader's own help
// names.
var formatCache answers

func (s Set) formats(ctx context.Context) (string, error) {
	return formatCache.get(ctx, "ZXingReader", s.Reader, func() (string, error) {
		out, _, err := run(ctx, "ZXingReader", s.Reader, nil, "--help")
		if err != nil {
			return "", err
		}
		return parseFormats(out), nil
	})
}

// parseFormats pulls the format names out of ZXingReader's help, where each
// line is a symbology and its variants after " : ".
func parseFormats(help []byte) string {
	started := false
	var names []string
	for _, raw := range strings.Split(string(help), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if !started {
			if strings.Contains(line, "Supported formats are") {
				started = true
			}
			continue
		}
		if line == "" {
			break
		}
		left, right, found := strings.Cut(line, " : ")
		if found {
			if left = strings.TrimSpace(left); left != "" {
				names = append(names, left)
			}
		} else if strings.HasSuffix(line, " :") {
			if left := strings.TrimSpace(strings.TrimSuffix(line, " :")); left != "" {
				names = append(names, left)
			}
			continue
		} else {
			right = line
		}
		for _, part := range strings.Split(right, ",") {
			if part = strings.TrimSpace(part); part != "" {
				names = append(names, part)
			}
		}
	}
	return strings.Join(names, ",")
}

type rawCode struct {
	Text     string `json:"Text"`
	Format   string `json:"Format"`
	Position string `json:"Position"`
	Error    string `json:"Error"`
}

// Codes reads every code ZXingReader sees in a picture, including several
// in one picture and codes it saw but could not read.
func (s Set) Codes(ctx context.Context, picture string) ([]Code, error) {
	if s.Reader == "" {
		return nil, &Missing{Program: "ZXingReader"}
	}
	picture, err := abs(picture)
	if err != nil {
		return nil, err
	}
	formats, err := s.formats(ctx)
	if err != nil {
		return nil, err
	}
	var args []string
	if formats != "" {
		args = append(args, "-formats", formats)
	}
	args = append(args, "-errors", "-json", picture)
	stdout, stderr, err := run(ctx, "ZXingReader", s.Reader, nil, args...)
	if err != nil {
		// ZXingReader's exit status tells of barcode errors it reported, not
		// that the run failed, when it wrote JSON for the codes it saw.
		var ee *exitError
		if !errors.As(err, &ee) || ee.code < 1 || ee.code > 3 || len(bytes.TrimSpace(stdout)) == 0 {
			return nil, err
		}
	}
	if len(bytes.TrimSpace(stdout)) == 0 {
		if line := firstLine(stderr, nil); line != "" {
			return nil, fmt.Errorf("ZXingReader: %s", line)
		}
		return nil, nil
	}
	var codes []Code
	for _, raw := range bytes.Split(stdout, []byte("\n")) {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 {
			continue
		}
		var rc rawCode
		if err := json.Unmarshal(line, &rc); err != nil {
			return nil, fmt.Errorf("ZXingReader: %s", firstLine(nil, line))
		}
		codes = append(codes, Code{
			Text:   rc.Text,
			Format: rc.Format,
			Box:    parseBox(rc.Position),
			Broken: rc.Error != "",
		})
	}
	return codes, nil
}

// parseBox turns ZXingReader's "xXy xXy xXy xXy" corners into their bounding
// rectangle.
func parseBox(pos string) image.Rectangle {
	minX, minY := math.MaxInt, math.MaxInt
	maxX, maxY := math.MinInt, math.MinInt
	for _, field := range strings.Fields(pos) {
		x, y, ok := strings.Cut(field, "x")
		if !ok {
			continue
		}
		xi, errX := strconv.Atoi(x)
		yi, errY := strconv.Atoi(y)
		if errX != nil || errY != nil {
			continue
		}
		minX = min(minX, xi)
		maxX = max(maxX, xi)
		minY = min(minY, yi)
		maxY = max(maxY, yi)
	}
	if minX == math.MaxInt {
		return image.Rectangle{}
	}
	return image.Rect(minX, minY, maxX, maxY)
}

// ErrLocked says that pdfinfo could not read a PDF because it is locked with
// a password. PDFPages and PDFPageSize return it wrapped.
var ErrLocked = errors.New("the PDF is locked with a password")

// pdfInfo runs pdfinfo and returns its output. A run that ended with the
// password line Poppler prints for a locked file is ErrLocked, so the text of
// the program is compared only here.
func (s Set) pdfInfo(ctx context.Context, args ...string) ([]byte, error) {
	if s.Info == "" {
		return nil, &Missing{Program: "pdfinfo"}
	}
	out, errOut, err := run(ctx, "pdfinfo", s.Info, nil, args...)
	for _, data := range [][]byte{errOut, out} {
		for _, raw := range bytes.Split(data, []byte("\n")) {
			line := strings.TrimSpace(strings.TrimSuffix(string(raw), "\r"))
			if strings.HasSuffix(line, "Incorrect password") {
				return nil, fmt.Errorf("pdfinfo: %w", ErrLocked)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// PDFPages returns how many pages a PDF has.
func (s Set) PDFPages(ctx context.Context, pdf string) (int, error) {
	if s.Info == "" {
		return 0, &Missing{Program: "pdfinfo"}
	}
	pdf, err := abs(pdf)
	if err != nil {
		return 0, err
	}
	out, err := s.pdfInfo(ctx, pdf)
	if err != nil {
		return 0, err
	}
	for _, raw := range strings.Split(string(out), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if v, found := strings.CutPrefix(line, "Pages:"); found {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err == nil {
				return n, nil
			}
		}
	}
	return 0, fmt.Errorf("pdfinfo: %s", firstLine(nil, out))
}

// PDFPageSize returns the width and height of one page of a PDF in points,
// as pdfinfo prints them for -f page -l page.
func (s Set) PDFPageSize(ctx context.Context, pdf string, page int) (wPt, hPt float64, err error) {
	if s.Info == "" {
		return 0, 0, &Missing{Program: "pdfinfo"}
	}
	pdf, err = abs(pdf)
	if err != nil {
		return 0, 0, err
	}
	out, err := s.pdfInfo(ctx, "-f", strconv.Itoa(page), "-l", strconv.Itoa(page), pdf)
	if err != nil {
		return 0, 0, err
	}
	for _, raw := range strings.Split(string(out), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[0] != "Page" || fields[2] != "size:" || fields[4] != "x" {
			continue
		}
		n, errN := strconv.Atoi(fields[1])
		if errN != nil || n != page {
			continue
		}
		w, errW := strconv.ParseFloat(fields[3], 64)
		h, errH := strconv.ParseFloat(fields[5], 64)
		if errW != nil || errH != nil {
			continue
		}
		return w, h, nil
	}
	return 0, 0, fmt.Errorf("pdfinfo: no size for page %d", page)
}

// pixels is how many the picture of a page of wPt by hPt points has at dpi.
// No side of a picture is shorter than one pixel.
func pixels(wPt, hPt float64, dpi int) float64 {
	return max(1, wPt/72*float64(dpi)) * max(1, hPt/72*float64(dpi))
}

// DrawPDF draws one page of a PDF as JPEG at dpi. The caller closes the
// returned reader. A page whose picture would pass MaxPixels is not drawn and
// is a *PageTooLarge.
func (s Set) DrawPDF(ctx context.Context, pdf string, page, dpi int) (io.ReadCloser, error) {
	return s.draw(ctx, pdf, page, dpi, "-jpeg", ".jpg")
}

// DrawPDFExact draws one page as DrawPDF does, but as PNG, which loses nothing.
func (s Set) DrawPDFExact(ctx context.Context, pdf string, page, dpi int) (io.ReadCloser, error) {
	return s.draw(ctx, pdf, page, dpi, "-png", ".png")
}

func (s Set) draw(ctx context.Context, pdf string, page, dpi int, format, ext string) (io.ReadCloser, error) {
	if s.Draw == "" {
		return nil, &Missing{Program: "pdftoppm"}
	}
	pdf, err := abs(pdf)
	if err != nil {
		return nil, err
	}
	wPt, hPt, err := s.PDFPageSize(ctx, pdf, page)
	if err != nil {
		return nil, err
	}
	// Asked this way round so that a size that is no number is refused too.
	if !(pixels(wPt, hPt, dpi) <= MaxPixels) {
		fits := dpi - 1
		for fits > 0 && !(pixels(wPt, hPt, fits) <= MaxPixels) {
			fits--
		}
		return nil, &PageTooLarge{Page: page, Fits: fits}
	}
	dir, err := os.MkdirTemp("", "skra-draw-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	out := filepath.Join(dir, "page")
	args := []string{
		"-f", strconv.Itoa(page),
		"-l", strconv.Itoa(page),
		"-r", strconv.Itoa(dpi),
		// The crop box is the page as a viewer shows it, and the size that
		// pdfinfo gives. The media box around it can be far larger.
		"-cropbox", format, "-singlefile",
		pdf, out,
	}
	if _, _, err := run(ctx, "pdftoppm", s.Draw, nil, args...); err != nil {
		return nil, err
	}
	path := out + ext
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("pdftoppm: %w", err)
	}
	if info.Size() > maxPicture {
		return nil, fmt.Errorf("pdftoppm: its picture is larger than %d MB", maxPicture>>20)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("pdftoppm: %w", err)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}
