// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"

	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/scan"
)

// uprightRunningText is the message of the strip while turn all upright runs.
const uprightRunningText = "Turning pages upright…"

// uprightAvailable reports whether Tesseract is there to turn pages upright.
// A fake in tests stands in for it, so any helper that is not a plain Set is
// taken to have it.
func (s *Server) uprightAvailable() bool {
	switch h := s.deps.Helpers.(type) {
	case nil:
		return false
	case helper.Set:
		return h.Tesseract != ""
	case *helper.Set:
		return h != nil && h.Tesseract != ""
	}
	return true
}

// uprightScan turns every page that goes out upright with Tesseract. It holds
// the scan as a save does, runs outside the request and shows its state in the
// strip's message line. Each page is changed and saved by itself, so a stop in
// the middle leaves a scan that works.
func (s *Server) uprightScan(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	if !s.uprightAvailable() {
		scanReply(w, http.StatusConflict, (&helper.Missing{Program: "tesseract"}).Error(), "need")
		return
	}
	sess, release, ok := d.claim(w, r.PathValue("id"))
	if !ok {
		return
	}
	d.scanMu.Lock()
	j := d.jobOf(sess)
	d.scanMu.Unlock()
	s.record(r, "scan.upright", sess.Scanner.Name, "scan "+sess.ID, nil)
	s.setScan(d, j, uprightRunningText, "", false)
	s.waits.Add(1)
	releaseIdle := s.holdIdle()
	go func() {
		defer s.waits.Done()
		defer releaseIdle()
		defer func() {
			release()
			d.refresh()
		}()
		turned, total := d.turnAllUpright(s.waitCtx, sess)
		s.setScan(d, j, fmt.Sprintf("Turned %d of %d pages.", turned, total), "", false)
	}()
	scanReply(w, http.StatusAccepted, uprightRunningText, "")
}

// turnAllUpright turns the pages of sess that go out and are not yet upright
// with the helper, and returns how many of them it turned and how many were
// considered. A page left out, as blank or by hand, needs no turn; a blank one
// that was kept goes out and is turned like any other. A missing
// or failing Tesseract leaves a page as it was and does not stop the others.
func (d *desk) turnAllUpright(ctx context.Context, sess *scan.Session) (turned, total int) {
	was := map[string]int{} // by file
	for _, p := range sess.PageList() {
		was[p.File] = p.Rotate
	}
	// Let a look that already waits on a page finish first, so no page is
	// turned twice. What it turns meanwhile counts as turned.
	if !d.waitLook(ctx, sess) {
		return 0, 0
	}
	for _, p := range sess.PageList() {
		if p.Skip {
			continue
		}
		total++
		if p.Turn == turnUpright && p.Turned {
			if p.Rotate != was[p.File] {
				turned++
			}
			continue
		}
		turn, sure, err := d.uprightTurn(ctx, sess, p)
		if err != nil {
			if ctx.Err() != nil {
				return turned, total
			}
			var missing *helper.Missing
			if !errors.As(err, &missing) {
				log.Printf("skra: turning scan %s page %s upright: %v", sess.ID, p.File, err)
			}
			continue
		}
		if !sure || !validTurn(turn) {
			// Not sure: the page stays as it was, and the wish is done.
			_ = setPageFields(sess, p.File, func(q *scan.Page) {
				if q.Turn == p.Turn && !q.Turned {
					q.Turn = turnUpright
					q.Turned = true
				}
			})
			continue
		}
		changed := turn != p.Rotate
		err = setPageFields(sess, p.File, func(q *scan.Page) {
			if q.Turn == turnUpright && q.Turned {
				return
			}
			if q.EditKey() != p.EditKey() {
				return
			}
			q.Rotate = turn
			q.Turn = turnUpright
			q.Turned = true
		})
		if err != nil {
			if errors.Is(err, scan.ErrGone) || errors.Is(err, scan.ErrSending) {
				return turned, total
			}
			log.Printf("skra: turning scan %s page %s upright: %v", sess.ID, p.File, err)
			continue
		}
		if changed {
			turned++
		}
		d.refresh()
	}
	return turned, total
}
