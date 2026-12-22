// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/printer"
)

const (
	// pollEvery is how often the hub asks CUPS while somebody watches. New
	// copies it into the server, where a test can lower it.
	pollEvery = 2 * time.Second
	// pollTimeout bounds one whole poll. CUPS answers a listing in
	// milliseconds, so a poll that takes longer means CUPS is stuck. A page
	// load can first wait behind a hub poll and then runs its own, so a page
	// takes about twice this at most to say that CUPS does not answer.
	pollTimeout = 2 * time.Second
	// doneEvery fetches the completed jobs on every fifth poll: they change
	// only when a job ends.
	doneEvery = 5
	doneLimit = 200
	// recentJobs is how many finished jobs the overview shows.
	recentJobs = 5
	maxInks    = 8
)

// Glyphs from the Nerd Font, as in the prototype.
const (
	glyphHeld = "\U000F03E4"
	glyphNeed = "\U000F002A"
)

// poll asks CUPS for everything the overview shows. It never fails: when CUPS
// does not answer, the snapshot keeps the last good data and carries the
// reason in Err, so the page tells the truth instead of going blank. Polls are
// serialized because the hub's poller and a page load can overlap. One that
// waits behind another stops waiting when ctx ends: it then returns the last
// good data, which nobody reads, since its page or its hub is gone.
func (s *Server) poll(ctx context.Context, withDone bool) Snapshot {
	select {
	case s.pollLock <- struct{}{}:
	case <-ctx.Done():
		snap := s.known()
		snap.Err, snap.At = "CUPS does not answer: "+ctx.Err().Error(), time.Now()
		return snap
	}
	defer func() { <-s.pollLock }()
	ctx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()

	withDone = withDone || !s.haveDone || s.ticks%doneEvery == 0
	s.ticks++

	snap := s.good
	snap.Err = ""
	snap.Live = s.liveNow()
	// An error from cups that knows why CUPS did not answer reads as the next
	// step already; any other is said to be CUPS not answering.
	fail := func(err error) Snapshot {
		msg := err.Error()
		if !strings.HasPrefix(msg, "CUPS") {
			msg = "CUPS does not answer: " + msg
		}
		snap.Err = msg
		snap.At = time.Now()
		return snap
	}
	c := s.deps.CUPS
	if c == nil {
		return fail(fmt.Errorf("no CUPS client is set up"))
	}
	var err error
	if snap.Printers, err = c.Printers(ctx); err != nil {
		snap.Printers = s.good.Printers
		return fail(err)
	}
	if snap.Default, err = c.Default(ctx); err != nil {
		snap.Default = s.good.Default
		return fail(err)
	}
	if snap.Active, err = c.Jobs(ctx, "not-completed", 0); err != nil {
		snap.Active = s.good.Active
		return fail(err)
	}
	// A job that just ended is in the completed list, so refresh it as soon
	// as the active jobs change instead of waiting for the fifth poll.
	if withDone || !sameJobs(snap.Active, s.good.Active) {
		if snap.Done, err = c.Jobs(ctx, "completed", doneLimit); err != nil {
			snap.Done = s.good.Done
			return fail(err)
		}
		s.haveDone = true
	}
	snap.At = time.Now()
	s.goodMu.Lock()
	s.good = snap
	s.goodMu.Unlock()
	return snap
}

func sameJobs(a, b []cups.Job) bool {
	return slices.EqualFunc(a, b, func(x, y cups.Job) bool { return x.ID == y.ID && x.State == y.State })
}

// tickPoll is the hub's poll function.
func (s *Server) tickPoll(ctx context.Context) Snapshot { return s.poll(ctx, false) }

