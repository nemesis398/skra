// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nemesis398/skra/internal/cups"
)

// maxText is the longest description, location or address CUPS takes, in bytes.
const maxText = 1023

// A queue action is the CUPS call, the event it logs and the footer message.
var queueActions = map[string]struct {
	event string
	do    func(CUPS, context.Context, string) error
	said  func(name, short string) string
}{
	"default": {"printer.default", CUPS.SetDefault, func(_, short string) string { return short + " is the default printer now." }},
	"delete":  {"printer.delete", CUPS.Delete, func(name, _ string) string { return "Removed the queue " + name + "." }},
	"accept": {"printer.accept", func(c CUPS, ctx context.Context, n string) error { return c.Accept(ctx, n, true) },
		func(_, short string) string { return short + " accepts new jobs again." }},
	"reject": {"printer.reject", func(c CUPS, ctx context.Context, n string) error { return c.Accept(ctx, n, false) },
		func(_, short string) string { return short + " turns new jobs away now." }},
	"pause": {"printer.pause", func(c CUPS, ctx context.Context, n string) error { return c.Pause(ctx, n, true) },
		func(_, short string) string { return "Paused the queue of " + short + "." }},
	"resume": {"printer.resume", func(c CUPS, ctx context.Context, n string) error { return c.Pause(ctx, n, false) },
		func(_, short string) string { return "Resumed the queue of " + short + "." }},
}

func (s *Server) printerRoutes(mux *http.ServeMux) {
	s.addRoutes(mux)
	s.logRoutes(mux)
	s.sizeRoutes(mux)
	mux.HandleFunc("GET /printers/{name}/settings", s.settingsPanel)
	mux.HandleFunc("POST /printers/{name}/settings", s.saveSettings)
	for act := range queueActions {
		mux.HandleFunc("POST /printers/{name}/"+act, s.queueAction(act))
	}
	mux.HandleFunc("POST /printers/{name}/cancel-all", s.cancelAll)
	mux.HandleFunc("POST /printers/{name}/move-all", s.moveAll)
	mux.HandleFunc("POST /printers/{name}/command", s.command)
}

// declared reports whether ravnix declares the queue, which then can be
// neither removed nor given another address here.
// The names compare without regard to case, because CUPS does.
func (s *Server) declared(name string) bool {
	return slices.ContainsFunc(s.cfg.DeclaredQueues, func(d string) bool { return strings.EqualFold(d, name) })
}

func declaredText(name string) string { return name + " is declared in ravnix; remove it there." }

var errNoQueue = errors.New("no such queue")

// maxQueueName is the longest queue name CUPS takes, in bytes.
const maxQueueName = 127

// validQueueName reports whether CUPS could have a queue of that name: it
// refuses an empty or long name and any space, slash, hash, control character
// or DEL. The path of a route arrives URL-decoded, so it can hold all of them.
func validQueueName(name string) bool {
	return name != "" && len(name) <= maxQueueName &&
		!strings.ContainsFunc(name, func(r rune) bool { return r == '/' || r == '#' || r == ' ' || r == 0x7f || unicode.IsControl(r) })
}

// queue asks CUPS afresh for the queue and, for the move dialog and the short
// names, for all queues. CUPS matches a queue name without regard to case, so
// the returned queue carries the name CUPS knows it by, and that is the name
// every guard and every call has to use, not the one the path spelled.
func (s *Server) queue(ctx context.Context, name string) (cups.Printer, []cups.Printer, error) {
	all, err := s.deps.CUPS.Printers(ctx)
	if err != nil {
		return cups.Printer{}, nil, err
	}
	if p, ok := findQueue(all, name); ok {
		return p, all, nil
	}
	return cups.Printer{}, all, errNoQueue
}

// findQueue finds the queue of a name among all. A queue with exactly that
// name comes first, and then one that differs in case only: CUPS compares
// the ASCII letters without case, but EqualFold folds more than those, so
// two queues it keeps apart can fold together here.
func findQueue(all []cups.Printer, name string) (cups.Printer, bool) {
	for _, p := range all {
		if p.Name == name {
			return p, true
		}
	}
	for _, p := range all {
		if strings.EqualFold(p.Name, name) {
			return p, true
		}
	}
	return cups.Printer{}, false
}

