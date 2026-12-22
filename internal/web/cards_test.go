// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/ipp"
	"github.com/nemesis398/skra/internal/printer"
)

// cardPDF is a PDF whose pages are cards, unless size says otherwise. The front is
// colored all over and a page in blank is white.
type cardPDF struct {
	fakePDF
	size  func(page int) (w, h float64)
	blank map[int]bool
}

func (f *cardPDF) PDFPageSize(_ context.Context, _ string, page int) (float64, float64, error) {
	if f.size != nil {
		w, h := f.size(page)
		return w, h, nil
	}
	return 595.3, 280.6, nil
}

func (f *cardPDF) DrawPDFExact(_ context.Context, _ string, page, dpi int) (io.ReadCloser, error) {
	img := image.NewRGBA(image.Rect(0, 0, 210*dpi*10/254, 99*dpi*10/254))
	c := color.RGBA{200, 220, 180, 255}
	if f.blank[page] {
		c = color.RGBA{255, 255, 255, 255}
	}
	draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, img); err != nil {
		return nil, err
	}
	return io.NopCloser(&buf), nil
}

// fakeCards is a printer that answers what a test tells it to.
type fakeCards struct {
	mu    sync.Mutex
	sent  []string // the names of the jobs
	docs  [][]byte
	uri   string
	err   error
	state func() (printer.Job, error)

	canceled []int
	onCancel func() error
	onSend   func()
}

// answer sets what the printer says about every job from now on.
func (f *fakeCards) answer(j printer.Job, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = func() (printer.Job, error) { return j, err }
}

func (f *fakeCards) Cancel(_ context.Context, _, _ string, id int) error {
	f.mu.Lock()
	f.canceled = append(f.canceled, id)
	f.mu.Unlock()
	if f.onCancel != nil {
		return f.onCancel()
	}
	return nil
}

func (f *fakeCards) Send(_ context.Context, uri, _, name, _ string, _ []ipp.Attr, doc []byte) (int, error) {
	if f.onSend != nil {
		defer f.onSend()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	f.sent, f.docs, f.uri = append(f.sent, name), append(f.docs, doc), uri
	return 100 + len(f.sent), nil
}

func (f *fakeCards) JobState(context.Context, string, string, int) (printer.Job, error) {
	f.mu.Lock()
	state := f.state
	f.mu.Unlock()
	if state != nil {
		return state()
	}
	return printer.Job{State: 9}, nil
}

func (f *fakeCards) jobs() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

type cardRig struct {
	t     *testing.T
	s     *Server
	h     http.Handler
	cards *fakeCards
	id    string
}

func newCardRig(t *testing.T, pages int, pdf *cardPDF) *cardRig {
	t.Helper()
	pdf.pages = pages
	cards := &fakeCards{}
	f := &fakeCUPS{printers: []cups.Printer{
		{Name: "MFC", MakeModel: "Brother MFC-J6975DW, driverless", DeviceURI: "ipp://printer.example/ipp/print"},
		{Name: "Twin", MakeModel: "Brother MFC-J6975DW", DeviceURI: "ipps://printer.example/ipp/print"},
		{Name: "Other", MakeModel: "Brother HL-L2350DW", DeviceURI: "ipp://other.example/ipp/print"},
		{Name: "USB", MakeModel: "Brother MFC-J6975DW", DeviceURI: "usb://Brother/MFC-J6975DW"},
	}}
	s, h, _ := heldServer(t, f, pdf)
	s.deps.Cards, s.cardEvery = cards, time.Millisecond
	rig := &cardRig{t: t, s: s, h: h, cards: cards}
	rec := postHeldUpload(t, s, h, "voucher.pdf", []byte("%PDF-1.4\n"))
	var held heldReply
	if err := json.Unmarshal(rec.Body.Bytes(), &held); err != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rig.id = held.ID
	return rig
}

func (c *cardRig) start(queue, card string) *httptest.ResponseRecorder {
	return postTo(c.s, c.h, "/print/file/"+c.id+"/card", url.Values{"printer": {queue}, "card": {card}})
}

func (c *cardRig) print(step, turn string) *httptest.ResponseRecorder {
	return postTo(c.s, c.h, "/print/file/"+c.id+"/card/print", url.Values{"step": {step}, "turn": {turn}})
}

func (c *cardRig) run(rec *httptest.ResponseRecorder) cardRun {
	c.t.Helper()
	var run cardRun
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &run) != nil {
		c.t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return run
}

// until reads the state of the card until ok says it is the one.
func (c *cardRig) until(ok func(cardRun) bool) cardRun {
	c.t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if run := c.run(get(c.h, "/print/file/"+c.id+"/card")); ok(run) {
			return run
		}
	}
	c.t.Fatal("the card does not get there")
	return cardRun{}
}

