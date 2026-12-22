// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/store"
)

// maxUpload is the largest file that can be printed from the page. A variable
// so a test against the harness can lower it.
var maxUpload int64 = 200 << 20

// formOverhead is what the multipart framing and the small form fields may add
// to a body of maxUpload bytes.
const formOverhead = 64 << 10

const (
	// actionTimeout bounds a job action; printTimeout bounds an upload, which
	// runs at the speed of the browser's disk and CUPS's spooler.
	actionTimeout = 30 * time.Second
	printTimeout  = 10 * time.Minute

	// sniffLen is how much of a file http.DetectContentType looks at.
	sniffLen = 512
	// maxField caps a small form field.
	maxField = 1 << 10
)

const (
	tooLargeText   = "Files up to 200 MB can be printed from here."
	badFormatText  = "Only PDF, JPEG, PNG and plain text can be printed from here."
	emptyFileText  = "The file is empty."
	notUploadText  = "That was not a file upload. Reload the page and try again."
	fieldOrderText = "The form came in the wrong order. Reload the page and try again."
	noPrinterText  = "Choose the printer to print on."
	stoppedText    = "The upload stopped before the end. Send the file again."
)

// errTooLarge is what the counting reader returns once a file passes maxUpload.
var errTooLarge = errors.New("file too large")

// A job action is the CUPS call, the event it logs and the verb of the
// footer message.
var jobActions = map[string]struct {
	event, verb string
	do          func(CUPS, context.Context, int) error
}{
	"hold":    {"job.hold", "Held", CUPS.Hold},
	"release": {"job.release", "Released", CUPS.Release},
	"cancel":  {"job.cancel", "Canceled", CUPS.Cancel},
	"restart": {"job.restart", "Reprinting", CUPS.Restart},
}

func (s *Server) actionRoutes(mux *http.ServeMux) {
	for name := range jobActions {
		mux.HandleFunc("POST /jobs/{id}/"+name, s.jobAction(name))
	}
	mux.HandleFunc("POST /jobs/{id}/move", s.moveJob)
	mux.HandleFunc("POST /print", s.printFile)
	mux.HandleFunc("POST /printers/{name}/testpage", s.testPage)
}

// reply answers with a short text that core.js shows in the footer.
func reply(w http.ResponseWriter, status int, msg string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	io.WriteString(w, msg)
}

// record logs an action under the name of the person who asked for it.
func (s *Server) record(r *http.Request, action, target, detail string, err error) {
	s.recordAs(r.Context(), s.person(r), action, target, detail, err)
}

// recordAs logs an action of p. A failure to log is reported on stderr and
// never turned into a failed action.
func (s *Server) recordAs(ctx context.Context, p Person, action, target, detail string, err error) {
	if s.deps.Store == nil {
		return
	}
	if err != nil {
		// The reason joins what the action was about; it does not replace it.
		if detail == "" {
			detail = err.Error()
		} else {
			detail += ": " + err.Error()
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	e := store.Event{Actor: p.Name, Action: action, Target: target, Detail: detail, OK: err == nil}
	if lerr := s.deps.Store.Log(ctx, e); lerr != nil {
		log.Printf("skra: %v", lerr)
	}
}

// ownJob notes that the person of the request sent job id. A failure to note it
// is reported on stderr, as the job is printed either way. The note of the
// number then stays as it was: none, so the job is nobody's, or, when CUPS
// started its numbers over, the one of whoever sent the earlier job of that
// number, who then counts as the owner of this one too.
func (s *Server) ownJob(r *http.Request, id int) {
	if s.deps.Store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	if err := s.deps.Store.OwnJob(ctx, id, s.person(r).Name); err != nil {
		log.Printf("skra: %v", err)
	}
}

// known is the last good data of a poll, for names. It does not wait for a
// poll that is running.
func (s *Server) known() Snapshot {
	s.goodMu.RLock()
	defer s.goodMu.RUnlock()
	return s.good
}

// jobName is the name the last poll saw for the job, or "job N".
func (s *Server) jobName(id int) string {
	snap := s.known()
	for _, list := range [][]cups.Job{snap.Active, snap.Done} {
		for _, j := range list {
			if j.ID == id && j.Name != "" {
				return j.Name
			}
		}
	}
	return fmt.Sprintf("job %d", id)
}

// shortPrinter is the short name the overview uses for a queue, or the queue
// name itself when the last poll did not see it.
func (s *Server) shortPrinter(name string) string {
	return shortOf(s.known().Printers, name)
}

// shortOf is the short name of a queue among printers, or the queue name
// itself when they do not have it. Handlers that have just read the queues
// from CUPS use it, so they name a queue by what CUPS has now and not by the
// last poll.
func shortOf(printers []cups.Printer, name string) string {
	if short, ok := shortNames(printers)[name]; ok {
		return short
	}
	return name
}

func quoted(name string) string { return `"` + name + `"` }

// jobID reads the {id} of the route. It answers 400 itself when there is none.
func jobID(w http.ResponseWriter, r *http.Request) (int, bool) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id <= 0 {
		reply(w, http.StatusBadRequest, "That is not a job number.")
		return 0, false
	}
	return id, true
}

func (s *Server) jobAction(name string) http.HandlerFunc {
	a := jobActions[name]
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := jobID(w, r)
		if !ok {
			return
		}
		jobName := s.jobName(id)
		ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
		defer cancel()
		err := a.do(s.deps.CUPS, ctx, id)
		s.record(r, a.event, fmt.Sprintf("job %d", id), jobName, err)
		s.hub.Refresh()
		if err != nil {
			reply(w, http.StatusBadGateway, err.Error())
			return
		}
		reply(w, http.StatusOK, fmt.Sprintf("%s %s.", a.verb, quoted(jobName)))
	}
}

