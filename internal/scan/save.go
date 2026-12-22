// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"bufio"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// maxStemRunes is the longest file name, in characters, before its
	// extension: the date, the title and any number added to keep a name free.
	maxStemRunes = 120
	// maxNameBytes is what a file system takes for one name. A title of
	// emoji can reach it before it reaches maxStemRunes.
	maxNameBytes = 255
	// maxClaimTries bounds the search for a free name.
	maxClaimTries = 1000
	// jpegQuality is for pages that have to be turned and written again.
	jpegQuality = 90
)

var errNoPages = errors.New("scan: there is nothing to save, as the scan has no pages")

// FileName returns the default name of a saved scan: the date of now, a
// space, the title and the extension, such as "2026-11-14 Invoice.pdf". The
// title is made safe for a file name: slashes and control characters become
// spaces, runs of spaces become one, leading dots go, and it is cut to fit
// maxStemRunes. Umlauts and emoji stay. An empty title gives "Scan 09-41",
// with the time of now. A title that begins with a date of its own gets no
// second one, and one that ends in the extension does not get it twice.
func FileName(title string, now time.Time, ext string) string {
	return stemName(title, now, ext, "", "") + "." + ext
}

// stemName is the name without its extension. tail goes at the end, such as
// " (2)" or " (2) 3", and counts toward the length. widest is the longest tail
// in a set of names, so every name in the set is cut at the same place.
func stemName(title string, now time.Time, ext, tail, widest string) string {
	return cutStem(dated(cleanTitle(title, now, ext), now), ext, tail, widest)
}

// cutStem cuts base to fit maxStemRunes and maxNameBytes with room for tail
// and ext, and adds tail.
func cutStem(base, ext, tail, widest string) string {
	if len(widest) < len(tail) {
		widest = tail
	}
	runes := maxStemRunes - utf8.RuneCountInString(widest)
	bytes := maxNameBytes - len(ext) - 1 - len(widest)

	end, count := 0, 0
	for i, r := range base {
		size := utf8.RuneLen(r)
		if count == runes || i+size > bytes {
			break
		}
		count++
		end = i + size
	}
	return strings.TrimRight(base[:end], " .") + tail
}

// dated puts the date of now in front of name, unless name begins with a date
// of its own, as YYYY-MM-DD.
func dated(name string, now time.Time) string {
	day, _, _ := strings.Cut(name, " ")
	if _, err := time.Parse(time.DateOnly, day); err == nil {
		return name
	}
	return now.Format(time.DateOnly) + " " + name
}

// cleanName makes text fit for a file name: slashes, control characters and
// spaces become one space, runs of spaces become one, leading dots and spaces
// go, and the end loses spaces. An empty text gives an empty string.
func cleanName(text string) string {
	var b strings.Builder
	gap := true // so a leading gap is dropped
	for _, r := range strings.ToValidUTF8(text, " ") {
		if r == '/' || unicode.IsControl(r) || unicode.IsSpace(r) {
			if !gap {
				b.WriteByte(' ')
			}
			gap = true
			continue
		}
		gap = false
		b.WriteRune(r)
	}
	t := strings.TrimLeft(b.String(), ". ")
	return strings.TrimRight(t, " ")
}

// cleanTitle makes a title fit for a file name, as FileName describes. One
// ending that is the format's own is dropped, in any case. An empty title
// becomes the time of now.
func cleanTitle(title string, now time.Time, ext string) string {
	if t := cleanName(dropTitleEnding(strings.TrimSpace(title), ext)); t != "" {
		return t
	}
	return "Scan " + now.Format("15-04")
}

// dropTitleEnding removes one ending that equals the extension's own, in any
// case. A JPEG title may end in .jpg or .jpeg.
func dropTitleEnding(t, ext string) string {
	var endings []string
	switch strings.ToLower(ext) {
	case "pdf":
		endings = []string{".pdf"}
	case "jpg", "jpeg":
		endings = []string{".jpg", ".jpeg"}
	case "png":
		endings = []string{".png"}
	}
	for _, suffix := range endings {
		if len(t) >= len(suffix) && strings.EqualFold(t[len(t)-len(suffix):], suffix) {
			return t[:len(t)-len(suffix)]
		}
	}
	return t
}

