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
	"runtime/debug"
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
	// cardGrace is what a card gets on top that went in at the last moment, and
	// cardSendTimeout and cardAskTimeout bound one request to the printer.
	cardDrawTimeout = time.Minute
	cardTimeout     = 15 * time.Minute
	cardGrace       = 5 * time.Minute
	cardSendTimeout = 3 * time.Minute
	cardAskTimeout  = 5 * time.Second
	// cardLost is how often in a row the printer may not answer about a job.
	cardLost = 10
	// cardTries is how many presses a pass that the printer says nothing about
	// can hold up.
	cardTries = 3

	cardNoneText    = "This file holds no cards of 210 × 99 mm."
	cardPrinterText = "skrá has no measurements for borderless cards on this printer."
	cardFirstText   = "Start the card first."
	cardOldText     = "This page is behind. Look at the step again before you print."
	cardStepText    = "There is no such step for this card. Reload the page."
	cardDrawText    = "Could not draw the card. Try again."
	cardLostText    = "The printer does not answer any more. Look whether the card came out before you go on."
	cardStoppedText = "The printer stopped this pass. Look at the card before you go on."
	cardUnsureText  = "The connection broke off, so the printer may have this pass all the same. Look at the card before you go on, and if the printer still waits for one, cancel that job there."
	cardWaitText    = "The printer waited too long for the card, so skrá called this pass off. Look at the card before you go on."
	cardOldJobText  = "The printer still has an earlier pass. Wait until it is printed, or cancel it at the printer, then try again."
	cardCameText    = "The printer had this pass already and printed it, so skrá did not send it again. Look at the card, and go on if it is on there."
	cardGiveUpText  = "The printer says nothing about an earlier pass, so skrá stops asking. Cancel any job that waits at the printer, look at the card, then print again."
	cardStillText   = "The printer still has this pass, but skrá does not wait for it any longer. Print this step again to go on waiting; it is not sent twice."
	cardForgotText  = "The printer does not know any more what became of this pass, so skrá did not send it again. Look at the card: go on if it is on there, and print it again if not."
	cardOtherText   = "This printer is busy with another card. Wait until that pass is printed."
	cardLeverText   = "The printer does not see the card. Put it into the bypass tray and push it all the way in with the lever."
)

