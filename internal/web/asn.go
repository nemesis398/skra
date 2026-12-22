// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/http"

	"github.com/nemesis398/skra/internal/config"
	"github.com/nemesis398/skra/internal/labels"
	"github.com/nemesis398/skra/internal/store"
)

const (
	asnNoAnswerText = "Paperless did not answer, so skrá cannot tell which numbers are free."
	asnNoRangeText  = "skrá has no ASN range in its config."
	asnNoSheetText  = "There is no sheet to print again yet. Make the next sheet first."
	asnNoReadText   = "skrá could not read the printed ranges. Try again."
)

// asnView is the Settings tab's ASN labels section: the last printed number, 0
// when none was printed, and whether the person has a sheet to print again.
type asnView struct {
	Last    int
	HasLast bool
}

// asnNextView is the next free number for a sticker by hand, or why there is
// none to show.
type asnNextView struct {
	Next int
	Err  string
}

func (s *Server) asnRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /settings/asn", s.asnNext)
	mux.HandleFunc("POST /settings/asn/sheet", s.asnSheet)
	mux.HandleFunc("POST /settings/asn/again", s.asnAgain)
}

// paperlessSet reports whether this skrá has a Paperless to share labels
// through, from the person's desk or the config a test set up without a desk.
func (s *Server) paperlessSet(d *desk) bool {
	return d.paperless != nil || s.cfg.Paperless != nil
}

// fillASN fills the Settings tab's label part. The next free number is left
// to its own fragment, as asking Paperless may take a while.
func (s *Server) fillASN(ctx context.Context, person string, d *desk, v *view) {
	v.ASNNote = s.cfg.ASNElsewhere && s.paperlessSet(d)
	ar := s.cfg.ASNRange
	if ar == nil {
		return
	}
	av := &asnView{Last: ar.Printed}
	if s.deps.Store != nil {
		if high, err := s.deps.Store.HighestPrinted(ctx); err == nil && high > av.Last {
			av.Last = high
		}
		if ranges, err := s.deps.Store.PrintedRanges(ctx, person); err == nil && len(ranges) > 0 {
			av.HasLast = true
		}
	}
	v.ASN = av
}

// asnTaken is the highest number of the range that is no longer free: the
// highest of what Paperless holds in it, what was printed before skrá kept
// count and what skrá printed since, or one below the start when there is
// none. The next free number and the next sheet both begin above it.
func (s *Server) asnTaken(ctx context.Context, ar config.ASNRange, highest int) (int, error) {
	taken := max(ar.From-1, ar.Printed, highest)
	if s.deps.Store == nil {
		return taken, nil
	}
	printed, err := s.deps.Store.HighestPrinted(ctx)
	return max(taken, printed), err
}

// asnNext answers the Settings tab's fragment with the next free number for
// a sticker by hand, one above asnTaken.
func (s *Server) asnNext(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	ar := s.cfg.ASNRange
	if ar == nil {
		reply(w, http.StatusNotFound, asnNoRangeText)
		return
	}
	v := asnNextView{}
	if d.paperless == nil {
		v.Err = asnNoAnswerText
		s.fragment(w, "asnNext", v, renderFailedText)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), paperlessTimeout)
	defer cancel()
	highest, err := d.paperless.HighestASN(ctx, ar.From, ar.To)
	if err != nil {
		v.Err = asnNoAnswerText
		s.fragment(w, "asnNext", v, renderFailedText)
		return
	}
	taken, err := s.asnTaken(ctx, *ar, highest)
	switch {
	case err != nil:
		log.Printf("skra: the next free ASN: %v", err)
		v.Err = asnNoReadText
	case taken >= ar.To:
		v.Err = fmt.Sprintf("The range has no free number after %d.", taken)
	default:
		v.Next = taken + 1
	}
	s.fragment(w, "asnNext", v, renderFailedText)
}

