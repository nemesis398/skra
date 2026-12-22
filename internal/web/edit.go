// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/nemesis398/skra/internal/scan"
)

// editRefusal is a bad crop, angle or box that the handler answers with its
// sentence and 400, without changing the page.
type editRefusal string

func (r editRefusal) Error() string { return string(r) }

// errPageChanged refuses an area that was drawn on a picture of the page as it
// was before its last turn, mirror, angle or crop.
var errPageChanged = errors.New("the page has changed since the area was drawn")

const rectEps = 1e-9

// editPointView and editBoxView are the edits route's JSON: points and boxes
// in fractions of the straightened, uncropped page as shown.
type editPointView struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type editBoxView [4]editPointView

type editRectView struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type pageEditsView struct {
	Straighten float64       `json:"straighten"`
	Crop       *editRectView `json:"crop"`
	Boxes      []editBoxView `json:"boxes"`
	Keys       []string      `json:"keys"` // the name of each box, to remove it by
}

// uprightPoint maps a point of the shown page, with only its quarter turn
// and mirror, into the straightened, unmirrored, unturned picture where a
// crop is stored. ToSource does the mapping when straighten and crop are off.
func uprightPoint(p scan.Page, v scan.Point) scan.Point {
	q := p
	q.Straighten, q.Crop, q.Boxes = 0, nil, nil
	return q.ToSource(v)
}

// shownPoint maps a point of the straightened, unmirrored, unturned picture
// into the page as shown, with only its quarter turn and mirror.
func shownPoint(p scan.Page, v scan.Point) scan.Point {
	q := p
	q.Straighten, q.Crop, q.Boxes = 0, nil, nil
	return q.FromSource(v)
}

// uncroppedPoint maps a point of the scanned picture into the straightened,
// uncropped page as shown.
func uncroppedPoint(p scan.Page, v scan.Point) scan.Point {
	q := p
	q.Crop = nil
	return q.FromSource(v)
}

func clamp01(v float64) float64 { return max(0, min(1, v)) }

// rectCorners returns the bounds of a rectangle's four corners after f.
func rectCorners(p scan.Page, x, y, w, h float64, f func(scan.Page, scan.Point) scan.Point) scan.Rect {
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for _, pt := range [4]scan.Point{{X: x, Y: y}, {X: x + w, Y: y}, {X: x + w, Y: y + h}, {X: x, Y: y + h}} {
		q := f(p, pt)
		minX, maxX = min(minX, q.X), max(maxX, q.X)
		minY, maxY = min(minY, q.Y), max(maxY, q.Y)
	}
	return scan.Rect{X: minX, Y: minY, W: maxX - minX, H: maxY - minY}
}

// storedCrop maps a crop drawn on the page as shown into the fractions of
// the straightened, unmirrored, unturned picture, keeping it a rectangle.
func storedCrop(p scan.Page, x, y, w, h float64) scan.Rect {
	r := rectCorners(p, x, y, w, h, uprightPoint)
	r.X, r.Y = clamp01(r.X), clamp01(r.Y)
	if r.X+r.W > 1 {
		r.W = 1 - r.X
	}
	if r.Y+r.H > 1 {
		r.H = 1 - r.Y
	}
	// The smallest crop checkPage keeps is one percent; rounding at a mirror
	// or a quarter turn can shave a floating point sliver off that edge.
	const minCrop = 0.01
	if r.W < minCrop && r.W > minCrop-1e-6 {
		r.W = minCrop
		if r.X+r.W > 1 {
			r.X = 1 - r.W
		}
	}
	if r.H < minCrop && r.H > minCrop-1e-6 {
		r.H = minCrop
		if r.Y+r.H > 1 {
			r.Y = 1 - r.H
		}
	}
	return r
}

