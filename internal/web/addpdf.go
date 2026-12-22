// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/nemesis398/skra/internal/escl"
	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/scan"
)

const (
	// pdfScannerName is the scanner of a scan that began with a PDF file. It
	// has no address, so no scanner can add pages to that scan.
	pdfScannerName = "a PDF file"
	// pdfDPI is the resolution a PDF page is drawn at when it fits.
	pdfDPI = 300
	// pdfMinDPI is the lowest resolution a page is drawn at. A page that is
	// still over pdfMaxPixels at this resolution is refused.
	pdfMinDPI = 36
	// pdfMaxPixels caps one drawn page at 60 megapixels.
	pdfMaxPixels = 60_000_000
	// pdfMaxPages is the most pages one PDF may hold: what a scan holds, so
	// that a longer one is not drawn only to be cut off.
	pdfMaxPages = 200
	// pdfPageTimeout bounds the size lookup and the drawing of one page.
	pdfPageTimeout = 60 * time.Second
)

// maxPDFUpload is the largest PDF that can be added. A variable so a test can
// lower it.
var maxPDFUpload int64 = 100 << 20

const (
	pdfTooLargeText       = "PDF files up to 100 MB can be added."
	pdfOnlyText           = "Only a PDF can be added here."
	pdfLockedText         = "This PDF is locked with a password. Remove it first, then add the file again."
	pdfTooManyPagesText   = "A PDF of up to 200 pages can be added."
	pdfNoRoomFormat       = "This PDF has %s and this scan has %s. A scan holds at most %d. Save this scan first, then add the file again."
	pdfNoPagesText        = "This PDF has no pages."
	pdfPageTooLargeFormat = "Page %d of the PDF is too large to add."
	pdfScanMoreText       = "This scan began with a PDF file, so a scanner cannot add to it. Add another PDF."
	pdfStartingText       = "Adding the PDF…"
	pdfReadFailedText     = "The PDF could not be read. Check that it is a PDF and try again."
)

// pdfHelper is the part of the outside programs that adds PDF pages. The
// helpers of other pages need not have it.
type pdfHelper interface {
	PDFPages(ctx context.Context, pdf string) (int, error)
	PDFPageSize(ctx context.Context, pdf string, page int) (float64, float64, error)
	DrawPDF(ctx context.Context, pdf string, page, dpi int) (io.ReadCloser, error)
}

// pdfHelpers returns the programs that read and draw a PDF, or the missing
// program when skrá cannot add a PDF here. A fake that is not a Set is taken
// to have them.
func (s *Server) pdfHelpers() (pdfHelper, *helper.Missing) {
	h := s.deps.Helpers
	if h == nil {
		return nil, &helper.Missing{Program: "pdftoppm"}
	}
	check := func(set helper.Set) *helper.Missing {
		if set.Draw == "" {
			return &helper.Missing{Program: "pdftoppm"}
		}
		if set.Info == "" {
			return &helper.Missing{Program: "pdfinfo"}
		}
		return nil
	}
	var missing *helper.Missing
	switch set := h.(type) {
	case helper.Set:
		missing = check(set)
	case *helper.Set:
		if set == nil {
			missing = &helper.Missing{Program: "pdftoppm"}
		} else {
			missing = check(*set)
		}
	}
	if missing != nil {
		return nil, missing
	}
	ph, ok := h.(pdfHelper)
	if !ok {
		return nil, &helper.Missing{Program: "pdftoppm"}
	}
	return ph, nil
}

func (s *Server) pdfAvailable() bool {
	_, missing := s.pdfHelpers()
	return missing == nil
}

