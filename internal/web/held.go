// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/helper"
)

const (
	// heldTTL is how long a held file stays without a use.
	heldTTL = 30 * time.Minute
	// heldMax is how many held files one person has.
	heldMax = 5
	// heldPageDPI is the resolution a preview page is drawn at, and
	// heldDrawTimeout bounds one drawing.
	heldPageDPI       = 80
	heldDrawTimeout   = 20 * time.Second
	heldGoneText      = "That file is no longer here. Drop it again."
	heldNoPageText    = "There is no such page in this file. Reload the page."
	heldNoPicture     = "This file has no page picture."
	heldPageTooLarge  = "This page is too large to show."
	heldBusyText      = "That file is being printed. Wait a moment."
	heldWithFileText  = "Send either a file or a held file, not both."
	heldDropFailed    = "Could not drop the file. Try again."
	heldKeepFailed    = "Could not keep the file. Check the state directory and try again."
	heldReadFailed    = "Could not read the held file. Try again."
	pdfLockedNote     = "This PDF is locked with a password, so it cannot be shown."
	pdfUnreadableNote = "The pages of this file could not be shown."
)

// A held id is 16 random bytes in hex. It is checked before it touches a path.
var heldID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// drawSlot holds the one preview page that may be drawn at a time in the
// whole process, so pdftoppm never runs many drawings at once.
var drawSlot = make(chan struct{}, 1)

// heldFile is one uploaded file kept for a person until it is printed,
// dropped or expires. The name and what the file is live here in memory only;
// the prints directory holds only the id as its name.
type heldFile struct {
	id, name, format string
	pages            int
	note             string
	seq              uint64
	used             time.Time
	printing         bool
	card             bool     // every page is a card, see cards.go
	run              *cardRun // the card that is being printed
	printed          bool     // a pass of a card was started
}

// heldReply is the JSON answer to POST /print/file.
type heldReply struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Pages  int    `json:"pages"`
	Format string `json:"format"`
	Note   string `json:"note,omitempty"`
	Card   bool   `json:"card,omitempty"`
}

func validHeldID(id string) bool { return heldID.MatchString(id) }

// printsDir is the directory of held files under the state directory.
func (s *Server) printsDir() string {
	if s.cfg.StateDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.StateDir, "prints")
}

// ensurePrintsDir makes the prints directory with mode 0700 and tightens it
// when it exists with a wider mode.
func ensurePrintsDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if fi.Mode().Perm() != 0o700 {
		return os.Chmod(dir, 0o700)
	}
	return nil
}

// removeHeldFile removes one held file, and only when it is a regular file
// with a held id as its name. A link is left alone, so its target is never
// removed. A missing file is no error.
func removeHeldFile(dir, id string) error {
	if dir == "" || !validHeldID(id) {
		return nil
	}
	path := filepath.Join(dir, id)
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return nil
	}
	err = os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// cleanupPrintsDir removes every regular file named as a held id from dir. A
// missing directory is no error.
func cleanupPrintsDir(dir string) error {
	if dir == "" {
		return nil
	}
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !validHeldID(e.Name()) {
			continue
		}
		if err := removeHeldFile(dir, e.Name()); err != nil {
			log.Printf("skra: cleaning the prints directory: %v", err)
		}
	}
	return nil
}

// cleanupHeldOnStart makes the prints directory with mode 0700 and removes
// what an earlier process left there: after a start nobody knows the names of
// those files.
func (s *Server) cleanupHeldOnStart() {
	dir := s.printsDir()
	if dir == "" {
		return
	}
	if err := ensurePrintsDir(dir); err != nil {
		log.Printf("skra: making the prints directory: %v", err)
		return
	}
	if err := cleanupPrintsDir(dir); err != nil {
		log.Printf("skra: cleaning the prints directory: %v", err)
	}
}

// cleanupHeldOnExit removes the held files and the memory of them when Serve
// ends.
func (s *Server) cleanupHeldOnExit() {
	if dir := s.printsDir(); dir != "" {
		if err := cleanupPrintsDir(dir); err != nil {
			log.Printf("skra: cleaning the prints directory: %v", err)
		}
	}
	s.deskMu.Lock()
	desks := make([]*desk, 0, len(s.desks))
	for _, d := range s.desks {
		desks = append(desks, d)
	}
	s.deskMu.Unlock()
	for _, d := range desks {
		d.heldMu.Lock()
		d.held = map[string]*heldFile{}
		d.heldMu.Unlock()
	}
}

