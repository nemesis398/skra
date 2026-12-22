// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/escl"
	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/scan"
)

const (
	// findTimeout bounds a listing of the scanners: the configured ones are
	// there at once, and avahi answers on a LAN well within it.
	findTimeout = 4 * time.Second
	// cancelTimeout bounds the cancel a job sends the scanner when it ends
	// early, and stopWait how long a stop waits for the job to end.
	cancelTimeout = 5 * time.Second
	stopWait      = 10 * time.Second
)

// scanLimit is how long one scan job may run: a full feeder of 40 sides at
// 600 dpi fits. A stalled job ends sooner, as each page has 60 seconds, and
// a runaway one at 200 pages. A variable so a test can lower it.
var scanLimit = 60 * time.Minute

// saveScanFiles writes a scan into a folder. A variable so a test can hold a
// save while it runs.
var saveScanFiles = scan.SaveSearchable

const (
	scanRunningText   = "A scan is running. Wait for it or stop it."
	scanBusyText      = "That scan is being saved or discarded. Wait a moment."
	scanGoneJobText   = "This scan was saved or discarded."
	unknownScanner    = "That scanner is not in the list. Reload the page and pick it again."
	noScansText       = "Scanning is not set up here: skrá has no place to keep scans."
	scanStartingText  = "Starting the scan…"
	scanNoPagesText   = "The scanner sent no pages."
	scanTooLongFormat = "The scan ran for %g minutes, the longest one may run, and was stopped. Scan more for the rest."
	scanGoneText      = "That scan is no longer here: it was saved or discarded. Reload the page."
	scanUnreadable    = "skrá cannot read that scan. Reload the page."
	noPageText        = "There is no such page in this scan. Reload the page."
	movedPageText     = "The pages moved up since. Look at the page again."
	changedPageText   = "The page has changed since. Look at it and draw again."
	noPagesText       = "There are no pages to save."
	allLeftOutText    = "Every page is left out. Keep one first."
	noFolderText      = "Scans have no folder to go to. Set scan_folder in the config."
	pickFormatText    = "Pick PDF, PNG or JPEG."
)

// The color modes the form offers, richest first, and their words.
var (
	scanColors     = []string{"RGB24", "Grayscale8", "BlackAndWhite1"}
	scanColorWords = map[string]string{"RGB24": "color", "Grayscale8": "gray", "BlackAndWhite1": "black and white"}
)

// The resolutions the form offers, in dots per inch.
const minDPI, maxDPI = 100, 600

// paperSize is a size the form offers, in three-hundredths of an inch rounded
// down, as eSCL counts. A large size shows only for a scanner that takes it
// whole; the others are cut to the scanner's largest when it is smaller. Auto
// asks the scanner for the largest area of the chosen source.
type paperSize struct {
	Name  string
	Label string
	W, H  int
	Large bool
}

var scanSizes = []paperSize{
	{Name: "Auto", Label: "automatic"},
	{Name: "A4", W: 2480, H: 3507},
	{Name: "Letter", W: 2550, H: 3300},
	{Name: "A3", W: 3507, H: 4960, Large: true},
}

func (p paperSize) offered(c escl.Caps) bool {
	return !p.Large || (c.MaxWidth >= p.W && c.MaxHeight >= p.H)
}

// a3Offered reports whether the scanner takes an A3 sheet whole.
func a3Offered(c escl.Caps) bool {
	for _, p := range scanSizes {
		if p.Name == "A3" {
			return p.offered(c)
		}
	}
	return false
}

// A scan error that the person at the scanner can act on shows as its own
// sentence, never with the Go error behind it, and in its color: "need" for
// Peach, "away" for Overlay0 and "bad" for Red.
var scanErrors = []struct {
	err   error
	class string
}{
	{escl.ErrFeederEmpty, "need"},
	{escl.ErrJam, "need"},
	{escl.ErrBusy, "need"},
	{escl.ErrAway, "away"},
	{scan.ErrTooManyPages, "bad"},
	{scan.ErrNotJPEG, "bad"},
	{scan.ErrPageTooBig, "bad"},
}

// scanReply answers a start or a stop with msg and tells the page, in the
// X-Skra-Class header, which color to show it in: "need", "away" or "bad",
// as the scan messages of the event stream. A scanner that is away is never
// a failure, so its answer must not come out red.
func scanReply(w http.ResponseWriter, status int, msg, class string) {
	w.Header().Set("X-Skra-Class", class)
	reply(w, status, msg)
}

// scanErrText is what the page says for err, and its class. A session
// discarded under a job, which the claims of save and discard should leave
// no room for, still reads as a sentence.
func scanErrText(err error) (msg, class string) {
	if errors.Is(err, scan.ErrGone) {
		return scanGoneJobText, "need"
	}
	for _, e := range scanErrors {
		if errors.Is(err, e.err) {
			return e.err.Error(), e.class
		}
	}
	return "The scan failed: " + err.Error(), "bad"
}

// scanJob is the last scan of one session. Only one runs per session; the
// fields below done change with the desk's scanMu held. created says the job's
// start made the session; such a session is discarded again when the job took no
// page, and gone says that happened. busy says a save, discard, turn, drop
// or send holds the session, and no scan may start into it meanwhile;
// sendHeld says the one that holds it is a send.
type scanJob struct {
	session *scan.Session
	scanner escl.Scanner
	started time.Time
	created bool
	cancel  context.CancelFunc
	done    chan struct{} // closed when the job has ended

	running    bool
	gone       bool
	complete   bool // the scan took all its pages, neither stopped nor failed
	busy       bool
	sendHeld   bool
	msg, class string
	// looking says a background look worker runs for the session, and
	// lookDone is closed when it ends.
	looking  bool
	lookDone chan struct{}
	// unsaid are the files of pages that a save or a send was to write when it
	// came, and that went out of the scan while it waited for the looks.
	// Whoever pressed the button has not seen that, so the next ones ask about
	// them until a yes. While one waits, and after one that ended waiting, they
	// are all the pages it was to write.
	unsaid []string
	// lead is the sentence before the text of a send that ended partial or
	// overdue because Paperless refused the token; the line of the kept
	// scans repeats it.
	lead string
}

// takeLook takes over the look worker of the job before, which goes on with
// the pages of the same scan, and what is still to be said of them. It is
// called with scanMu held.
func (j *scanJob) takeLook(old *scanJob) {
	if old != nil {
		j.looking, j.lookDone = old.looking, old.lookDone
		j.unsaid = old.unsaid
	}
}

func (s *Server) scanRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /scan/scanners", s.scannerList)
	mux.HandleFunc("GET /scan/form", s.scanForm)
	mux.HandleFunc("POST /scan/start", s.startScan)
	mux.HandleFunc("POST /scan/pdf", s.addPDF)
	mux.HandleFunc("POST /scan/{id}/stop", s.stopScan)
	mux.HandleFunc("GET /scan/{id}/page/{n}", s.pageImage)
	mux.HandleFunc("POST /scan/{id}/page/{n}/rotate", s.rotatePage)
	mux.HandleFunc("POST /scan/{id}/page/{n}/drop", s.dropPage)
	mux.HandleFunc("POST /scan/{id}/page/{n}/mirror", s.mirrorPage)
	mux.HandleFunc("POST /scan/{id}/page/{n}/skip", s.skipPage)
	mux.HandleFunc("POST /scan/{id}/page/{n}/start", s.startPage)
	s.editRoutes(mux)
	mux.HandleFunc("POST /scan/{id}/order", s.orderPages)
	mux.HandleFunc("POST /scan/{id}/upright", s.uprightScan)
	mux.HandleFunc("GET /scan/{id}/name", s.saveName)
	mux.HandleFunc("POST /scan/{id}/title", s.suggestTitle)
	mux.HandleFunc("POST /scan/{id}/save", s.saveScan)
	mux.HandleFunc("POST /scan/{id}/print", s.printScan)
	mux.HandleFunc("POST /scan/{id}/discard", s.discardScan)
	s.folderRoutes(mux)
	s.paperlessRoutes(mux)
}

// listScanners asks for the scanners afresh and remembers them. unanswered
// reports that a scanner was seen but did not answer in time.
func (s *Server) listScanners(ctx context.Context) (list []escl.Scanner, unanswered bool) {
	if s.deps.Scanners == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, findTimeout)
	defer cancel()
	list, unanswered = s.deps.Scanners(ctx)
	s.scannersMu.Lock()
	s.scanners = list
	s.scannersMu.Unlock()
	return list, unanswered
}