// addPDF takes a multipart upload, session first and file last, into a
// session's directory. When the scan made for it has no pages, a refused
// upload discards it again. The request answers once the upload is there and
// its pages are counted; the pages are drawn in the background as a scan job.
func (s *Server) addPDF(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	if d.scans == nil {
		scanReply(w, http.StatusServiceUnavailable, noScansText, "bad")
		return
	}
	limit := maxPDFUpload + formOverhead
	if r.ContentLength > limit {
		scanReply(w, http.StatusRequestEntityTooLarge, pdfTooLargeText, "need")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	// A refusal in the middle of an upload reads the rest first, so the browser
	// gets the answer and not a reset connection.
	w = &drainFirst{ResponseWriter: w, r: r}
	helpers, missing := s.pdfHelpers()
	if missing != nil {
		scanReply(w, http.StatusConflict, missing.Error(), "need")
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		scanReply(w, http.StatusBadRequest, notUploadText, "bad")
		return
	}

	var (
		sess     *scan.Session
		created  bool
		claimed  func()
		tempFile *os.File
		tempPath string
	)
	cleanup := func() {
		if tempFile != nil {
			_ = tempFile.Close()
			tempFile = nil
		}
		if tempPath != "" {
			_ = os.Remove(tempPath)
			tempPath = ""
		}
		if claimed != nil {
			claimed()
			claimed = nil
		}
		if created && sess != nil {
			if err := d.scans.Discard(sess.ID); err != nil && !errors.Is(err, os.ErrNotExist) {
				log.Printf("skra: discarding the PDF scan %s: %v", sess.ID, err)
			}
			d.forget(sess.ID)
			sess, created = nil, false
		}
	}
	setup := func(id string) bool {
		if id == "" {
			var err error
			sess, err = d.scans.New(escl.Scanner{Name: pdfScannerName}, escl.Settings{Resolution: pdfDPI})
			if err != nil {
				scanReply(w, http.StatusInternalServerError, "Could not keep the scan: "+err.Error(), "bad")
				return false
			}
			created = true
			id = sess.ID
		}
		// The new scan is claimed as well: an empty scan that nobody holds is
		// swept when a page connects.
		got, release, ok := d.claim(w, id)
		if !ok {
			cleanup()
			return false
		}
		sess, claimed = got, release
		f, err := sess.TempFile()
		if err != nil {
			cleanup()
			scanReply(w, http.StatusInternalServerError, "Could not keep the PDF file. Try again.", "bad")
			return false
		}
		tempFile, tempPath = f, f.Name()
		return true
	}

	var sawSession bool
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			cleanup()
			scanReply(w, http.StatusBadRequest, "No file came with the request.", "bad")
			return
		}
		if err != nil {
			cleanup()
			if isTooLarge(err) {
				scanReply(w, http.StatusRequestEntityTooLarge, pdfTooLargeText, "need")
			} else {
				scanReply(w, http.StatusBadRequest, notUploadText, "bad")
			}
			return
		}
		field := part.FormName()
		if field != "file" {
			raw, err := io.ReadAll(io.LimitReader(part, maxField))
			if err != nil || len(raw) >= maxField {
				cleanup()
				scanReply(w, http.StatusBadRequest, notUploadText, "bad")
				return
			}
			if field == "session" && !sawSession {
				sawSession = true
				if !setup(strings.TrimSpace(string(raw))) {
					return
				}
			}
			continue
		}
		if !sawSession {
			if !setup("") {
				return
			}
		}

		counted := &capReader{r: part, max: maxPDFUpload}
		br := bufio.NewReaderSize(counted, sniffLen)
		head, err := br.Peek(sniffLen)
		switch {
		case isTooLarge(err):
			cleanup()
			scanReply(w, http.StatusRequestEntityTooLarge, pdfTooLargeText, "need")
			return
		case err != nil && err != io.EOF:
			cleanup()
			scanReply(w, http.StatusBadRequest, "The file could not be read. Try again.", "bad")
			return
		case sniffFormat(head) != "application/pdf":
			cleanup()
			scanReply(w, http.StatusUnsupportedMediaType, pdfOnlyText, "need")
			return
		}
		if _, err := io.Copy(tempFile, br); err != nil || counted.over {
			cleanup()
			if isTooLarge(err) || counted.over {
				scanReply(w, http.StatusRequestEntityTooLarge, pdfTooLargeText, "need")
			} else {
				scanReply(w, http.StatusBadRequest, stoppedText, "bad")
			}
			return
		}
		if err := tempFile.Close(); err != nil {
			tempFile = nil
			cleanup()
			scanReply(w, http.StatusInternalServerError, "Could not keep the PDF file. Try again.", "bad")
			return
		}
		tempFile = nil
		if !sawSession {
			// A session that came after the file is the wrong order. Without
			// one at all, the file began a scan of its own.
			for {
				extra, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					cleanup()
					if isTooLarge(err) {
						scanReply(w, http.StatusRequestEntityTooLarge, pdfTooLargeText, "need")
					} else {
						scanReply(w, http.StatusBadRequest, notUploadText, "bad")
					}
					return
				}
				if extra.FormName() == "session" {
					cleanup()
					scanReply(w, http.StatusBadRequest, fieldOrderText, "bad")
					return
				}
				_, _ = io.Copy(io.Discard, io.LimitReader(extra, maxField))
			}
		}

		ctx, cancel := context.WithTimeout(r.Context(), pdfPageTimeout)
		pages, err := helpers.PDFPages(ctx, tempPath)
		cancel()
		if err != nil {
			cleanup()
			var miss *helper.Missing
			switch {
			case errors.Is(err, helper.ErrLocked):
				scanReply(w, http.StatusBadRequest, pdfLockedText, "need")
			case errors.As(err, &miss):
				scanReply(w, http.StatusConflict, miss.Error(), "need")
			default:
				log.Printf("skra: reading the PDF: %v", err)
				scanReply(w, http.StatusBadRequest, pdfReadFailedText, "bad")
			}
			return
		}
		if pages == 0 {
			cleanup()
			scanReply(w, http.StatusBadRequest, pdfNoPagesText, "need")
			return
		}
		if pages > pdfMaxPages {
			cleanup()
			scanReply(w, http.StatusBadRequest, pdfTooManyPagesText, "need")
			return
		}
		// The claim keeps the scan as it is, so what does not fit now never
		// will, and nobody has to wait for the pages before the one refused.
		if have := len(sess.PageList()); have+pages > pdfMaxPages {
			cleanup()
			scanReply(w, http.StatusBadRequest, fmt.Sprintf(pdfNoRoomFormat,
				plural(pages, "page", "pages"), plural(have, "page", "pages"), pdfMaxPages), "need")
			return
		}

		jctx, jcancel := context.WithTimeout(context.Background(), scanLimit)
		j := &scanJob{session: sess, scanner: sess.Scanner, started: time.Now(), created: created,
			cancel: jcancel, done: make(chan struct{}), running: true, msg: pdfStartingText}
		d.scanMu.Lock()
		j.takeLook(d.scanJobs[sess.ID])
		d.scanJobs[sess.ID] = j
		d.scanMu.Unlock()
		claimed = nil // the running job holds the scan now
		s.record(r, "scan.pdf", sess.Scanner.Name, plural(pages, "page", "pages")+" · scan "+sess.ID, nil)
		go s.runAddPDF(jctx, d, j, tempPath, pages, s.holdIdle())
		tempPath = ""
		d.refresh()
		scanReply(w, http.StatusAccepted, sess.ID, "")
		return
	}
}