// formatExt is the file extension of a format to save in, and whether it
// gives a file a page.
func formatExt(format string) (ext string, perPage bool, err error) {
	switch format {
	case "pdf":
		return "pdf", false, nil
	case "jpeg":
		return "jpg", true, nil
	case "png":
		return "png", true, nil
	}
	return "", false, fmt.Errorf("scan: %q is not a format to save in", format)
}

// NamePartError is the refusal of a name pattern with a part skrá does not
// know.
type NamePartError struct{ Part string }

func (e NamePartError) Error() string {
	return fmt.Sprintf("{%s} is not a part of a name. Use {title}, {date}, {n} or {asn}.", e.Part)
}

// splitPart is a piece of a split name pattern: a literal text when Name is
// empty, or the part to put there.
type splitPart struct{ Text, Name string }

func splitParts(pattern string) ([]splitPart, error) {
	var parts []splitPart
	for len(pattern) > 0 {
		i := strings.IndexByte(pattern, '{')
		if i < 0 {
			parts = append(parts, splitPart{Text: pattern})
			break
		}
		if i > 0 {
			parts = append(parts, splitPart{Text: pattern[:i]})
		}
		rest := pattern[i+1:]
		j := strings.IndexByte(rest, '}')
		if j < 0 {
			parts = append(parts, splitPart{Text: pattern[i:]})
			break
		}
		name := rest[:j]
		switch name {
		case "title", "date", "n", "asn":
			parts = append(parts, splitPart{Name: name})
		default:
			return nil, NamePartError{Part: name}
		}
		pattern = rest[j+1:]
	}
	return parts, nil
}

// CheckSplitName reports whether pattern holds only the parts a split name
// may use.
func CheckSplitName(pattern string) error {
	_, err := splitParts(pattern)
	return err
}

