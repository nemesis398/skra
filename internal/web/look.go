// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/paperless"
	"github.com/nemesis398/skra/internal/scan"
)

const (
	// asnPrefix starts the text of an ASN code.
	asnPrefix = "ASN"
	// separatorCode is the text of a separator sheet's code.
	separatorCode = "PATCHT"
	// codesDPI is the resolution a page is read for codes at. A scan with
	// more is read from a smaller copy.
	codesDPI = 250
	// uprightDPI is the greatest resolution a page is given to Tesseract
	// at to tell how it stands. A scan with more is read from a smaller copy.
	uprightDPI = 300

	// The turns a scan can ask for a page.
	turnUpright = "upright"
	turnA390    = "a3-90"
	turnA3180   = "a3-180"
	turnA3270   = "a3-270"

	// a3MM is the longer side above which a page counts as A3: an A3
	// sheet is 420 mm long, an A4 one 297 mm.
	a3MM = 380.0

	// The states of finding the edge of an automatically sized page.
	sheetWant   = "want"
	sheetFound  = "found"
	sheetUnsure = "unsure"
)

// asnLookup is the answer of Paperless for one archive serial number, kept
// so a number is looked up once per scan. failed is a number Paperless could
// not be asked for: nothing is known of it, and the next send asks again.
type asnLookup struct {
	doc    paperless.Document
	found  bool
	failed bool
}

// needView is one line a scan shows about its codes and a send asks before
// it goes out. URL links the line to a document in Paperless when there is
// one.
type needView struct{ Text, URL string }

// pageLook is one piece of work a page gets after it arrived. needs says
// whether the page still waits for it; do does the work and leaves the page
// changed in the session.
type pageLook struct {
	needs func(d *desk, id string, p scan.Page) bool
	do    func(ctx context.Context, d *desk, sess *scan.Session, p scan.Page) error
}

// pageLooks is the list of work every page gets, one page of a scan at a
// time. Later steps hang their own work here. The edge is found first, so
// that the rest looks at the finished picture and not at the lid around it.
var pageLooks = []pageLook{
	{needsEdge, lookEdge},
	{needsBlankLook, lookBlank},
	{needsTurn, lookTurn},
	{needsCodes, lookCodes},
	{needsASNLookup, lookASN},
}

func needsEdge(_ *desk, _ string, p scan.Page) bool { return p.Sheet == sheetWant }

func needsCodes(d *desk, _ string, p scan.Page) bool {
	return d.s.deps.Helpers != nil && !d.codesOff.Load() && !p.CodesRead
}

// needsTurn reports whether the page still waits for the turn its scan asked
// for. A page that is left out needs none: its look marks it done without
// asking Tesseract.
func needsTurn(_ *desk, _ string, p scan.Page) bool {
	return p.Turn != "" && !p.Turned
}

// lookEdge finds the edge of an automatic-size page and stores the crop and
// angle, or marks the page as left whole when it is not sure.
func lookEdge(_ context.Context, d *desk, sess *scan.Session, p scan.Page) error {
	straighten, crop, sure, err := findEdge(sess, p)
	if err != nil {
		return err
	}
	return setPageFields(sess, p.File, func(q *scan.Page) {
		if q.Sheet != sheetWant {
			return
		}
		if q.Straighten != p.Straighten || !sameCrop(q.Crop, p.Crop) {
			// A person chose the angle or the crop while the edge was looked
			// for; keep that. A mirror or a black box says nothing about it.
			q.Sheet = sheetFound
			return
		}
		applyEdge(q, straighten, crop, sure)
	})
}

// sameCrop reports whether a and b cut out the same area.
func sameCrop(a, b *scan.Rect) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// rawPage is p without its edits, whose picture is the one the scanner sent.
func rawPage(p scan.Page) scan.Page {
	p.MirrorX, p.MirrorY = false, false
	p.Straighten, p.Crop, p.Boxes = 0, nil, nil
	return p
}

// findEdge looks for the edge of the sheet on the picture of p as scanned, as
// that still shows the lid around the sheet.
func findEdge(sess *scan.Session, p scan.Page) (straighten float64, crop scan.Rect, sure bool, err error) {
	err = sess.WithPicture(rawPage(p), func(img image.Image, np scan.Page) error {
		straighten, crop, sure = scan.FindSheet(img, np.DPI)
		return nil
	})
	return straighten, crop, sure, err
}