// readRect reads x, y, w and h of the form as fractions of the page. It
// returns the sentence to show when one is missing, not a number, or not
// inside the page.
func readRect(r *http.Request, what string) (x, y, w, h float64, refusal string) {
	parse := func(name string) (float64, bool) {
		raw := strings.TrimSpace(r.PostFormValue(name))
		if raw == "" {
			return 0, false
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return v, true
	}
	var ok bool
	if x, ok = parse("x"); !ok {
		return 0, 0, 0, 0, "The " + what + " needs x, y, w and h as fractions of the page."
	}
	if y, ok = parse("y"); !ok {
		return 0, 0, 0, 0, "The " + what + " needs x, y, w and h as fractions of the page."
	}
	if w, ok = parse("w"); !ok {
		return 0, 0, 0, 0, "The " + what + " needs x, y, w and h as fractions of the page."
	}
	if h, ok = parse("h"); !ok {
		return 0, 0, 0, 0, "The " + what + " needs x, y, w and h as fractions of the page."
	}
	if x < 0 || y < 0 || w <= 0 || h <= 0 || x+w > 1+rectEps || y+h > 1+rectEps {
		return 0, 0, 0, 0, "The " + what + " must lie inside the page."
	}
	return x, y, w, h, ""
}

// parseAngle reads the new straighten angle, one decimal, from -15 to 15.
func parseAngle(raw string) (float64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < -15 || v > 15 {
		return 0, false
	}
	v = math.Round(v*10) / 10
	if v == 0 {
		v = 0 // no negative zero in the manifest
	}
	return v, true
}

func (s *Server) editRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /scan/{id}/page/{n}/edits", s.pageEdits)
	mux.HandleFunc("POST /scan/{id}/page/{n}/crop", s.cropPage)
	mux.HandleFunc("POST /scan/{id}/page/{n}/straighten", s.straightenPage)
	mux.HandleFunc("POST /scan/{id}/page/{n}/black", s.blackPage)
	mux.HandleFunc("POST /scan/{id}/page/{n}/find", s.findPage)
	mux.HandleFunc("POST /scan/{id}/page/{n}/edge", s.edgePage)
	mux.HandleFunc("POST /scan/{id}/page/{n}/split", s.splitPage)
}

// splitPage cuts a page in half, or both sides of a folded sheet into their
// four pages. For a folded sheet inside names the file of page n+1, so a page
// dropped in another tab is not taken for the inside.
func (s *Server) splitPage(w http.ResponseWriter, r *http.Request) {
	foldedRaw := r.PostFormValue("folded")
	if foldedRaw != "true" && foldedRaw != "false" {
		scanReply(w, http.StatusBadRequest, "folded is true or false.", "bad")
		return
	}
	folded := foldedRaw == "true"
	d := s.desk(r)
	sess, release, ok := d.claim(w, r.PathValue("id"))
	if !ok {
		return
	}
	defer release()
	n, ok := pageNumber(w, r, sess)
	if !ok {
		return
	}
	what := fmt.Sprintf("page %d", n)
	detail := fmt.Sprintf("page %d · scan %s", n, sess.ID)
	var err error
	if folded {
		inside := r.PostFormValue("inside")
		pages := sess.PageList()
		if n < len(pages) && pages[n].File != inside {
			err = scan.ErrMoved
		}
	}
	if err == nil {
		err = sess.Split(n, r.PostFormValue("file"), folded)
	}
	if err != nil {
		s.record(r, "scan.split", sess.Scanner.Name, detail, err)
		switch {
		case errors.Is(err, scan.ErrNoInside):
			scanReply(w, http.StatusBadRequest, err.Error(), "need")
		case errors.Is(err, scan.ErrTooManyPages):
			scanReply(w, http.StatusConflict, err.Error(), "need")
		default:
			s.editFailed(w, d, sess, what, err, "Could not split the page. Try again.")
		}
		return
	}
	s.record(r, "scan.split", sess.Scanner.Name, detail, nil)
	d.lookAt(sess)
	d.sendChanged(sess)
	d.refresh()
	scanReply(w, http.StatusOK, fmt.Sprintf("Split page %d.", n), "")
}

