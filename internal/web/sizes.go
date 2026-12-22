// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/presets"
)

// The paper sizes a person adds to a queue stand in the queue's PPD, so CUPS
// lists them like the sizes of the printer. A change reads the PPD, adds or
// removes the size and writes the PPD back as a whole.

// maxSizeName is the longest name of an own size, in characters, and
// maxSizeBytes the most bytes that a PPD takes as a label.
const (
	maxSizeName  = 40
	maxSizeBytes = 80
)

// plainMargin is the white edge in millimeters of a size that is not
// borderless, for a printer whose PPD does not say which edge it needs.
const plainMargin = 6

const (
	noPPDText    = "This queue has no PPD, and CUPS keeps paper sizes there, so it takes none of your own."
	noLimitsText = "The driver of this queue does not say which paper sizes the printer takes, so it takes none of your own."
)

func (s *Server) sizeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /printers/{name}/sizes/add", s.addSize)
	mux.HandleFunc("POST /printers/{name}/sizes/remove", s.removeSize)
}

// --- one change of a queue at a time ---

// resolveLocked is resolve for a change that must not run beside another one
// of the same queue: two changes of a PPD would each write back what they read,
// and a write that comes after a delete would make the queue again. The queue is
// read again once its turn has come, as the change before it may have altered
// or deleted it. unlock is never nil.
func (s *Server) resolveLocked(ctx context.Context, w http.ResponseWriter, r *http.Request) (p cups.Printer, all []cups.Printer, unlock func(), ok bool) {
	unlock = func() {}
	if p, all, ok = s.resolve(ctx, w, r); !ok {
		return p, all, unlock, false
	}
	s.turnsMu.Lock()
	turn := s.turns[p.Name]
	if turn == nil {
		turn = make(chan struct{}, 1)
		s.turns[p.Name] = turn
	}
	s.turnsMu.Unlock()
	select {
	case turn <- struct{}{}:
	case <-ctx.Done():
		reply(w, http.StatusServiceUnavailable, "Another change of "+shortOf(all, p.Name)+" is still running. Try again in a moment.")
		return p, all, unlock, false
	}
	unlock = func() { <-turn }
	p, all, ok = s.resolveName(ctx, w, p.Name)
	return p, all, unlock, ok
}

// --- the part of the settings panel ---

type sizeRow struct{ Key, Name, Text string }

type sizesView struct {
	Queue      string
	List       []sizeRow
	Why        string // why no size can be added; empty when one can
	Limits     string
	Borderless segView
}

func sizesFor(queue string, ppd []byte, err error) sizesView {
	v := sizesView{Queue: queue}
	if err != nil {
		v.Why = "CUPS did not give the PPD of this queue, where your paper sizes are. Close the settings and open them again."
		return v
	}
	for _, own := range cups.OwnSizes(ppd) {
		v.List = append(v.List, sizeRow{Key: cups.OwnKey(own), Name: sizeName(own), Text: sizeText(own)})
	}
	if ppd == nil {
		v.Why = noPPDText
		return v
	}
	limits, err := cups.SizeLimits(ppd)
	if err != nil {
		v.Why = noLimitsText
		return v
	}
	v.Limits = limitsText(limits)
	v.Borderless = segOf("borderless", []string{"no", "yes"}, ident, "no")
	return v
}

func formatMM(v float64) string { return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) }

// sizeText is an own size in words, as in "99 × 210 mm, borderless".
func sizeText(s cups.Size) string {
	text := formatMM(s.Width) + " × " + formatMM(s.Height) + " mm"
	if s.Margin == 0 {
		text += ", borderless"
	}
	return text
}

// sizeName is the name a person gave, or the size when the PPD lost it.
func sizeName(s cups.Size) string {
	if s.Name == "" {
		return sizeText(s)
	}
	return s.Name
}

// limitsText names the limits in tenths of a millimeter, rounded so that a
// size at the edge of what the text says is one the printer takes.
func limitsText(l cups.Limits) string {
	const slack = 1e-6
	up := func(v float64) string { return formatMM(math.Ceil(v*10-slack) / 10) }
	down := func(v float64) string { return formatMM(math.Floor(v*10+slack) / 10) }
	return fmt.Sprintf("%s to %s mm wide and %s to %s mm high",
		up(l.MinWidth), down(l.MaxWidth), up(l.MinHeight), down(l.MaxHeight))
}