// runAddPDF is the background job: it draws the pages of the PDF one after
// another into the session, until it has them all, something goes wrong, or
// ctx ends. The pages already added stay. release lets go of the idle clock.
func (s *Server) runAddPDF(ctx context.Context, d *desk, j *scanJob, pdf string, pages int, release func()) {
	defer release()
	defer j.cancel()
	defer os.Remove(pdf)
	n := 0
	var err error
	for i := 1; i <= pages; i++ {
		if err = ctx.Err(); err != nil {
			break
		}
		s.setScan(d, j, fmt.Sprintf("Adding page %d of the PDF…", i), "", true)
		if err = s.addPDFPage(ctx, j.session, pdf, i); err != nil {
			break
		}
		n++
		d.lookAt(j.session)
	}
	gone := j.created && n == 0 && len(j.session.PageList()) == 0 && d.scans.Discard(j.session.ID) == nil
	msg, class := addPDFOutcome(ctx, err, n)
	d.scanMu.Lock()
	j.gone = gone
	j.complete = err == nil && n > 0
	d.scanMu.Unlock()
	s.setScan(d, j, msg, class, false)
	close(j.done)
}

// addPDFPage draws one page of the PDF at the highest resolution up to
// pdfDPI that keeps the picture within pdfMaxPixels, and adds it to sess
// with its own resolution. Its other wants stay empty: no edge, blank or turn
// look.
func (s *Server) addPDFPage(ctx context.Context, sess *scan.Session, pdf string, n int) error {
	pctx, cancel := context.WithTimeout(ctx, pdfPageTimeout)
	defer cancel()
	helpers, missing := s.pdfHelpers()
	if missing != nil {
		return missing
	}
	wPt, hPt, err := helpers.PDFPageSize(pctx, pdf, n)
	if err != nil {
		return err
	}
	dpi, ok := pdfPageDPI(wPt, hPt)
	if !ok {
		return pdfPageTooLarge{page: n}
	}
	rc, err := helpers.DrawPDF(pctx, pdf, n, dpi)
	if err != nil {
		return err
	}
	defer rc.Close()
	if err := pctx.Err(); err != nil {
		return err
	}
	_, err = sess.AddPageFor(rc, scan.Wants{DPI: dpi})
	return err
}