func over(run cardRun) bool { return run.State != "printing" }

func TestCardSteps(t *testing.T) {
	c := newCardRig(t, 3, &cardPDF{blank: map[int]bool{2: true}})
	run := c.run(c.start("MFC", "0"))
	// The back of the first card is empty.
	want := []cardStep{{Page: 1}, {Page: 1, Right: true}}
	if run.Cards != 2 || len(run.Steps) != 2 || run.Steps[0] != want[0] || run.Steps[1] != want[1] || run.State != "ready" {
		t.Fatalf("start = %+v", run)
	}
	if c.cards.jobs() != 0 {
		t.Fatal("starting a card prints")
	}

	if run = c.run(c.print("0", "1")); run.State != "printing" || run.Turn != 2 {
		t.Errorf("print = %+v", run)
	}
	if run = c.until(over); run.State != "done" || run.Step != 0 || run.Text != "" {
		t.Errorf("after the first pass: %+v", run)
	}
	c.run(c.print("1", "2"))
	c.until(over)
	if c.cards.uri != "ipp://printer.example/ipp/print" || bytes.Equal(c.cards.docs[0], c.cards.docs[1]) {
		t.Errorf("both passes print the same, or went to %s", c.cards.uri)
	}
	for _, doc := range c.cards.docs {
		if !bytes.HasPrefix(doc, []byte("RaS2PwgRaster")) {
			t.Errorf("the document starts with %q", doc[:12])
		}
	}
	if ev := lastEvent(t, c.s); ev.Action != "print.card" || ev.Target != "MFC" || !ev.OK || !strings.Contains(ev.Detail, "voucher.pdf") {
		t.Errorf("history: %+v", ev)
	}

	// The second card has a front only.
	if run = c.run(c.start("MFC", "1")); run.Card != 1 || len(run.Steps) != 2 || run.Steps[0].Page != 3 || run.Turn != 4 {
		t.Errorf("the second card: %+v", run)
	}
	if rec := c.start("MFC", "2"); rec.Code != http.StatusBadRequest {
		t.Errorf("a third card of three pages: %d", rec.Code)
	}
}

// TestCardPrintsOnce: a second press of the same button never reaches the printer,
// neither while the pass runs nor after it.
func TestCardPrintsOnce(t *testing.T) {
	c := newCardRig(t, 1, &cardPDF{})
	if rec := c.print("0", "0"); rec.Code != http.StatusConflict {
		t.Errorf("a pass of a card that was not started: %d", rec.Code)
	}
	c.run(c.start("MFC", "0"))
	hold := make(chan struct{})
	c.cards.state = func() (printer.Job, error) { <-hold; return printer.Job{State: 9}, nil }
	c.run(c.print("0", "1"))
	for _, rec := range []*httptest.ResponseRecorder{c.print("0", "1"), c.print("0", "2"), c.start("MFC", "0"),
		postTo(c.s, c.h, "/print/file/"+c.id+"/drop", nil)} {
		if rec.Code != http.StatusConflict {
			t.Errorf("while it prints: %d %s", rec.Code, rec.Body)
		}
	}
	close(hold)
	c.until(over)
	if rec := c.print("0", "1"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "behind") {
		t.Errorf("an old press after it: %d %s", rec.Code, rec.Body)
	}
	c.run(c.start("MFC", "0"))
	if rec := c.print("0", "2"); rec.Code != http.StatusConflict {
		t.Errorf("an old press after a new start: %d", rec.Code)
	}
	if c.cards.jobs() != 1 {
		t.Errorf("%d jobs, want 1", c.cards.jobs())
	}
	if rec := c.print("7", "3"); rec.Code != http.StatusConflict {
		t.Errorf("a step that is not there: %d", rec.Code)
	}
}