// ownPaperLabel is mediaLabel for a queue with own sizes, which it calls by the
// name the person gave.
func ownPaperLabel(qo cups.QueueOptions) func(string) string {
	return func(m string) string {
		if own, ok := qo.OwnFor(m); ok && own.Name != "" {
			return own.Name + " · " + strings.Replace(m[strings.LastIndexByte(m, '_')+1:], "x", " × ", 1)
		}
		return mediaLabel(m)
	}
}

// --- adding one ---

var sizeNumber = regexp.MustCompile(`^\d{1,4}([.,]\d{1,3})?$`)

// readMM reads a length a person typed, in tenths of a millimeter. A comma is
// a decimal point.
func readMM(text string) (float64, bool) {
	text = strings.TrimSpace(text)
	if !sizeNumber.MatchString(text) {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.Replace(text, ",", ".", 1), 64)
	return math.Round(v*10) / 10, err == nil
}

// readSize reads the form of a new size and checks what needs no PPD.
func readSize(r *http.Request) (cups.Size, *refusal) {
	bad := func(msg string) (cups.Size, *refusal) {
		return cups.Size{}, &refusal{http.StatusBadRequest, msg}
	}
	if err := r.ParseForm(); err != nil {
		return bad("The form could not be read. Reload the page and try again.")
	}
	raw := r.PostForm.Get("name")
	// Format characters are invisible or turn the text around them, so two
	// names could look alike.
	if !utf8.ValidString(raw) || strings.ContainsFunc(raw, func(c rune) bool { return unicode.IsControl(c) || unicode.Is(unicode.Cf, c) }) {
		return bad("The name has characters that cannot be shown. Type it again.")
	}
	size := cups.Size{Name: strings.Join(strings.Fields(raw), " ")}
	switch {
	case size.Name == "":
		return bad("Give the size a name first.")
	case utf8.RuneCountInString(size.Name) > maxSizeName:
		return bad(fmt.Sprintf("The name can have up to %d characters.", maxSizeName))
	case len(size.Name) > maxSizeBytes:
		return bad("The name is too long for a PPD. Pick a shorter one.")
	}
	var ok bool
	if size.Width, ok = readMM(r.PostForm.Get("width")); !ok {
		return bad("Write the width in millimeters, like 99 or 99.5.")
	}
	if size.Height, ok = readMM(r.PostForm.Get("height")); !ok {
		return bad("Write the height in millimeters, like 210 or 210.5.")
	}
	switch r.PostForm.Get("borderless") {
	case "yes":
	case "", "no":
		size.Margin = plainMargin
	default:
		return bad("Pick borderless yes or no.")
	}
	return size, nil
}

// checkSize compares a new size with what the queue has and gives it the edge
// the printer needs.
func checkSize(p cups.Printer, short string, ppd []byte, size cups.Size) (cups.Size, *refusal) {
	conflict := func(msg string) (cups.Size, *refusal) { return size, &refusal{http.StatusConflict, msg} }
	if ppd == nil {
		return conflict(noPPDText)
	}
	limits, err := cups.SizeLimits(ppd)
	if err != nil {
		return conflict(noLimitsText)
	}
	const slack = 1e-6
	if size.Width < limits.MinWidth-slack || size.Width > limits.MaxWidth+slack ||
		size.Height < limits.MinHeight-slack || size.Height > limits.MaxHeight+slack {
		return size, &refusal{http.StatusBadRequest, short + " takes paper from " + limitsText(limits) + "."}
	}
	if size.Margin > 0 && limits.Margin > 0 {
		size.Margin = limits.Margin
	}
	if have, ok := cups.SameSize(ppd, size); ok {
		return conflict(short + " has a paper of that size already: " + have + ".")
	}
	// Two papers with one name could not be told apart in the print row.
	qo := cups.ReadOptions(ppd)
	taken := []string{"printer's default"}
	for _, own := range qo.Own {
		taken = append(taken, sizeName(own))
	}
	for _, m := range offeredMedia(p) {
		if _, own := qo.OwnFor(m); !own {
			label, _, _ := strings.Cut(mediaLabel(m), " · ")
			taken = append(taken, words("paper", m), label)
		}
	}
	for _, name := range taken {
		if strings.EqualFold(name, size.Name) {
			return conflict(short + " has a paper named " + name + " already. Pick another name.")
		}
	}
	return size, nil
}