// pdfPageDPI is the resolution a PDF page of wPt by hPt points is drawn at:
// 300 dpi, or lower so that the picture has at most 60 megapixels, at least
// 36 dpi. A page whose size is not positive, or that is still over 60
// megapixels at 36 dpi, is refused.
func pdfPageDPI(wPt, hPt float64) (int, bool) {
	if !(wPt > 0) || !(hPt > 0) || math.IsInf(wPt, 0) || math.IsInf(hPt, 0) {
		return 0, false
	}
	dpi := pdfDPI
	fit := 72 * math.Sqrt(float64(pdfMaxPixels)/(wPt*hPt))
	if fit < float64(dpi) {
		dpi = int(math.Floor(fit))
	}
	if dpi < pdfMinDPI {
		return 0, false
	}
	if (wPt/72*float64(dpi))*(hPt/72*float64(dpi)) > pdfMaxPixels {
		return 0, false
	}
	return dpi, true
}

// pdfPageTooLarge is the refusal of one page that cannot be drawn within the
// picture cap. The pages before it stay.
type pdfPageTooLarge struct{ page int }

func (e pdfPageTooLarge) Error() string { return fmt.Sprintf(pdfPageTooLargeFormat, e.page) }

// addPDFOutcome is the last message of a PDF job that added n pages and
// ended with err, and its class.
func addPDFOutcome(ctx context.Context, err error, n int) (msg, class string) {
	if err == nil {
		if n == 0 {
			return "The PDF added no pages.", "need"
		}
		return plural(n, "page", "pages") + " added.", ""
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		if n == 0 {
			return "Stopped before the first page.", ""
		}
		return "Stopped after " + plural(n, "page", "pages") + ".", ""
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Sprintf(scanTooLongFormat, scanLimit.Minutes()), "need"
	}
	if errors.Is(err, helper.ErrLocked) {
		return pdfLockedText, "need"
	}
	var tooLarge pdfPageTooLarge
	if errors.As(err, &tooLarge) {
		return tooLarge.Error(), "need"
	}
	var missing *helper.Missing
	if errors.As(err, &missing) {
		return missing.Error(), "need"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "A page of the PDF took too long to draw.", "need"
	}
	for _, known := range []error{scan.ErrGone, scan.ErrTooManyPages, scan.ErrPageTooBig, scan.ErrNotJPEG} {
		if errors.Is(err, known) {
			return scanErrText(err)
		}
	}
	log.Printf("skra: adding page %d of a PDF: %v", n+1, err)
	return fmt.Sprintf("Page %d of the PDF could not be added.", n+1), "bad"
}