// knownScanner finds the scanner at u among those last listed, and lists them
// afresh when it is not there. Only a listed scanner is ever spoken to, so no
// request can make skrá connect to an address of its choosing.
func (s *Server) knownScanner(ctx context.Context, u string) (escl.Scanner, bool) {
	find := func(list []escl.Scanner) (escl.Scanner, bool) {
		i := slices.IndexFunc(list, func(sc escl.Scanner) bool { return sc.URL == u })
		if i < 0 {
			return escl.Scanner{}, false
		}
		return list[i], true
	}
	if u == "" {
		return escl.Scanner{}, false
	}
	s.scannersMu.Lock()
	sc, ok := find(s.scanners)
	s.scannersMu.Unlock()
	if ok {
		return sc, true
	}
	list, _ := s.listScanners(ctx)
	return find(list)
}

func (s *Server) scannerClient(u string) (ScannerClient, error) {
	if s.deps.Scanner != nil {
		return s.deps.Scanner(u)
	}
	c, err := escl.New(u)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// scannerCaps is what the scanner at u can do: what the form last read, or a
// fresh answer when fresh is set or nothing was read yet.
func (s *Server) scannerCaps(ctx context.Context, c ScannerClient, u string, fresh bool) (escl.Caps, error) {
	if !fresh {
		s.scannersMu.Lock()
		caps, ok := s.scanCaps[u]
		s.scannersMu.Unlock()
		if ok {
			return caps, nil
		}
	}
	caps, err := c.Capabilities(ctx)
	if err != nil {
		return escl.Caps{}, err
	}
	s.scannersMu.Lock()
	s.scanCaps[u] = caps
	s.scannersMu.Unlock()
	return caps, nil
}

// --- the fragments ---

// scannersView is the scanner list, and whether a scanner was seen but did
// not answer in time, for the empty list's text.
type scannersView struct {
	Scanners   []escl.Scanner
	Unanswered bool
}

// scannerList draws the scanners. With cached=1 it draws the ones of the last
// search without a new one, or answers 204 when that found none: the page then
// says that it looks, and not that there is no scanner.
func (s *Server) scannerList(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("cached") == "1" {
		s.scannersMu.Lock()
		list := s.scanners
		s.scannersMu.Unlock()
		if len(list) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		s.fragment(w, "scanners", scannersView{Scanners: list}, renderFailedText)
		return
	}
	list, unanswered := s.listScanners(r.Context())
	s.fragment(w, "scanners", scannersView{list, unanswered}, renderFailedText)
}

type scanFormView struct {
	Model, Away                                  string
	Source, Blank, Color, Resolution, Size, Turn segView
}

// segFirst offers the choices with the first of want on, or the first choice
// when none of them is there. Unlike segOf it keeps a single choice, so the
// page always has one to send.
func segFirst(group string, choices []choice, want ...string) segView {
	on := 0
	for _, w := range want {
		if i := slices.IndexFunc(choices, func(c choice) bool { return c.Value == w }); i >= 0 {
			on = i
			break
		}
	}
	if len(choices) > 0 {
		choices[on].On = true
	}
	return segView{Group: group, Choices: choices}
}

// formFor is the form for a scanner that can do caps. The feeder is on when
// there is one, gray at 300 dpi, and A4. Upright is offered only when
// Tesseract is there, and the fixed A3 turns only when the scanner takes A3.
func formFor(caps escl.Caps, upright bool) scanFormView {
	var sources, colors, dpis, sizes []choice
	for _, src := range caps.Sources {
		switch src.Name {
		case "Platen":
			sources = append(sources, choice{Value: "Platen", Label: "glass"})
		case "Feeder":
			sources = append(sources, choice{Value: "Feeder", Label: "feeder"})
			if src.Duplex {
				sources = append(sources, choice{Value: "Duplex", Label: "feeder · both sides"})
			}
		}
	}
	for _, m := range scanColors {
		if slices.Contains(caps.Colors, m) {
			colors = append(colors, choice{Value: m, Label: scanColorWords[m]})
		}
	}
	dpiOn := ""
	for _, d := range caps.Resolutions {
		if d >= minDPI && d <= maxDPI {
			v := strconv.Itoa(d)
			dpis = append(dpis, choice{Value: v, Label: v})
			if d <= 300 {
				dpiOn = v // the highest up to 300
			}
		}
	}
	for _, p := range scanSizes {
		if p.offered(caps) {
			label := p.Label
			if label == "" {
				label = p.Name
			}
			sizes = append(sizes, choice{Value: p.Name, Label: label})
		}
	}
	turns := []choice{{Value: "none", Label: "as scanned"}}
	if upright {
		turns = append(turns, choice{Value: turnUpright, Label: "upright"})
	}
	if a3Offered(caps) {
		turns = append(turns,
			choice{Value: turnA390, Label: turnLabel(turnA390)},
			choice{Value: turnA3180, Label: turnLabel(turnA3180)},
			choice{Value: turnA3270, Label: turnLabel(turnA3270)})
	}
	source := segFirst("source", sources, "Feeder")
	blankOn := "keep"
	for _, c := range source.Choices {
		if c.On && c.Value == "Duplex" {
			blankOn = "leave-out"
		}
	}
	return scanFormView{
		Model:      caps.Model,
		Source:     source,
		Blank:      segFirst("blank", []choice{{Value: "leave-out", Label: "leave out"}, {Value: "keep", Label: "keep"}}, blankOn),
		Color:      segFirst("color", colors, "Grayscale8"),
		Resolution: segFirst("resolution", dpis, dpiOn),
		Size:       segFirst("size", sizes, "A4"),
		Turn:       segFirst("turn", turns, "none"),
	}
}

func (s *Server) scanForm(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
	defer cancel()
	sc, ok := s.knownScanner(ctx, r.URL.Query().Get("scanner"))
	if !ok {
		reply(w, http.StatusBadRequest, unknownScanner)
		return
	}
	c, err := s.scannerClient(sc.URL)
	if err != nil {
		reply(w, http.StatusBadRequest, "skrá cannot speak to "+sc.Name+": "+err.Error())
		return
	}
	caps, err := s.scannerCaps(ctx, c, sc.URL, true)
	if err != nil {
		msg, class := scanErrText(err)
		if class == "away" { // a state of the scanner, not a failure
			s.fragment(w, "scanform", scanFormView{Away: msg}, renderFailedText)
			return
		}
		reply(w, http.StatusBadGateway, sc.Name+" did not say what it can do: "+err.Error())
		return
	}
	form := formFor(caps, s.uprightAvailable())
	s.fragment(w, "scanform", form, renderFailedText)
}

// scanJobView is one scan as the event stream draws it. Scanner and DPI are
// the eSCL root and the resolution the session's pages share, which the page
// holds its form to while the scan has pages. Gone marks a scan whose
// session was discarded because it took no page.
type scanJobView struct {
	ID, Msg, Class, Scanner string
	DPI                     int
	Running, Gone, Busy     bool
	Upright                 bool  // the pages can be turned upright by Tesseract
	PDF                     bool  // the scan began with a PDF file, so no scanner can add pages
	Complete                bool  // the last scan took all its pages
	Began                   int64 // when the last job of the scan began, which tells it from the one before
	Pages                   []pageView
	Out                     int  // pages a save writes, without those left out and the separator sheets
	Send                    int  // pages a send takes along, which has the separator sheets too
	Docs                    int  // documents the pages make
	SplitPoints             bool // a sticker after page 1 or a separator between pages
	HandMarks               bool // a person set a document start by hand
	Needs                   []needView
	// Kept is set for a scan whose send ended partial or overdue and that no
	// scan or save holds: the line every tab gets, which scan.js leaves out
	// for a tab that shows the scan or has its row.
	Kept *keptView
}

// keptView is the line of a kept scan whose send did not end in Paperless: its
// title, what the send said, and its pages for the buttons.
type keptView struct{ ID, Title, Text, Pages string }

// pageView is one page of the strip: its number, counted from 1, its turn
// clockwise in degrees, its file, which tells the picture's URL apart from
// that of the page that had the number before a drop, and its edit key, so
// an edit shows in the picture at once.
type pageView struct {
	N, Rotate   int
	File        string
	Key         string
	View        string
	ASN         int
	Sheet       string
	Skip, Blank bool
	Separator   bool // a separator sheet, which a save leaves out
	// Starts says a document starts with the page, and CanStart that a person
	// may change that: the page goes out and is not the first of them.
	Starts, CanStart bool
}

// scanViews lists the scans the service knows of this desk, oldest first.
func (d *desk) scanViews() []scanJobView {
	type row struct {
		v       scanJobView
		sess    *scan.Session
		started time.Time
		lead    string
		held    bool
	}
	d.scanMu.Lock()
	rows := make([]row, 0, len(d.scanJobs))
	for id, j := range d.scanJobs {
		rows = append(rows, row{scanJobView{ID: id, Msg: j.msg, Class: j.class, Running: j.running, Gone: j.gone, Complete: j.complete, Busy: j.busy, Upright: d.s.uprightAvailable(),
			Began: j.started.UnixNano(), PDF: j.session.Scanner.URL == "", Scanner: j.session.Scanner.URL, DPI: j.session.Settings.Resolution}, j.session, j.started, j.lead, j.running || j.busy})
	}
	d.scanMu.Unlock()
	slices.SortFunc(rows, func(a, b row) int { return a.started.Compare(b.started) })
	out := make([]scanJobView, len(rows))
	for i, r := range rows {
		pages := r.sess.PageList()
		docs := r.sess.Documents()
		starts := make(map[string]bool, len(docs))
		for _, doc := range docs {
			starts[doc[0].File] = true
		}
		r.v.Docs = len(docs)
		for i, p := range pages {
			r.v.Pages = append(r.v.Pages, pageView{N: i + 1, Rotate: p.Rotate, File: p.File, Key: p.EditKey(), View: p.ViewKey(), ASN: p.ASN, Sheet: p.Sheet, Skip: p.Skip, Blank: p.Blank,
				Separator: len(docs) > 0 && p.Splits(),
				Starts:    len(docs) > 1 && starts[p.File],
				CanStart:  len(docs) > 0 && !p.Skip && !p.Splits() && p.File != docs[0][0].File})
		}
		outPages := r.sess.OutPages()
		r.v.Out, r.v.Send = len(r.sess.SavedPages()), len(outPages)
		for j, p := range outPages {
			if p.ASN > 0 && j > 0 {
				r.v.SplitPoints = true
			}
			if p.Separator && j > 0 && j < len(outPages)-1 {
				r.v.SplitPoints = true
			}
		}
		for _, p := range pages {
			if p.Mark != "" {
				r.v.HandMarks = true
			}
		}
		r.v.Needs = d.scanNeeds(r.sess)
		if send, ok := r.sess.Send(); ok && !r.held && len(r.v.Pages) > 0 && (send.State == scan.Partial || send.State == scan.Overdue) {
			r.v.Kept = &keptView{ID: r.v.ID, Title: send.Title, Text: unfiledText(send, r.lead), Pages: plural(len(r.v.Pages), "page", "pages")}
		}
		out[i] = r.v
	}
	return out
}

// scanFragment is the event stream's scan fragment for one desk: every scan the
// service knows of it, each with its last message and its pages. The page shows
// the one it started.
func (s *Server) scanFragment(d *desk) (string, error) {
	var buf bytes.Buffer
	err := s.tpl.ExecuteTemplate(&buf, "scan", struct {
		Jobs  []scanJobView
		Filed []filedSend
	}{d.scanViews(), d.filedSends()})
	return buf.String(), err
}

// scanState is the last message and class of the session's scan, and whether
// it runs; ok is false when the service knows no scan of it.
func (d *desk) scanState(id string) (msg, class string, running, ok bool) {
	d.scanMu.Lock()
	defer d.scanMu.Unlock()
	j := d.scanJobs[id]
	if j == nil {
		return "", "", false, false
	}
	return j.msg, j.class, j.running, true
}

// scanBusy reports whether a save, discard, turn or drop holds the session.
func (d *desk) scanBusy(id string) bool {
	d.scanMu.Lock()
	defer d.scanMu.Unlock()
	j := d.scanJobs[id]
	return j != nil && j.busy
}

// scanRunning reports whether a scan of the session runs.
func (d *desk) scanRunning(id string) bool {
	_, _, running, _ := d.scanState(id)
	return running
}

// --- starting and stopping ---

// scanRequest is a start form that passed the checks that need no scanner.
type scanRequest struct {
	scanner, source, color string
	duplex, copy           bool
	blank                  string
	resolution             int
	size                   paperSize
	turn                   string
}

// parseScanForm reads the start form. A value no form offers is refused
// with the sentence to show, before any scanner is asked.
func parseScanForm(f url.Values) (scanRequest, string) {
	req := scanRequest{scanner: f.Get("scanner"), source: f.Get("source"), color: f.Get("color")}
	if req.source != "Platen" && req.source != "Feeder" {
		return req, "Pick the glass or the feeder."
	}
	switch f.Get("duplex") {
	case "true":
		req.duplex = true
	case "false", "":
	default:
		return req, "Both sides is true or false."
	}
	if req.duplex && req.source != "Feeder" {
		return req, "Only the feeder scans both sides."
	}
	switch f.Get("copy") {
	case "true":
		req.copy = true
	case "false", "":
	default:
		return req, "Copy is true or false."
	}
	switch f.Get("blank") {
	case "leave-out", "keep":
		req.blank = f.Get("blank")
	case "":
		if req.duplex {
			req.blank = "leave-out"
		} else {
			req.blank = "keep"
		}
	default:
		return req, "Pick leave out or keep for blank pages."
	}
	if _, ok := scanColorWords[req.color]; !ok {
		return req, "Pick color, gray or black and white."
	}
	dpi, err := strconv.Atoi(f.Get("resolution"))
	if err != nil || dpi < minDPI || dpi > maxDPI {
		return req, fmt.Sprintf("Pick a resolution from %d to %d dpi.", minDPI, maxDPI)
	}
	req.resolution = dpi
	i := slices.IndexFunc(scanSizes, func(p paperSize) bool { return p.Name == f.Get("size") })
	if i < 0 {
		return req, "Pick automatic, A4, Letter or A3."
	}
	req.size = scanSizes[i]
	switch f.Get("turn") {
	case "", "none":
		req.turn = "none"
	case turnUpright, turnA390, turnA3180, turnA3270:
		req.turn = f.Get("turn")
	default:
		return req, "Pick as scanned, upright or an A3 turn."
	}
	return req, ""
}

// scanSettingsFor turns the request into the settings of a scan on a scanner that
// can do caps, or refuses it with the sentence to show.
func scanSettingsFor(req scanRequest, caps escl.Caps) (escl.Settings, string) {
	i := slices.IndexFunc(caps.Sources, func(src escl.Source) bool { return src.Name == req.source })
	switch {
	case i < 0 && req.source == "Feeder":
		return escl.Settings{}, "This scanner has no feeder."
	case i < 0:
		return escl.Settings{}, "This scanner has no glass."
	case req.duplex && !caps.Sources[i].Duplex:
		return escl.Settings{}, "This scanner's feeder scans one side only."
	case !slices.Contains(caps.Colors, req.color):
		return escl.Settings{}, "This scanner does not scan in " + scanColorWords[req.color] + "."
	case !slices.Contains(caps.Resolutions, req.resolution):
		return escl.Settings{}, fmt.Sprintf("This scanner does not scan at %d dpi.", req.resolution)
	case !req.size.offered(caps):
		return escl.Settings{}, req.size.Name + " is larger than this scanner takes."
	case strings.HasPrefix(req.turn, "a3-") && !a3Offered(caps):
		return escl.Settings{}, "This scanner does not take A3."
	}
	set := escl.Settings{Source: req.source, Duplex: req.duplex, Color: req.color, Resolution: req.resolution}
	// A copy takes whole pages, so Auto has no edge to find; it counts as A4,
	// cut to the scanner's largest smaller area below.
	size := req.size
	if req.copy && size.Name == "Auto" {
		size = scanSizes[slices.IndexFunc(scanSizes, func(p paperSize) bool { return p.Name == "A4" })]
	}
	if size.Name == "Auto" {
		set.Width, set.Height = caps.MaxArea(req.source)
		if set.Width <= 0 {
			set.Width = 2480
		}
		if set.Height <= 0 {
			set.Height = 3507
		}
		return set, ""
	}
	set.Width, set.Height = size.W, size.H
	if caps.MaxWidth > 0 {
		set.Width = min(set.Width, caps.MaxWidth)
	}
	if caps.MaxHeight > 0 {
		set.Height = min(set.Height, caps.MaxHeight)
	}
	return set, ""
}

// sourceWords says where a scan takes its paper from.
func sourceWords(set escl.Settings) string {
	switch {
	case set.Source == "Platen":
		return "glass"
	case set.Duplex:
		return "feeder · both sides"
	}
	return "feeder"
}

// startScan starts a scan into a new session, or into the one named, and
// answers 202 with the session's ID while the pages come in the background.
func (s *Server) startScan(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	if d.scans == nil {
		scanReply(w, http.StatusServiceUnavailable, noScansText, "bad")
		return
	}
	if err := r.ParseForm(); err != nil {
		scanReply(w, http.StatusBadRequest, "The form could not be read. Reload the page and try again.", "bad")
		return
	}
	req, refused := parseScanForm(r.PostForm)
	if refused != "" {
		scanReply(w, http.StatusBadRequest, refused, "bad")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
	defer cancel()

	// A session that is gone, such as one a scan discarded because it took
	// no page, leaves nothing to scan more into: the scan starts a new one.
	// A copy always starts a new scan of its own.
	var sess *scan.Session
	if !req.copy {
		if id := r.PostForm.Get("session"); id != "" {
			var err error
			sess, err = d.scans.Get(id)
			switch {
			case errors.Is(err, os.ErrNotExist):
				sess = nil
			case err != nil:
				scanReply(w, http.StatusBadRequest, "That is not a scan. Reload the page and try again.", "bad")
				return
			case d.scanRunning(id):
				scanReply(w, http.StatusConflict, scanRunningText, "need")
				return
			case d.scanBusy(id):
				scanReply(w, http.StatusConflict, scanBusyText, "need")
				return
			case sending(sess):
				scanReply(w, http.StatusConflict, scan.ErrSending.Error(), "need")
				return
			}
		}
	}
	if sess != nil && len(sess.PageList()) == 0 {
		// Every page was dropped, so there are no pages before to match.
		// A page takes the resolution the session was opened with, so the
		// scan starts a new session and the empty one goes.
		if err := d.scans.Discard(sess.ID); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("skra: discarding the empty scan %s: %v", sess.ID, err)
		}
		d.forget(sess.ID)
		sess = nil
	}
	if sess != nil {
		if sess.Scanner.URL == "" {
			scanReply(w, http.StatusBadRequest, pdfScanMoreText, "need")
			return
		}
		// A page's size in the PDF comes from the resolution the session
		// was opened with, so the pages of one scan share it.
		if sess.Scanner.URL != req.scanner || sess.Settings.Resolution != req.resolution {
			scanReply(w, http.StatusBadRequest, fmt.Sprintf("Scan more on %s at %d dpi, as the pages before, or save this scan first.",
				sess.Scanner.Name, sess.Settings.Resolution), "need")
			return
		}
	}
	sc, ok := s.knownScanner(ctx, req.scanner)
	if !ok {
		scanReply(w, http.StatusBadRequest, unknownScanner, "bad")
		return
	}
	c, err := s.scannerClient(sc.URL)
	if err != nil {
		scanReply(w, http.StatusBadRequest, "skrá cannot speak to "+sc.Name+": "+err.Error(), "bad")
		return
	}
	caps, err := s.scannerCaps(ctx, c, sc.URL, false)
	if err != nil {
		msg, class := scanErrText(err)
		scanReply(w, http.StatusBadGateway, msg, class)
		return
	}
	set, refused := scanSettingsFor(req, caps)
	if refused != "" {
		scanReply(w, http.StatusBadRequest, refused, "bad")
		return
	}
	created := sess == nil
	if created {
		if sess, err = d.scans.New(sc, set); err != nil {
			scanReply(w, http.StatusInternalServerError, "Could not keep the scan: "+err.Error(), "bad")
			return
		}
	}

	// The job outlives this request: it ends on stop or after scanLimit.
	jctx, jcancel := context.WithTimeout(context.Background(), scanLimit)
	j := &scanJob{session: sess, scanner: sc, started: time.Now(), created: created, cancel: jcancel,
		done: make(chan struct{}), running: true, msg: scanStartingText}
	// The claim of a save, discard or send and this one exclude each other,
	// so no page comes into a session that a save is about to delete or a
	// send has locked. A session that went or was sent in the meantime is
	// checked under the same lock.
	d.scanMu.Lock()
	refuse, msg := 0, ""
	switch old := d.scanJobs[sess.ID]; {
	case old != nil && old.running:
		refuse, msg = http.StatusConflict, scanRunningText
	case old != nil && old.busy:
		refuse, msg = http.StatusConflict, scanBusyText
	case !created && sending(sess):
		refuse, msg = http.StatusConflict, scan.ErrSending.Error()
	case !created:
		if _, err := d.scans.Get(sess.ID); err != nil {
			refuse, msg = http.StatusNotFound, scanGoneText
		}
	}
	if refuse != 0 {
		d.scanMu.Unlock()
		jcancel()
		scanReply(w, refuse, msg, "need")
		return
	}
	j.takeLook(d.scanJobs[sess.ID])
	d.scanJobs[sess.ID] = j
	d.scanMu.Unlock()

	s.record(r, "scan.start", sc.Name, fmt.Sprintf("%s, %s, %d dpi, %s · scan %s",
		sourceWords(set), scanColorWords[set.Color], set.Resolution, req.size.Name, sess.ID), nil)
	want := scan.Wants{Edge: req.size.Name == "Auto", Blank: req.blank == "leave-out", Turn: req.turn}
	if req.turn == "none" {
		want.Turn = ""
	}
	if req.copy {
		want = scan.Wants{} // whole pages: no auto crop, no turning, nothing left out as blank
	}
	go s.runScan(jctx, d, j, c, set, want, s.holdIdle())
	d.refresh()
	scanReply(w, http.StatusAccepted, sess.ID, "")
}

// scanningText is the message while page n of a job is on its way.
func scanningText(set escl.Settings, n int) string {
	if set.Source == "Platen" {
		return "Scanning the glass…"
	}
	return fmt.Sprintf("Scanning page %d of the feeder…", n)
}

// setScan changes what the job says and tells the open Scan pages.
func (s *Server) setScan(d *desk, j *scanJob, msg, class string, running bool) {
	d.scanMu.Lock()
	j.msg, j.class, j.running = msg, class, running
	d.scanMu.Unlock()
	d.refresh()
}

// runScan is the background job: it starts the scan and takes the pages into
// the session one by one, until the scanner has no more, something goes
// wrong, or ctx ends. The pages that came stay in the session whatever ends
// it. release lets go of the idle clock once the job has ended.
func (s *Server) runScan(ctx context.Context, d *desk, j *scanJob, c ScannerClient, set escl.Settings, want scan.Wants, release func()) {
	defer release()
	defer j.cancel()
	n := 0
	job, err := c.Start(ctx, set)
	for err == nil {
		s.setScan(d, j, scanningText(set, n+1), "", true)
		var page io.ReadCloser
		page, err = c.NextPage(ctx, job)
		// Some scanners say the feeder is empty, not that the job has no
		// more pages, once it took its last page.
		if err == io.EOF || (n > 0 && errors.Is(err, escl.ErrFeederEmpty)) {
			err = nil
			break
		} else if err != nil {
			break
		}
		_, err = j.session.AddPageFor(page, want)
		page.Close()
		if err == nil {
			n++
			d.lookAt(j.session)
		}
	}
	// A job that ended early is ended on the scanner too, unless the
	// scanner is away and would only make the stop wait.
	if err != nil && job != "" && !errors.Is(err, escl.ErrAway) {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancelTimeout)
		_ = c.Cancel(cctx, job) // the scan has ended here either way
		cancel()
	}
	// A scan that took nothing into a session it made leaves no session
	// behind: there is nothing to save, and the next start is free to pick
	// another scanner or resolution.
	gone := j.created && n == 0 && len(j.session.PageList()) == 0 && d.scans.Discard(j.session.ID) == nil
	msg, class := scanOutcome(ctx, err, n)
	d.scanMu.Lock()
	j.gone = gone
	j.complete = err == nil && n > 0
	d.scanMu.Unlock()
	s.setScan(d, j, msg, class, false)
	close(j.done)
}