// resolve reads {name} of the route and finds the queue (resolveName).
func (s *Server) resolve(ctx context.Context, w http.ResponseWriter, r *http.Request) (cups.Printer, []cups.Printer, bool) {
	return s.resolveName(ctx, w, r.PathValue("name"))
}

// resolveName finds the queue of a name the page sent. It answers 400 for a
// name no queue can have, without asking CUPS, and 404 for one it does not
// have, and then returns false.
func (s *Server) resolveName(ctx context.Context, w http.ResponseWriter, name string) (cups.Printer, []cups.Printer, bool) {
	if !validQueueName(name) {
		reply(w, http.StatusBadRequest, "That is not a queue name.")
		return cups.Printer{}, nil, false
	}
	p, all, err := s.queue(ctx, name)
	if err != nil {
		queueFailed(w, name, err)
		return cups.Printer{}, nil, false
	}
	return p, all, true
}

// queueFailed answers for a queue that could not be read.
func queueFailed(w http.ResponseWriter, name string, err error) {
	if errors.Is(err, errNoQueue) {
		reply(w, http.StatusNotFound, "There is no queue named "+name+".")
		return
	}
	reply(w, http.StatusBadGateway, err.Error())
}

// jobsOn counts the jobs that are not over on the queue.
func (s *Server) jobsOn(ctx context.Context, name string) (int, error) {
	jobs, err := s.deps.CUPS.Jobs(ctx, "not-completed", 0)
	if err != nil {
		return 0, err
	}
	return countOn(jobs, name), nil
}

func countOn(jobs []cups.Job, name string) int {
	n := 0
	for _, j := range jobs {
		if j.Printer == name {
			n++
		}
	}
	return n
}

func (s *Server) queueAction(act string) http.HandlerFunc {
	a := queueActions[act]
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
		defer cancel()
		// Only a delete waits for its turn: a change of the PPD that came after
		// it would make the queue again.
		find := func(ctx context.Context, w http.ResponseWriter, r *http.Request) (cups.Printer, []cups.Printer, func(), bool) {
			p, all, ok := s.resolve(ctx, w, r)
			return p, all, func() {}, ok
		}
		if act == "delete" {
			find = s.resolveLocked
		}
		p, all, unlock, ok := find(ctx, w, r)
		defer unlock()
		if !ok {
			return
		}
		name := p.Name
		if act == "delete" && s.declared(name) {
			reply(w, http.StatusForbidden, declaredText(name))
			return
		}
		err := a.do(s.deps.CUPS, ctx, name)
		s.record(r, a.event, name, "", err)
		s.hub.Refresh()
		if err != nil {
			reply(w, http.StatusBadGateway, err.Error())
			return
		}
		if act == "delete" {
			s.invalidateQueueOptions(name)
		}
		reply(w, http.StatusOK, a.said(name, shortOf(all, name)))
	}
}

func (s *Server) cancelAll(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
	defer cancel()
	p, all, ok := s.resolve(ctx, w, r)
	if !ok {
		return
	}
	name := p.Name
	// The count is read apart from the cancel, because CUPS answers the cancel
	// with no number. A job that arrives or ends in between makes the count in
	// the footer and the history off by that job; that is kept, since it is
	// right in all but a narrow race, and it tells what happened.
	n, err := s.jobsOn(ctx, name)
	if err != nil {
		// CUPS failed a read this action depends on: the attempt is logged.
		s.record(r, "printer.cancelall", name, "", err)
		reply(w, http.StatusBadGateway, err.Error())
		return
	}
	err = s.deps.CUPS.CancelAll(ctx, name)
	s.record(r, "printer.cancelall", name, plural(n, "job", "jobs"), err)
	s.hub.Refresh()
	if err != nil {
		reply(w, http.StatusBadGateway, err.Error())
		return
	}
	reply(w, http.StatusOK, fmt.Sprintf("Canceled %s on %s.", plural(n, "job", "jobs"), shortOf(all, name)))
}