// pageUpdate applies fn to page n through Session.Update, with the file the
// request names, records the action and answers done with the page number.
func (s *Server) pageUpdate(w http.ResponseWriter, r *http.Request, action, done, failed string, fn func(*scan.Page) error) {
	d := s.desk(r)
	sess, release, ok := d.claim(w, r.PathValue("id"))
	if !ok {
		return
	}
	defer release()
	n, ok := pageNumber(w, r, sess)
	if !ok {
		return
	}
	what := fmt.Sprintf("page %d", n)
	detail := fmt.Sprintf("page %d · scan %s", n, sess.ID)
	if err := sess.Update(n, r.PostFormValue("file"), fn); err != nil {
		s.record(r, action, sess.Scanner.Name, detail, err)
		var refusal editRefusal
		if errors.As(err, &refusal) {
			scanReply(w, http.StatusBadRequest, refusal.Error(), "bad")
			return
		}
		if errors.Is(err, errPageChanged) {
			scanReply(w, http.StatusConflict, changedPageText, "need")
			return
		}
		s.editFailed(w, d, sess, what, err, failed)
		return
	}
	s.record(r, action, sess.Scanner.Name, detail, nil)
	d.lookAt(sess)
	d.refresh()
	scanReply(w, http.StatusOK, fmt.Sprintf(done, n), "")
}

