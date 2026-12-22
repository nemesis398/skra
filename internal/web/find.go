// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/private"
	"github.com/nemesis398/skra/internal/scan"
)

const (
	// findDPI is the greatest resolution a page is given to Tesseract at for
	// finding numbers. A scan with more is read from a smaller copy.
	findDPI = uprightDPI
	// numbersTimeout bounds one search for numbers on a page.
	numbersTimeout = 30 * time.Second
	// findMarginMM is how far a box of a found number reaches past its words
	// on every side.
	findMarginMM = 0.5
)

// findBoxView is a box in fractions of the page as shown, in the shape the
// black out route takes.
type findBoxView struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// findMatchView is one number found, its kind and a box for each line it
// lies on. The text of the number is not part of it.
type findMatchView struct {
	Kind  string        `json:"kind"`
	Boxes []findBoxView `json:"boxes"`
}

type findView struct {
	Matches []findMatchView `json:"matches"`
}

// findPage reads the page as it is shown and answers the numbers on it whose
// check digits match, with boxes in fractions of the shown page. It holds no
// scan lock, as a save does: a person may look at a page while a scan runs,
// and a page that changed meanwhile is refused.
func (s *Server) findPage(w http.ResponseWriter, r *http.Request) {
	if !s.uprightAvailable() {
		scanReply(w, http.StatusConflict, (&helper.Missing{Program: "tesseract"}).Error(), "need")
		return
	}
	d := s.desk(r)
	sess, ok := d.findScan(w, r.PathValue("id"))
	if !ok {
		return
	}
	n, ok := pageNumber(w, r, sess)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), numbersTimeout)
	defer cancel()
	select {
	case d.findLock <- struct{}{}:
		defer func() { <-d.findLock }()
	case <-ctx.Done():
		if r.Context().Err() != nil {
			return
		}
		scanReply(w, http.StatusGatewayTimeout, "Looking for numbers took too long. Try again.", "away")
		return
	}
	pages := sess.PageList()
	if n > len(pages) {
		scanReply(w, http.StatusConflict, changedPageText, "need")
		return
	}
	p := pages[n-1]
	file := r.PostFormValue("file")
	view := r.PostFormValue("view")
	if (file != "" && file != p.File) || p.ViewKey() != view {
		scanReply(w, http.StatusConflict, changedPageText, "need")
		return
	}
	words, picW, picH, err := d.readPageWords(ctx, sess, p)
	if err != nil {
		var missing *helper.Missing
		if errors.As(err, &missing) {
			scanReply(w, http.StatusConflict, missing.Error(), "need")
			return
		}
		if errors.Is(err, context.DeadlineExceeded) {
			scanReply(w, http.StatusGatewayTimeout, "Looking for numbers took too long. Try again.", "away")
			return
		}
		if errors.Is(err, context.Canceled) {
			return
		}
		// Neither the error nor what Tesseract read joins the log, so no
		// found text can leave the page through it.
		log.Printf("skra: could not read the numbers on a page")
		scanReply(w, http.StatusInternalServerError, "Could not read the page for numbers. Try again.", "bad")
		return
	}
	pages = sess.PageList()
	// The view key leaves out the black boxes, and one of them may cover a
	// number by now, so the edits are compared too.
	if n > len(pages) || pages[n-1].File != p.File || pages[n-1].ViewKey() != view || pages[n-1].EditKey() != p.EditKey() {
		scanReply(w, http.StatusConflict, changedPageText, "need")
		return
	}
	matches := []findMatchView{}
	if len(words) > 0 {
		matches = matchesForWords(words, p, picW, picH)
	}
	data, err := json.Marshal(findView{Matches: matches})
	if err != nil {
		scanReply(w, http.StatusInternalServerError, "Could not answer the numbers of the page. Try again.", "bad")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

// readPageWords reads the words of p as it is shown, and returns the pixel
// size of the picture Tesseract read. The temporary picture is removed before
// it returns.
func (d *desk) readPageWords(ctx context.Context, sess *scan.Session, p scan.Page) ([]helper.Word, int, int, error) {
	path, dpi, cleanup, err := shownPicture(sess, p, findDPI)
	if err != nil {
		return nil, 0, 0, err
	}
	defer cleanup()
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, 0, err
	}
	cfg, err := jpeg.DecodeConfig(bufio.NewReader(f))
	f.Close()
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, 0, 0, errors.New("scan: the page is not a picture")
	}
	words, err := d.s.deps.Helpers.Words(ctx, path, dpi)
	if err != nil {
		return nil, 0, 0, err
	}
	return words, cfg.Width, cfg.Height, nil
}

// matchesForWords finds the numbers in words and turns each into boxes of the
// shown page, one box for each line, 0.5 mm larger on every side.
func matchesForWords(words []helper.Word, p scan.Page, picW, picH int) []findMatchView {
	// An empty word ends a line in private.Find, so one goes between two words
	// that Tesseract put on different lines, and back maps each word to its
	// index in words.
	texts := make([]string, 0, len(words)+4)
	back := make([]int, 0, len(words)+4)
	for i, w := range words {
		if i > 0 && w.Line != words[i-1].Line {
			texts = append(texts, "")
			back = append(back, -1)
		}
		texts = append(texts, w.Text)
		back = append(back, i)
	}
	found := private.Find(texts)
	dx, dy := findMargin(p)
	out := make([]findMatchView, 0, len(found))
	for _, m := range found {
		var boxes []findBoxView
		var lastLine int
		var hasLine bool
		var union image.Rectangle
		flush := func() {
			if hasLine {
				boxes = append(boxes, boxFraction(union, picW, picH, dx, dy))
				hasLine = false
			}
		}
		for _, idx := range m.Words {
			if idx < 0 || idx >= len(back) || back[idx] < 0 {
				continue
			}
			w := words[back[idx]]
			if hasLine && w.Line == lastLine {
				union = union.Union(w.Box)
				continue
			}
			flush()
			lastLine, hasLine = w.Line, true
			union = w.Box
		}
		flush()
		if len(boxes) > 0 {
			out = append(out, findMatchView{Kind: m.Kind, Boxes: boxes})
		}
	}
	return out
}

// findMargin is the 0.5 mm around a found box in fractions of the shown page,
// along each axis.
func findMargin(p scan.Page) (dx, dy float64) {
	w, h := p.Size()
	if w <= 0 || h <= 0 {
		return 0, 0
	}
	if p.Rotate == 90 || p.Rotate == 270 {
		w, h = h, w
	}
	dpi := p.DPI
	if dpi <= 0 {
		dpi = 300
	}
	return findMarginMM * float64(dpi) / (float64(w) * 25.4),
		findMarginMM * float64(dpi) / (float64(h) * 25.4)
}

// boxFraction maps a box of pixels of the shown picture into fractions of the
// shown page, grown by dx and dy and kept inside the page so the black out
// route takes it as it is.
func boxFraction(r image.Rectangle, picW, picH int, dx, dy float64) findBoxView {
	x := float64(r.Min.X)/float64(picW) - dx
	y := float64(r.Min.Y)/float64(picH) - dy
	x2 := float64(r.Max.X)/float64(picW) + dx
	y2 := float64(r.Max.Y)/float64(picH) + dy
	x, y = clamp01(x), clamp01(y)
	x2, y2 = clamp01(x2), clamp01(y2)
	return findBoxView{X: x, Y: y, W: x2 - x, H: y2 - y}
}