func (s *Server) moveJob(w http.ResponseWriter, r *http.Request) {
	id, ok := jobID(w, r)
	if !ok {
		return
	}
	to := strings.TrimSpace(r.PostFormValue("to"))
	if to == "" {
		reply(w, http.StatusBadRequest, "Choose the printer to move the job to.")
		return
	}
	jobName := s.jobName(id)
	ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
	defer cancel()
	err := s.deps.CUPS.Move(ctx, id, to)
	s.record(r, "job.move", fmt.Sprintf("job %d", id), "to "+to, err)
	s.hub.Refresh()
	if err != nil {
		reply(w, http.StatusBadGateway, err.Error())
		return
	}
	reply(w, http.StatusOK, fmt.Sprintf("Moved %s to %s.", quoted(jobName), s.shortPrinter(to)))
}

func (s *Server) testPage(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
	defer cancel()
	p, all, ok := s.resolve(ctx, w, r)
	if !ok {
		return
	}
	printer := p.Name
	hold, _ := strconv.ParseBool(r.PostFormValue("hold"))
	id, err := s.deps.CUPS.PrintTestPage(ctx, printer, hold)
	if err == nil {
		s.ownJob(r, id)
	}
	s.record(r, "print.testpage", printer, fmt.Sprintf("job %d", id), err)
	s.hub.Refresh()
	if err != nil {
		reply(w, http.StatusBadGateway, err.Error())
		return
	}
	reply(w, http.StatusOK, fmt.Sprintf("Test page sent to %s as job %d.", shortOf(all, printer), id))
}

// --- printing a file ---

const (
	minCopies, maxCopies = 1, 99
	copiesText           = "Copies are 1 to 99."
	qualityText          = "That quality is not one this printer offers."
	paperText            = "That paper is not one this printer offers."
)

// optionValue is what a sides or color option may look like: an IPP keyword.
var optionValue = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// capReader fails once more than max bytes have passed through it, so a file
// without a declared length still stops at the limit. It keeps the first
// error that the reader under it returned (other than the end of the file), so
// the caller can tell a body that broke off from a CUPS that failed.
type capReader struct {
	r    io.Reader
	n    int64
	max  int64
	over bool
	err  error
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.over {
		return 0, errTooLarge
	}
	n, err := c.r.Read(p)
	if err != nil && err != io.EOF && c.err == nil {
		c.err = err
	}
	c.n += int64(n)
	if c.n > c.max {
		c.over = true
		return 0, errTooLarge
	}
	return n, err
}

func isTooLarge(err error) bool {
	var mb *http.MaxBytesError
	return errors.Is(err, errTooLarge) || errors.As(err, &mb)
}

// drain reads what is left of the body, within the body limit, so the browser
// receives the answer instead of a reset connection.
func drain(r *http.Request) { io.Copy(io.Discard, r.Body) }

// drainFirst drains the body of r before the answer is written.
type drainFirst struct {
	http.ResponseWriter
	r *http.Request
}

func (d *drainFirst) WriteHeader(code int) {
	drain(d.r)
	d.ResponseWriter.WriteHeader(code)
}

// sniffFormat maps the first bytes of a file to a document format CUPS
// prints, or "" when it is none of them. The file name plays no part.
func sniffFormat(head []byte) string {
	switch ct := http.DetectContentType(head); ct {
	case "application/pdf", "image/jpeg", "image/png":
		return ct
	case "text/plain; charset=utf-8":
		return "text/plain"
	}
	return ""
}