// changeContext is the time a change of a PPD has. It outlives the page that
// asked: a browser that goes away must not stop a change half way.
func changeContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), actionTimeout)
}

// checkJobs refuses a change of the PPD that would harm a job. CUPS starts the
// job that is printing again from its first page when the queue gets a new PPD.
// When a size goes, a job that is not done may ask for it, so there none may be
// left. An error means that nobody knows, and then nothing may change either.
func (s *Server) checkJobs(ctx context.Context, p cups.Printer, short string, sizeGoes bool) (*refusal, error) {
	jobs, err := s.deps.CUPS.Jobs(ctx, "not-completed", 0)
	if err != nil {
		return nil, fmt.Errorf("skrá could not see whether %s is printing, so its paper sizes stay as they are. Try again in a moment. %w", short, err)
	}
	conflict := func(msg string) (*refusal, error) { return &refusal{http.StatusConflict, msg}, nil }
	if n := countOn(jobs, p.Name); sizeGoes && n == 1 {
		return conflict(short + " has 1 job that is not done, and it may need this paper size. Let it print or cancel it, then remove the size.")
	} else if sizeGoes && n > 1 {
		return conflict(fmt.Sprintf("%s has %d jobs that are not done, and they may need this paper size. Let them print or cancel them, then remove the size.", short, n))
	}
	// CUPS lists a job for a class under the class, so only the state of the
	// queue tells that it prints one. One that still waits for a class is not
	// counted above (docs/known-limits.md).
	if p.State == 4 || slices.ContainsFunc(jobs, func(j cups.Job) bool { return j.Printer == p.Name && j.State == 5 }) {
		return conflict(short + " is printing, and CUPS would start that job again from its first page. Wait until it is done, then change the paper sizes.")
	}
	return nil, nil
}

// writePPD sends a changed PPD, unless a job stands against it. The jobs are
// read right before the write, as one can begin at any time; CUPS has no way to
// make the two one step. Whatever CUPS answered, the queue may have changed, so
// what was read of it before is forgotten.
func (s *Server) writePPD(ctx context.Context, p cups.Printer, short string, ppd []byte, sizeGoes bool) (*refusal, error) {
	if ref, err := s.checkJobs(ctx, p, short, sizeGoes); ref != nil || err != nil {
		return ref, err
	}
	err := s.deps.CUPS.SetPPD(ctx, p.Name, ppd)
	s.invalidateQueueOptions(p.Name)
	return nil, err
}

func (s *Server) addSize(w http.ResponseWriter, r *http.Request) {
	size, ref := readSize(r)
	if ref != nil {
		reply(w, ref.status, ref.msg)
		return
	}
	ctx, cancel := changeContext(r)
	defer cancel()
	p, all, unlock, ok := s.resolveLocked(ctx, w, r)
	defer unlock()
	if !ok {
		return
	}
	name, short := p.Name, shortOf(all, p.Name)
	what := quoted(size.Name) + " (" + sizeText(size) + ")"
	ppd, err := s.deps.CUPS.PPD(ctx, name)
	if err == nil {
		if size, ref = checkSize(p, short, ppd, size); ref != nil {
			reply(w, ref.status, ref.msg)
			return
		}
		if ppd, err = cups.AddSize(ppd, size); err == nil {
			if ref, err = s.writePPD(ctx, p, short, ppd, false); ref != nil {
				reply(w, ref.status, ref.msg)
				return
			}
		}
	}
	s.record(r, "printer.addsize", name, what, err)
	s.hub.Refresh()
	if err != nil {
		reply(w, http.StatusBadGateway, err.Error())
		return
	}
	reply(w, http.StatusOK, "Added the paper size "+what+" to "+short+".")
}

// --- removing one ---