// applyEdge stores what finding the sheet edge said about the page. When it
// is not sure the page is left whole.
func applyEdge(q *scan.Page, straighten float64, crop scan.Rect, sure bool) {
	if sure {
		c := crop
		q.Straighten = straighten
		q.Crop = &c
		q.Sheet = sheetFound
		return
	}
	q.Sheet = sheetUnsure
}

// lookTurn turns the page as its scan asked, after the edge of the sheet is
// found. A page that is left out or blank needs no turn, and one that somebody
// turned by hand in the meantime stays as they left it; the wish is marked done
// without asking the helper.
//
// Upright asks Tesseract, whose answer is a clockwise turn of the picture that
// OpenPage gives, which leaves out the quarter turn of the page. A missing or failing Tesseract leaves the page as
// it was and marks the wish done, so it holds up no other look and no send.
func lookTurn(ctx context.Context, d *desk, sess *scan.Session, p scan.Page) error {
	if p.Skip || p.Blank || p.Rotate != 0 {
		return markTurned(sess, p)
	}
	switch p.Turn {
	case turnA390, turnA3180, turnA3270:
		if !pageIsA3(p) {
			return markTurned(sess, p)
		}
		deg := a3Turn(p.Turn)
		return setPageFields(sess, p.File, func(q *scan.Page) {
			if q.Turn != p.Turn || q.Turned || q.Skip || q.Blank {
				return
			}
			if q.EditKey() != p.EditKey() {
				return // changed while it was looked at: look again
			}
			if q.Rotate == p.Rotate {
				q.Rotate = deg
			}
			q.Turned = true
		})
	case turnUpright:
		turn, sure, err := d.uprightTurn(ctx, sess, p)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var missing *helper.Missing
			if !errors.As(err, &missing) {
				log.Printf("skra: turning scan %s page %s upright: %v", sess.ID, p.File, err)
			}
			return markTurned(sess, p)
		}
		if !sure || !validTurn(turn) {
			return markTurned(sess, p)
		}
		return setPageFields(sess, p.File, func(q *scan.Page) {
			if q.Turn != turnUpright || q.Turned || q.Skip || q.Blank {
				return
			}
			if q.EditKey() != p.EditKey() {
				return // changed while it was looked at: look again
			}
			if q.Rotate == p.Rotate { // else turned by hand while Tesseract looked
				q.Rotate = turn
			}
			q.Turned = true
		})
	default:
		return markTurned(sess, p)
	}
}

// markTurned records that the page's turn wish was looked at, whether the
// page turned or stayed as it was.
func markTurned(sess *scan.Session, p scan.Page) error {
	return setPageFields(sess, p.File, func(q *scan.Page) {
		if q.Turn == p.Turn && !q.Turned {
			q.Turned = true
		}
	})
}

// a3Turn is the clockwise quarter turn a fixed A3 wish asks for.
func a3Turn(wish string) int {
	switch wish {
	case turnA390:
		return 90
	case turnA3180:
		return 180
	case turnA3270:
		return 270
	}
	return 0
}

// validTurn reports whether turn is a clockwise quarter turn Tesseract gives.
func validTurn(turn int) bool {
	return turn == 0 || turn == 90 || turn == 180 || turn == 270
}

// pageIsA3 reports whether the longer side of p is over a3MM. The size comes
// from the page's pixels after its crop and its resolution.
func pageIsA3(p scan.Page) bool {
	w, h := p.Size()
	if w <= 0 || h <= 0 {
		w, h = p.Width, p.Height
	}
	if w <= 0 || h <= 0 {
		return false
	}
	dpi := p.DPI
	if dpi <= 0 {
		dpi = 300
	}
	return float64(max(w, h))/float64(dpi)*25.4 > a3MM
}

// uprightTurn asks the helper which clockwise turn makes p upright. The
// picture is the page as OpenPage gives it at uprightDPI, without its quarter
// turn, so the answer is relative to the unturned picture.
func (d *desk) uprightTurn(ctx context.Context, sess *scan.Session, p scan.Page) (int, bool, error) {
	if d.s == nil || d.s.deps.Helpers == nil {
		return 0, false, &helper.Missing{Program: "tesseract"}
	}
	path, cleanup, err := lookPicture(sess, p, uprightDPI)
	if err != nil {
		return 0, false, err
	}
	defer cleanup()
	return d.s.deps.Helpers.Upright(ctx, path)
}