// CardPrinter sends a pass of a card straight to the printer, without CUPS, and
// asks how it stands, so that a test can stand in a fake.
type CardPrinter interface {
	Send(ctx context.Context, deviceURI, user, name, format string, attrs []ipp.Attr, doc []byte) (int, error)
	JobState(ctx context.Context, deviceURI, user string, id int) (printer.Job, error)
	Cancel(ctx context.Context, deviceURI, user string, id int) error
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
// Turn grows with every start and every pass; a request to print names it, so
// pressing twice prints once, and an old page prints nothing. Step is the last pass
// that was started. All of it is guarded by heldMu.
type cardRun struct {
	Card  int        `json:"card"`
	Cards int        `json:"cards"`
	Steps []cardStep `json:"steps"`
	Turn  int        `json:"turn"`
	Step  int        `json:"step"`
	State string     `json:"state"` // ready, printing, done or failed
	Text  string     `json:"text,omitempty"`

	file, queue, uri string
	profile          card.Profile
}

// cardTray is the bypass tray of a printer. It takes one card at a time, whoever
// prints it. Busy is guarded by cardMu, and left belongs to the pass that made it
// busy.
type cardTray struct {
	busy bool
	left cardJob
}

// cardJob is a pass that the printer has under a number. While one is left in the
// tray, nobody saw its end, and it may take the next card.
type cardJob struct {
	uri, file string
	step      cardStep
	id        int
	tries     int // how many presses got no answer about it
}

// takeTray returns the tray for one pass, or nil while another card is on its way
// there. Two queues of one printer have different addresses, so a tray belongs to
// the model.
func (s *Server) takeTray(model string) *cardTray {
	s.cardMu.Lock()
	defer s.cardMu.Unlock()
	t := s.cardTrays[model]
	if t == nil {
		t = &cardTray{}
		s.cardTrays[model] = t
	}
	if t.busy {
		return nil
	}
	t.busy = true
	return t
}

func (s *Server) freeTray(t *cardTray) {
	s.cardMu.Lock()
	t.busy = false
	s.cardMu.Unlock()
}

// stayForCard lets go of the idle clock only after as long as a held file may wait:
// the ink of a card dries for minutes, and nobody looks at the page meanwhile.
func stayForCard(release func()) { time.AfterFunc(heldTTL, release) }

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
	id, first, last, turn := hf.id, 2*n+1, min(2*n+2, hf.pages), 1
	if hf.run != nil {
		turn = hf.run.Turn + 1
	}
	d.heldMu.Unlock()
	stayForCard(s.holdIdle())

	run := cardRun{Card: n, Cards: cards, Steps: []cardStep{}, Turn: turn, Step: -1, State: "ready", file: id, queue: p.Name, uri: p.DeviceURI, profile: profile}
	for page := first; page <= last && err == nil; page++ {
		var passes []card.Pass
		passes, err = s.cardPasses(ctx, id, page)
		for _, pass := range passes {
			run.Steps = append(run.Steps, cardStep{Page: page, Back: pass.Back, Right: pass.Right})
		}
	}
	debug.FreeOSMemory() // the pictures of a side are hundreds of megabytes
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
	turn, errTurn := strconv.Atoi(r.PostFormValue("turn"))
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
	case errTurn != nil || turn != run.Turn:
		refuse = cardOldText
	}
	var tray *cardTray
	if refuse == "" {
		if tray = s.takeTray(hf.run.profile.Model); tray == nil {
			refuse = cardOtherText
		}
	}
	if refuse != "" {
		d.heldMu.Unlock()
		reply(w, http.StatusConflict, refuse)
		return
	}
	hf.printing, hf.printed = true, true
	hf.run.Turn++
	hf.run.Step, hf.run.State, hf.run.Text = n, "printing", ""
	run := *hf.run
	d.heldMu.Unlock()

	ctx, person, release := context.WithoutCancel(r.Context()), s.person(r), s.holdIdle()
	go func() {
		defer stayForCard(release)
		job, text := s.cardPass(ctx, d, hf, run, tray)
		s.freeTray(tray)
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
func (s *Server) cardPass(ctx context.Context, d *desk, hf *heldFile, run cardRun, tray *cardTray) (id int, problem string) {
	ctx, cancel := context.WithTimeout(ctx, s.cardWait+cardGrace)
	defer cancel()
	end := time.Now().Add(s.cardWait)
	this := cardJob{uri: run.uri, file: run.file, step: run.Steps[run.Step]}
	send, problem := s.settleTray(ctx, tray, this)
	if problem != "" {
		return tray.left.id, problem
	}
	if send {
		doc, err := s.cardDocument(ctx, run)
		if err != nil {
			log.Printf("skra: drawing a card: %v", err)
			return 0, cardDrawText
		}
		name := fmt.Sprintf("card %d, step %d, %s", run.Card+1, run.Step+1, hf.name)
		sctx, cancel := context.WithTimeout(ctx, cardSendTimeout)
		this.id, err = s.deps.Cards.Send(sctx, run.uri, "skra", name, "image/pwg-raster", run.profile.Attrs(), doc)
		cancel()
		if err != nil {
			log.Printf("skra: sending a card to the printer: %v", err)
			if errors.Is(err, printer.ErrUnsure) {
				return 0, cardUnsureText
			}
			return 0, "The printer did not take the card: " + err.Error()
		}
		tray.left = this
	}
	id = tray.left.id
	for lost := 0; lost < cardLost; {
		j, err := s.askCard(ctx, tray.left)
		if err == nil && cardWaits(j) && time.Now().After(end) {
			j, err = s.callOff(ctx, tray.left)
			if err == nil && (j.State == jobCanceled || j.State == jobUnknown) {
				tray.left = cardJob{}
				return id, cardWaitText
			}
		}
		switch {
		case err != nil || j.State == jobUnknown:
			lost++
		case j.State == jobCompleted:
			tray.left = cardJob{}
			return id, ""
		case j.State >= jobCanceled:
			tray.left = cardJob{}
			return id, cardStoppedText
		default:
			lost = 0
			d.heldMu.Lock()
			hf.run.Text = cardNeeds(j)
			d.heldMu.Unlock()
		}
		select {
		case <-time.After(s.cardEvery):
		case <-ctx.Done():
			if lost == 0 {
				return id, cardStillText
			}
			return id, cardLostText
		}
	}
	return id, cardLostText
}

// The states of an IPP job that matter here; those from jobCanceled on are final.
// jobUnknown is none of IPP's: the printer answers, but does not know the job.
const (
	jobUnknown    = 0
	jobProcessing = 5
	jobCanceled   = 7
	jobCompleted  = 9
)

// cardDocument draws the current step of run as the file for the printer.
func (s *Server) cardDocument(ctx context.Context, run cardRun) ([]byte, error) {
	defer debug.FreeOSMemory()
	step := run.Steps[run.Step]
	passes, err := s.cardPasses(ctx, run.file, step.Page)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(passes, func(p card.Pass) bool { return p.Right == step.Right })
	if i < 0 {
		return nil, fmt.Errorf("page %d lost a pass", step.Page)
	}
	var doc bytes.Buffer
	if err := passes[i].WritePWG(&doc, run.profile); err != nil {
		return nil, err
	}
	return doc.Bytes(), nil
}

// askCard asks the printer once about a job. An error means that it said nothing
// about it: it may be away, busy or confused.
func (s *Server) askCard(ctx context.Context, job cardJob) (printer.Job, error) {
	ctx, cancel := context.WithTimeout(ctx, cardAskTimeout)
	defer cancel()
	j, err := s.deps.Cards.JobState(ctx, job.uri, "skra", job.id)
	var status *ipp.StatusError
	if errors.As(err, &status) && (status.Status == ipp.StatusNotFound || status.Status == ipp.StatusGone) {
		return printer.Job{State: jobUnknown}, nil
	}
	return j, err
}

// callOff cancels a job and says how it stands after that.
func (s *Server) callOff(ctx context.Context, job cardJob) (j printer.Job, err error) {
	cctx, cancel := context.WithTimeout(ctx, cardAskTimeout)
	if err := s.deps.Cards.Cancel(cctx, job.uri, "skra", job.id); err != nil {
		log.Printf("skra: canceling a pass of a card: %v", err)
	}
	cancel()
	for range 5 { // the printer takes a moment to let go of it
		if j, err = s.askCard(ctx, job); err != nil || j.State == jobUnknown || j.State >= jobCanceled {
			break
		}
		time.Sleep(s.cardEvery)
	}
	return j, err
}

// settleTray looks after a pass that was left in the printer, before the pass this
// goes there. Send is false when the printer still has this very pass: it is not
// sent twice, only watched again. A pass that is being printed is never canceled.
// problem is a sentence for the person, and nothing may be sent then.
func (s *Server) settleTray(ctx context.Context, tray *cardTray, this cardJob) (send bool, problem string) {
	left := tray.left
	if left.id == 0 {
		return true, ""
	}
	same := left.file == this.file && left.step == this.step
	j, err := s.askCard(ctx, left)
	if err == nil && !same && cardWaits(j) {
		j, err = s.callOff(ctx, left)
	}
	switch over := j.State == jobUnknown || j.State >= jobCanceled; {
	case err != nil:
		if tray.left.tries++; tray.left.tries >= cardTries {
			tray.left = cardJob{}
			return false, cardGiveUpText
		}
		return false, cardLostText
	case !over && same:
		return false, ""
	case !over:
		return false, cardOldJobText
	}
	tray.left = cardJob{}
	if same && j.State == jobCompleted {
		return false, cardCameText
	}
	if same && j.State == jobUnknown {
		return false, cardForgotText
	}
	return true, ""
}

// cardWaits reports whether a job has not begun to print, because no card is in. One
// that stopped for another reason, such as empty ink, may be half printed.
func cardWaits(j printer.Job) bool {
	if j.State == jobUnknown || j.State >= jobCanceled {
		return false
	}
	needs := cardNeeds(j)
	return needs == cardLeverText || needs == "" && j.State != jobProcessing
}

// cardNeeds says what the printer waits for in the middle of a pass, and "" when
// it prints.
func cardNeeds(j printer.Job) string {
	for _, reason := range j.Reasons {
		word, stops := reasonSuffix.ReplaceAllString(reason, ""), strings.HasSuffix(reason, "-error")
		// Another tray may be empty while the card prints.
		if (word == "media-needed" || word == "media-empty") && (stops || j.State != jobProcessing) {
			return cardLeverText
		}
		if stops {
			return "The printer needs you: " + strings.ReplaceAll(word, "-", " ") + "."
		}
	}
	return ""
}
