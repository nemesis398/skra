// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/png" // a page of a card comes as PNG
	"io"
	"log"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nemesis398/skra/internal/card"
	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/ipp"
	"github.com/nemesis398/skra/internal/printer"
)

const (
	// cardMaxPages is how many pages are looked at to find out whether a file
	// holds cards; a longer file holds none.
	cardMaxPages = 40
	// cardDrawTimeout bounds the drawing of one side, and cardTimeout one whole
	// pass. The printer waits with a job until the card is in, so that is long.
	cardDrawTimeout = time.Minute
	cardTimeout     = 15 * time.Minute
	// cardLost is how often in a row the printer may not answer about a job.
	cardLost = 10

	cardNoneText    = "This file holds no cards of 210 × 99 mm."
	cardPrinterText = "skrá has no measurements for borderless cards on this printer."
	cardFirstText   = "Start the card first."
	cardOldText     = "This page is behind. Look at the step again before you print."
	cardStepText    = "There is no such step for this card. Reload the page."
	cardDrawText    = "Could not draw the card. Try again."
	cardLostText    = "The printer does not answer any more. Look whether the card came out before you go on."
	cardStoppedText = "The printer stopped this pass. Look at the card before you go on."
	cardLeverText   = "The printer does not see the card. Put it into the bypass tray and push it all the way in with the lever."
)

// CardPrinter sends a pass of a card straight to the printer, without CUPS, and
// asks how it stands, so that a test can stand in a fake.
type CardPrinter interface {
	Send(ctx context.Context, deviceURI, user, name, format string, attrs []ipp.Attr, doc []byte) (int, error)
	JobState(ctx context.Context, deviceURI, user string, id int) (printer.Job, error)
}

var _ CardPrinter = printer.Direct{}

// pdfSizer and pdfExactDrawer are what a card needs of the helper programs.
type pdfSizer interface {
	PDFPageSize(ctx context.Context, pdf string, page int) (wPt, hPt float64, err error)
}

type pdfExactDrawer interface {
	DrawPDFExact(ctx context.Context, pdf string, page, dpi int) (io.ReadCloser, error)
}

// cardStep is one pass of a card: the page it prints, whether that is the back, and
// whether the right end of it goes in first.
type cardStep struct {
	Page  int  `json:"page"`
	Back  bool `json:"back"`
	Right bool `json:"right"`
}

// cardRun is the card of a held file that is being printed. Card counts from 0.
// Sent counts the passes that were started; a request to print names it, so
// pressing twice prints once. Step is the last one that was started. All of it
// is guarded by heldMu.
type cardRun struct {
	Card  int        `json:"card"`
	Cards int        `json:"cards"`
	Steps []cardStep `json:"steps"`
	Sent  int        `json:"sent"`
	Step  int        `json:"step"`
	State string     `json:"state"` // ready, printing, done or failed
	Text  string     `json:"text,omitempty"`

	queue, uri string
	profile    card.Profile
}

// cardProfile returns the measurements for a queue whose printer can print cards
// and be reached without CUPS.
func (s *Server) cardProfile(p cups.Printer) (card.Profile, bool) {
	pr, ok := card.For(p.MakeModel)
	return pr, ok && s.deps.Cards != nil && queryable(p.DeviceURI)
}

// isCard reports whether every page of a held PDF is a card.
func (s *Server) isCard(ctx context.Context, format, path string, pages int) bool {
	h, ok := s.deps.Helpers.(pdfSizer)
	if _, draws := s.deps.Helpers.(pdfExactDrawer); !ok || !draws || s.deps.Cards == nil {
		return false
	}
	if format != "application/pdf" || pages < 1 || pages > cardMaxPages {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, actionTimeout)
	defer cancel()
	for n := 1; n <= pages; n++ {
		if w, h, err := h.PDFPageSize(ctx, path, n); err != nil || !card.Fits(w, h) {
			return false
		}
	}
	return true
}

func (s *Server) cardRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /print/file/{id}/card", s.cardState)
	mux.HandleFunc("POST /print/file/{id}/card", s.startCard)
	mux.HandleFunc("POST /print/file/{id}/card/print", s.printCard)
}