// expireHeld removes the held files of d that have not been used for
// heldTTL. A file that is being printed is left for that print to finish.
func (d *desk) expireHeld(now time.Time) {
	dir := d.s.printsDir()
	var gone []string
	d.heldMu.Lock()
	for id, hf := range d.held {
		if !hf.printing && !now.Before(hf.used.Add(heldTTL)) {
			delete(d.held, id)
			gone = append(gone, id)
		}
	}
	d.heldMu.Unlock()
	for _, id := range gone {
		if err := removeHeldFile(dir, id); err != nil {
			log.Printf("skra: dropping the expired held file %s: %v", id, err)
		}
	}
}

// watchHeld removes a held file once it was not used for heldTTL, also when
// nobody opens a page in the meantime.
func (d *desk) watchHeld(id string, in time.Duration) {
	time.AfterFunc(in, func() {
		now := d.s.now()
		d.expireHeld(now)
		d.heldMu.Lock()
		hf := d.held[id]
		var left time.Duration
		if hf != nil {
			left = max(time.Minute, hf.used.Add(heldTTL).Sub(now))
		}
		d.heldMu.Unlock()
		if hf != nil {
			d.watchHeld(id, left)
		}
	})
}

// touchHeld marks a held file as used now.
func (d *desk) touchHeld(id string) {
	now := d.s.now()
	d.heldMu.Lock()
	if hf := d.held[id]; hf != nil {
		hf.used = now
	}
	d.heldMu.Unlock()
}

// pdfPageser is the helper that counts the pages of a PDF.
type pdfPageser interface {
	PDFPages(ctx context.Context, pdf string) (int, error)
}

// pdfDrawer is the helper that draws one page of a PDF.
type pdfDrawer interface {
	DrawPDF(ctx context.Context, pdf string, page, dpi int) (io.ReadCloser, error)
}

// previewAvailable reports whether pdftoppm is there to draw preview pages.
// A fake in tests stands in for it, as with uprightAvailable.
func (s *Server) previewAvailable() bool {
	switch h := s.deps.Helpers.(type) {
	case nil:
		return false
	case helper.Set:
		return h.Draw != ""
	case *helper.Set:
		return h != nil && h.Draw != ""
	}
	_, ok := s.deps.Helpers.(pdfDrawer)
	return ok
}

// heldPages reads how many pages a held file has and the note the panel shows
// when they cannot be known. It never fails: a file is still offered for
// printing when its pages cannot be shown.
func (s *Server) heldPages(ctx context.Context, format, path string) (int, string) {
	switch format {
	case "image/jpeg", "image/png", "text/plain":
		return 1, ""
	case "application/pdf":
		h, ok := s.deps.Helpers.(pdfPageser)
		if !ok {
			return 0, pdfUnreadableNote
		}
		cctx, cancel := context.WithTimeout(ctx, actionTimeout)
		defer cancel()
		n, err := h.PDFPages(cctx, path)
		if err != nil {
			if errors.Is(err, helper.ErrLocked) {
				return 0, pdfLockedNote
			}
			return 0, pdfUnreadableNote
		}
		return max(0, n), ""
	}
	return 0, ""
}

// newHeldID makes 16 random bytes in hex.
func newHeldID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func (s *Server) heldRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /print/file", s.uploadHeld)
	mux.HandleFunc("GET /print/file/{id}/page/{n}", s.heldPage)
	mux.HandleFunc("POST /print/file/{id}/drop", s.dropHeld)
}

// uploadHeld keeps a dropped file for the person's preview panel and answers
// its id, name, pages and format as JSON. It takes the same uploads and limits
// as POST /print.
func (s *Server) uploadHeld(w http.ResponseWriter, r *http.Request) {
	limit := maxUpload + formOverhead
	if r.ContentLength > limit {
		reply(w, http.StatusRequestEntityTooLarge, tooLargeText)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	mr, err := r.MultipartReader()
	if err != nil {
		reply(w, http.StatusBadRequest, notUploadText)
		return
	}
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			reply(w, http.StatusBadRequest, "No file came with the request.")
			return
		}
		if err != nil {
			if isTooLarge(err) {
				reply(w, http.StatusRequestEntityTooLarge, tooLargeText)
			} else {
				reply(w, http.StatusBadRequest, notUploadText)
			}
			return
		}
		if part.FormName() == "file" {
			s.storeHeld(w, r, part)
			return
		}
		if _, err := io.Copy(io.Discard, io.LimitReader(part, maxField)); err != nil {
			drain(r)
			reply(w, http.StatusBadRequest, notUploadText)
			return
		}
	}
}