// asnSheet makes the next sheet of labels: it asks Paperless for the highest
// number in the range, reserves the first range after every printed range and
// after Paperless, records it, and writes the PDF into the answer.
func (s *Server) asnSheet(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	ar := s.cfg.ASNRange
	if ar == nil {
		reply(w, http.StatusNotFound, asnNoRangeText)
		return
	}
	if d.paperless == nil {
		s.record(r, "asn.sheet", "Paperless", "", errors.New(asnNoAnswerText))
		scanReply(w, http.StatusBadGateway, asnNoAnswerText, "away")
		return
	}
	if s.deps.Store == nil {
		s.record(r, "asn.sheet", "Paperless", "", errors.New("no store"))
		scanReply(w, http.StatusInternalServerError, "skrá cannot keep the printed ranges. Check its state directory.", "bad")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), paperlessTimeout)
	defer cancel()
	highest, err := d.paperless.HighestASN(ctx, ar.From, ar.To)
	if err != nil {
		s.record(r, "asn.sheet", "Paperless", "", errors.New(asnNoAnswerText))
		scanReply(w, http.StatusBadGateway, asnNoAnswerText, "away")
		return
	}
	taken, err := s.asnTaken(r.Context(), *ar, highest)
	if err != nil {
		s.record(r, "asn.sheet", "ASN labels", "", err)
		scanReply(w, http.StatusInternalServerError, asnNoReadText, "bad")
		return
	}
	rng, err := s.deps.Store.ReserveASN(r.Context(), s.person(r).Name, taken, labels.PerSheet, ar.To)
	if errors.Is(err, store.ErrRangePastEnd) {
		msg := fmt.Sprintf("The next sheet of %d labels would pass the end of the range, %d.", labels.PerSheet, ar.To)
		s.record(r, "asn.sheet", fmt.Sprintf("ASN %d-%d", ar.From, ar.To), msg, err)
		scanReply(w, http.StatusConflict, msg, "need")
		return
	}
	if err != nil {
		s.record(r, "asn.sheet", "ASN labels", "", err)
		scanReply(w, http.StatusInternalServerError, "skrá could not keep the printed range. Try again.", "bad")
		return
	}
	var pdf bytes.Buffer
	if err := labels.Sheet(&pdf, rng.First); err != nil {
		s.record(r, "asn.sheet", fmt.Sprintf("ASN %05d-%05d", rng.First, rng.Last), "", err)
		scanReply(w, http.StatusInternalServerError, "skrá could not draw the sheet. Try again.", "bad")
		return
	}
	name := asnFileName(rng)
	s.record(r, "asn.sheet", fmt.Sprintf("ASN %05d-%05d", rng.First, rng.Last), name, nil)
	writeASNPDF(w, name, pdf.Bytes())
}

// asnAgain writes the last sheet the person printed, without taking a new
// range.
func (s *Server) asnAgain(w http.ResponseWriter, r *http.Request) {
	if s.cfg.ASNRange == nil {
		reply(w, http.StatusNotFound, asnNoRangeText)
		return
	}
	if s.deps.Store == nil {
		s.record(r, "asn.sheet", "ASN labels", "", errors.New("no store"))
		scanReply(w, http.StatusInternalServerError, "skrá cannot keep the printed ranges. Check its state directory.", "bad")
		return
	}
	ranges, err := s.deps.Store.PrintedRanges(r.Context(), s.person(r).Name)
	if err != nil {
		s.record(r, "asn.sheet", "ASN labels", "again", err)
		scanReply(w, http.StatusInternalServerError, asnNoReadText, "bad")
		return
	}
	if len(ranges) == 0 {
		s.record(r, "asn.sheet", "ASN labels", "again", errors.New(asnNoSheetText))
		scanReply(w, http.StatusConflict, asnNoSheetText, "need")
		return
	}
	last := ranges[len(ranges)-1]
	var pdf bytes.Buffer
	if err := labels.Sheet(&pdf, last.First); err != nil {
		s.record(r, "asn.sheet", fmt.Sprintf("ASN %05d-%05d", last.First, last.Last), "again", err)
		scanReply(w, http.StatusInternalServerError, "skrá could not draw the sheet. Try again.", "bad")
		return
	}
	name := asnFileName(last)
	s.record(r, "asn.sheet", fmt.Sprintf("ASN %05d-%05d", last.First, last.Last), "again", nil)
	writeASNPDF(w, name, pdf.Bytes())
}

// asnFileName is the download's name, holding the first and last number of
// the sheet.
func asnFileName(r store.ASNRange) string {
	return fmt.Sprintf("asn-%05d-%05d.pdf", r.First, r.Last)
}

// writeASNPDF answers with the sheet as a download.
func writeASNPDF(w http.ResponseWriter, name string, pdf []byte) {
	h := w.Header()
	h.Set("Content-Type", "application/pdf")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Write(pdf)
}