func (s *Server) moveAll(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
	defer cancel()
	p, all, ok := s.resolve(ctx, w, r)
	if !ok {
		return
	}
	name := p.Name
	to := strings.TrimSpace(r.PostFormValue("to"))
	if to == "" {
		reply(w, http.StatusBadRequest, "Choose the queue to move the jobs to.")
		return
	}
	// The target is named in the case CUPS has it, when it has it; a queue it
	// does not have goes on as typed and CUPS refuses it.
	if o, ok := findQueue(all, to); ok {
		to = o.Name
	}
	if to == name {
		reply(w, http.StatusBadRequest, "The jobs are on that queue already. Choose another one.")
		return
	}
	// The count is read apart from the move, as in cancelAll, and is off by a
	// job that arrives or ends in between.
	n, err := s.jobsOn(ctx, name)
	if err != nil {
		s.record(r, "printer.moveall", name, "to "+to, err)
		reply(w, http.StatusBadGateway, err.Error())
		return
	}
	err = s.deps.CUPS.MoveAll(ctx, name, to)
	s.record(r, "printer.moveall", name, "to "+to, err)
	s.hub.Refresh()
	if err != nil {
		reply(w, http.StatusBadGateway, err.Error())
		return
	}
	reply(w, http.StatusOK, fmt.Sprintf("Moved %s from %s to %s.", plural(n, "job", "jobs"), shortOf(all, name), shortOf(all, to)))
}

// commandLabels are the words for the maintenance commands CUPS drivers
// commonly list; any other command is shown by its own name.
var commandLabels = map[string]string{
	"Clean":             "clean print heads",
	"PrintSelfTestPage": "print a self-test page",
	"ReportLevels":      "ask for ink levels",
}

func commandLabel(c string) string {
	if l, ok := commandLabels[c]; ok {
		return l
	}
	return c
}

func (s *Server) command(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
	defer cancel()
	p, all, ok := s.resolve(ctx, w, r)
	if !ok {
		return
	}
	name, cmd := p.Name, r.PostFormValue("command")
	short := shortOf(all, name)
	if !slices.Contains(p.Commands, cmd) {
		reply(w, http.StatusBadRequest, short+" does not offer that command.")
		return
	}
	id, err := s.deps.CUPS.Command(ctx, name, cmd)
	detail := cmd
	if err == nil {
		s.ownJob(r, id)
		detail = fmt.Sprintf("%s as job %d", cmd, id)
	}
	s.record(r, "printer.command", name, detail, err)
	s.hub.Refresh()
	if err != nil {
		reply(w, http.StatusBadGateway, err.Error())
		return
	}
	reply(w, http.StatusOK, fmt.Sprintf("Sent %s to %s as job %d.", quoted(commandLabel(cmd)), short, id))
}

// --- the page and the queue table ---

// queueView is one row of the queue table.
type queueView struct {
	Name, Info, Conn, State, Class, Notes string
	Default, CanRemove                    bool
	// The remove button always asks first, and names the waiting jobs.
	RemoveTitle, RemoveText, RemoveLabel string
	jobButtons
}

// jobButtons are the table's two buttons for the jobs of a queue: cancel them
// all, move them all. Both are empty when the queue has no jobs, and the move
// when there is nowhere to move them.
type jobButtons struct {
	Jobs                                   int
	CancelTitle, CancelText, CancelLabel   string
	MoveTo, MoveTitle, MoveText, MoveLabel string
}