// scanOutcome is the last message of a job that took n pages and ended with
// err, and its class.
func scanOutcome(ctx context.Context, err error, n int) (msg, class string) {
	switch {
	case err == nil && n == 0:
		return scanNoPagesText, "need"
	case err == nil:
		return plural(n, "page", "pages") + " scanned.", ""
	case errors.Is(ctx.Err(), context.Canceled):
		if n == 0 {
			return "Stopped before the first page.", ""
		}
		return "Stopped after " + plural(n, "page", "pages") + ".", ""
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Sprintf(scanTooLongFormat, scanLimit.Minutes()), "need"
	}
	return scanErrText(err)
}

// stopScan ends the session's running scan and waits for it to end, so the
// answer says how it ended.
func (s *Server) stopScan(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	id := r.PathValue("id")
	d.scanMu.Lock()
	j := d.scanJobs[id]
	running := j != nil && j.running
	d.scanMu.Unlock()
	if !running {
		scanReply(w, http.StatusConflict, "No scan is running there.", "need")
		return
	}
	j.cancel()
	select {
	case <-j.done:
	case <-time.After(stopWait):
	}
	s.record(r, "scan.stop", j.scanner.Name, "scan "+id, nil)
	msg, class, _, _ := d.scanState(id)
	scanReply(w, http.StatusOK, msg, class)
}