func (s *Server) storeHeld(w http.ResponseWriter, r *http.Request, part *multipart.Part) {
	name := part.FileName()
	if name == "" {
		name = "document"
	}
	counted, br, format, ok := sniffUpload(w, r, part)
	if !ok {
		return
	}
	dir := s.printsDir()
	if dir == "" {
		drain(r)
		reply(w, http.StatusInternalServerError, heldKeepFailed)
		return
	}
	if err := ensurePrintsDir(dir); err != nil {
		log.Printf("skra: making the prints directory: %v", err)
		drain(r)
		reply(w, http.StatusInternalServerError, heldKeepFailed)
		return
	}
	id, err := newHeldID()
	if err != nil {
		log.Printf("skra: making a held file id: %v", err)
		drain(r)
		reply(w, http.StatusInternalServerError, heldKeepFailed)
		return
	}
	path := filepath.Join(dir, id)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		log.Printf("skra: keeping the held file: %v", err)
		drain(r)
		reply(w, http.StatusInternalServerError, heldKeepFailed)
		return
	}
	_, copyErr := io.Copy(f, br)
	if copyErr == nil && counted.over {
		copyErr = errTooLarge
	}
	if closeErr := f.Close(); copyErr == nil && closeErr != nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		_ = os.Remove(path)
		drain(r)
		switch {
		case isTooLarge(copyErr) || counted.over:
			reply(w, http.StatusRequestEntityTooLarge, tooLargeText)
		case counted.err != nil || r.Context().Err() != nil:
			reply(w, http.StatusBadRequest, stoppedText)
		default:
			reply(w, http.StatusBadRequest, "The file could not be read. Try again.")
		}
		return
	}
	if r.Context().Err() != nil {
		_ = os.Remove(path)
		return
	}

	pages, note := s.heldPages(r.Context(), format, path)
	isCard := s.isCard(r.Context(), format, path, pages)
	if r.Context().Err() != nil {
		_ = os.Remove(path)
		return
	}
	now := s.now()
	d := s.desk(r)
	d.expireHeld(now)
	hf := &heldFile{id: id, name: name, format: format, pages: pages, note: note, used: now, card: isCard}
	d.heldMu.Lock()
	d.heldSeq++
	hf.seq = d.heldSeq
	d.held[id] = hf
	var evict []string
	for len(d.held) > heldMax {
		var victim *heldFile
		for _, e := range d.held {
			if e.printing {
				continue
			}
			if victim == nil || e.seq < victim.seq {
				victim = e
			}
		}
		if victim == nil {
			break // every held file is being printed: none may be removed under it
		}
		delete(d.held, victim.id)
		evict = append(evict, victim.id)
	}
	d.heldMu.Unlock()
	for _, vid := range evict {
		if err := removeHeldFile(dir, vid); err != nil {
			log.Printf("skra: dropping an old held file: %v", err)
		}
	}

	d.watchHeld(id, heldTTL)

	// Looking at a file is nothing for the history; its print is.
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(heldReply{ID: id, Name: name, Pages: pages, Format: format, Note: note, Card: isCard})
}

// heldPage answers one preview page of a held file: a picture uploaded as it
// is, or a PDF page drawn at 80 dpi by pdftoppm.
func (s *Server) heldPage(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	id := r.PathValue("id")
	if !validHeldID(id) {
		reply(w, http.StatusNotFound, heldGoneText)
		return
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 {
		reply(w, http.StatusNotFound, heldNoPageText)
		return
	}
	d.expireHeld(s.now())
	d.heldMu.Lock()
	hf := d.held[id]
	if hf == nil {
		d.heldMu.Unlock()
		reply(w, http.StatusNotFound, heldGoneText)
		return
	}
	format, pages := hf.format, hf.pages
	d.heldMu.Unlock()
	if pages == 0 || n > pages {
		reply(w, http.StatusNotFound, heldNoPageText)
		return
	}
	dir := s.printsDir()
	if dir == "" {
		reply(w, http.StatusNotFound, heldGoneText)
		return
	}
	path := filepath.Join(dir, id)
	if format == "image/jpeg" || format == "image/png" {
		f, err := os.Open(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				reply(w, http.StatusNotFound, heldGoneText)
				return
			}
			log.Printf("skra: opening the held picture %s: %v", id, err)
			reply(w, http.StatusInternalServerError, heldReadFailed)
			return
		}
		defer f.Close()
		d.touchHeld(id)
		h := w.Header()
		h.Set("Content-Type", format)
		h.Set("Cache-Control", "private, max-age=1800")
		h.Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, "", time.Time{}, f)
		return
	}
	if format != "application/pdf" {
		reply(w, http.StatusNotFound, heldNoPicture)
		return
	}
	data, err := s.drawHeldPage(r.Context(), path, n)
	if err != nil {
		var missing *helper.Missing
		if errors.As(err, &missing) {
			reply(w, http.StatusServiceUnavailable, missing.Error())
			return
		}
		var big *helper.PageTooLarge
		if errors.As(err, &big) {
			reply(w, http.StatusUnprocessableEntity, heldPageTooLarge)
			return
		}
		reply(w, http.StatusBadGateway, "Could not draw the page. Try again.")
		return
	}
	d.touchHeld(id)
	ct := "image/jpeg"
	if len(data) >= 8 && string(data[:8]) == "\x89PNG\r\n\x1a\n" {
		ct = "image/png"
	}
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("Cache-Control", "private, max-age=1800")
	h.Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(data)
}