func jobButtonsFor(p cups.Printer, all []cups.Printer, names map[string]string, jobs int) jobButtons {
	if jobs == 0 {
		return jobButtons{}
	}
	short, count := names[p.Name], plural(jobs, "job", "jobs")
	jb := jobButtons{
		Jobs:        jobs,
		CancelTitle: "Cancel " + count + " on " + short + "?",
		CancelText:  "Everything waiting or printing on this queue is canceled. A sheet already in the printer may still come out.",
		CancelLabel: "cancel " + count,
	}
	if to := otherQueues(all, p.Name, names); to != "" {
		jb.MoveTo = to
		jb.MoveTitle = "Move " + count + " from " + short
		jb.MoveText = "Choose the printer to move the jobs to."
		jb.MoveLabel = "move " + count
	}
	return jb
}

func (s *Server) queueRows(snap Snapshot, names map[string]string, now time.Time) []queueView {
	var out []queueView
	for _, p := range snap.Printers {
		pv := printerCell(p, snap.Default, now, snap.Live)
		q := queueView{
			Name: p.Name, Info: p.Info, Conn: connection(p.DeviceURI), State: pv.State,
			Default: pv.Default, CanRemove: !s.declared(p.Name),
		}
		switch pv.Class {
		case "need":
			q.Class = "held"
		case "bad":
			q.Class = "bad"
		case "away":
			q.Class = "off"
		}
		var notes []string
		if q.Default {
			notes = append(notes, "default")
		}
		if !p.Accepting {
			notes = append(notes, "rejects jobs")
		}
		if !q.CanRemove {
			notes = append(notes, "declared in ravnix")
		}
		q.Notes = "·"
		if len(notes) > 0 {
			q.Notes = strings.Join(notes, " · ")
		}
		q.RemoveTitle = "Remove the queue " + p.Name + "?"
		q.RemoveLabel = "remove " + p.Name
		waiting := countOn(snap.Active, p.Name)
		q.RemoveText = removeText(waiting)
		q.jobButtons = jobButtonsFor(p, snap.Printers, names, waiting)
		out = append(out, q)
	}
	return out
}

func removeText(waiting int) string {
	const rest = "The printer itself is not touched, and you can add it again below."
	switch waiting {
	case 0:
		return rest
	case 1:
		return "Its 1 waiting job is canceled with it. " + rest
	}
	return fmt.Sprintf("Its %d waiting jobs are canceled with it. %s", waiting, rest)
}

// --- the settings panel ---

type choice struct {
	Value, Label string
	On           bool
}

// segView is a row of buttons of which one is on; selView a drop-down.
type segView struct {
	Group   string
	Choices []choice
}

type selView struct {
	ID, Name string
	Choices  []choice
}

// commandView is a maintenance button. Cleaning uses ink, so it carries the
// texts of a confirm; the other commands carry none and go at once.
type commandView struct{ Name, Label, ConfirmTitle, ConfirmText, ConfirmLabel, Keep string }

type settingsView struct {
	Name, Title, Info, Location, Address, AddressHint string
	Declared                                          bool
	State, Accept, Shared, Sides, Color, Quality      segView
	Media, Policy                                     selView

	Commands []commandView
	Sizes    sizesView
}

var (
	qualityLabels = map[int]string{3: "draft", 4: "normal", 5: "high"}
	policyLabels  = map[string]string{
		"retry-job": "try the job again later", "retry-current-job": "try the job again now",
		"abort-job": "drop the job, carry on", "stop-printer": "pause the queue",
	}
	sidesWords = strings.NewReplacer("two-sided-", "2-sided, ", "one-sided", "1-sided", "-edge", " edge")
	paperName  = regexp.MustCompile(`^[a-c]\d+$`)
)

// mediaLabel turns a PWG media name such as iso_a4_210x297mm into "A4 · 210 × 297mm".
func mediaLabel(m string) string {
	parts := strings.Split(m, "_")
	if len(parts) < 3 {
		return m
	}
	if size := sizeWords(m); size != m {
		return size
	}
	name := strings.Join(parts[1:len(parts)-1], " ")
	if paperName.MatchString(name) {
		name = strings.ToUpper(name)
	} else if r, n := utf8.DecodeRuneInString(name); n > 0 {
		name = string(unicode.ToUpper(r)) + name[n:]
	}
	return name + " · " + strings.Replace(parts[len(parts)-1], "x", " × ", 1)
}