// --- the pages, saving and unsaved scans ---

// The formats a scan saves in, as scan.Save names them, with their labels
// and file extensions.
var (
	saveFormats = []choice{{Value: "pdf", Label: "PDF"}, {Value: "png", Label: "PNG"}, {Value: "jpeg", Label: "JPEG"}}
	saveExts    = map[string]string{"pdf": "pdf", "png": "png", "jpeg": "jpg"}
)

// scanPageView is what the Scan tab draws itself: the folder scans are saved
// to, with ~ for the home, the format buttons, and the scans that were not
// saved, to continue or discard.
type scanPageView struct {
	Folder  string
	Folders []folderView
	Format  segView
	Unsaved []unsavedView
	// Paperless says Paperless is configured: the save row then has the
	// switch between the folder and Paperless, which Dest is.
	Paperless bool
	Dest      segView
	// Presets says there is a presets file: the page has the preset row.
	Presets bool
	// CopyPresets are the print presets the copy button offers, or the
	// sentence why the file cannot be read.
	CopyPresets        []presetOption
	CopyPresetsProblem string
	// Picker says there is a folder root: the save row offers another folder
	// and the page has its panel.
	Picker bool
	// FindNumbers says Tesseract is there to find numbers on a page.
	FindNumbers bool
	// Searchable says Tesseract is there to read a PDF for searchable text.
	Searchable bool
	// Suggest is the text of the button beside the title, empty without
	// Tesseract to read the page.
	Suggest string
	// PDF says pdftoppm and pdfinfo are there to add PDF files.
	PDF bool
}