// render draws a full page, the overview, the printers tab or the history,
// with the shared tab bar around it.
func (s *Server) render(w http.ResponseWriter, r *http.Request, which string) {
	d := s.desk(r)
	d.expireHeld(s.now())
	snap := s.poll(r.Context(), true)
	if r.Context().Err() != nil {
		return // the request ended while it waited: nobody reads the page
	}
	if which == "overview" {
		s.warmQueueOptions(r.Context(), snap.Printers)
	}
	var buf bytes.Buffer
	v := s.view(snap)
	if which == "overview" {
		v.Preview = s.previewAvailable()
	}
	data := struct {
		Token, Page string
		V           view
	}{s.token, which, v}
	if which == "scan" {
		data.V.Scan = s.scanPage(d)
	}
	data.V.PresetsOn = d.presets != ""
	s.fillASN(r.Context(), s.person(r).Name, d, &data.V)
	if err := s.tpl.ExecuteTemplate(&buf, "layout.html", data); err != nil {
		http.Error(w, "Could not render the page.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	buf.WriteTo(w)
}

type fragment struct{ event, html string }

// Which fragments a page's event stream swaps. The history page asks for its
// own set, so the overview's pieces are not sent to a page that has no place
// for them, nor its 200 rows to the others.
var (
	overviewSlots = []string{"printers", "opts", "queue", "queues", "recent", "need", "foot"}
	historySlots  = []string{"history", "need", "foot"}
	scanSlots     = []string{"scan", "opts", "need", "foot"}
	settingsSlots = []string{"need", "foot"}
)

// fragmentsFor renders the pieces the event stream of the page swaps for the
// person of d; page is "history" for the history tab, "scan" for the scan tab
// and anything else for the rest. Only the scan tab gets the scan fragment.
func (s *Server) fragmentsFor(d *desk, page string, snap Snapshot) []fragment {
	v := s.view(snap)
	var out []fragment
	slots := overviewSlots
	switch page {
	case "history":
		slots = historySlots
	case "scan":
		slots = scanSlots
	case "settings":
		slots = settingsSlots
	}
	for _, name := range slots {
		var html string
		var err error
		if name == "scan" {
			html, err = s.scanFragment(d)
		} else {
			var buf bytes.Buffer
			err = s.tpl.ExecuteTemplate(&buf, name, v)
			html = buf.String()
		}
		if err != nil {
			// A template bug must not end the stream, but it must show
			// somewhere: the page only keeps its old piece.
			log.Printf("skra: fragment %s: %v", name, err)
			continue
		}
		out = append(out, fragment{name, html})
	}
	return out
}

// view is what the overview templates draw.
type view struct {
	Printers     []printerView
	PrinterCount string
	NoPrinters   string
	Queue        []jobView
	QueueCount   string
	Queues       []queueView // the table of the printers tab
	Recent       []jobView
	History      []jobView // every completed job CUPS keeps
	HistoryCount string
	Need         string
	Msg          string
	MsgBad       bool
	Fresh        string
	// Opts is the JSON the print form is drawn from, and DefaultName the
	// queue it starts on.
	Opts        string
	DefaultName string
	// Scan is the Scan tab's own part; only that tab draws it.
	Scan *scanPageView
	// PresetsOn says the config has a presets file; the Settings tab shows
	// its tree only then.
	PresetsOn bool
	// ASN is the Settings tab's label section, nil without asn_range.
	ASN *asnView
	// ASNNote says labels are made on another skrá.
	ASNNote bool
	// Preview says the overview has the panel before printing, which needs
	// pdftoppm to draw a PDF page.
	Preview bool
}

// moveTarget is a queue the move dialog offers.
type moveTarget struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// optChoice is one value the queue offers in the print form.
type optChoice struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// optPrinter is one queue in the print form: what it can do for the
// choices the form offers.
type optPrinter struct {
	Name         string   `json:"name"`
	Label        string   `json:"label"`
	Sides        []string `json:"sides"`
	Color        []string `json:"color"`
	SidesDefault string   `json:"sidesDefault"`
	ColorDefault string   `json:"colorDefault"`
	// Quality and Media are what the queue lists, Media with the queue's
	// default first, or with "" for a default that is not in the list, which
	// sends no paper; both are left out when it lists none, and the row then
	// has no control for them. Words names each of their values: the quality
	// enums as text, and the media keywords as paper sizes.
	Quality        []int             `json:"quality,omitempty"`
	QualityDefault int               `json:"qualityDefault,omitempty"`
	Media          []string          `json:"media,omitempty"`
	MediaDefault   string            `json:"mediaDefault,omitempty"`
	Words          map[string]string `json:"words,omitempty"`
	// Trays and Types are the PPD choices, default first. Borderless lists
	// the media keywords that have a borderless page size, and "" when the
	// queue's default paper does.
	Trays      []optChoice `json:"trays,omitempty"`
	Types      []optChoice `json:"types,omitempty"`
	Borderless []string    `json:"borderless,omitempty"`
	// Edge lists the papers that are borderless themselves, in the same way.
	// They have no switch, and like a borderless print they take one side only.
	Edge []string `json:"edge,omitempty"`
	// Card says that the printer can print cut cards without a border.
	Card bool `json:"card,omitempty"`
}

// printOptions fills the quality and paper part of an optPrinter.
func printOptions(o *optPrinter, p cups.Printer) {
	o.Quality = p.QualitySupported
	if len(o.Quality) > 0 {
		o.QualityDefault = p.QualityDefault
		o.Words = make(map[string]string)
		for _, q := range o.Quality {
			o.Words[qualityKey(q)] = words("quality", qualityKey(q))
		}
	}
	if len(p.MediaSupported) == 0 {
		return
	}
	if o.Words == nil {
		o.Words = make(map[string]string)
	}
	o.Media = slices.DeleteFunc(slices.Clone(p.MediaSupported), sizeLimit)
	for _, m := range o.Media {
		o.Words[m] = words("paper", m)
	}
	if i := slices.Index(o.Media, p.MediaDefault); i >= 0 {
		o.Media = slices.Insert(slices.Delete(o.Media, i, i+1), 0, p.MediaDefault)
		o.MediaDefault = p.MediaDefault
		return
	}
	o.Media = slices.Insert(o.Media, 0, "")
	o.Words[""] = "printer's default"
}

// sizeLimit says that a paper of media-supported is no paper: a queue that
// takes any size lists its smallest and its largest as custom_min_ and
// custom_max_.
func sizeLimit(media string) bool {
	return strings.HasPrefix(media, "custom_min_") || strings.HasPrefix(media, "custom_max_")
}

// printQueueOptions fills the PPD choices of an optPrinter.
func printQueueOptions(o *optPrinter, p cups.Printer, qo cups.QueueOptions) {
	choices := func(cs []cups.Choice) []optChoice {
		var out []optChoice
		for _, c := range cs {
			label := c.Label
			if label == "" {
				label = c.Value
			}
			out = append(out, optChoice{Value: c.Value, Label: label})
		}
		return out
	}
	o.Trays = choices(qo.Trays)
	o.Types = choices(qo.Types)
	// A size a person added has the name they gave. One that prints to the edge
	// does so without being asked, so the row has no switch for it.
	edge := func(media string) bool { return edgePaper(qo, media) }
	for _, m := range o.Media {
		if edge(m) || m == "" && edge(p.MediaDefault) {
			o.Edge = append(o.Edge, m)
		}
		if own, ok := qo.OwnFor(m); ok && own.Name != "" {
			o.Words[m] = own.Name
		}
	}
	seen := map[string]bool{}
	add := func(media string) {
		if !seen[media] && !edge(media) && qo.BorderlessFor(media) != "" {
			seen[media] = true
			o.Borderless = append(o.Borderless, media)
		}
	}
	for _, m := range p.MediaSupported {
		add(m)
	}
	if p.MediaDefault != "" && !edge(p.MediaDefault) && qo.BorderlessFor(p.MediaDefault) != "" {
		// The row's empty paper is the queue's default paper.
		if !seen[""] {
			seen[""] = true
			o.Borderless = append(o.Borderless, "")
		}
		add(p.MediaDefault)
	}
}

type printerView struct {
	Name, Display, State, Class, Facts, AsOf, Link string
	// Why is the printer's message, one line under the state, and WhyClass
	// its color; both are empty when the state needs no reason.
	Why, WhyClass string
	// Tray is one line about the input trays that have something to say, and
	// TrayClass its color; both are empty when the trays are fine.
	Tray, TrayClass       string
	Default, Away, Paused bool
	Inks                  []inkView
}

type inkView struct {
	Label, Value string
	Pct          int
	Low          bool
}

type jobView struct {
	ID                                       int
	Name, Printer, State, Class, When, Pages string
	// CanHold and CanRelease say which of the two buttons the row offers. A
	// job that is printing carries the confirm texts of the dialog that
	// stands before its cancel.
	CanHold, CanRelease                     bool
	ConfirmTitle, ConfirmText, ConfirmLabel string
	// MoveTo is the JSON of the other queues a waiting or held job can go to,
	// and MoveTitle the heading of the dialog that asks; both are empty when
	// there is nowhere to move it.
	MoveTo, MoveTitle string
}

// view is what the pages and the event stream draw from snap. It never waits:
// PPD choices that are not read yet are left out and come with a later poll.
func (s *Server) view(snap Snapshot) view {
	now := snap.At
	if now.IsZero() {
		now = time.Now()
	}
	v := view{
		PrinterCount: plural(len(snap.Printers), "queue", "queues"),
		QueueCount:   plural(len(snap.Active), "job", "jobs"),
	}
	if snap.Err != "" {
		v.NoPrinters = "No printers to show until CUPS answers."
	} else {
		v.NoPrinters = "CUPS has no printers. Add one in the CUPS tab."
	}

	held, stuck := 0, 0
	for _, p := range snap.Printers {
		pv := printerCell(p, snap.Default, now, snap.Live)
		if pv.Class == "need" {
			stuck++
		}
		v.Printers = append(v.Printers, pv)
	}
	names := shortNames(snap.Printers)
	opts := make([]optPrinter, 0, len(snap.Printers))
	for _, p := range snap.Printers {
		o := optPrinter{Name: p.Name, Label: names[p.Name], Sides: p.SidesSupported, Color: p.ColorSupported,
			SidesDefault: p.SidesDefault, ColorDefault: p.ColorDefault}
		printOptions(&o, p)
		choices, _ := s.readQueueOptions(p.Name)
		printQueueOptions(&o, p, choices)
		_, o.Card = s.cardProfile(p)
		opts = append(opts, o)
	}
	if raw, err := json.Marshal(opts); err == nil {
		v.Opts = string(raw)
	}
	v.DefaultName = snap.Default
	v.Queues = s.queueRows(snap, names, now)
	for _, j := range snap.Active {
		if j.State == 4 {
			held++
		}
		jv := jobRow(j, names, now, true)
		if jv.MoveTo = moveTargets(j, snap.Printers, names); jv.MoveTo != "" {
			jv.MoveTitle = "Move " + quoted(jv.Name)
		}
		v.Queue = append(v.Queue, jv)
	}
	for _, j := range snap.Done {
		v.History = append(v.History, jobRow(j, names, now, false))
	}
	v.Recent = v.History[:min(len(v.History), recentJobs)]
	if len(snap.Done) > 0 { // an empty history says so in its own words
		v.HistoryCount = "the last " + plural(len(snap.Done), "job", "jobs") + " CUPS keeps"
	}

	var need []string
	if held > 0 {
		need = append(need, fmt.Sprintf("%d held", held))
	}
	switch {
	case stuck == 1:
		need = append(need, "1 printer needs you")
	case stuck > 1:
		need = append(need, fmt.Sprintf("%d printers need you", stuck))
	}
	if len(need) > 0 {
		v.Need = glyphNeed + " " + strings.Join(need, " · ")
	}

	if snap.Err != "" {
		v.Msg, v.MsgBad = snap.Err+" · trying again", true
	} else {
		v.Msg = "CUPS answers · acting as " + s.cfg.User
	}
	if !snap.At.IsZero() {
		v.Fresh = fmt.Sprintf("updated %s · every %g s while a page is open", snap.At.Format("15:04:05"), s.pollEvery.Seconds())
	}
	return v
}

// moveTargets is the JSON of the other queues a waiting or held job can move
// to, or "" when it cannot move.
func moveTargets(j cups.Job, printers []cups.Printer, names map[string]string) string {
	if (j.State != 3 && j.State != 4) || len(printers) < 2 {
		return ""
	}
	return otherQueues(printers, j.Printer, names)
}

// otherQueues is the JSON of the move dialog's choices: every queue but the
// one named, or "" when there is none.
func otherQueues(printers []cups.Printer, except string, names map[string]string) string {
	var targets []moveTarget
	for _, p := range printers {
		if p.Name != except {
			targets = append(targets, moveTarget{Name: p.Name, Label: names[p.Name]})
		}
	}
	if raw, err := json.Marshal(targets); err == nil && len(targets) > 0 {
		return string(raw)
	}
	return ""
}

// shortNames maps each queue name to the short name the overview uses for it:
// the first word of its description, or the queue name when it has none.
func shortNames(printers []cups.Printer) map[string]string {
	names := make(map[string]string, len(printers))
	for _, p := range printers {
		names[p.Name] = p.Name
		if f := strings.Fields(p.Info); len(f) > 0 {
			names[p.Name] = f[0]
		}
	}
	return names
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

var reasonSuffix = regexp.MustCompile(`-(report|warning|error)$`)

// printerState turns the IPP state and reasons into a state word and a class:
// "" for fine, "need" for Peach, "bad" for Red and "away" for Overlay0. An
// unreachable printer is away and never red.
func printerState(p cups.Printer) (word, class string) {
	var reasons, plain []string
	for _, r := range p.Reasons {
		if r == "none" || strings.HasPrefix(r, "cups-") {
			continue
		}
		reasons = append(reasons, r)
		base := reasonSuffix.ReplaceAllString(r, "")
		// A reason ending in -report is a remark and no state. CUPS's
		// offline-report is how the queue's device is said to be unreachable,
		// so it still counts as away.
		if strings.HasSuffix(r, "-report") && base != "offline" {
			continue
		}
		plain = append(plain, base)
	}
	has := func(names ...string) bool {
		return slices.ContainsFunc(plain, func(r string) bool { return slices.Contains(names, r) })
	}
	switch {
	case has("offline"):
		return "away", "away"
	case has("media-empty", "media-needed"):
		return "out of paper", "need"
	case has("media-jam"):
		return "paper jam", "need"
	case has("marker-supply-empty"):
		return "ink empty", "need"
	}
	for i, r := range reasons {
		if strings.HasSuffix(r, "-error") {
			return strings.ReplaceAll(plain[i], "-", " "), "bad"
		}
	}
	switch {
	case p.State == 5:
		return "paused", "need"
	case p.State == 4:
		return "printing", ""
	}
	return "ready", ""
}

// printerCell draws one queue. live holds the answers of the printers
// themselves, keyed by queue name; a queue with no entry was not asked, or not
// yet, and shows what CUPS knows.
func printerCell(p cups.Printer, def string, now time.Time, live map[string]printer.Live) printerView {
	l, asked := live[p.Name]
	state := p
	if asked && l.Reachable {
		// The printer just answered, which is fresher than a CUPS offline
		// report that CUPS clears only when it next probes the queue.
		state.Reasons = slices.DeleteFunc(slices.Clone(p.Reasons), func(r string) bool {
			return reasonSuffix.ReplaceAllString(r, "") == "offline"
		})
	}
	word, class := printerState(state)
	if asked && !l.Reachable {
		word, class = "away", "away" // it did not answer: not on this network, which is no fault
	}
	pv := printerView{
		Name:    p.Name,
		Display: p.Info,
		State:   word,
		Class:   class,
		Away:    class == "away",
		Paused:  p.State == 5,
		Default: p.Name == def,
		Link:    "http://localhost:631/printers/" + url.PathEscape(p.Name),
	}
	if pv.Display == "" {
		pv.Display = p.Name
	}
	pv.Why, pv.WhyClass = whyLine(p, state.Reasons, l, asked && l.Reachable, word, class)
	if asked && l.Reachable {
		pv.Tray, pv.TrayClass = trayLine(l.Trays)
	}
	var facts []string
	for _, f := range []string{p.Location, connection(p.DeviceURI), model(p.MakeModel)} {
		if f != "" {
			facts = append(facts, f)
		}
	}
	pv.Facts = strings.Join(facts, " · ")

	markers := p.Markers
	switch {
	case asked && l.Reachable && len(l.Markers) > 0:
		markers = l.Markers // the printer's own word, so no age to state
	case len(markers) == 0:
		pv.AsOf = "no ink levels reported yet"
	case !p.MarkersAt.IsZero():
		pv.AsOf = "ink as of " + when(p.MarkersAt, now) + ", the last time CUPS spoke to it"
	}
	for i, m := range markers {
		if i == maxInks {
			break
		}
		iv := inkCell(m, i)
		// An away printer's ink is drawn grey, which hides the low color; the
		// class would only promise a warning that never shows.
		iv.Low = iv.Low && !pv.Away
		pv.Inks = append(pv.Inks, iv)
	}
	return pv
}

// whyLine is the message a queue shows under its state when CUPS stopped it
// or a reason ends in -error or -warning: the printer's own message when it
// just answered and has one, else CUPS's, on one line. Its class is the
// state's, so an away printer's message is Overlay0 and never red; a ready
// printer with a warning or an error shows it in Peach or Red. Both are ""
// when there is no such state or no message, or when the message only says
// the state again, as CUPS's "Paused" does.
func whyLine(p cups.Printer, reasons []string, l printer.Live, answered bool, word, class string) (msg, msgClass string) {
	msg = p.Message
	if answered {
		reasons = append(slices.Clone(reasons), l.Reasons...)
		if strings.TrimSpace(l.Message) != "" {
			msg = l.Message
		}
	}
	worst := ""
	for _, r := range reasons {
		switch {
		case strings.HasSuffix(r, "-error"):
			worst = "bad"
		case strings.HasSuffix(r, "-warning") && worst == "":
			worst = "need"
		}
	}
	if p.State != 5 && worst == "" {
		return "", ""
	}
	msg = strings.Join(strings.Fields(msg), " ")
	if msg == "" || strings.EqualFold(strings.TrimSuffix(msg, "."), word) {
		return "", ""
	}
	return msg, pick(class != "", class, worst)
}

// The bits of the Printer MIB's subunit status that say something about a
// tray. The low three are its availability, and a tray that is only empty
// comes with a critical alert as well.
const (
	trayCriticalAlert = 16
	trayOffline       = 32
	trayTransition    = 64
)

// trayLine is one line about the input trays that have something to say: an
// empty tray in the quiet color, as the bypass tray is mostly empty and the
// printer itself says when a job lacks paper; a tray that is missing or has an
// alert of another kind as need. A status skrá does not know says nothing
// rather than something wrong.
func trayLine(trays []printer.Tray) (text, class string) {
	var parts []string
	for _, tr := range trays {
		name := trayName(tr.Name)
		switch {
		case tr.Status&trayTransition != 0:
		case tr.Status&trayOffline != 0:
			parts = append(parts, name+" is missing")
			class = "need"
		case tr.Level == 0:
			parts = append(parts, name+" empty")
		case tr.Status&trayCriticalAlert != 0:
			parts = append(parts, name+" needs a look")
			class = "need"
		}
	}
	return strings.Join(parts, " · "), class
}

// trayName writes a tray's name plainly: known names get their skrá words,
// and any other name is left as the printer sent it.
func trayName(name string) string {
	upper := strings.ToUpper(strings.TrimSpace(name))
	if upper == "MP" || upper == "MP TRAY" {
		return "bypass tray"
	}
	if rest, ok := strings.CutPrefix(upper, "TRAY"); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil {
			return fmt.Sprintf("tray %d", n)
		}
	}
	return name
}

var driverless = regexp.MustCompile(`(?i)driverless|everywhere`)

func model(makeModel string) string {
	if driverless.MatchString(makeModel) {
		return "driverless"
	}
	return makeModel
}

// connection says how the printer is attached, from its device URI.
func connection(uri string) string {
	if uri == "" {
		return ""
	}
	scheme, _, _ := strings.Cut(uri, ":")
	plain, err := url.PathUnescape(uri)
	if err != nil {
		plain = uri
	}
	switch {
	case scheme == "usb":
		return "USB"
	case ippUSB(uri) || strings.Contains(plain, "(USB)"):
		return "USB through ipp-usb"
	}
	switch scheme {
	case "dnssd", "ipp", "ipps", "socket", "lpd", "http", "https":
		return "network"
	}
	return scheme
}

// ippUSB reports whether uri is one ipp-usb serves: this machine, on a port of
// 60000 or higher. Any other port on localhost is a printer of its own, such
// as the harness's on 8631.
func ippUSB(uri string) bool {
	u, err := url.Parse(uri)
	if err != nil || (u.Scheme != "ipp" && u.Scheme != "ipps") {
		return false
	}
	if h := u.Hostname(); h != "localhost" && h != "127.0.0.1" {
		return false
	}
	port, err := strconv.Atoi(u.Port())
	return err == nil && port >= 60000
}

var inkName = regexp.MustCompile(`(?i)black|cyan|magenta|yellow`)

// inkCell draws one supply. Every field can be missing: a nameless supply is
// "#n" and a level below 0 is "·" with an empty bar. The bar is always
// neutral, as in the prototype: the marker color is not drawn.
func inkCell(m cups.Marker, i int) inkView {
	iv := inkView{Label: fmt.Sprintf("#%d", i+1), Value: "·"}
	if m.Name != "" {
		if k := inkName.FindString(m.Name); k != "" {
			iv.Label = strings.ToUpper(k[:1])
		} else if utf8.RuneCountInString(m.Name) > 2 {
			iv.Label = string([]rune(m.Name)[:2])
		} else {
			iv.Label = m.Name
		}
	}
	if m.Level >= 0 {
		iv.Pct = min(m.Level, 100)
		iv.Value = fmt.Sprintf("%d %%", m.Level)
		low := m.Low
		if low < 0 {
			low = 10
		}
		iv.Low = m.Level <= low
	}
	return iv
}

var jobWords = map[int]string{3: "waiting", 4: "held", 5: "printing", 6: "stopped", 7: "canceled", 8: "failed", 9: "printed"}

// jobReasonWords are the reasons a job waits or stops in words where skrá
// knows them; any other keyword loses its hyphens.
var jobReasonWords = map[string]string{
	"media-needed":        "needs paper",
	"media-empty":         "out of paper",
	"input-tray-missing":  "tray missing",
	"cover-open":          "cover open",
	"marker-supply-low":   "ink low",
	"marker-supply-empty": "ink empty",
	"offline":             "offline",
}

// jobReason is why a job waits or stopped: the printer's own message when it
// sent one, else its job-state-reasons without those that only say the state
// again.
func jobReason(j cups.Job) string {
	if msg := strings.Join(strings.Fields(j.Message), " "); msg != "" {
		return msg
	}
	var out []string
	for _, r := range j.Reasons {
		base := reasonSuffix.ReplaceAllString(r, "")
		if base == "none" || base == "aborted-by-system" || strings.HasPrefix(base, "cups-") || strings.HasPrefix(base, "job-") {
			continue
		}
		if w, ok := jobReasonWords[base]; ok {
			out = append(out, w)
		} else {
			out = append(out, strings.ReplaceAll(base, "-", " "))
		}
	}
	return strings.Join(out, " · ")
}

func jobRow(j cups.Job, names map[string]string, now time.Time, active bool) jobView {
	jv := jobView{
		ID:      j.ID,
		Name:    j.Name,
		Printer: names[j.Printer],
		State:   "·",
	}
	if jv.Name == "" {
		jv.Name = fmt.Sprintf("job %d", j.ID)
	}
	if jv.Printer == "" {
		jv.Printer = j.Printer
	}
	if w, ok := jobWords[j.State]; ok {
		jv.State = w
	}
	switch j.State {
	case 3:
		jv.CanHold = true
		if r := jobReason(j); r != "" {
			jv.State += " · " + r
		}
	case 4:
		jv.State, jv.Class = glyphHeld+" held · waits for you", "held"
		jv.CanRelease = true
	case 5:
		jv.State = fmt.Sprintf("printing · sheet %d", j.Sheets+1)
		jv.ConfirmTitle = "Cancel " + quoted(jv.Name) + "?"
		jv.ConfirmText = fmt.Sprintf("It is printing on the %s. The sheet in the printer may still come out.", jv.Printer)
		jv.ConfirmLabel = fmt.Sprintf("cancel job %d", j.ID)
	case 7:
		jv.Class = "off"
	case 6, 8:
		jv.Class = "bad"
		if r := jobReason(j); r != "" {
			jv.State += " · " + r
		}
	}
	if active {
		jv.When = when(j.Created, now)
	} else {
		jv.When = when(j.Completed, now)
		jv.Pages = "·"
		if j.Sheets > 0 {
			jv.Pages = fmt.Sprint(j.Sheets)
		}
	}
	return jv
}

// when is the time of day for today and the weekday and date before that.
func when(t, now time.Time) string {
	if t.IsZero() {
		return "·"
	}
	t = t.In(now.Location())
	if t.YearDay() == now.YearDay() && t.Year() == now.Year() {
		return t.Format("15:04")
	}
	return t.Format("Mon 2006-01-02 15:04")
}