// SplitNames returns the stem of the name of each document of docs, made from
// pattern. An empty pattern is "{title} {n}". A pattern without {date} keeps
// the date in front, as FileName does. {asn} is the archive serial number of
// the document with five digits, or empty. Two documents that would have the
// same name get the document number added.
func SplitNames(pattern, title, ext string, docs [][]Page, now time.Time) ([]string, error) {
	if strings.TrimSpace(pattern) == "" {
		pattern = "{title} {n}"
	}
	parts, err := splitParts(pattern)
	if err != nil {
		return nil, err
	}
	hasDate := false
	for _, part := range parts {
		if part.Name == "date" {
			hasDate = true
		}
	}
	day := now.Format("2006-01-02")
	clean := cleanTitle(title, now, ext)
	bases := make([]string, len(docs))
	for i, doc := range docs {
		asn := ""
		for _, p := range doc {
			if p.ASN > 0 {
				asn = fmt.Sprintf("%05d", p.ASN)
				break
			}
		}
		vals := map[string]string{"title": clean, "date": day, "n": strconv.Itoa(i + 1), "asn": asn}
		var b strings.Builder
		for _, part := range parts {
			if part.Name == "" {
				b.WriteString(part.Text)
			} else {
				b.WriteString(vals[part.Name])
			}
		}
		bases[i] = cleanName(b.String())
		if !hasDate {
			bases[i] = cleanName(dated(bases[i], now))
		}
		if bases[i] == "" {
			bases[i] = day
		}
	}
	for range 100 {
		counts := make(map[string]int, len(bases))
		for _, b := range bases {
			counts[b]++
		}
		changed := false
		for i, b := range bases {
			if counts[b] > 1 {
				bases[i] = cleanName(b + " " + strconv.Itoa(i+1))
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	return bases, nil
}

// saveFile is one file of a save: the base stem it is named from and the page
// number tail after it, when it is one picture of several.
type saveFile struct {
	doc, page  int
	base, tail string
}

// savePlan lists the files a save writes. A single document keeps the name
// FileName gives it. Several documents use names, one stem per document, or
// the default split pattern when names is nil. Pictures add their page number
// after the name of their document.
func savePlan(title, ext string, perPage bool, docs [][]Page, names []string, now time.Time) ([]saveFile, error) {
	total := 0
	for _, doc := range docs {
		total += len(doc)
	}
	if total == 0 {
		return nil, errNoPages
	}
	if len(docs) == 1 {
		base := dated(cleanTitle(title, now, ext), now)
		if !perPage {
			return []saveFile{{doc: 0, base: base}}, nil
		}
		plan := make([]saveFile, len(docs[0]))
		for j := range docs[0] {
			tail := ""
			if len(docs[0]) > 1 {
				tail = " " + strconv.Itoa(j+1)
			}
			plan[j] = saveFile{doc: 0, page: j, base: base, tail: tail}
		}
		return plan, nil
	}
	if len(names) == 0 {
		var err error
		names, err = SplitNames("", title, ext, docs, now)
		if err != nil {
			return nil, err
		}
	}
	if len(names) != len(docs) {
		return nil, fmt.Errorf("scan: %d names for %d documents", len(names), len(docs))
	}
	var plan []saveFile
	for i, doc := range docs {
		if !perPage {
			if len(doc) > 0 {
				plan = append(plan, saveFile{doc: i, base: names[i]})
			}
			continue
		}
		for j := range doc {
			tail := ""
			if len(doc) > 1 {
				tail = " " + strconv.Itoa(j+1)
			}
			plan = append(plan, saveFile{doc: i, page: j, base: names[i], tail: tail})
		}
	}
	if len(plan) == 0 {
		return nil, errNoPages
	}
	return plan, nil
}

// fileNames are the paths of the files of a save at its try-th attempt: the
// first has no number, the others " (2)", " (3)" and so on. Names that would
// be equal, because a long title is cut before what told them apart, get the
// number of their document behind the cut.
func fileNames(folder string, plan []saveFile, ext string, try int) []string {
	out := cutNames(folder, plan, ext, try, false)
	seen := make(map[string]bool, len(out))
	for _, p := range out {
		if seen[p] {
			return cutNames(folder, plan, ext, try, true)
		}
		seen[p] = true
	}
	return out
}

// cutNames are the paths of the files of plan, all cut at the same place, with
// the number of the document behind the cut when numbered is set.
func cutNames(folder string, plan []saveFile, ext string, try int, numbered bool) []string {
	tails := make([]string, len(plan))
	widest := ""
	for i, f := range plan {
		if try > 1 {
			tails[i] = " (" + strconv.Itoa(try) + ")"
		}
		if numbered {
			tails[i] += " " + strconv.Itoa(f.doc+1)
		}
		tails[i] += f.tail
		if len(tails[i]) > len(widest) {
			widest = tails[i]
		}
	}
	out := make([]string, len(plan))
	for i, f := range plan {
		out[i] = filepath.Join(folder, cutStem(f.base, ext, tails[i], widest)+"."+ext)
	}
	return out
}

// Names returns the paths Save would write now for the documents docs:
// the first set of names of which none is taken, as Save picks it. Another
// program can take a name between the two calls; Save then moves on to the
// next free set.
func Names(folder, title, format string, docs [][]Page, names []string, now time.Time) ([]string, error) {
	ext, perPage, err := formatExt(format)
	if err != nil {
		return nil, err
	}
	plan, err := savePlan(title, ext, perPage, docs, names, now)
	if err != nil {
		return nil, err
	}
	folder = filepath.Clean(folder)
	for try := 1; try <= maxClaimTries; try++ {
		want := fileNames(folder, plan, ext, try)
		free := true
		for _, p := range want {
			if _, err := os.Lstat(p); err == nil {
				free = false
				break
			}
		}
		if free {
			return want, nil
		}
	}
	return nil, errors.New("scan: could not find a free name for the scan")
}

// Save writes the documents docs of sess into folder and returns the paths it
// wrote. format is "pdf", for one file a document, or "jpeg" or "png", for
// one file a page, named with the document's name and the page number after
// it when it has several pages. names gives the stem of each document when
// there is more than one; nil uses the default split pattern.
//
// Each file is written whole to a hidden temp file in the folder, then linked
// to its name. A link fails if the name exists, so a file is never
// overwritten and two saves cannot take the same name, and nobody sees a name
// that is empty or half written. When a name is taken, " (2)", " (3)" and so
// on is added, to the whole set of names. A missing folder is created with
// mode 0700. If anything fails, Save removes everything it made, folders
// included, and the folder is as it was.
//
// Save only reads the session, and does not discard it.
func Save(sess *Session, folder, title, format string, docs [][]Page, names []string, now time.Time) (paths []string, err error) {
	return SaveSearchable(sess, folder, title, format, docs, names, now, nil)
}

// SaveSearchable is Save with invisible text over the pages of a PDF, so that
// it can be searched. words gives the words of a page as it is shown, and is
// asked for every page in turn; an error of it ends the save. It is nil for a
// save without text.
func SaveSearchable(sess *Session, folder, title, format string, docs [][]Page, names []string, now time.Time, words func(Page) ([]Word, error)) (paths []string, err error) {
	ext, perPage, err := formatExt(format)
	if err != nil {
		return nil, err
	}
	if folder == "" {
		return nil, errors.New("scan: there is no folder to save in")
	}
	plan, err := savePlan(title, ext, perPage, docs, names, now)
	if err != nil {
		return nil, err
	}

	folder = filepath.Clean(folder)
	created, err := MakeFolder(folder)
	var temps, linked []string
	defer func() {
		for _, p := range temps {
			_ = os.Remove(p)
		}
		if err == nil {
			return
		}
		paths = nil
		for _, p := range linked {
			_ = os.Remove(p)
		}
		for i := len(created) - 1; i >= 0; i-- {
			_ = os.Remove(created[i])
		}
	}()
	if err != nil {
		return nil, err
	}

	for _, f := range plan {
		tmp, err := writeTemp(folder, func(w io.Writer) error {
			if !perPage {
				return writePDF(sess, docs[f.doc], w, words)
			}
			return writeImage(w, sess, docs[f.doc][f.page], format)
		})
		if tmp != "" {
			temps = append(temps, tmp)
		}
		if err != nil {
			return nil, err
		}
	}

	for try := 1; ; try++ {
		if try > maxClaimTries {
			return nil, errors.New("scan: could not find a free name for the scan")
		}
		got, err := linkAll(temps, fileNames(folder, plan, ext, try))
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		linked = got
		if err != nil {
			return nil, err
		}
		break
	}
	return linked, nil
}

// WritePDFOf writes the pages of sess to w as one PDF, the PDF that Save
// writes for the format pdf: the same pages, in the same order, with the
// same turns and edits.
func WritePDFOf(sess *Session, w io.Writer) error {
	pages := sess.OutPages()
	if len(pages) == 0 {
		return errNoPages
	}
	return writePDF(sess, pages, w, nil)
}

// SendPDF writes the PDF of sess, as WritePDFOf does, to a file of its own
// and returns it, positioned at 0, with its size. The file has no name in
// the session directory: it is removed at once, and its name is one the
// session loader sweeps as a temporary file, so even a crash before the
// removal leaves nothing behind. The caller closes the file.
func (s *Session) SendPDF() (f *os.File, size int64, err error) {
	f, err = os.CreateTemp(s.dir, manifestName+".send-*.tmp")
	if err != nil {
		return nil, 0, fmt.Errorf("scan: %w", err)
	}
	if err := os.Remove(f.Name()); err != nil {
		_ = f.Close()
		return nil, 0, fmt.Errorf("scan: %w", err)
	}
	if err := WritePDFOf(s, f); err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	size, err = f.Seek(0, io.SeekCurrent)
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		_ = f.Close()
		return nil, 0, fmt.Errorf("scan: %w", err)
	}
	return f, size, nil
}

// writePDF writes the given pages of sess to w as one PDF, opening each page
// through OpenPage so an edited page goes in as it was rendered.
func writePDF(sess *Session, pages []Page, w io.Writer, words func(Page) ([]Word, error)) error {
	return writeSearchablePDF(w, pages, func(p Page) (io.ReadCloser, error) {
		rc, _, err := sess.OpenPage(p)
		return rc, err
	}, words)
}

// MakeFolder creates folder and the levels above it that are missing, with
// mode 0700, and returns what it created, outermost first. Levels that exist
// keep their mode.
func MakeFolder(folder string) (created []string, err error) {
	var missing []string
	for d := folder; ; d = filepath.Dir(d) {
		_, err := os.Stat(d)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("scan: %w", err)
		}
		missing = append(missing, d)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], dirMode); err != nil {
			return created, fmt.Errorf("scan: %w", err)
		}
		created = append(created, missing[i])
	}
	return created, nil
}