// folderView is one scan folder to pick: its name, its path with ~ for the
// home and a closing /, and the path the save sends.
type folderView struct {
	Name, Path, Value string
}

// unsavedView is one scan kept from before: when it began and its pages.
// Waiting says it is on its way to Paperless, and Note why an earlier send
// did not end in Paperless.
type unsavedView struct {
	ID, From, Pages, Note string
	Count                 int
	Waiting               bool
}

// scanPage is the Scan tab's own part. It lists the scans that wait to be
// saved and offers each to continue, which it can because each is then in
// the event stream's scan fragment.
func (s *Server) scanPage(d *desk) *scanPageView {
	upright := s.uprightAvailable()
	v := &scanPageView{
		Format:      segFirst("format", slices.Clone(saveFormats), "pdf"),
		Presets:     d.presets != "",
		Picker:      len(d.roots) > 0,
		FindNumbers: upright,
		Searchable:  upright,
		PDF:         s.pdfAvailable(),
	}
	if upright {
		v.Suggest = "suggest"
		if host := titleAIHost(s.cfg.TitleAI); host != "" {
			v.Suggest = "suggest with " + host
		}
	}
	if v.Presets {
		v.CopyPresets, _, v.CopyPresetsProblem = d.printPresetList()
	}
	if d.paperless != nil {
		v.Paperless = true
		v.Dest = segFirst("dest", []choice{{Value: "folder", Label: "Folder"}, {Value: "paperless", Label: "Paperless"}}, "folder")
	}
	for _, f := range d.folders {
		v.Folders = append(v.Folders, folderView{Name: f.Name, Path: homeShort(f.Path) + "/", Value: folderParam(f.Path)})
	}
	if len(v.Folders) > 0 {
		v.Folder = v.Folders[0].Path
	}
	now := s.now()
	for _, sess := range s.keptScans(d) {
		n := len(sess.PageList())
		u := unsavedView{ID: sess.ID, From: scanFrom(sess.Created, now), Pages: plural(n, "page", "pages"), Count: n}
		if send, ok := sess.Send(); ok {
			switch send.State {
			case scan.Sending, scan.Accepted:
				u.Waiting = true
			case scan.Overdue, scan.Partial:
				u.Note = unfiledText(send, "")
			}
		}
		v.Unsaved = append(v.Unsaved, u)
	}
	return v
}

// keptScans takes the scans with pages that the desk keeps into this
// process's scans, so the scan fragment draws them, and returns them oldest
// first. A page open across an idle exit needs them before it has drawn the
// Scan tab again, so a scan event stream takes them too when it connects. A
// scan with no page from an earlier process, as a crash leaves one, goes
// without a word; one that runs or is held is the page's to adopt, and is
// not returned.
func (s *Server) keptScans(d *desk) []*scan.Session {
	if d.scans == nil {
		return nil
	}
	list, err := d.scans.List()
	if err != nil {
		log.Printf("skra: listing the scans: %v", err)
		return nil
	}
	if d.unresumed.CompareAndSwap(true, false) {
		// A send of this process has a wait of its own, or gets one.
		s.resumeList(d, slices.DeleteFunc(slices.Clone(list), func(sess *scan.Session) bool {
			send, ok := sess.Send()
			return !ok || !send.At.Before(s.born)
		}))
	}
	var out []*scan.Session
	for _, sess := range list {
		n := len(sess.PageList())
		d.scanMu.Lock()
		j := d.scanJobs[sess.ID]
		known, held := j != nil, j != nil && (j.running || j.busy)
		d.scanMu.Unlock()
		switch {
		case held:
			continue
		case n == 0:
			if !known && sess.Created.Before(s.born) {
				if err := d.scans.Discard(sess.ID); err != nil && !errors.Is(err, os.ErrNotExist) {
					log.Printf("skra: discarding the empty scan %s: %v", sess.ID, err)
				}
			}
			continue
		}
		d.adopt(sess)
		out = append(out, sess)
	}
	return out
}

// scanFrom says when a scan began: the time on the day of now, or the day
// and the time before it.
func scanFrom(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format("15:04")
	}
	return t.Format("Mon 2006-01-02 15:04")
}

// homeShort writes a path under the home directory with ~, as the config
// may name it.
func homeShort(p string) string {
	home := os.Getenv("HOME")
	if home == "" || home == "/" {
		return p
	}
	if p == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(p, home+"/"); ok {
		return "~/" + rest
	}
	return p
}

// adopt puts a session the service did not scan into in this process, such
// as one kept from before, among its scans, so the scan fragment draws it.
func (d *desk) adopt(sess *scan.Session) {
	d.scanMu.Lock()
	d.jobOf(sess)
	d.scanMu.Unlock()
	d.lookAt(sess)
}

// jobOf is the session's job, made as an idle one that has ended when the
// service has none. The caller holds d.scanMu.
func (d *desk) jobOf(sess *scan.Session) *scanJob {
	if j := d.scanJobs[sess.ID]; j != nil {
		return j
	}
	done := make(chan struct{})
	close(done)
	j := &scanJob{session: sess, scanner: sess.Scanner, started: sess.Created, cancel: func() {}, done: done}
	// A scan kept from before, whose send did not end in Paperless, says so
	// under its pages again.
	if send, ok := sess.Send(); ok {
		if j.msg = unfiledText(send, ""); j.msg != "" {
			j.class = "need"
		}
	}
	d.scanJobs[sess.ID] = j
	return j
}

// forget drops the service's record of a session that was saved or discarded.
func (d *desk) forget(id string) {
	d.scanMu.Lock()
	delete(d.scanJobs, id)
	d.scanMu.Unlock()
	d.plMu.Lock()
	delete(d.asn, id)
	d.plMu.Unlock()
}

// claim finds the session a request names and holds it for one save,
// discard, turn or drop until release is called. It refuses a session whose
// scan runs, as a discard during a page on its way could leave a session of
// that one page, and one another request holds; a start refuses a held one
// in turn. When it answers false it has answered the request.
func (d *desk) claim(w http.ResponseWriter, id string) (sess *scan.Session, release func(), ok bool) {
	return d.claimFor(w, id, false)
}

// claimSend is claim for a send. While it holds the session, as during the
// upload, a second send is told that the scan is on its way to Paperless.
func (d *desk) claimSend(w http.ResponseWriter, id string) (sess *scan.Session, release func(), ok bool) {
	return d.claimFor(w, id, true)
}

func (d *desk) claimFor(w http.ResponseWriter, id string, send bool) (sess *scan.Session, release func(), ok bool) {
	if sess, ok = d.findScan(w, id); !ok {
		return nil, nil, false
	}
	d.scanMu.Lock()
	j := d.jobOf(sess)
	// The send is tested first, so a second send is told the scan is on its
	// way, not that it is being saved.
	switch {
	case sending(sess) || j.sendHeld:
		d.scanMu.Unlock()
		scanReply(w, http.StatusConflict, scan.ErrSending.Error(), "need")
		return nil, nil, false
	case j.running:
		d.scanMu.Unlock()
		scanReply(w, http.StatusConflict, scanRunningText, "need")
		return nil, nil, false
	case j.busy:
		d.scanMu.Unlock()
		scanReply(w, http.StatusConflict, scanBusyText, "need")
		return nil, nil, false
	}
	j.busy, j.sendHeld = true, send
	d.scanMu.Unlock()
	release = func() {
		d.scanMu.Lock()
		j.busy, j.sendHeld = false, false
		d.scanMu.Unlock()
		// News drawn while the claim held says busy and locks the tools.
		d.refresh()
	}
	// The one that held it before may have saved or discarded it.
	if _, err := d.scans.Get(id); err != nil {
		release()
		d.forget(id)
		scanReply(w, http.StatusNotFound, scanGoneText, "need")
		return nil, nil, false
	}
	return sess, release, true
}