// edgeUnsureText is what the page says when the edge of the sheet could not
// be told from the lid on the pages ns.
func edgeUnsureText(ns ...int) string {
	return fmt.Sprintf("P%s: skrá could not find the edge of the sheet and left the page as it was. A dark sheet behind it helps.", pageList(ns)[1:])
}

func needsASNLookup(d *desk, id string, p scan.Page) bool {
	return p.CodesRead && p.ASN > 0 && d.paperless != nil && !d.asnAsked(id, p.ASN)
}

// pageNeedsLook reports whether any work in pageLooks waits for p.
func (d *desk) pageNeedsLook(id string, p scan.Page) bool {
	for _, look := range pageLooks {
		if look.needs(d, id, p) {
			return true
		}
	}
	return false
}

// sessionNeedsLook reports whether any page of sess waits for a look.
func (d *desk) sessionNeedsLook(sess *scan.Session) bool {
	for _, p := range sess.PageList() {
		if d.pageNeedsLook(sess.ID, p) {
			return true
		}
	}
	return false
}

// lookAt starts the background reader of sess unless one runs already, and
// returns at once. It holds the desk it was started with, never a global.
func (d *desk) lookAt(sess *scan.Session) {
	if d.s == nil {
		return
	}
	if !d.sessionNeedsLook(sess) {
		return
	}
	d.scanMu.Lock()
	j := d.jobOf(sess)
	if j.looking {
		d.scanMu.Unlock()
		return
	}
	j.looking = true
	j.lookDone = make(chan struct{})
	d.scanMu.Unlock()
	d.s.waits.Add(1)
	release := d.s.holdIdle()
	go func() {
		defer d.s.waits.Done()
		defer release()
		d.lookLoop(sess)
	}()
}

// lookLoop runs the looks on one page of sess at a time, outside the scan
// job's loop, until no page waits for one.
//
// A page that cannot be looked at is passed over, so that the ones after it
// still are; the next start of the reader tries it again.
func (d *desk) lookLoop(sess *scan.Session) {
	ctx := d.s.waitCtx
	passed := map[string]bool{} // by file
	for {
		if ctx.Err() != nil {
			d.stopLook(sess)
			return
		}
		pages := sess.PageList()
		idx := -1
		for i, p := range pages {
			if !passed[p.File] && d.pageNeedsLook(sess.ID, p) {
				idx = i
				break
			}
		}
		if idx < 0 {
			if d.finishLook(sess, passed) {
				return
			}
			continue
		}
		if err := d.lookPage(ctx, sess, pages[idx]); err != nil {
			var missing *helper.Missing
			if errors.As(err, &missing) {
				// The reader is not installed. Skip reading codes for now so
				// the edges of later pages are still found.
				d.codesOff.Store(true)
				d.refresh()
				continue
			}
			if errors.Is(err, scan.ErrGone) || errors.Is(err, scan.ErrSending) || ctx.Err() != nil {
				d.stopLook(sess)
				return
			}
			log.Printf("skra: looking at scan %s page %d: %v", sess.ID, idx+1, err)
			passed[pages[idx].File] = true
			continue
		}
		d.refresh()
	}
}

// lookPage runs the first look that still waits for p.
func (d *desk) lookPage(ctx context.Context, sess *scan.Session, p scan.Page) error {
	for _, look := range pageLooks {
		if look.needs(d, sess.ID, p) {
			return look.do(ctx, d, sess, p)
		}
	}
	return nil
}

// finishLook ends the reader when no page of sess waits for it but those it
// passed over, and says whether it ended. It checks under the lock, so a page that arrives as it
// decides starts the reader again.
func (d *desk) finishLook(sess *scan.Session, passed map[string]bool) bool {
	d.scanMu.Lock()
	defer d.scanMu.Unlock()
	j := d.scanJobs[sess.ID]
	if j == nil {
		return true
	}
	for _, p := range sess.PageList() {
		if !passed[p.File] && d.pageNeedsLook(sess.ID, p) {
			return false
		}
	}
	if j.looking {
		j.looking = false
		if j.lookDone != nil {
			close(j.lookDone)
			j.lookDone = nil
		}
	}
	return true
}