// pageEdits answers the edits of a page in the fractions of the
// straightened, uncropped page as shown, so the page can draw them.
func (s *Server) pageEdits(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.desk(r).findScan(w, r.PathValue("id"))
	if !ok {
		return
	}
	n, ok := pageNumber(w, r, sess)
	if !ok {
		return
	}
	pages := sess.PageList()
	if n > len(pages) {
		scanReply(w, http.StatusNotFound, noPageText, "need")
		return
	}
	p := pages[n-1]
	view := pageEditsView{Straighten: p.Straighten, Boxes: make([]editBoxView, 0, len(p.Boxes)), Keys: make([]string, 0, len(p.Boxes))}
	if p.Crop != nil {
		r := rectCorners(p, p.Crop.X, p.Crop.Y, p.Crop.W, p.Crop.H, shownPoint)
		view.Crop = &editRectView{X: r.X, Y: r.Y, W: r.W, H: r.H}
	}
	for _, box := range p.Boxes {
		var b editBoxView
		for i, pt := range box {
			v := uncroppedPoint(p, pt)
			b[i] = editPointView{X: v.X, Y: v.Y}
		}
		view.Boxes = append(view.Boxes, b)
		view.Keys = append(view.Keys, box.Key())
	}
	data, err := json.Marshal(view)
	if err != nil {
		scanReply(w, http.StatusInternalServerError, "Could not read the edits of the page. Try again.", "bad")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

// edgePage finds the edge of the sheet on a page of any scan and stores the
// crop and angle, or leaves the page whole when it is not sure.
func (s *Server) edgePage(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	sess, release, ok := d.claim(w, r.PathValue("id"))
	if !ok {
		return
	}
	defer release()
	n, ok := pageNumber(w, r, sess)
	if !ok {
		return
	}
	what := fmt.Sprintf("page %d", n)
	detail := fmt.Sprintf("page %d · scan %s", n, sess.ID)
	p := sess.PageList()[n-1]
	// The crop belongs to the picture that was looked at, named or not.
	file := cmp.Or(r.PostFormValue("file"), p.File)
	straighten, crop, sure, err := findEdge(sess, p)
	if err == nil {
		err = sess.Update(n, file, func(q *scan.Page) error {
			applyEdge(q, straighten, crop, sure)
			return nil
		})
		if err == nil {
			s.record(r, "scan.edge", sess.Scanner.Name, detail, nil)
			d.lookAt(sess)
			d.refresh()
			if sure {
				scanReply(w, http.StatusOK, fmt.Sprintf("Cropped page %d to its edge.", n), "")
			} else {
				scanReply(w, http.StatusOK, edgeUnsureText(n), "need")
			}
			return
		}
	}
	s.record(r, "scan.edge", sess.Scanner.Name, detail, err)
	s.editFailed(w, d, sess, what, err, "Could not find the edge of the page. Try again.")
}

// namesPicture reports whether the request names the picture an area was drawn
// on, and refuses it otherwise. Two pages that lie the same way have the same
// ViewKey, so only the file tells which of them is meant after a drop.
func namesPicture(w http.ResponseWriter, r *http.Request) bool {
	if r.PostFormValue("file") != "" {
		return true
	}
	scanReply(w, http.StatusConflict, changedPageText, "need")
	return false
}

// cropPage crops a page to a rectangle drawn on the straightened, uncropped
// page as shown, or brings the whole page back with whole=true. view is the
// ViewKey of the page the rectangle was drawn on, and file names its picture.
func (s *Server) cropPage(w http.ResponseWriter, r *http.Request) {
	whole := r.PostFormValue("whole")
	if whole != "" && whole != "true" && whole != "false" {
		scanReply(w, http.StatusBadRequest, "whole is true or nothing.", "bad")
		return
	}
	if whole == "true" {
		s.pageUpdate(w, r, "scan.crop", "Removed the crop and straightening from page %d.", "Could not crop the page. Try again.",
			func(p *scan.Page) error {
				p.Crop, p.Straighten, p.Sheet = nil, 0, ""
				return nil
			})
		return
	}
	if !namesPicture(w, r) {
		return
	}
	view := r.PostFormValue("view")
	x, y, width, height, refusal := readRect(r, "crop")
	if refusal != "" {
		scanReply(w, http.StatusBadRequest, refusal, "bad")
		return
	}
	if width < 0.01 || height < 0.01 {
		scanReply(w, http.StatusBadRequest, "The crop must keep at least one percent of the page in each direction.", "bad")
		return
	}
	s.pageUpdate(w, r, "scan.crop", "Cropped page %d.", "Could not crop the page. Try again.",
		func(p *scan.Page) error {
			if p.ViewKey() != view {
				return errPageChanged
			}
			c := storedCrop(*p, x, y, width, height)
			if c.W < 0.01 || c.H < 0.01 || c.X < 0 || c.Y < 0 || c.X+c.W > 1+rectEps || c.Y+c.H > 1+rectEps {
				return editRefusal("The crop must lie inside the page and keep at least one percent in each direction.")
			}
			p.Crop, p.Sheet = &c, "" // a person decided, so no word about the edge
			return nil
		})
}

// straightenPage sets the angle of a page to by degrees, one decimal, from
// -15 to 15.
func (s *Server) straightenPage(w http.ResponseWriter, r *http.Request) {
	angle, ok := parseAngle(r.PostFormValue("by"))
	if !ok {
		scanReply(w, http.StatusBadRequest, "The angle must be a number from -15 to 15 degrees.", "bad")
		return
	}
	s.pageUpdate(w, r, "scan.straighten", "Straightened page %d.", "Could not straighten the page. Try again.",
		func(p *scan.Page) error {
			p.Straighten, p.Sheet = angle, "" // a person decided, so no look for the edge
			return nil
		})
}

// blackPage adds a black box drawn on the page as shown, stored in the
// scanned picture through ToSource, or removes the box named by remove. view
// is the ViewKey of the page the box was drawn on; a box to remove is named by
// its corners, so a second click cannot take its neighbor.
func (s *Server) blackPage(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		scanReply(w, http.StatusBadRequest, "The form could not be read. Reload the page and try again.", "bad")
		return
	}
	if !namesPicture(w, r) {
		return
	}
	if vals, removing := r.PostForm["remove"]; removing {
		s.pageUpdate(w, r, "scan.black", "Removed the black box from page %d.", "Could not remove the black box. Try again.",
			func(p *scan.Page) error {
				index := slices.IndexFunc(p.Boxes, func(q scan.Quad) bool { return q.Key() == vals[0] })
				if index < 0 {
					return editRefusal("There is no such black box on this page. Look at the page again.")
				}
				p.Boxes = slices.Delete(p.Boxes, index, index+1)
				return nil
			})
		return
	}
	view := r.PostFormValue("view")
	x, y, width, height, refusal := readRect(r, "box")
	if refusal != "" {
		scanReply(w, http.StatusBadRequest, refusal, "bad")
		return
	}
	s.pageUpdate(w, r, "scan.black", "Blacked out an area on page %d.", "Could not black out the area. Try again.",
		func(p *scan.Page) error {
			if p.ViewKey() != view {
				return errPageChanged
			}
			if len(p.Boxes) >= 200 {
				return editRefusal("A page holds at most 200 boxes.")
			}
			var q scan.Quad
			for i, pt := range [4]scan.Point{{X: x, Y: y}, {X: x + width, Y: y}, {X: x + width, Y: y + height}, {X: x, Y: y + height}} {
				// On a straightened page a corner can lie outside the scanned
				// picture. It stays there, so that the sides stay straight.
				q[i] = p.ToSource(pt)
			}
			p.Boxes = append(p.Boxes, q)
			return nil
		})
}