// linkAll links each temp file to the path at the same index. A link fails if
// the name exists, so an existing file is never touched. If any link fails
// it removes the names it made and returns the error; for a name that was
// taken the error satisfies errors.Is(err, fs.ErrExist).
func linkAll(temps, paths []string) ([]string, error) {
	var got []string
	for i, p := range paths {
		if err := os.Link(temps[i], p); err != nil {
			for _, g := range got {
				_ = os.Remove(g)
			}
			return nil, fmt.Errorf("scan: %w", err)
		}
		got = append(got, p)
	}
	return got, nil
}

// writeTemp has fill write the content to a new hidden temp file in dir and
// returns its path, with the data on disk. On an error it removes the file
// and returns no path.
func writeTemp(dir string, fill func(io.Writer) error) (string, error) {
	// CreateTemp makes the file 0600 and never reuses a name.
	f, err := os.CreateTemp(dir, ".skra-*.tmp")
	if err != nil {
		return "", fmt.Errorf("scan: %w", err)
	}
	tmp := f.Name()
	bw := bufio.NewWriterSize(f, 256<<10)
	err = fill(bw)
	if err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return "", err
	}
	err = bw.Flush()
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("scan: %w", err)
	}
	return tmp, nil
}

// writeImage writes one page as a JPEG or PNG. An unturned JPEG page is copied
// as OpenPage gives it, which is the scanner's own file when the page has no
// edits. Anything else is decoded, turned and encoded.
func writeImage(w io.Writer, sess *Session, p Page, format string) error {
	rc, ep, err := sess.OpenPage(p)
	if err != nil {
		return err
	}
	defer rc.Close()
	if format == "jpeg" && ep.Rotate == 0 {
		if _, err := io.Copy(w, rc); err != nil {
			return fmt.Errorf("scan: %w", err)
		}
		return nil
	}
	renderMu.Lock()
	defer renderMu.Unlock()
	err = encodePage(w, rc, ep, format)
	// A decoded page at 600 dpi is about 50 MB, which the process would
	// otherwise keep from the system long after the save. Collecting here,
	// once the page is out of reach, also keeps the pages of one save from
	// piling up.
	debug.FreeOSMemory()
	return err
}