func TestCardTrouble(t *testing.T) {
	c := newCardRig(t, 1, &cardPDF{})
	c.run(c.start("MFC", "0"))
	set := c.cards.answer
	set(printer.Job{State: 6, Reasons: []string{"media-needed-error"}}, nil)
	c.run(c.print("0", "1"))
	c.until(func(r cardRun) bool { return strings.Contains(r.Text, "lever") && r.State == "printing" })
	set(printer.Job{State: 5, Reasons: []string{"media-empty-warning"}}, nil)
	c.until(func(r cardRun) bool { return r.Text == "" && r.State == "printing" })
	set(printer.Job{State: 7}, nil)
	if run := c.until(over); run.State != "failed" || run.Text != cardStoppedText {
		t.Errorf("a canceled pass: %+v", run)
	}
	if ev := lastEvent(t, c.s); ev.Action != "print.card" || ev.OK {
		t.Errorf("history: %+v", ev)
	}

	set(printer.Job{}, errors.New("no route to host"))
	c.run(c.print("0", "2"))
	if run := c.until(over); run.State != "failed" || run.Text != cardLostText {
		t.Errorf("a printer that went away: %+v", run)
	}
}

// TestCardSendFails: only a printer that surely has nothing is said to have nothing.
func TestCardSendFails(t *testing.T) {
	c := newCardRig(t, 1, &cardPDF{})
	c.run(c.start("MFC", "0"))
	c.cards.err = errors.New("connection refused")
	c.run(c.print("0", "1"))
	if run := c.until(over); run.State != "failed" || !strings.Contains(run.Text, "did not take") {
		t.Errorf("a printer that does not take it: %+v", run)
	}
	c.cards.err = fmt.Errorf("%w: EOF", printer.ErrUnsure)
	c.run(c.print("0", "2"))
	if run := c.until(over); run.State != "failed" || run.Text != cardUnsureText {
		t.Errorf("a connection that broke off: %+v", run)
	}
}

// lostCard is a card whose first pass went to the printer, and then the printer did
// not answer any more.
func lostCard(t *testing.T) *cardRig {
	c := newCardRig(t, 1, &cardPDF{})
	c.run(c.start("MFC", "0"))
	c.cards.answer(printer.Job{}, errors.New("no route to host"))
	for _, turn := range []string{"1", "2"} { // away still: nothing more is sent
		c.run(c.print("0", turn))
		if run := c.until(over); run.State != "failed" || run.Text != cardLostText || c.cards.jobs() != 1 {
			t.Fatalf("a printer that went away: %+v, %d jobs", run, c.cards.jobs())
		}
	}
	return c
}