// printFile streams an upload to CUPS. The form fields come first and the file
// last, so the file never has to be held: the handler reads the multipart body
// part by part and hands the file part to CUPS as it arrives.
func (s *Server) printFile(w http.ResponseWriter, r *http.Request) {
	// The tolerance: formOverhead (64 KiB) above maxUpload is let through here
	// for the form framing. A file that is a little over 200 MB is stopped by
	// the counter below instead, after CUPS has been called and aborted.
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
	var (
		printer string
		sawName bool // the printer field came, even if it came empty
		opts    cups.JobOptions
	)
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
		field := part.FormName()
		if field == "file" {
			s.printPart(w, r, part, printer, sawName, opts)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(part, maxField))
		if err != nil || len(raw) >= maxField {
			drain(r)
			reply(w, http.StatusBadRequest, notUploadText)
			return
		}
		val := strings.TrimSpace(string(raw))
		switch field {
		case "printer":
			printer, sawName = val, true
		case "sides", "color":
			if val != "" && !optionValue.MatchString(val) {
				drain(r)
				reply(w, http.StatusBadRequest, "That print option is not valid.")
				return
			}
			if field == "sides" {
				opts.Sides = val
			} else {
				opts.Color = val
			}
		case "copies", "quality":
			n, err := strconv.Atoi(val)
			switch {
			case val == "": // not sent: the queue's own default applies
			case field == "copies" && (err != nil || n < minCopies || n > maxCopies):
				drain(r)
				reply(w, http.StatusBadRequest, copiesText)
				return
			case field == "quality" && (err != nil || n < 1):
				drain(r)
				reply(w, http.StatusBadRequest, qualityText)
				return
			case field == "copies":
				opts.Copies = n
			default:
				opts.Quality = n
			}
		case "paper":
			opts.Media = val
		case "hold":
			opts.Hold, _ = strconv.ParseBool(val)
		}
	}
}

func (s *Server) printPart(w http.ResponseWriter, r *http.Request, part *multipart.Part, printer string, sawName bool, opts cups.JobOptions) {
	name := part.FileName()
	if printer == "" {
		drain(r)
		if sawName {
			reply(w, http.StatusBadRequest, noPrinterText)
		} else {
			reply(w, http.StatusBadRequest, fieldOrderText)
		}
		return
	}
	if name == "" {
		name = "document"
	}
	counted := &capReader{r: part, max: maxUpload}
	// A reader of exactly sniffLen bytes buffers no more than it sniffs, and
	// is the same reader that goes on to CUPS.
	br := bufio.NewReaderSize(counted, sniffLen)
	head, err := br.Peek(sniffLen)
	switch {
	case isTooLarge(err):
		drain(r)
		reply(w, http.StatusRequestEntityTooLarge, tooLargeText)
		return
	case err != nil && err != io.EOF:
		drain(r)
		reply(w, http.StatusBadRequest, "The file could not be read. Try again.")
		return
	case len(head) == 0:
		drain(r)
		reply(w, http.StatusBadRequest, emptyFileText)
		return
	}
	format := sniffFormat(head)
	if format == "" {
		drain(r)
		reply(w, http.StatusUnsupportedMediaType, badFormatText)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), printTimeout)
	defer cancel()
	// The printer is found like the queue of every per-queue route, and
	// named as CUPS knows it. The rest of the body is read first, so the
	// browser gets the answer and not a reset connection.
	p, all, ok := s.resolveName(ctx, &drainFirst{ResponseWriter: w, r: r}, printer)
	if !ok {
		return
	}
	printer = p.Name
	// What the queue lists is the only list there is: a value it does not
	// list is refused, and a queue that lists none takes none.
	if opts.Media != "" && !slices.Contains(p.MediaSupported, opts.Media) {
		reply(&drainFirst{ResponseWriter: w, r: r}, http.StatusBadRequest, paperText)
		return
	}
	if opts.Quality != 0 && !slices.Contains(p.QualitySupported, opts.Quality) {
		reply(&drainFirst{ResponseWriter: w, r: r}, http.StatusBadRequest, qualityText)
		return
	}
	id, err := s.deps.CUPS.Print(ctx, printer, name, format, opts, br)
	if err == nil {
		s.ownJob(r, id)
	}
	tooLarge := counted.over || isTooLarge(err)
	if tooLarge {
		err = errors.New(tooLargeText)
	} else if err != nil && ((counted.err != nil && !isTooLarge(counted.err)) || r.Context().Err() != nil) {
		// The browser left, or the body broke off. CUPS did not fail; it was
		// handed a file that ended early, and its complaint says nothing.
		err = errors.New(stoppedText)
	}
	s.record(r, "print.file", printer, fmt.Sprintf("%s as job %d", quoted(name), id), err)
	s.hub.Refresh()
	switch {
	case tooLarge:
		reply(w, http.StatusRequestEntityTooLarge, tooLargeText)
	case err != nil:
		// CUPS may have refused before it read the whole document; the rest
		// of the upload is read first, as for every other refusal.
		drain(r)
		reply(w, http.StatusBadGateway, err.Error())
	default:
		reply(w, http.StatusOK, fmt.Sprintf("Sent %s to %s as job %d.", quoted(name), shortOf(all, printer), id))
	}
}