// sending reports whether the scan is on its way to Paperless or accepted
// there, so its pages must not change.
func sending(sess *scan.Session) bool {
	send, ok := sess.Send()
	return ok && (send.State == scan.Sending || send.State == scan.Accepted)
}

// findScan finds the session a request names among those of this desk; one of
// another person is not there, as one that never was. When it answers false it
// has answered the request with 404, or 503 when nothing can be scanned.
func (d *desk) findScan(w http.ResponseWriter, id string) (*scan.Session, bool) {
	if d.scans == nil {
		scanReply(w, http.StatusServiceUnavailable, noScansText, "bad")
		return nil, false
	}
	sess, err := d.scans.Get(id)
	switch {
	case errors.Is(err, os.ErrNotExist):
		scanReply(w, http.StatusNotFound, scanGoneText, "need")
		return nil, false
	case err != nil:
		log.Printf("skra: reading scan %q: %v", id, err)
		scanReply(w, http.StatusNotFound, scanUnreadable, "bad")
		return nil, false
	}
	return sess, true
}

// pageNumber reads the page number of the request, counted from 1, and
// answers 404 when the session has no such page.
func pageNumber(w http.ResponseWriter, r *http.Request, sess *scan.Session) (int, bool) {
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 || n > len(sess.PageList()) {
		scanReply(w, http.StatusNotFound, noPageText, "need")
		return 0, false
	}
	return n, true
}

// pageImage answers the JPEG of a page, for its thumbnail, as OpenPage gives
// it with the page's edits. With raw=1 it gives the straightened, uncropped
// picture, as the crop tool draws on it. The black boxes are painted in every
// time. When f names another file than that of page n, there is no such page.
// A cross-site read is refused by the guard, as this is no page another site
// may open.
func (s *Server) pageImage(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.desk(r).findScan(w, r.PathValue("id"))
	if !ok {
		return
	}
	n, ok := pageNumber(w, r, sess)
	if !ok {
		return
	}
	query := r.URL.Query()
	pages := sess.PageList()
	if n > len(pages) { // dropped since
		scanReply(w, http.StatusNotFound, noPageText, "need")
		return
	}
	p := pages[n-1]
	// The address names the picture it was made for. After a drop another page
	// has the number, and its picture must not stand in for the one asked for.
	if file := query.Get("f"); file != "" && file != p.File {
		scanReply(w, http.StatusNotFound, noPageText, "need")
		return
	}
	if query.Get("raw") == "1" {
		p.Crop = nil
	}
	rc, _, err := sess.OpenPage(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) { // dropped or discarded since
			scanReply(w, http.StatusNotFound, noPageText, "need")
			return
		}
		log.Printf("skra: showing scan %s, page %d: %v", sess.ID, n, err)
		scanReply(w, http.StatusInternalServerError, "Could not show the page. Try again.", "bad")
		return
	}
	defer rc.Close()
	h := w.Header()
	h.Set("Content-Type", "image/jpeg")
	h.Set("Cache-Control", "no-store")
	if rs, ok := rc.(io.ReadSeeker); ok {
		http.ServeContent(w, r, "", time.Time{}, rs)
		return
	}
	_, _ = io.Copy(w, rc)
}

// editPage turns or drops a page with edit and answers done. A failure the
// page number explains, as when another tab dropped the page first, is a
// 404; anything else is logged and answered with failed.
func (s *Server) editPage(w http.ResponseWriter, r *http.Request, edit func(*scan.Session, int) error, done, failed string) {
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
	// The page names the picture it showed: after a drop another page has the
	// number, and a second click on the button must not take that one.
	if file := r.PostFormValue("file"); file != "" && file != sess.PageList()[n-1].File {
		scanReply(w, http.StatusConflict, movedPageText, "need")
		return
	}
	if err := edit(sess, n); err != nil {
		if errors.Is(err, scan.ErrGone) {
			d.forget(sess.ID)
			scanReply(w, http.StatusNotFound, scanGoneText, "need")
			return
		}
		if n > len(sess.PageList()) {
			scanReply(w, http.StatusNotFound, noPageText, "need")
			return
		}
		log.Printf("skra: scan %s, page %d: %v", sess.ID, n, err)
		scanReply(w, http.StatusInternalServerError, failed, "bad")
		return
	}
	d.refresh()
	scanReply(w, http.StatusOK, fmt.Sprintf(done, n), "")
}

// rotatePage turns a page a quarter, by 90 (clockwise) or -90.
func (s *Server) rotatePage(w http.ResponseWriter, r *http.Request) {
	by, err := strconv.Atoi(r.PostFormValue("by"))
	if err != nil || (by != 90 && by != -90) {
		scanReply(w, http.StatusBadRequest, "A page turns by 90 or -90 degrees.", "bad")
		return
	}
	s.editPage(w, r, func(sess *scan.Session, n int) error { return sess.Rotate(n, by) },
		"Turned page %d.", "Could not turn the page. Try again.")
}

// dropPage removes a page from the scan and deletes its file.
func (s *Server) dropPage(w http.ResponseWriter, r *http.Request) {
	s.editPage(w, r, func(sess *scan.Session, n int) error {
		if err := sess.Drop(n); err != nil {
			return err
		}
		s.desk(r).sendChanged(sess)
		return nil
	}, "Dropped page %d.", "Could not drop the page. Try again.")
}

// startPage marks page n as the start of a document, or joins it to the
// document before, by start=true or start=false. The page is named by file.
func (s *Server) startPage(w http.ResponseWriter, r *http.Request) {
	var start bool
	switch r.PostFormValue("start") {
	case "true":
		start = true
	case "false":
		start = false
	default:
		scanReply(w, http.StatusBadRequest, "start is true or false.", "bad")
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
		if start {
			p.Mark = "start"
		} else {
			p.Mark = "join"
		}
		return nil
	})
	if err != nil {
		s.record(r, "scan.mark", sess.Scanner.Name, detail, err)
		s.editFailed(w, d, sess, what, err, "Could not change the start of the document. Try again.")
		return
	}
	s.record(r, "scan.mark", sess.Scanner.Name, detail, nil)
	d.refresh()
	done := "Page %d starts a document."
	if !start {
		done = "Page %d joins the document before."
	}
	scanReply(w, http.StatusOK, fmt.Sprintf(done, n), "")
}

// editFailed answers a failed change of the pages of sess: a page that moved
// or a send on its way is a 409, a discarded scan or a missing page a 404,
// and anything else is logged and answered with failed.
func (s *Server) editFailed(w http.ResponseWriter, d *desk, sess *scan.Session, what string, err error, failed string) {
	switch {
	case errors.Is(err, scan.ErrMoved), errors.Is(err, scan.ErrSending):
		scanReply(w, http.StatusConflict, err.Error(), "need")
	case errors.Is(err, scan.ErrGone):
		d.forget(sess.ID)
		scanReply(w, http.StatusNotFound, scanGoneText, "need")
	default:
		log.Printf("skra: scan %s, %s: %v", sess.ID, what, err)
		scanReply(w, http.StatusInternalServerError, failed, "bad")
	}
}