// TestCardLeftBehind: a pass that skrá lost sight of is never sent a second time on
// its own, and never canceled while it prints.
func TestCardLeftBehind(t *testing.T) {
	media := []string{"media-needed-error"}
	gone, busy := &ipp.StatusError{Status: ipp.StatusNotFound}, &ipp.StatusError{Status: 0x0507}
	ink := []string{"marker-supply-empty-error"}
	for _, tc := range []struct {
		name  string
		step  string
		job   printer.Job
		err   error
		text  string // "" for a pass that is done
		jobs  int
		calls int // cancels
	}{
		{"the same pass came out", "0", printer.Job{State: 9}, nil, cardCameText, 1, 0},
		{"the same pass is forgotten", "0", printer.Job{}, gone, cardForgotText, 1, 0},
		{"the same pass was canceled", "0", printer.Job{State: 7}, nil, "", 2, 0},
		{"the next pass, and the lost one came out", "1", printer.Job{State: 9}, nil, "", 2, 0},
		{"the next pass, and the lost one is forgotten", "1", printer.Job{}, gone, "", 2, 0},
		{"the next pass, and the lost one prints", "1", printer.Job{State: 5}, nil, cardOldJobText, 1, 0},
		{"the same pass, and the printer is busy", "0", printer.Job{}, busy, cardLostText, 1, 0},
		{"the next pass, and the printer is busy", "1", printer.Job{}, busy, cardLostText, 1, 0},
		{"the next pass, and the lost one ran out of ink", "1", printer.Job{State: 6, Reasons: ink}, nil, cardOldJobText, 1, 0},
		{"the next pass, and the lost one cannot be canceled", "1", printer.Job{State: 5, Reasons: media}, nil, cardOldJobText, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := lostCard(t)
			c.cards.answer(tc.job, tc.err)
			c.cards.onSend = func() { c.cards.answer(printer.Job{State: 9}, nil) }
			c.run(c.print(tc.step, "3"))
			run := c.until(over)
			if run.Text != tc.text || (run.State == "done") != (tc.text == "") || c.cards.jobs() != tc.jobs || len(c.cards.canceled) != tc.calls {
				t.Errorf("%+v, %d jobs, canceled %v", run, c.cards.jobs(), c.cards.canceled)
			}
		})
	}

	t.Run("the printer never says anything about it", func(t *testing.T) {
		t.Parallel()
		c := lostCard(t) // the first press without an answer
		c.cards.answer(printer.Job{}, printer.ErrNoState)
		for i, want := range []string{cardLostText, cardGiveUpText} {
			c.run(c.print("1", strconv.Itoa(3+i)))
			if run := c.until(over); run.Text != want || c.cards.jobs() != 1 {
				t.Errorf("press %d: %+v, %d jobs", i+2, run, c.cards.jobs())
			}
		}
		c.cards.onSend = func() { c.cards.answer(printer.Job{State: 9}, nil) }
		c.run(c.print("1", "5"))
		if run := c.until(over); run.State != "done" || c.cards.jobs() != 2 {
			t.Errorf("after that: %+v, %d jobs", run, c.cards.jobs())
		}
	})
	t.Run("the same pass still waits", func(t *testing.T) {
		t.Parallel()
		c := lostCard(t)
		c.cards.answer(printer.Job{State: 6, Reasons: media}, nil)
		c.run(c.print("0", "3"))
		c.until(func(r cardRun) bool { return r.Text == cardLeverText && r.State == "printing" })
		c.cards.answer(printer.Job{State: 9}, nil)
		if run := c.until(over); run.State != "done" || c.cards.jobs() != 1 || len(c.cards.canceled) != 0 {
			t.Errorf("%+v, %d jobs, canceled %v", run, c.cards.jobs(), c.cards.canceled)
		}
	})
	t.Run("the next pass, and the lost one waits", func(t *testing.T) {
		t.Parallel()
		c := lostCard(t)
		c.cards.answer(printer.Job{State: 6, Reasons: media}, nil)
		c.cards.onCancel = func() error { c.cards.answer(printer.Job{State: 7}, nil); return nil }
		c.cards.onSend = func() { c.cards.answer(printer.Job{State: 9}, nil) }
		c.run(c.print("1", "3"))
		if run := c.until(over); run.State != "done" || c.cards.jobs() != 2 || len(c.cards.canceled) != 1 || c.cards.canceled[0] != 101 {
			t.Errorf("%+v, %d jobs, canceled %v", run, c.cards.jobs(), c.cards.canceled)
		}
	})
}