// encodePage decodes the JPEG page in f, turns it and encodes it in format.
// The page stays in the color model the decoder gives, as YCbCr with its
// chroma subsampled or as gray, which png and jpeg encode as it is, so the
// heap holds at most the page and its turned copy.
func encodePage(w io.Writer, f io.Reader, p Page, format string) error {
	img, err := jpeg.Decode(bufio.NewReader(f))
	if err != nil {
		return fmt.Errorf("scan: %s: %w", p.File, err)
	}
	if p.Rotate != 0 {
		img = Turn(img, p.Rotate)
		// The page as decoded is garbage now. Collect it before encoding:
		// the png encoder makes garbage as it goes, which the collector
		// lets grow to the size of what was live when it last ran.
		runtime.GC()
	}
	if format == "png" {
		err = png.Encode(w, img)
	} else {
		err = jpeg.Encode(w, img, &jpeg.Options{Quality: jpegQuality})
	}
	if err != nil {
		return fmt.Errorf("scan: %w", err)
	}
	return nil
}

// turnedAt is where the pixel at x, y of a w by h picture goes when the
// picture is turned clockwise by deg, 90, 180 or 270.
func turnedAt(x, y, w, h, deg int) (int, int) {
	switch deg {
	case 90:
		return h - 1 - y, x
	case 180:
		return w - 1 - x, h - 1 - y
	case 270:
		return y, w - 1 - x
	}
	return x, y
}

// turnedSize is the size of a w by h picture turned by deg.
func turnedSize(w, h, deg int) (int, int) {
	if deg == 90 || deg == 270 {
		return h, w
	}
	return w, h
}

// turnPlane turns the w by h plane of bpp-byte pixels in pix, whose rows are
// stride apart, clockwise by deg, and returns the turned plane with its rows
// packed.
func turnPlane(pix []byte, stride, w, h, bpp, deg int) []byte {
	ow, _ := turnedSize(w, h, deg)
	out := make([]byte, w*h*bpp)
	for y := range h {
		row := pix[y*stride : y*stride+w*bpp]
		for x := range w {
			dx, dy := turnedAt(x, y, w, h, deg)
			o := (dy*ow + dx) * bpp
			if bpp == 1 {
				out[o] = row[x]
				continue
			}
			copy(out[o:o+bpp], row[x*bpp:(x+1)*bpp])
		}
	}
	return out
}

// subsampling is how many pixels across and down share one chroma sample in
// a YCbCr picture of ratio r.
func subsampling(r image.YCbCrSubsampleRatio) (fx, fy int, ok bool) {
	switch r {
	case image.YCbCrSubsampleRatio444:
		return 1, 1, true
	case image.YCbCrSubsampleRatio422:
		return 2, 1, true
	case image.YCbCrSubsampleRatio420:
		return 2, 2, true
	case image.YCbCrSubsampleRatio440:
		return 1, 2, true
	case image.YCbCrSubsampleRatio411:
		return 4, 1, true
	case image.YCbCrSubsampleRatio410:
		return 4, 2, true
	}
	return 0, 0, false
}