// stopLook ends the reader even though pages may still wait, as when the
// helper program is missing or the session went away.
func (d *desk) stopLook(sess *scan.Session) {
	d.scanMu.Lock()
	defer d.scanMu.Unlock()
	j := d.scanJobs[sess.ID]
	if j != nil && j.looking {
		j.looking = false
		if j.lookDone != nil {
			close(j.lookDone)
			j.lookDone = nil
		}
	}
}

// waitLook waits until the look work of sess ends, which is needed before
// a send knows what it must ask. It starts the work when a scan kept from
// before has not been looked at yet. It reports false when ctx ends first.
func (d *desk) waitLook(ctx context.Context, sess *scan.Session) bool {
	if d.s == nil {
		return true
	}
	d.forgetFailedASNs(sess.ID)
	d.lookAt(sess)
	d.scanMu.Lock()
	j := d.jobOf(sess)
	looking, done := j.looking, j.lookDone
	d.scanMu.Unlock()
	if !looking || done == nil {
		return true
	}
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

// lookCodes reads every code of a page at codesDPI and keeps what it found
// on the page. A page with edits is read as it goes out, as OpenPage renders
// it.
func lookCodes(ctx context.Context, d *desk, sess *scan.Session, p scan.Page) error {
	path, cleanup, err := lookPicture(sess, p, codesDPI)
	if err != nil {
		return err
	}
	defer cleanup()
	codes, err := d.s.deps.Helpers.Codes(ctx, path)
	if err != nil {
		return err
	}
	var asn int
	var broken, separator bool
	for _, c := range codes {
		if c.Broken {
			broken = true
			continue
		}
		if c.Text == separatorCode {
			separator = true
		}
		if asn == 0 {
			if n, ok := parseASN(c.Text); ok {
				asn = n
			}
		}
	}
	return setPageFields(sess, p.File, func(q *scan.Page) {
		if q.EditKey() != p.EditKey() {
			return // changed while it was read: the next round reads it again
		}
		q.ASN = asn
		q.CodeBroken = broken
		q.Separator = separator
		q.CodesRead = true
	})
}

// parseASN reads an archive serial number from the text of a code, which is
// asnPrefix followed by digits.
func parseASN(text string) (int, bool) {
	digits, ok := strings.CutPrefix(text, asnPrefix)
	if !ok || digits == "" {
		return 0, false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// lookASN looks an archive serial number up in Paperless once for its scan.
func lookASN(ctx context.Context, d *desk, sess *scan.Session, p scan.Page) error {
	cctx, cancel := context.WithTimeout(ctx, paperlessTimeout)
	doc, found, err := d.paperless.ByASN(cctx, p.ASN)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		log.Printf("skra: looking up ASN %d in Paperless: %v", p.ASN, err)
		d.setASNAnswer(sess.ID, p.ASN, asnLookup{failed: true})
		return nil
	}
	d.setASNAnswer(sess.ID, p.ASN, asnLookup{doc: doc, found: found})
	return nil
}

// shownPicture is lookPicture for a program that reads text: the page as it is
// shown, with its quarter turn. dpi is the resolution of the picture.
func shownPicture(sess *scan.Session, p scan.Page, most int) (path string, dpi int, cleanup func(), err error) {
	dpi = p.DPI
	if dpi <= 0 || dpi > most {
		dpi = most
	}
	path, cleanup, err = lookPicture(sess, p, most)
	if err != nil || p.Rotate == 0 {
		return path, dpi, cleanup, err
	}
	defer cleanup()
	f, err := os.Open(path)
	if err != nil {
		return "", 0, func() {}, err
	}
	img, err := jpeg.Decode(bufio.NewReader(f))
	f.Close()
	if err != nil {
		return "", 0, func() {}, err
	}
	dir, err := os.MkdirTemp("", "skra-shown-")
	if err != nil {
		return "", 0, func() {}, err
	}
	remove := func() { _ = os.RemoveAll(dir) }
	out := filepath.Join(dir, "page.jpg")
	if err := writeJPEG(out, scan.Turn(img, p.Rotate)); err != nil {
		remove()
		return "", 0, func() {}, err
	}
	return out, dpi, remove, nil
}

// lookPicture returns the picture of p as it goes out, scaled down to dpi
// when the scan has more, and what removes the copy. A page with edits comes
// through OpenPage, which leaves out the quarter turn: the picture is the
// page without its Rotate, as the scanner sent it with the edits applied.
func lookPicture(sess *scan.Session, p scan.Page, dpi int) (string, func(), error) {
	var rc io.ReadCloser
	if p.DPI <= dpi {
		var err error
		if rc, _, err = sess.OpenPage(p); err != nil {
			return "", func() {}, err
		}
		defer rc.Close()
		if f, ok := rc.(*os.File); ok && !p.Edited() {
			return f.Name(), func() {}, nil
		}
	}
	dir, err := os.MkdirTemp("", "skra-look-")
	if err != nil {
		return "", func() {}, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	out := filepath.Join(dir, "page.jpg")
	if rc == nil {
		err := sess.WithPicture(p, func(img image.Image, np scan.Page) error {
			w, h := np.Width, np.Height
			if w <= 0 || h <= 0 {
				w, h = img.Bounds().Dx(), img.Bounds().Dy()
			}
			scale := float64(dpi) / float64(p.DPI)
			nw := max(1, int(math.Round(float64(w)*scale)))
			nh := max(1, int(math.Round(float64(h)*scale)))
			return writeJPEG(out, resize(img, nw, nh))
		})
		if err != nil {
			cleanup()
			return "", func() {}, err
		}
		return out, cleanup, nil
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		cleanup()
		return "", func() {}, err
	}
	_, cerr := io.Copy(f, rc)
	if closeErr := f.Close(); cerr == nil {
		cerr = closeErr
	}
	if cerr != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("scan: %s: %w", p.File, cerr)
	}
	return out, cleanup, nil
}

func writeJPEG(path string, img image.Image) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(f, 64<<10)
	werr := jpeg.Encode(bw, img, &jpeg.Options{Quality: 90})
	if werr == nil {
		werr = bw.Flush()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// resize scales src to w by h pixels, sampling bilinearly.
func resize(src image.Image, w, h int) image.Image {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		fy := (float64(y)+0.5)*float64(sh)/float64(h) - 0.5
		y0 := int(math.Floor(fy))
		ty := fy - float64(y0)
		y1 := y0 + 1
		y0 = clampInt(y0, 0, sh-1)
		y1 = clampInt(y1, 0, sh-1)
		for x := 0; x < w; x++ {
			fx := (float64(x)+0.5)*float64(sw)/float64(w) - 0.5
			x0 := int(math.Floor(fx))
			tx := fx - float64(x0)
			x1 := x0 + 1
			x0 = clampInt(x0, 0, sw-1)
			x1 = clampInt(x1, 0, sw-1)
			r00, g00, b00, _ := src.At(b.Min.X+x0, b.Min.Y+y0).RGBA()
			r10, g10, b10, _ := src.At(b.Min.X+x1, b.Min.Y+y0).RGBA()
			r01, g01, b01, _ := src.At(b.Min.X+x0, b.Min.Y+y1).RGBA()
			r11, g11, b11, _ := src.At(b.Min.X+x1, b.Min.Y+y1).RGBA()
			dst.SetRGBA(x, y, color.RGBA{
				R: blendPixel(r00, r10, r01, r11, tx, ty),
				G: blendPixel(g00, g10, g01, g11, tx, ty),
				B: blendPixel(b00, b10, b01, b11, tx, ty),
				A: 255,
			})
		}
	}
	return dst
}

func blendPixel(p00, p10, p01, p11 uint32, tx, ty float64) uint8 {
	top := float64(p00)*(1-tx) + float64(p10)*tx
	bot := float64(p01)*(1-tx) + float64(p11)*tx
	return uint8(math.Round((top*(1-ty) + bot*ty) / 257))
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// setPageFields changes the page with file name, finding its place afresh,
// so a page dropped while the helper ran is not mistaken for its neighbor.
func setPageFields(sess *scan.Session, file string, set func(*scan.Page)) error {
	for {
		n := 0
		for i, p := range sess.PageList() {
			if p.File == file {
				n = i + 1
				break
			}
		}
		if n == 0 {
			return nil
		}
		err := sess.Update(n, file, func(p *scan.Page) error {
			set(p)
			return nil
		})
		if err == nil || errors.Is(err, scan.ErrMoved) {
			if err == nil {
				return nil
			}
			continue
		}
		if errors.Is(err, scan.ErrGone) || errors.Is(err, scan.ErrSending) {
			return err
		}
		still := false
		for _, p := range sess.PageList() {
			if p.File == file {
				still = true
				break
			}
		}
		if !still {
			return nil
		}
		return err
	}
}

// asnAsked reports whether Paperless was already asked for asn in scan id.
func (d *desk) asnAsked(id string, asn int) bool {
	d.plMu.Lock()
	defer d.plMu.Unlock()
	_, ok := d.asn[id][asn]
	return ok
}

// asnAnswer returns what Paperless said for asn in scan id, if it was asked.
func (d *desk) asnAnswer(id string, asn int) (asnLookup, bool) {
	d.plMu.Lock()
	defer d.plMu.Unlock()
	a, ok := d.asn[id][asn]
	return a, ok
}

// forgetFailedASNs lets the numbers Paperless could not be asked for be looked
// up again.
func (d *desk) forgetFailedASNs(id string) {
	d.plMu.Lock()
	defer d.plMu.Unlock()
	maps.DeleteFunc(d.asn[id], func(_ int, a asnLookup) bool { return a.failed })
}

func (d *desk) setASNAnswer(id string, asn int, a asnLookup) {
	d.plMu.Lock()
	defer d.plMu.Unlock()
	m := d.asn[id]
	if m == nil {
		m = map[int]asnLookup{}
		d.asn[id] = m
	}
	m[asn] = a
}

// edgeNeeds is one line about the pages of sess whose edge could not be found.
// It is a line of the strip, not a question of the send.
func (d *desk) edgeNeeds(sess *scan.Session) []needView {
	var unsure []int
	for i, p := range sess.PageList() {
		if !p.Skip && p.Sheet == sheetUnsure {
			unsure = append(unsure, i+1)
		}
	}
	if len(unsure) == 0 {
		return nil
	}
	return []needView{{Text: edgeUnsureText(unsure...)}}
}

// scanNeeds is every line the strip shows about the pages of sess.
func (d *desk) scanNeeds(sess *scan.Session) []needView {
	return append(d.codeNeeds(sess), d.edgeNeeds(sess)...)
}

// codeNeeds lists what the codes of sess say about a send: an ASN Paperless
// already uses, a code skrá cannot read, and an ASN found more than once. A
// page that is left out says nothing.
func (d *desk) codeNeeds(sess *scan.Session) []needView {
	pages := sess.PageList()
	var out []needView
	var order []int
	seen := map[int][]int{}
	told := map[int]bool{}
	for i, p := range pages {
		if p.Skip {
			continue
		}
		n := i + 1
		if p.ASN > 0 {
			if _, ok := seen[p.ASN]; !ok {
				order = append(order, p.ASN)
			}
			seen[p.ASN] = append(seen[p.ASN], n)
			if d.paperless != nil && !told[p.ASN] {
				if a, ok := d.asnAnswer(sess.ID, p.ASN); ok && a.found {
					told[p.ASN] = true
					out = append(out, needView{
						Text: fmt.Sprintf("%s %d is taken by %q in Paperless. It would refuse this document.",
							asnPrefix, p.ASN, a.doc.Title),
						URL: d.paperless.DocumentURL(a.doc.ID),
					})
				}
			}
		}
		if p.CodeBroken {
			out = append(out, needView{Text: fmt.Sprintf("Page %d has a code that skrá cannot read.", n)})
		}
	}
	for _, asn := range order {
		ns := seen[asn]
		if len(ns) > 1 {
			out = append(out, needView{Text: fmt.Sprintf("%s %d is on %s.", asnPrefix, asn, pageList(ns))})
		}
	}
	return out
}

// pageList names page numbers as words, as "page 1 and page 2" or "pages 1,
// 2 and 3".
func pageList(ns []int) string {
	parts := make([]string, len(ns))
	for i, n := range ns {
		parts[i] = strconv.Itoa(n)
	}
	switch len(parts) {
	case 1:
		return "page " + parts[0]
	case 2:
		return "pages " + parts[0] + " and " + parts[1]
	}
	return "pages " + strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}