func (s *Server) removeSize(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		reply(w, http.StatusBadRequest, "The form could not be read. Reload the page and try again.")
		return
	}
	key := r.PostForm.Get("size")
	ctx, cancel := changeContext(r)
	defer cancel()
	p, all, unlock, ok := s.resolveLocked(ctx, w, r)
	defer unlock()
	if !ok {
		return
	}
	name, short := p.Name, shortOf(all, p.Name)
	fail := func(what string, err error) {
		s.record(r, "printer.removesize", name, what, err)
		s.hub.Refresh()
		reply(w, http.StatusBadGateway, err.Error())
	}
	ppd, err := s.deps.CUPS.PPD(ctx, name)
	if err != nil {
		fail("", err)
		return
	}
	had := cups.ReadOptions(ppd)
	i := slices.IndexFunc(had.Own, func(own cups.Size) bool { return cups.OwnKey(own) == key })
	if i < 0 {
		reply(w, http.StatusNotFound, short+" does not have that paper size any more. Open the settings again to see what it has.")
		return
	}
	size := had.Own[i]
	what := quoted(sizeName(size)) + " (" + sizeText(size) + ")"

	// CUPS would keep a default paper that is gone, and every job that names
	// none would ask for it.
	inUse := quoted(sizeName(size)) + " is the default paper of " + short + ". Choose another default paper first."
	if own, ok := had.OwnFor(p.MediaDefault); ok && cups.OwnKey(own) == key {
		reply(w, http.StatusConflict, inUse)
		return
	}
	without, err := cups.RemoveSize(ppd, size)
	if err != nil { // the PPD itself names it as the default
		reply(w, http.StatusConflict, inUse)
		return
	}
	ref, err := s.writePPD(ctx, p, short, without, true)
	if ref != nil {
		reply(w, ref.status, ref.msg)
		return
	}
	if err != nil {
		fail(what, err)
		return
	}

	// Of two sizes with the same width and height CUPS names the second after
	// the PPD. With the first gone the second gets the first one's keyword, and
	// a default paper that names it by the old one names nothing.
	now, _, err := s.queue(ctx, name)
	known := err == nil
	if known && slices.Contains(p.MediaSupported, p.MediaDefault) && !slices.Contains(now.MediaSupported, now.MediaDefault) {
		back, cancel := changeContext(r)
		defer cancel()
		ref, err := s.writePPD(back, now, short, ppd, false)
		if ref != nil {
			err = errors.New(ref.msg)
		}
		if err != nil {
			fail(what, fmt.Errorf("The default paper of %s went with the size, and skrá could not put the size back. Choose a default paper. %w", short, err))
			return
		}
		s.record(r, "printer.removesize", name, what, errors.New("the default paper went with it; put back"))
		s.hub.Refresh()
		reply(w, http.StatusConflict, "The default paper of "+short+" would be gone with "+quoted(sizeName(size))+", so it was put back. Choose another default paper first.")
		return
	}
	s.record(r, "printer.removesize", name, what, nil)
	s.hub.Refresh()

	have := cups.ReadOptions(without)
	lost := s.desk(r).presetsWithPaper(name, func(media string) bool {
		before, ok := had.OwnFor(media)
		if !ok || !slices.Contains(p.MediaSupported, media) {
			return false
		}
		after, ok := have.OwnFor(media)
		return !ok || after != before || known && !slices.Contains(now.MediaSupported, media)
	})
	msg := "Removed the paper size " + what + " from " + short + "."
	switch len(lost) {
	case 0:
	case 1:
		msg += " Your print preset " + lost[0] + " has lost its paper. Choose one for it again."
	default:
		msg += " Your print presets " + strings.Join(lost, ", ") + " have lost their paper. Choose one for them again."
	}
	reply(w, http.StatusOK, msg)
}

// presetsWithPaper lists the person's print presets, quoted, that print on the
// queue, or on any, with a paper that lost says is gone. The presets stay as
// they are: picking one says that the queue does not list its paper.
func (d *desk) presetsWithPaper(queue string, lost func(media string) bool) []string {
	if d.presets == "" {
		return nil
	}
	f, _, sentence := d.readPresets()
	if sentence != "" {
		return nil
	}
	var names []string
	for _, e := range f.Entries(presets.Print) {
		if e.Folder || e.Problem != "" {
			continue
		}
		resolved, err := f.Resolve(e.Ref)
		if err != nil {
			continue
		}
		printer, paper := "", ""
		for _, rf := range resolved {
			switch text, _ := resolvedText(rf); rf.Key {
			case "printer":
				printer = text
			case "paper":
				paper = text
			}
		}
		if (printer == "" || strings.EqualFold(printer, queue)) && lost(paper) {
			names = append(names, quoted(presetLabel(e.Ref.Path)))
		}
	}
	return names
}