// heldCard finds the held file of the route and keeps heldMu locked when ok. It
// answers itself when there is none, or when its pages are no cards.
func (s *Server) heldCard(w http.ResponseWriter, r *http.Request) (d *desk, hf *heldFile, ok bool) {
	d = s.desk(r)
	d.expireHeld(s.now())
	d.heldMu.Lock()
	hf = d.held[r.PathValue("id")]
	switch {
	case hf == nil:
		d.heldMu.Unlock()
		reply(w, http.StatusNotFound, heldGoneText)
		return nil, nil, false
	case !hf.card:
		d.heldMu.Unlock()
		reply(w, http.StatusConflict, cardNoneText)
		return nil, nil, false
	}
	return d, hf, true
}

func replyCard(w http.ResponseWriter, run cardRun) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(run)
}

// cardState answers how the card of a held file stands.
func (s *Server) cardState(w http.ResponseWriter, r *http.Request) {
	d, hf, ok := s.heldCard(w, r)
	if !ok {
		return
	}
	if hf.run == nil {
		d.heldMu.Unlock()
		reply(w, http.StatusConflict, cardFirstText)
		return
	}
	hf.used = s.now()
	run := *hf.run
	d.heldMu.Unlock()
	replyCard(w, run)
}

// startCard makes the steps of one card of a held file. It prints nothing.
// Starting a card again forgets how far it was.
func (s *Server) startCard(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*cardDrawTimeout)
	defer cancel()
	r.Body = http.MaxBytesReader(w, r.Body, maxField)
	p, _, ok := s.resolveName(ctx, w, r.PostFormValue("printer"))
	if !ok {
		return
	}
	profile, ok := s.cardProfile(p)
	if !ok {
		reply(w, http.StatusConflict, cardPrinterText)
		return
	}
	d, hf, ok := s.heldCard(w, r)
	if !ok {
		return
	}
	n, err := strconv.Atoi(r.PostFormValue("card"))
	cards := (hf.pages + 1) / 2
	if err != nil || n < 0 || n >= cards {
		d.heldMu.Unlock()
		reply(w, http.StatusBadRequest, cardStepText)
		return
	}
	if hf.printing {
		d.heldMu.Unlock()
		reply(w, http.StatusConflict, heldBusyText)
		return
	}
	hf.printing = true
	id, first, last, sent := hf.id, 2*n+1, min(2*n+2, hf.pages), 0
	if hf.run != nil {
		sent = hf.run.Sent // it only grows, so that an old page cannot print
	}
	d.heldMu.Unlock()

	run := cardRun{Card: n, Cards: cards, Sent: sent, Step: -1, State: "ready", queue: p.Name, uri: p.DeviceURI, profile: profile}
	for page := first; page <= last && err == nil; page++ {
		var passes []card.Pass
		passes, err = s.cardPasses(ctx, id, page)
		for _, pass := range passes {
			run.Steps = append(run.Steps, cardStep{Page: page, Back: pass.Back, Right: pass.Right})
		}
	}
	d.heldMu.Lock()
	hf.printing, hf.used = false, s.now()
	if err == nil {
		hf.run = &run
	}
	answer := run
	d.heldMu.Unlock()
	if err != nil {
		log.Printf("skra: drawing a card: %v", err)
		reply(w, http.StatusBadGateway, cardDrawText)
		return
	}
	replyCard(w, answer)
}

// cardPasses draws a page of a held file, one drawing at a time in the whole
// process, and makes the passes of it. Every second page is the back of a card.
func (s *Server) cardPasses(ctx context.Context, id string, page int) ([]card.Pass, error) {
	select {
	case drawSlot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-drawSlot }()
	ctx, cancel := context.WithTimeout(ctx, cardDrawTimeout)
	defer cancel()
	rc, err := s.deps.Helpers.(pdfExactDrawer).DrawPDFExact(ctx, filepath.Join(s.printsDir(), id), page, card.DPI)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	img, _, err := image.Decode(rc)
	if err != nil {
		return nil, err
	}
	// The size of the page does not say that it is turned.
	if b := img.Bounds(); b.Dx() <= b.Dy() {
		return nil, fmt.Errorf("page %d stands upright", page)
	}
	return card.Passes(img, page%2 == 0), nil
}