// ratioOf is the subsample ratio of fx pixels across and fy down.
func ratioOf(fx, fy int) (image.YCbCrSubsampleRatio, bool) {
	for _, r := range []image.YCbCrSubsampleRatio{
		image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420,
		image.YCbCrSubsampleRatio440, image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410,
	} {
		if x, y, _ := subsampling(r); x == fx && y == fy {
			return r, true
		}
	}
	return 0, false
}

// Turn returns img turned clockwise by deg, 0, 90, 180 or 270, in its own
// color model: a gray page stays an *image.Gray and a YCbCr page an
// *image.YCbCr, never four bytes a pixel. Anything else, which the JPEG
// decoder gives only for RGB and CMYK files, is turned as RGBA.
func Turn(img image.Image, deg int) image.Image {
	if deg == 0 {
		return img
	}
	switch src := img.(type) {
	case *image.Gray:
		w, h := src.Rect.Dx(), src.Rect.Dy()
		ow, oh := turnedSize(w, h, deg)
		return &image.Gray{Pix: turnPlane(src.Pix, src.Stride, w, h, 1, deg), Stride: ow, Rect: image.Rect(0, 0, ow, oh)}
	case *image.YCbCr:
		return turnYCbCr(src, deg)
	}
	rgba, ok := img.(*image.RGBA)
	if !ok {
		rgba = image.NewRGBA(image.Rect(0, 0, img.Bounds().Dx(), img.Bounds().Dy()))
		draw.Draw(rgba, rgba.Bounds(), img, img.Bounds().Min, draw.Src)
	}
	w, h := rgba.Rect.Dx(), rgba.Rect.Dy()
	ow, oh := turnedSize(w, h, deg)
	return &image.RGBA{Pix: turnPlane(rgba.Pix, rgba.Stride, w, h, 4, deg), Stride: ow * 4, Rect: image.Rect(0, 0, ow, oh)}
}

// turnYCbCr turns a YCbCr page by deg, 90, 180 or 270. Its three planes are
// turned each as they are when every edge that the turn flips holds whole
// chroma blocks, as it does for A4 and Letter at the resolutions a scanner
// offers. A turned 4:2:2 page is 4:4:0, and the other way round. Any other
// page is turned once into 4:4:4, which is still three bytes a pixel.
func turnYCbCr(src *image.YCbCr, deg int) *image.YCbCr {
	w, h := src.Rect.Dx(), src.Rect.Dy()
	ow, oh := turnedSize(w, h, deg)
	fx, fy, ok := subsampling(src.SubsampleRatio)
	ratio := src.SubsampleRatio
	if ok && deg != 180 {
		ratio, ok = ratioOf(fy, fx)
	}
	if ok && src.Rect.Min == (image.Point{}) &&
		(deg == 90 || w%fx == 0) && (deg == 270 || h%fy == 0) {
		cw, ch := (w+fx-1)/fx, (h+fy-1)/fy
		ocw, _ := turnedSize(cw, ch, deg)
		return &image.YCbCr{
			Y:              turnPlane(src.Y, src.YStride, w, h, 1, deg),
			Cb:             turnPlane(src.Cb, src.CStride, cw, ch, 1, deg),
			Cr:             turnPlane(src.Cr, src.CStride, cw, ch, 1, deg),
			YStride:        ow,
			CStride:        ocw,
			SubsampleRatio: ratio,
			Rect:           image.Rect(0, 0, ow, oh),
		}
	}
	out := image.NewYCbCr(image.Rect(0, 0, ow, oh), image.YCbCrSubsampleRatio444)
	for y := range h {
		for x := range w {
			yi := src.YOffset(src.Rect.Min.X+x, src.Rect.Min.Y+y)
			ci := src.COffset(src.Rect.Min.X+x, src.Rect.Min.Y+y)
			dx, dy := turnedAt(x, y, w, h, deg)
			out.Y[dy*out.YStride+dx] = src.Y[yi]
			out.Cb[dy*out.CStride+dx] = src.Cb[ci]
			out.Cr[dy*out.CStride+dx] = src.Cr[ci]
		}
	}
	return out
}