// mirrorPage flips a page left to right (axis x) or top to bottom (axis y), as
// the page is shown.
func (s *Server) mirrorPage(w http.ResponseWriter, r *http.Request) {
	axis := r.PostFormValue("axis")
	if axis != "x" && axis != "y" {
		scanReply(w, http.StatusBadRequest, "A mirror is x or y.", "bad")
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
	if err := sess.Mirror(n, r.PostFormValue("file"), axis == "x"); err != nil {
		s.record(r, "scan.mirror", sess.Scanner.Name, detail, err)
		s.editFailed(w, d, sess, what, err, "Could not mirror the page. Try again.")
		return
	}
	s.record(r, "scan.mirror", sess.Scanner.Name, detail, nil)
	d.lookAt(sess)
	d.refresh()
	scanReply(w, http.StatusOK, fmt.Sprintf("Mirrored page %d.", n), "")
}

// movedPage names the page of before that moved and where it went in files.
// hint, when it names a page that moved, is the page the strip moved; without
// it the page that travelled farthest is the one, and a tie takes the earlier.
func movedPage(before []scan.Page, files []string, hint int) (from, to int, moved bool) {
	newPos := make(map[string]int, len(files))
	for i, f := range files {
		newPos[f] = i + 1
	}
	if hint >= 1 && hint <= len(before) {
		if pos, ok := newPos[before[hint-1].File]; ok && pos != hint {
			return hint, pos, true
		}
	}
	best := 0
	for i, p := range before {
		pos := newPos[p.File]
		dist := pos - (i + 1)
		if dist < 0 {
			dist = -dist
		}
		if dist > best {
			best, from, to = dist, i+1, pos
		}
	}
	return from, to, best > 0
}

// orderPages puts the pages in the order of the comma-separated files, which
// must name every page once, and says which page moved where.
func (s *Server) orderPages(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	sess, release, ok := d.claim(w, r.PathValue("id"))
	if !ok {
		return
	}
	defer release()
	raw := r.PostFormValue("files")
	var files []string
	if raw != "" {
		files = strings.Split(raw, ",")
	}
	before := sess.PageList()
	if err := sess.Reorder(files); err != nil {
		s.record(r, "scan.order", sess.Scanner.Name, "scan "+sess.ID, err)
		s.editFailed(w, d, sess, "order", err, "Could not move the pages. Try again.")
		return
	}
	hint, _ := strconv.Atoi(r.PostFormValue("n"))
	from, to, moved := movedPage(before, files, hint)
	detail := "scan " + sess.ID
	msg := "No page moved."
	if moved {
		detail = fmt.Sprintf("page %d to %d · scan %s", from, to, sess.ID)
		msg = fmt.Sprintf("Moved page %d to %d.", from, to)
	}
	s.record(r, "scan.order", sess.Scanner.Name, detail, nil)
	d.refresh()
	scanReply(w, http.StatusOK, msg, "")
}

// andMore names the first of count files, and how many follow it.
func andMore(first string, count int) string {
	if count < 2 {
		return first
	}
	return fmt.Sprintf("%s and %d more", first, count-1)
}

// pickFolderText answers a folder path that is not allowed to save to.
const pickFolderText = "Pick one of the folders in the list."

// noOutText says why a scan has nothing to save or send: it has no pages, or
// every page of it is left out.
func noOutText(sess *scan.Session) string {
	if len(sess.PageList()) > 0 {
		return allLeftOutText
	}
	return noPagesText
}

// nameFolder resolves the path a save name request names and opens it the
// same way a save does.
func (s *Server) nameFolder(w http.ResponseWriter, d *desk, raw string) (pickedFolder, string, *os.File, bool) {
	folder, err := d.pickPath(raw)
	if err != nil {
		folderRefused(w, err)
		return pickedFolder{}, "", nil, false
	}
	dir, open, err := d.openPickedFolder(folder)
	if err != nil {
		folderRefused(w, err)
		return pickedFolder{}, "", nil, false
	}
	return folder, dir, open, true
}

// lostPages are the numbers of the pages whose files are in files and that
// neither a save nor a send takes along because they were found blank, and of
// those that only a save leaves out, as they were read as separator sheets.
func lostPages(sess *scan.Session, files []string) (blank, separators []int) {
	saved := make(map[string]bool)
	for _, p := range sess.SavedPages() {
		saved[p.File] = true
	}
	for i, p := range sess.PageList() {
		switch {
		case !slices.Contains(files, p.File) || saved[p.File]:
		case p.Skip && p.Blank:
			blank = append(blank, i+1)
		case p.Splits():
			separators = append(separators, i+1)
		}
	}
	return blank, separators
}

// filesOf are the file names of pages.
func filesOf(pages []scan.Page) []string {
	files := make([]string, 0, len(pages))
	for _, p := range pages {
		files = append(files, p.File)
	}
	return files
}

// expectPages remembers the pages a save would write now, before a save or a
// send waits for the looks. A request that ends while it waits leaves them to
// the next one, which nobody would have told of a page that goes out meanwhile.
func (d *desk) expectPages(sess *scan.Session) {
	files := filesOf(sess.SavedPages())
	d.scanMu.Lock()
	defer d.scanMu.Unlock()
	j := d.jobOf(sess)
	for _, f := range files {
		if !slices.Contains(j.unsaid, f) {
			j.unsaid = append(j.unsaid, f)
		}
	}
}

// lostQuestions says which of the pages that expectPages remembered went out
// of the scan. It is called once the looks are done, so the others go with the
// files and are forgotten. The lost ones stay until a yes. A send takes
// separator sheets along, so it says nothing of them.
func (d *desk) lostQuestions(sess *scan.Session, send bool) []string {
	pages := sess.PageList()
	d.scanMu.Lock()
	j := d.jobOf(sess)
	blank, separators := lostPages(sess, j.unsaid)
	j.unsaid = nil
	for _, n := range slices.Concat(blank, separators) {
		if n <= len(pages) {
			j.unsaid = append(j.unsaid, pages[n-1].File)
		}
	}
	d.scanMu.Unlock()
	var qs []string
	ask := func(ns []int, what string) {
		if len(ns) == 0 {
			return
		}
		was := " was "
		if len(ns) > 1 {
			was = " were "
		}
		qs = append(qs, "P"+pageList(ns)[1:]+was+what+" and would be left out.")
	}
	ask(blank, "found blank")
	if !send {
		sheets := "read as a separator sheet"
		if len(separators) > 1 {
			sheets = "read as separator sheets"
		}
		ask(separators, sheets)
	}
	return qs
}

// asks answers a save or a send with its questions, unless there are none or
// the request confirms them. The header holds a key of what was asked and of
// the pages as they are, and a yes counts only with that key: when another
// question came up in between, or a page has the number of another, the person
// has not seen it, so it is asked.
func (d *desk) asks(w http.ResponseWriter, r *http.Request, sess *scan.Session, qs []string, tail string) bool {
	if len(qs) == 0 {
		return false
	}
	text := strings.Join(qs, " ") + " " + tail
	pages, err := json.Marshal(sess.PageList())
	if err != nil { // a page is read from JSON, so it can be written as such
		log.Printf("skra: the pages of scan %s: %v", sess.ID, err)
	}
	sum := sha256.Sum256(append([]byte(text+"\n"), pages...))
	key := fmt.Sprintf("%x", sum[:8])
	if err == nil && r.PostFormValue("sure") == "yes" && r.PostFormValue("sure_key") == key {
		d.scanMu.Lock()
		d.jobOf(sess).unsaid = nil
		d.scanMu.Unlock()
		return false
	}
	w.Header().Set("X-Skra-Question", key)
	scanReply(w, http.StatusConflict, text, "need")
	return true
}

// leftOutText is what the answer of a save says about the pages it left out
// by itself: those found blank and the separator sheets.
func leftOutText(sess *scan.Session) string {
	blank := 0
	for _, p := range sess.PageList() {
		if p.Skip && p.Blank {
			blank++
		}
	}
	var text string
	for _, c := range []struct {
		n         int
		one, more string
	}{{blank, "blank page", "blank pages"}, {len(sess.OutPages()) - len(sess.SavedPages()), "separator sheet", "separator sheets"}} {
		switch {
		case c.n == 1:
			text += " 1 " + c.one + " was left out."
		case c.n > 1:
			text += fmt.Sprintf(" %d %s were left out.", c.n, c.more)
		}
	}
	return text
}

// saveDocs are the documents a save of sess writes, and the names of their
// files when there are several, as the fields one and split_name ask. The
// separator sheets are in none, but a scan of nothing else is saved as it is.
func saveDocs(sess *scan.Session, f url.Values, now time.Time) (docs [][]scan.Page, names []string, err error) {
	docs = sess.Documents()
	if len(docs) == 0 || f.Get("one") == "true" {
		return [][]scan.Page{sess.SavedPages()}, nil, nil
	}
	if len(docs) > 1 {
		names, err = scan.SplitNames(f.Get("split_name"), f.Get("title"), saveExts[f.Get("format")], docs, now)
	}
	return docs, names, err
}

// saveName answers the path a save would write now, with ~ for the home, so
// the page shows it as the title is typed and before anything is written. It
// is the name scan.Save picks, " (2)" included when the plain one is taken.
func (s *Server) saveName(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	sess, ok := d.findScan(w, r.PathValue("id"))
	if !ok {
		return
	}
	q := r.URL.Query()
	format := q.Get("format")
	if _, ok := saveExts[format]; !ok {
		scanReply(w, http.StatusBadRequest, pickFormatText, "bad")
		return
	}
	folder, dir, open, ok := s.nameFolder(w, d, q.Get("path"))
	if !ok {
		return
	}
	if open != nil {
		defer open.Close()
	}
	docs, names, err := saveDocs(sess, q, s.now())
	if err != nil {
		scanReply(w, http.StatusBadRequest, err.Error(), "bad")
		return
	}
	paths, err := scan.Names(dir, q.Get("title"), format, docs, names, s.now())
	if err != nil {
		scanReply(w, http.StatusBadRequest, noOutText(sess), "need")
		return
	}
	paths = pickedPaths(paths, folder.path)
	scanReply(w, http.StatusOK, andMore(homeShort(paths[0]), len(paths)), "")
}

// saveScan writes the scan into the folder the person picked under its title,
// and then forgets it. A failed save keeps the scan, so it can be saved again,
// and so does one that has a question first.
func (s *Server) saveScan(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	sess, release, ok := d.claim(w, r.PathValue("id"))
	if !ok {
		return
	}
	defer release()
	format := r.PostFormValue("format")
	if _, ok := saveExts[format]; !ok {
		scanReply(w, http.StatusBadRequest, pickFormatText, "bad")
		return
	}
	searchable := format == "pdf" && r.PostFormValue("searchable") == "true"
	if searchable && !s.uprightAvailable() {
		scanReply(w, http.StatusConflict, (&helper.Missing{Program: "tesseract"}).Error(), "need")
		return
	}
	folder, err := d.pickPath(r.PostFormValue("path"))
	if err != nil {
		folderRefused(w, err)
		return
	}
	d.expectPages(sess)
	if !d.waitLook(r.Context(), sess) {
		return
	}
	n := len(sess.SavedPages())
	if n == 0 {
		scanReply(w, http.StatusBadRequest, noOutText(sess), "need")
		return
	}
	if d.asks(w, r, sess, d.lostQuestions(sess, false), "Save it anyway?") {
		return
	}
	left := leftOutText(sess)
	kind := strings.ToUpper(format)
	if searchable {
		kind += " searchable"
	}
	detail := fmt.Sprintf("%s, %s · scan %s", kind, plural(n, "page", "pages"), sess.ID)
	docs, names, err := saveDocs(sess, r.PostForm, s.now())
	if err != nil {
		s.record(r, "scan.save", folder.path, detail, err)
		scanReply(w, http.StatusBadRequest, err.Error(), "bad")
		return
	}
	dir, open, err := d.openSaveFolder(folder)
	if err != nil && folder.inRoot {
		s.record(r, "scan.save", folder.path, detail, err)
		folderRefused(w, err)
		return
	}
	var paths []string
	var unread []int // the pages of the PDF that Tesseract could not read
	if err == nil {
		defer open.Close()
		var words func(scan.Page) ([]scan.Word, error)
		if searchable {
			var done func()
			words, done = s.savedWords(r.Context(), d, sess, n, &unread)
			defer done()
		}
		paths, err = saveScanFiles(sess, dir, r.PostFormValue("title"), format, docs, names, s.now(), words)
	}
	if err != nil {
		shown := pickedError(err, dir, folder.path)
		log.Printf("skra: saving scan %s in %s: %v", sess.ID, folder.path, shown)
		s.record(r, "scan.save", folder.path, detail, shown)
		msg := "Could not save the scan in " + folderParam(folder.path) +
			". Check that the folder exists or can be made and that skrá may write there, then save again."
		if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) {
			msg = "skrá may not write in " + folderParam(folder.path) + "."
		}
		scanReply(w, http.StatusInternalServerError, msg, "bad")
		return
	}
	open.keep()
	paths = pickedPaths(paths, folder.path)
	if err := d.scans.Discard(sess.ID); err != nil {
		log.Printf("skra: forgetting the saved scan %s: %v", sess.ID, err)
	}
	d.forget(sess.ID)
	s.record(r, "scan.save", andMore(paths[0], len(paths)), detail, nil)
	d.refresh()
	scanReply(w, http.StatusOK, "Saved "+andMore(`"`+filepath.Base(paths[0])+`"`, len(paths))+
		" in "+folderParam(folder.path)+"."+left+unreadText(unread), "")
}