// printCard starts one pass of a card and answers at once; cardState then says how
// it goes.
func (s *Server) printCard(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxField)
	n, errStep := strconv.Atoi(r.PostFormValue("step"))
	sent, errSent := strconv.Atoi(r.PostFormValue("sent"))
	d, hf, ok := s.heldCard(w, r)
	if !ok {
		return
	}
	refuse := ""
	switch run := hf.run; {
	case run == nil:
		refuse = cardFirstText
	case hf.printing:
		refuse = heldBusyText
	case errStep != nil || n < 0 || n >= len(run.Steps):
		refuse = cardStepText
	case errSent != nil || sent != run.Sent:
		refuse = cardOldText
	}
	if refuse != "" {
		d.heldMu.Unlock()
		reply(w, http.StatusConflict, refuse)
		return
	}
	hf.printing = true
	hf.run.Sent++
	hf.run.Step, hf.run.State, hf.run.Text = n, "printing", ""
	run := *hf.run
	d.heldMu.Unlock()

	ctx, person, release := context.WithoutCancel(r.Context()), s.person(r), s.holdIdle()
	go func() {
		defer release()
		job, text := s.cardPass(ctx, d, hf, run)
		var err error
		state := "done"
		if text != "" {
			state, err = "failed", errors.New(text)
		}
		s.recordAs(ctx, person, "print.card", run.queue,
			fmt.Sprintf("%s, card %d, step %d of %d, as job %d of the printer", quoted(hf.name), run.Card+1, n+1, len(run.Steps), job), err)
		d.heldMu.Lock()
		hf.printing, hf.used = false, s.now()
		hf.run.State, hf.run.Text = state, text
		d.heldMu.Unlock()
	}()
	replyCard(w, run)
}

// cardPass prints the current step of run and waits until the printer is done with
// it. It returns the number of the printer's job, and what went wrong as a
// sentence for the person.
func (s *Server) cardPass(ctx context.Context, d *desk, hf *heldFile, run cardRun) (job int, problem string) {
	ctx, cancel := context.WithTimeout(ctx, cardTimeout)
	defer cancel()
	step := run.Steps[run.Step]
	passes, err := s.cardPasses(ctx, hf.id, step.Page)
	i := slices.IndexFunc(passes, func(p card.Pass) bool { return p.Right == step.Right })
	if err != nil || i < 0 {
		log.Printf("skra: drawing a card: %v", err)
		return 0, cardDrawText
	}
	var doc bytes.Buffer
	if err := passes[i].WritePWG(&doc, run.profile); err != nil {
		log.Printf("skra: drawing a card: %v", err)
		return 0, cardDrawText
	}
	name := fmt.Sprintf("%s, card %d, step %d", hf.name, run.Card+1, run.Step+1)
	job, err = s.deps.Cards.Send(ctx, run.uri, "skra", name, "image/pwg-raster", run.profile.Attrs(), doc.Bytes())
	if err != nil {
		log.Printf("skra: sending a card to the printer: %v", err)
		return 0, "The printer did not take the card: " + err.Error()
	}
	for lost := 0; lost < cardLost; {
		select {
		case <-time.After(s.cardEvery):
		case <-ctx.Done():
			return job, cardLostText
		}
		j, err := s.deps.Cards.JobState(ctx, run.uri, "skra", job)
		if err != nil {
			lost++
			continue
		}
		lost = 0
		switch j.State {
		case 9: // completed
			return job, ""
		case 7, 8: // canceled, aborted
			return job, cardStoppedText
		}
		d.heldMu.Lock()
		hf.run.Text = cardNeeds(j)
		d.heldMu.Unlock()
	}
	return job, cardLostText
}

// cardNeeds says what the printer waits for in the middle of a pass, and "" when
// it prints.
func cardNeeds(j printer.Job) string {
	const processing = 5
	for _, reason := range j.Reasons {
		word, stops := reasonSuffix.ReplaceAllString(reason, ""), strings.HasSuffix(reason, "-error")
		// Another tray may be empty while the card prints.
		if (word == "media-needed" || word == "media-empty") && (stops || j.State != processing) {
			return cardLeverText
		}
		if stops {
			return "The printer needs you: " + strings.ReplaceAll(word, "-", " ") + "."
		}
	}
	return ""
}