// TestCardWaitEnds: a pass that nobody puts a card in for is called off, and one that
// has begun to print is left alone.
func TestCardWaitEnds(t *testing.T) {
	c := newCardRig(t, 1, &cardPDF{})
	c.s.cardWait = 0
	c.run(c.start("MFC", "0"))
	c.cards.answer(printer.Job{State: 6}, nil)
	c.cards.onCancel = func() error { c.cards.answer(printer.Job{State: 7}, nil); return nil }
	c.run(c.print("0", "1"))
	if run := c.until(over); run.State != "failed" || run.Text != cardWaitText || len(c.cards.canceled) != 1 {
		t.Errorf("a card that never came: %+v, canceled %v", run, c.cards.canceled)
	}

	asked := 0
	c.cards.mu.Lock()
	c.cards.state = func() (printer.Job, error) {
		if asked++; asked < 5 {
			return printer.Job{State: 5}, nil
		}
		return printer.Job{State: 9}, nil
	}
	c.cards.mu.Unlock()
	c.run(c.print("0", "2"))
	if run := c.until(over); run.State != "done" || len(c.cards.canceled) != 1 {
		t.Errorf("a card at the last moment: %+v, canceled %v", run, c.cards.canceled)
	}
}

// TestCardOneTray: two files, or two persons, never share the tray of a printer.
func TestCardOneTray(t *testing.T) {
	c := newCardRig(t, 1, &cardPDF{})
	c.run(c.start("MFC", "0"))
	c.cards.answer(printer.Job{State: 5}, nil)
	c.run(c.print("0", "1"))

	first := c.id
	var held heldReply
	if err := json.Unmarshal(postHeldUpload(t, c.s, c.h, "other.pdf", []byte("%PDF-1.4\n")).Body.Bytes(), &held); err != nil {
		t.Fatal(err)
	}
	c.id = held.ID
	c.run(c.start("Twin", "0")) // another queue of the same printer
	if rec := c.print("0", "1"); rec.Code != http.StatusConflict || rec.Body.String() != cardOtherText {
		t.Errorf("a second card: %d %s", rec.Code, rec.Body)
	}
	c.cards.answer(printer.Job{State: 9}, nil)
	c.id = first
	c.until(over)
	c.id = held.ID
	c.run(c.print("0", "1"))
	if run := c.until(over); run.State != "done" || c.cards.jobs() != 2 {
		t.Errorf("after the first one: %+v", run)
	}
}

func TestCardBlank(t *testing.T) {
	c := newCardRig(t, 4, &cardPDF{blank: map[int]bool{1: true, 2: true}})
	rec := c.start("MFC", "0")
	if run := c.run(rec); len(run.Steps) != 0 || !strings.Contains(rec.Body.String(), `"steps":[]`) {
		t.Errorf("an empty card: %s", rec.Body)
	}
	if rec := c.print("0", "1"); rec.Code != http.StatusConflict {
		t.Errorf("a pass of an empty card: %d", rec.Code)
	}
	if run := c.run(c.start("MFC", "1")); len(run.Steps) != 4 {
		t.Errorf("the card after it: %+v", run)
	}
}

func TestCardRefused(t *testing.T) {
	c := newCardRig(t, 2, &cardPDF{})
	for _, queue := range []string{"Other", "USB"} {
		if rec := c.start(queue, "0"); rec.Code != http.StatusConflict || rec.Body.String() != cardPrinterText {
			t.Errorf("a card on %s: %d %s", queue, rec.Code, rec.Body)
		}
	}
	page := get(c.h, "/").Body.String()
	if n := strings.Count(page, "&#34;card&#34;:true"); n != 2 {
		t.Errorf("%d queues are offered for cards, want 2", n)
	}

	// One page in another size, and the file holds no cards.
	c = newCardRig(t, 2, &cardPDF{size: func(page int) (float64, float64) {
		if page == 2 {
			return 595.3, 841.9
		}
		return 595.3, 280.6
	}})
	if rec := c.start("MFC", "0"); rec.Code != http.StatusConflict || rec.Body.String() != cardNoneText {
		t.Errorf("an A4 page: %d %s", rec.Code, rec.Body)
	}
	if rec := get(c.h, "/print/file/0123/card"); rec.Code != http.StatusNotFound {
		t.Errorf("a file that is not there: %d", rec.Code)
	}
}
