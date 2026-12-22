// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"image"
	"net/http"

	"github.com/nemesis398/skra/internal/scan"
)

// needsBlankLook reports whether a person's scan form asked for blank pages to
// be left out and the page has not been looked at yet.
func needsBlankLook(_ *desk, _ string, p scan.Page) bool { return p.BlankLook }

// lookBlank reads the page and, when it is blank, leaves it out. It needs no
// outside program; the picture is judged by scan.Blank.
func lookBlank(ctx context.Context, _ *desk, sess *scan.Session, p scan.Page) error {
	var blank bool
	err := sess.WithPicture(p, func(img image.Image, np scan.Page) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		blank = scan.Blank(img, np.DPI)
		return nil
	})
	if err != nil {
		return err
	}
	return setPageFields(sess, p.File, func(q *scan.Page) {
		if !q.BlankLook {
			return // looked at or kept by hand since
		}
		q.BlankLook = false
		q.Blank = blank
		if blank {
			q.Skip = true
		}
	})
}

// skipPage leaves a page out or takes it back, by skip=true or skip=false,
// and names the picture it was clicked on with file. To keep a separator sheet
// that is not left out is to make it an ordinary page; one that was left out
// is taken back as the separator it was.
func (s *Server) skipPage(w http.ResponseWriter, r *http.Request) {
	var skip bool
	switch r.PostFormValue("skip") {
	case "true":
		skip = true
	case "false":
		skip = false
	default:
		scanReply(w, http.StatusBadRequest, "skip is true or false.", "bad")
		return
	}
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
	err := sess.Update(n, r.PostFormValue("file"), func(p *scan.Page) error {
		p.KeepSeparator = !skip && (p.KeepSeparator || p.Separator && !p.Skip)
		p.Skip = skip
		p.BlankLook = false // a person's choice is final; it is never looked at again
		return nil
	})
	if err != nil {
		s.record(r, "scan.skip", sess.Scanner.Name, detail, err)
		s.editFailed(w, d, sess, what, err, "Could not change the page. Try again.")
		return
	}
	s.record(r, "scan.skip", sess.Scanner.Name, detail, nil)
	d.sendChanged(sess)
	d.refresh()
	d.lookAt(sess) // a page taken back may still wait for its turn
	done := "Left out page %d."
	if !skip {
		done = "Kept page %d."
	}
	scanReply(w, http.StatusOK, fmt.Sprintf(done, n), "")
}