// printScan prints the pages of a scan that go out as one PDF on a queue,
// with the fields of the print row or a print preset. The page prints a copy
// with copy=true, and that scan is discarded once CUPS has the job. Any other
// scan stays until it is saved or discarded, a copy whose print failed too.
func (s *Server) printScan(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	sess, release, ok := d.claim(w, r.PathValue("id"))
	if !ok {
		return
	}
	defer release()
	r.Body = http.MaxBytesReader(w, r.Body, presetFormLimit)
	if err := r.ParseForm(); err != nil {
		scanReply(w, http.StatusBadRequest, "That form is too big or not readable.", "bad")
		return
	}
	before := sess.OutPages()
	if !d.waitLook(r.Context(), sess) {
		return
	}
	if len(sess.OutPages()) == 0 {
		scanReply(w, http.StatusBadRequest, noOutText(sess), "need")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), printTimeout)
	defer cancel()

	form := r.PostForm
	isCopy := form.Get("copy") == "true"
	var (
		p     cups.Printer
		all   []cups.Printer
		notes []string
	)
	if preset := strings.TrimSpace(form.Get("preset")); preset != "" {
		fallback := strings.TrimSpace(form.Get("printer"))
		if fallback == "" {
			if def, err := s.deps.CUPS.Default(ctx); err == nil {
				fallback = def
			}
		}
		ans, target, have, queues, ref := s.printPresetAt(ctx, d, []string{preset}, fallback)
		if ref != nil {
			class := "need"
			if ref.Status >= 500 {
				class = "bad"
			}
			scanReply(w, ref.Status, ref.Text, class)
			return
		}
		// On another printer than the preset's the labels it is for would be
		// missing, and a copy would be gone after it.
		if ans.Gone != "" {
			scanReply(w, http.StatusNotFound, fmt.Sprintf("%s names the printer %q, which is not here. Nothing was printed. Pick another preset or printer.", preset, ans.Gone), "need")
			return
		}
		notes = ans.Notes
		form = printFieldsOf(ans)
		all = queues
		if have {
			p = target
		} else if fallback != "" {
			if p, all, ok = s.resolveName(ctx, w, fallback); !ok {
				return
			}
		} else {
			scanReply(w, http.StatusBadRequest, noPrinterText, "bad")
			return
		}
	} else {
		name := strings.TrimSpace(form.Get("printer"))
		if name == "" {
			def, err := s.deps.CUPS.Default(ctx)
			if err != nil {
				queueFailed(w, "", err)
				return
			}
			name = def
		}
		if name == "" {
			scanReply(w, http.StatusBadRequest, noPrinterText, "bad")
			return
		}
		if p, all, ok = s.resolveName(ctx, w, name); !ok {
			return
		}
	}
	qo := s.queueOptions(ctx, p.Name)
	opts, problem := printJobOptions(form, p, qo)
	if problem != "" {
		scanReply(w, http.StatusBadRequest, problem, "bad")
		return
	}

	name := scan.FileName(r.PostForm.Get("title"), s.now(), "pdf")
	f, _, err := sess.SendPDF()
	if err != nil {
		log.Printf("skra: building the PDF of scan %s: %v", sess.ID, err)
		s.record(r, "scan.print", p.Name, "scan "+sess.ID, err)
		scanReply(w, http.StatusInternalServerError, "Could not make the PDF of the scan. Try again.", "bad")
		return
	}
	defer f.Close()
	id, err := s.deps.CUPS.Print(ctx, p.Name, name, "application/pdf", opts, f)
	if err == nil && id > 0 {
		s.ownJob(r, id)
	}
	s.record(r, "scan.print", p.Name, fmt.Sprintf("scan %s as job %d", sess.ID, id), err)
	s.hub.Refresh()
	// The scan stays, so a page found blank meanwhile needs no question, but it
	// is said. The preset's notes follow the answer too.
	if blank, _ := lostPages(sess, filesOf(before)); len(blank) > 0 {
		notes = append(notes, "Left out as blank: "+pageList(blank)+".")
	}
	tail := ""
	if len(notes) > 0 {
		tail = " " + strings.Join(notes, " ")
	}
	if err != nil {
		scanReply(w, http.StatusBadGateway, err.Error()+tail, "bad")
		return
	}
	msg := sentJobText(name, shortOf(all, p.Name), id) + tail
	if isCopy && id > 0 {
		if derr := d.scans.Discard(sess.ID); derr != nil && !errors.Is(derr, os.ErrNotExist) {
			log.Printf("skra: discarding the printed copy %s: %v", sess.ID, derr)
		} else {
			d.forget(sess.ID)
		}
		d.refresh()
	}
	scanReply(w, http.StatusOK, msg, "")
}

// discardScan deletes the scan and its pages.
func (s *Server) discardScan(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	sess, release, ok := d.claim(w, r.PathValue("id"))
	if !ok {
		return
	}
	defer release()
	n := len(sess.PageList())
	if err := d.scans.Discard(sess.ID); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			d.forget(sess.ID)
			scanReply(w, http.StatusNotFound, scanGoneText, "need")
			return
		}
		log.Printf("skra: discarding scan %s: %v", sess.ID, err)
		scanReply(w, http.StatusInternalServerError, "Could not discard the scan. Try again.", "bad")
		return
	}
	d.forget(sess.ID)
	s.record(r, "scan.discard", sess.Scanner.Name, plural(n, "page", "pages")+" · scan "+sess.ID, nil)
	d.refresh()
	scanReply(w, http.StatusOK, "Discarded the scan and its "+plural(n, "page", "pages")+".", "")
}