// pick is a if cond holds and b otherwise.
func pick(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

func ident(s string) string { return s }

func colorLabel(c string) string {
	if c == "monochrome" {
		return "gray"
	}
	return c
}

// segOf offers the values, with the current one on. It is empty when there is
// no choice to make.
func segOf(group string, values []string, label func(string) string, cur string) segView {
	if len(values) < 2 {
		return segView{Group: group}
	}
	sv := segView{Group: group}
	for _, v := range values {
		sv.Choices = append(sv.Choices, choice{Value: v, Label: label(v), On: v == cur})
	}
	return sv
}

// selectOf offers the values as a drop-down. A current value that the list
// lacks is added, and no current value is shown as "(not set)" with value "",
// so the drop-down shows what CUPS has and a save does not change it to the
// first one.
func selectOf(id, name string, values []string, label func(string) string, cur string) selView {
	sv := selView{ID: id, Name: name}
	if len(values) == 0 {
		return sv
	}
	switch {
	case cur == "":
		sv.Choices = append(sv.Choices, choice{Value: "", Label: "(not set)", On: true})
	case !slices.Contains(values, cur):
		values = append(slices.Clone(values), cur)
	}
	for _, v := range values {
		sv.Choices = append(sv.Choices, choice{Value: v, Label: label(v), On: v == cur})
	}
	return sv
}

func (s *Server) settingsPanel(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
	defer cancel()
	p, _, ok := s.resolve(ctx, w, r)
	if !ok {
		return
	}
	sv := settingsFor(p, s.declared(p.Name))
	// The rest of the settings stands without the PPD, so it gets less time.
	read, stop := context.WithTimeout(ctx, queueOptionsRead)
	defer stop()
	ppd, err := s.deps.CUPS.PPD(read, p.Name)
	sv.Media = selectOf("c-media", "media", offeredMedia(p), ownPaperLabel(cups.ReadOptions(ppd)), p.MediaDefault)
	sv.Sizes = sizesFor(p.Name, ppd, err)
	s.fragment(w, "settings", sv, "Could not render the settings.")
}

func settingsFor(p cups.Printer, declared bool) settingsView {
	paused := p.State == 5
	var quality []string
	for _, v := range p.QualitySupported {
		quality = append(quality, strconv.Itoa(v))
	}
	sv := settingsView{
		Name: p.Name, Title: p.Info, Info: p.Info, Location: p.Location, Address: p.DeviceURI,
		AddressHint: connection(p.DeviceURI), Declared: declared,
		State:   segOf("state", []string{"running", "paused"}, ident, pick(paused, "paused", "running")),
		Accept:  segOf("accept", []string{"accepted", "rejected"}, ident, pick(p.Accepting, "accepted", "rejected")),
		Shared:  segOf("shared", []string{"no", "yes"}, ident, pick(p.Shared, "yes", "no")),
		Sides:   segOf("sides", p.SidesSupported, sidesWords.Replace, p.SidesDefault),
		Color:   segOf("color", p.ColorSupported, colorLabel, p.ColorDefault),
		Quality: segOf("quality", quality, qualityLabel, strconv.Itoa(p.QualityDefault)),
		Policy:  selectOf("c-policy", "policy", p.ErrorPolicies, policyLabel, p.ErrorPolicy),
	}
	if sv.Title == "" {
		sv.Title = p.Name
	}
	for _, c := range p.Commands {
		cv := commandView{Name: c, Label: commandLabel(c)}
		if c == "Clean" {
			cv.ConfirmTitle, cv.ConfirmText = "Clean the print heads?", "Cleaning the print heads uses ink. Clean them now?"
			cv.ConfirmLabel, cv.Keep = "clean print heads", "not now"
		}
		sv.Commands = append(sv.Commands, cv)
	}
	return sv
}

// offeredMedia is the paper the settings offer: what the queue supports,
// without the limits of a queue that takes any size, as the select cannot take a
// width and a height. A size a person added is one of them. The panel shows these and a post may choose these.
func offeredMedia(p cups.Printer) []string {
	return slices.DeleteFunc(slices.Clone(p.MediaSupported), sizeLimit)
}

func qualityLabel(v string) string {
	if n, err := strconv.Atoi(v); err == nil && qualityLabels[n] != "" {
		return qualityLabels[n]
	}
	return v
}

func policyLabel(p string) string {
	if l, ok := policyLabels[p]; ok {
		return l
	}
	return p
}

// --- saving the settings ---

// refusal is a request the server will not send on, with the status to answer.
type refusal struct {
	status int
	msg    string
}

// plan is what a settings post asks for, compared with the queue as it is.
type plan struct {
	ch     cups.Changes
	fields []string // the settings Modify sends, in the order of the form
	accept *bool
	pause  *bool
}

// okText reports whether v can be a description or a location: one line of
// text that fits an IPP text value.
func okText(v string) bool {
	return len(v) <= maxText && utf8.ValidString(v) && !strings.ContainsFunc(v, unicode.IsControl)
}

// dropBreaks removes the characters that a browser drops from the value of a
// one-line input.
var dropBreaks = strings.NewReplacer("\r", "", "\n", "")

// fieldText is a stored value as a one-line field shows it.
func fieldText(v string) string { return strings.TrimSpace(dropBreaks.Replace(v)) }

// planSettings reads the form against the queue as CUPS has it. A field the
// form leaves out stays as it is, and so does a field that has not changed.
// Anything changed that the queue does not offer is refused, so it never
// reaches CUPS.
func (s *Server) planSettings(ctx context.Context, p cups.Printer, f url.Values) (plan, *refusal) {
	var pl plan
	bad := func(msg string) (plan, *refusal) { return plan{}, &refusal{http.StatusBadRequest, msg} }
	// field returns the trimmed value of a form field when it differs from cur.
	// The field shows cur as the browser makes of it: without line breaks and
	// without spaces at the ends. The two are compared in that form, so a save
	// that leaves the field alone does not send it.
	field := func(name, cur string) (string, bool) {
		if !f.Has(name) {
			return "", false
		}
		v := strings.TrimSpace(f.Get(name))
		return v, v != fieldText(cur)
	}
	note := func(label string) { pl.fields = append(pl.fields, label) }

	if v, ok := field("info", p.Info); ok {
		if !okText(v) {
			return bad("The description takes one line of up to 1023 characters.")
		}
		pl.ch.Info = &v
		note("description")
	}
	if v, ok := field("location", p.Location); ok {
		if !okText(v) {
			return bad("The location takes one line of up to 1023 characters.")
		}
		pl.ch.Location = &v
		note("location")
	}
	// CUPS reports the address without its user[:password]@, so an
	// address with credentials comes back without them and the field shows
	// it so. Left as it is, the field is not sent and the stored
	// credentials stay; a new address goes through the checks of an add.
	if v, ok := field("address", p.DeviceURI); ok {
		if s.declared(p.Name) {
			return plan{}, &refusal{http.StatusForbidden, declaredText(p.Name)}
		}
		addr, ref := checkAddress(ctx, s.deps.Resolver, v)
		if ref != nil {
			return plan{}, ref
		}
		pl.ch.DeviceURI = &addr
		note("address")
	}
	if f.Has("shared") {
		v := f.Get("shared")
		if v != "yes" && v != "no" {
			return bad("Shared on the network is yes or no.")
		}
		if on := v == "yes"; on != p.Shared {
			pl.ch.Shared = &on
			note("shared")
		}
	}
	for _, o := range []struct {
		name, label string
		cur         string
		offered     []string
		dst         **string
	}{
		{"sides", "sides", p.SidesDefault, p.SidesSupported, &pl.ch.Sides},
		{"color", "color", p.ColorDefault, p.ColorSupported, &pl.ch.Color},
	} {
		if v, ok := field(o.name, o.cur); ok {
			if !slices.Contains(o.offered, v) {
				return bad("This printer does not offer that choice for " + o.label + ".")
			}
			*o.dst = &v
			note(o.label)
		}
	}
	if v, ok := field("quality", strconv.Itoa(p.QualityDefault)); ok {
		n, err := strconv.Atoi(v)
		if err != nil || !slices.Contains(p.QualitySupported, n) {
			return bad("This printer does not offer that choice for quality.")
		}
		pl.ch.Quality = &n
		note("quality")
	}
	if v, ok := field("media", p.MediaDefault); ok {
		if !slices.Contains(offeredMedia(p), v) {
			return bad("This printer does not offer that paper.")
		}
		pl.ch.Media = &v
		note("paper")
	}
	if v, ok := field("policy", p.ErrorPolicy); ok {
		if !slices.Contains(p.ErrorPolicies, v) {
			return bad("This printer does not offer that choice for what to do when printing fails.")
		}
		pl.ch.ErrorPolicy = &v
		note("when printing fails")
	}
	if f.Has("accept") {
		v := f.Get("accept")
		if v != "accepted" && v != "rejected" {
			return bad("New jobs are accepted or rejected.")
		}
		if on := v == "accepted"; on != p.Accepting {
			pl.accept = &on
		}
	}
	if f.Has("state") {
		v := f.Get("state")
		if v != "running" && v != "paused" {
			return bad("The queue is running or paused.")
		}
		if on := v == "paused"; on != (p.State == 5) {
			pl.pause = &on
		}
	}
	return pl, nil
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
	defer cancel()
	p, all, unlock, ok := s.resolveLocked(ctx, w, r)
	defer unlock()
	if !ok {
		return
	}
	name := p.Name
	if err := r.ParseForm(); err != nil {
		reply(w, http.StatusBadRequest, "The form could not be read. Reload the page and try again.")
		return
	}
	pl, ref := s.planSettings(ctx, p, r.PostForm)
	if ref != nil {
		reply(w, ref.status, ref.msg)
		return
	}

	var done []string
	// An error of CUPS may quote the new address, credentials and all.
	var addr string
	if pl.ch.DeviceURI != nil {
		addr = *pl.ch.DeviceURI
	}
	// step logs one CUPS call. When it failed, step answers for the whole save
	// and returns false; otherwise it notes what was done.
	step := func(event, detail, said string, err error) bool {
		if err != nil {
			err = errors.New(scrub(err.Error(), addr))
		}
		s.record(r, event, name, detail, err)
		if err != nil {
			s.hub.Refresh()
			msg := err.Error()
			if len(done) > 0 {
				// Modify went through before this step failed.
				msg = "Saved " + shortOf(all, name) + ": " + strings.Join(done, ", ") + ", but the next change did not go through. " + msg
			}
			reply(w, http.StatusBadGateway, msg)
			return false
		}
		done = append(done, said)
		return true
	}
	if len(pl.fields) > 0 {
		err := s.deps.CUPS.Modify(ctx, name, pl.ch)
		if !step("printer.modify", strings.Join(pl.fields, ", "), plural(len(pl.fields), "setting", "settings"), err) {
			return
		}
		s.invalidateQueueOptions(name)
	}
	if pl.accept != nil {
		event, said := "printer.reject", "rejects new jobs"
		if *pl.accept {
			event, said = "printer.accept", "accepts new jobs"
		}
		if err := s.deps.CUPS.Accept(ctx, name, *pl.accept); !step(event, "", said, err) {
			return
		}
	}
	if pl.pause != nil {
		event, said := "printer.resume", "running"
		if *pl.pause {
			event, said = "printer.pause", "paused"
		}
		if err := s.deps.CUPS.Pause(ctx, name, *pl.pause); !step(event, "", said, err) {
			return
		}
	}
	if len(done) == 0 {
		reply(w, http.StatusOK, "Nothing changed.")
		return
	}
	s.hub.Refresh()
	reply(w, http.StatusOK, "Saved "+shortOf(all, name)+": "+strings.Join(done, ", ")+".")
}