// drawHeldPage draws page n of a PDF at 80 dpi, or at the lower resolution a
// huge page needs, one drawing at a time in the whole process and with a time
// limit of 20 seconds each.
func (s *Server) drawHeldPage(ctx context.Context, path string, n int) ([]byte, error) {
	h, ok := s.deps.Helpers.(pdfDrawer)
	if !ok {
		return nil, &helper.Missing{Program: "pdftoppm"}
	}
	select {
	case drawSlot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-drawSlot }()
	dctx, cancel := context.WithTimeout(ctx, heldDrawTimeout)
	defer cancel()
	rc, err := h.DrawPDF(dctx, path, n, heldPageDPI)
	var big *helper.PageTooLarge
	if errors.As(err, &big) && big.Fits > 0 {
		rc, err = h.DrawPDF(dctx, path, n, big.Fits)
	}
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// dropHeld deletes a held file.
func (s *Server) dropHeld(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	id := r.PathValue("id")
	if !validHeldID(id) {
		reply(w, http.StatusNotFound, heldGoneText)
		return
	}
	d.expireHeld(s.now())
	d.heldMu.Lock()
	hf := d.held[id]
	if hf == nil {
		d.heldMu.Unlock()
		reply(w, http.StatusNotFound, heldGoneText)
		return
	}
	if hf.printing {
		d.heldMu.Unlock()
		reply(w, http.StatusConflict, heldBusyText)
		return
	}
	text := quoted(hf.name) + " was not printed."
	if hf.printed {
		text = quoted(hf.name) + " is put away."
	}
	delete(d.held, id)
	d.heldMu.Unlock()
	err := removeHeldFile(s.printsDir(), id)
	if err != nil {
		log.Printf("skra: dropping the held file %s: %v", id, err)
		reply(w, http.StatusInternalServerError, heldDropFailed)
		return
	}
	reply(w, http.StatusOK, text)
}

// printHeld sends a held file to CUPS through the same path as an upload,
// deleting it once CUPS has it. A failed print keeps it for another try.
func (s *Server) printHeld(w http.ResponseWriter, r *http.Request, id, printer string, sawName bool, fields url.Values) {
	if printer == "" {
		drain(r)
		if sawName {
			reply(w, http.StatusBadRequest, noPrinterText)
		} else {
			reply(w, http.StatusBadRequest, fieldOrderText)
		}
		return
	}
	if !validHeldID(id) {
		drain(r)
		reply(w, http.StatusNotFound, heldGoneText)
		return
	}
	d := s.desk(r)
	d.expireHeld(s.now())
	d.heldMu.Lock()
	hf := d.held[id]
	if hf == nil {
		d.heldMu.Unlock()
		drain(r)
		reply(w, http.StatusNotFound, heldGoneText)
		return
	}
	if hf.printing {
		d.heldMu.Unlock()
		drain(r)
		reply(w, http.StatusConflict, heldBusyText)
		return
	}
	hf.printing = true
	name, format := hf.name, hf.format
	d.heldMu.Unlock()

	sent := false
	defer func() {
		now := s.now()
		dir := s.printsDir()
		d.heldMu.Lock()
		hf.printing = false
		if sent {
			delete(d.held, id)
			d.heldMu.Unlock()
			if err := removeHeldFile(dir, id); err != nil {
				log.Printf("skra: dropping the printed held file %s: %v", id, err)
			}
			return
		}
		hf.used = now
		d.heldMu.Unlock()
	}()

	dir := s.printsDir()
	if dir == "" {
		drain(r)
		reply(w, http.StatusNotFound, heldGoneText)
		return
	}
	f, err := os.Open(filepath.Join(dir, id))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			d.heldMu.Lock()
			if d.held[id] == hf {
				delete(d.held, id)
			}
			d.heldMu.Unlock()
			drain(r)
			reply(w, http.StatusNotFound, heldGoneText)
			return
		}
		log.Printf("skra: opening the held file %s: %v", id, err)
		drain(r)
		reply(w, http.StatusInternalServerError, heldReadFailed)
		return
	}
	defer f.Close()

	finish := func(all []cups.Printer, queue string, job int, err error) (error, int, string, bool) {
		if err != nil {
			return err, http.StatusBadGateway, err.Error(), false
		}
		sent = true
		return nil, http.StatusOK, sentJobText(name, shortOf(all, queue), job), false
	}
	s.sendPrint(w, r, printer, name, format, fields, f, finish)
}
