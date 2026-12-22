// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/nemesis398/skra/internal/scan"
)

// searchableTimeout bounds the reading of one page for a searchable PDF.
const searchableTimeout = 60 * time.Second

// savedWords returns the reader of the words of each page of a save of n pages.
// The line of the scan says which page is being read, until done brings back
// the line before. A page that cannot be read is saved without text, and its
// number joins unread. Only the end of ctx ends the save.
func (s *Server) savedWords(ctx context.Context, d *desk, sess *scan.Session, n int, unread *[]int) (words func(scan.Page) ([]scan.Word, error), done func()) {
	d.scanMu.Lock()
	j := d.jobOf(sess)
	msg, class := j.msg, j.class
	d.scanMu.Unlock()
	page := 0
	done = func() { s.setScan(d, j, msg, class, false) }
	words = func(p scan.Page) ([]scan.Word, error) {
		page++
		s.setScan(d, j, fmt.Sprintf("Reading page %d of %d.", page, n), "", false)
		pctx, cancel := context.WithTimeout(ctx, searchableTimeout)
		defer cancel()
		// Read as it is shown, so a black box hides what is under it.
		found, w, h, err := d.readPageWords(pctx, sess, p)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			log.Printf("skra: could not read page %d of a scan for its text", page)
			*unread = append(*unread, page)
			return nil, nil
		}
		out := make([]scan.Word, len(found))
		for i, word := range found {
			b := word.Box
			out[i] = scan.Word{Text: word.Text,
				X: float64(b.Min.X) / float64(w), Y: float64(b.Min.Y) / float64(h),
				W: float64(b.Dx()) / float64(w), H: float64(b.Dy()) / float64(h)}
		}
		return out, nil
	}
	return words, done
}

// unreadText is what the answer of a save says about pages without text.
func unreadText(pages []int) string {
	switch len(pages) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf(" Page %d could not be read, so it has no searchable text.", pages[0])
	}
	return fmt.Sprintf(" %d pages could not be read, so they have no searchable text.", len(pages))
}
