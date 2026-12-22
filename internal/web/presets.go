// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/escl"
	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/presets"
	"github.com/nemesis398/skra/internal/scan"
)

// The Scan tab's preset row. The file is read on every request, so a hand
// edit shows at the next pick. A pick changes nothing on the server: it only
// says what the form should show. A save or an update goes through
// editPresets, which a later page of the Settings tab uses too.

const (
	// presetSep joins a path into one option value. It is a control
	// character, which no checked name can hold.
	presetSep = "\x1f"
	// presetFormLimit bounds a posted form.
	presetFormLimit = 64 << 10
	// presetValueRunes bounds the type, the correspondent and the title.
	presetValueRunes = 200

	presetsOffText   = "Presets are not set up here."
	noPresetText     = "There is no such preset."
	goneFolderText   = "That folder is gone from presets.json. Reload the page."
	gonePresetText   = "That preset is gone from presets.json. Reload the page."
	noPaperlessText  = "Paperless is not set up in skrá's config."
	pickStampText    = "The presets stamp is missing. Reload the page and try again."
	nothingToSaveTxt = "Nothing was changed."
	sessionLockedTxt = "Scanner and resolution stay as this scan started."
)

func (s *Server) presetRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /scan/presets", s.presetList)
	mux.HandleFunc("GET /scan/preset", s.presetPick)
	mux.HandleFunc("POST /presets/scan/save", s.presetSave(presets.Scan))
	mux.HandleFunc("POST /presets/scan/update", s.presetUpdate(presets.Scan))
	mux.HandleFunc("GET /print/presets", s.presetListPrint)
	mux.HandleFunc("GET /print/preset", s.printPresetPick)
	mux.HandleFunc("POST /presets/print/save", s.presetSave(presets.Print))
	mux.HandleFunc("POST /presets/print/update", s.presetUpdate(presets.Print))
}

// presetsOff answers 404 and says so when the desk has no presets file.
func (d *desk) presetsOff(w http.ResponseWriter) bool {
	if d.presets != "" {
		return false
	}
	reply(w, http.StatusNotFound, presetsOffText)
	return true
}

// --- reading the file ---

// readPresets reads the presets file afresh. A file that is not there is an
// empty one with the zero stamp, which Write then creates. The sentence is
// what to tell about a file that cannot be read, empty when it can.
func (d *desk) readPresets() (f *presets.File, stamp presets.Stamp, sentence string) {
	f, stamp, err := presets.Load(d.presets)
	switch {
	case err == nil:
		return f, stamp, ""
	case errors.Is(err, presets.ErrNotExist):
		return &presets.File{}, presets.Stamp{}, ""
	}
	return nil, presets.Stamp{}, presetReadText(err)
}

// presetReadText is the sentence for a file skrá cannot read.
func presetReadText(err error) string {
	var syn *presets.SyntaxError
	if errors.As(err, &syn) {
		return err.Error()
	}
	return "skrá cannot read presets.json: " + strings.TrimRight(err.Error(), ".") + ". Check that skrá may read it."
}

// presetRefusal is an answer that is no success: the status, the sentence, and
// whether the page should offer to replace. Failed says a write went wrong,
// which the action record keeps; a refusal is not recorded.
type presetRefusal struct {
	Status int
	Text   string
	Ask    string
	Failed bool
}

func (e *presetRefusal) Error() string { return e.Text }

func refuse(status int, text string) *presetRefusal {
	return &presetRefusal{Status: status, Text: text}
}

// replyRefusal sends a refusal. 409 is a state the person can fix by
// reloading or by hand, so it reads as a need.
func replyRefusal(w http.ResponseWriter, e *presetRefusal) {
	if e.Ask != "" {
		w.Header().Set("X-Skra-Ask", e.Ask)
	}
	class := ""
	switch {
	case e.Status == http.StatusConflict:
		class = "need"
	case e.Status >= 500:
		class = "bad"
	}
	scanReply(w, e.Status, e.Text, class)
}

// editPresets changes presets.json for a page that opened it with the stamp
// it posts. It refuses a file that cannot be read, and a file that changed
// since, before it runs edit on the file read afresh, and then writes it
// back, refusing when the file changed in between. It returns the new stamp.
// An error from edit is turned into an answer by refuseEdit; the error of
// editPresets is a *presetRefusal.
func (d *desk) editPresets(posted string, edit func(*presets.File) error) (presets.Stamp, *presetRefusal) {
	want, err := presets.ParseStamp(posted)
	if err != nil {
		return presets.Stamp{}, refuse(http.StatusBadRequest, pickStampText)
	}
	f, got, sentence := d.readPresets()
	if sentence != "" {
		return presets.Stamp{}, refuse(http.StatusConflict, sentence)
	}
	if got.String() != want.String() {
		return presets.Stamp{}, refuse(http.StatusConflict, presets.ErrChanged.Error())
	}
	if err := edit(f); err != nil {
		var e *presetRefusal
		if errors.As(err, &e) {
			return presets.Stamp{}, e
		}
		return presets.Stamp{}, refuseEdit(err)
	}
	next, err := presets.Write(d.presets, f, got)
	switch {
	case err == nil:
		return next, nil
	case errors.Is(err, presets.ErrChanged):
		return presets.Stamp{}, refuse(http.StatusConflict, err.Error())
	}
	e := refuse(http.StatusInternalServerError, "Could not write presets.json: "+strings.TrimRight(err.Error(), ".")+". Check that skrá may write there and that the disk has room, then try again.")
	e.Failed = true
	return presets.Stamp{}, e
}

// refuseEdit turns an error of the presets package into an answer, each with
// its own status and its own sentence. A state the person can fix by
// reloading, by choosing another name or by hand is a 409, a file or a body
// that is too big a 413, and what the person typed or picked wrong a 400.
func refuseEdit(err error) *presetRefusal {
	switch {
	case errors.Is(err, presets.ErrNoEntry):
		return refuse(http.StatusNotFound, gonePresetText)
	case errors.Is(err, presets.ErrUnreadableEntry):
		return refuse(http.StatusConflict, strings.TrimRight(err.Error(), ".")+". Fix presets.json by hand.")
	case errors.Is(err, presets.ErrNameTaken), errors.Is(err, presets.ErrChanged):
		return refuse(http.StatusConflict, err.Error())
	case errors.Is(err, presets.ErrTooBig):
		return refuse(http.StatusRequestEntityTooLarge, presets.ErrTooBig.Error())
	case errors.Is(err, presets.ErrBadImport):
		return refuse(http.StatusBadRequest, strings.TrimRight(err.Error(), ".")+". Pick a file that skrá exported, or one preset as a JSON object.")
	case errors.Is(err, presets.ErrCaseOnly), errors.Is(err, presets.ErrTooDeep), errors.Is(err, presets.ErrIntoItself),
		errors.Is(err, presets.ErrNoFolders), errors.Is(err, presets.ErrOtherTree), errors.Is(err, presets.ErrTop),
		errors.Is(err, presets.ErrBadValues):
		return refuse(http.StatusBadRequest, err.Error())
	}
	// What is left is a name that breaks the rules: its error is the rule.
	return refuse(http.StatusBadRequest, err.Error())
}

// --- the list ---

type presetOption struct{ Value, Label string }

// presetListView is the preset select and the folders the save panel offers.
// Problem is the sentence that stands for them when the file cannot be read.
type presetListView struct {
	// Kind is "scan" or "print": the select's id is Kind + "-preset".
	Kind    string
	Stamp   string
	Options []presetOption
	Folders []presetOption
	Problem string
}

func presetValue(path []string) string { return strings.Join(path, presetSep) }

func presetLabel(path []string) string { return strings.Join(path, " ▸ ") }

func hasSep(path []string) bool {
	return slices.ContainsFunc(path, func(n string) bool { return strings.Contains(n, presetSep) })
}

func (s *Server) presetList(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	if d.presetsOff(w) {
		return
	}
	f, stamp, sentence := d.readPresets()
	v := presetListView{Kind: "scan", Stamp: stamp.String(), Problem: sentence}
	if sentence == "" {
		v.Folders = append(v.Folders, presetOption{"", "scan"})
		for _, e := range f.Entries(presets.Scan) {
			if e.Problem != "" || len(e.Ref.Path) == 0 || hasSep(e.Ref.Path) {
				continue
			}
			opt := presetOption{presetValue(e.Ref.Path), presetLabel(e.Ref.Path)}
			if e.Folder {
				v.Folders = append(v.Folders, opt)
			} else {
				v.Options = append(v.Options, opt)
			}
		}
	}
	s.fragment(w, "presets", v, renderFailedText)
}

// printPresetList gives the flat list of print presets, or the sentence for
// a file that cannot be read.
func (d *desk) printPresetList() (opts []presetOption, stamp presets.Stamp, problem string) {
	f, stamp, problem := d.readPresets()
	if problem != "" {
		return nil, stamp, problem
	}
	for _, e := range f.Entries(presets.Print) {
		if e.Problem != "" || e.Folder || len(e.Ref.Path) != 1 || hasSep(e.Ref.Path) {
			continue
		}
		opts = append(opts, presetOption{e.Ref.Path[0], e.Ref.Path[0]})
	}
	return opts, stamp, ""
}

// presetListPrint is the print row's preset select: the flat list, without
// folders.
func (s *Server) presetListPrint(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	if d.presetsOff(w) {
		return
	}
	opts, stamp, problem := d.printPresetList()
	v := presetListView{Kind: "print", Stamp: stamp.String(), Problem: problem, Options: opts}
	s.fragment(w, "presets", v, renderFailedText)
}

// --- the pick ---

// presetField is one field of the form as a preset fills it. A nil Value is
// the form's own default. From names the folder it comes from, "scan" for the
// top, and Own says the preset sets it itself.
type presetField struct {
	Value *string `json:"value"`
	From  string  `json:"from,omitempty"`
	Own   bool    `json:"own,omitempty"`
}

// presetPicked is the answer to a pick. Gone is the printer a print preset
// names when there is no such queue: the row can still take the other values,
// but nothing may be printed on another printer without the person.
type presetPicked struct {
	Fields map[string]presetField `json:"fields"`
	Notes  []string               `json:"notes"`
	Stamp  string                 `json:"stamp"`
	Gone   string                 `json:"gone,omitempty"`
}

// isPreset says the path names a preset, not a folder.
func isPreset(f *presets.File, path []string) bool {
	if len(path) == 0 || f.Scan == nil {
		return false
	}
	d := f.Scan
	for _, n := range path[:len(path)-1] {
		if d = d.Folders[n]; d == nil {
			return false
		}
	}
	_, ok := d.Presets[path[len(path)-1]]
	return ok
}

func (s *Server) listedScanners(ctx context.Context) []escl.Scanner {
	s.scannersMu.Lock()
	list := slices.Clone(s.scanners)
	s.scannersMu.Unlock()
	if len(list) == 0 {
		list, _ = s.listScanners(ctx)
	}
	return list
}

// nearestDPI is the offered resolution closest to want, the higher one of
// two that are as close.
func nearestDPI(offered []choice, want int) (int, bool) {
	best, ok := 0, false
	for _, c := range offered {
		n, err := strconv.Atoi(c.Value)
		if err != nil {
			continue
		}
		if !ok || abs(n-want) < abs(best-want) || (abs(n-want) == abs(best-want) && n > best) {
			best, ok = n, true
		}
	}
	return best, ok
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func offers(seg segView, value string) bool {
	return slices.ContainsFunc(seg.Choices, func(c choice) bool { return c.Value == value })
}

// The words of the form for the values a preset keeps, and back.
var (
	sourceForm  = map[string]string{"glass": "Platen", "feeder": "Feeder", "feeder-duplex": "Duplex"}
	sourceAsked = map[string]string{"glass": "the glass", "feeder": "the feeder", "feeder-duplex": "both sides from the feeder"}
	colorForm   = map[string]string{"color": "RGB24", "gray": "Grayscale8", "bw": "BlackAndWhite1"}
	colorWords  = map[string]string{"color": "color", "gray": "gray", "bw": "black and white"}
	colorKey    = map[string]string{"RGB24": "color", "Grayscale8": "gray", "BlackAndWhite1": "bw"}
)

// turnLabel is the word of a turn in the form and in a note.
func turnLabel(turn string) string {
	switch turn {
	case "none":
		return "as scanned"
	case "a3-90":
		return "A3 90°"
	case "a3-180":
		return "A3 180°"
	case "a3-270":
		return "A3 270°"
	}
	return turn
}

func (s *Server) presetPick(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	if d.presetsOff(w) {
		return
	}
	q := r.URL.Query()
	path := q["p"]
	f, stamp, sentence := d.readPresets()
	if sentence != "" {
		scanReply(w, http.StatusConflict, sentence, "need")
		return
	}
	if !isPreset(f, path) {
		scanReply(w, http.StatusNotFound, noPresetText, "need")
		return
	}
	ref := presets.Ref{Tree: presets.Scan, Path: path}
	resolved, err := f.Resolve(ref)
	if err != nil {
		e := refuseEdit(err)
		scanReply(w, e.Status, e.Text, "need")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
	defer cancel()

	name := path[len(path)-1]
	ans := presetPicked{Fields: map[string]presetField{}, Notes: []string{}, Stamp: stamp.String()}
	note := func(format string, a ...any) {
		n := fmt.Sprintf(format, a...)
		if !slices.Contains(ans.Notes, n) {
			ans.Notes = append(ans.Notes, n)
		}
	}

	// A scan that has pages keeps its scanner and resolution.
	locked := false
	if id := q.Get("session"); id != "" && d.scans != nil {
		if sess, err := d.scans.Get(id); err == nil && len(sess.PageList()) > 0 {
			locked = true
		}
	}

	text := func(rf presets.Resolved) (string, bool) {
		if rf.Value == nil {
			return "", false
		}
		if rf.Key == "resolution" {
			var n int
			if json.Unmarshal(rf.Value, &n) != nil {
				return "", false
			}
			return strconv.Itoa(n), true
		}
		if rf.Key == "searchable" {
			var b bool
			if json.Unmarshal(rf.Value, &b) != nil {
				return "", false
			}
			return strconv.FormatBool(b), true
		}
		var t string
		if json.Unmarshal(rf.Value, &t) != nil {
			return "", false
		}
		return t, true
	}
	values := map[string]presets.Resolved{}
	for _, rf := range resolved {
		values[rf.Key] = rf
		if rf.Warning != "" {
			note("%s: %s. The form's default is used.", name, rf.Warning)
		}
	}

	// The scanner the form will have, for what it offers.
	var target escl.Scanner
	haveTarget := false
	list := s.listedScanners(ctx)
	if t, ok := text(values["scanner"]); ok && !locked {
		if i := slices.IndexFunc(list, func(sc escl.Scanner) bool { return sc.Name == t }); i >= 0 {
			target, haveTarget = list[i], true
			ans.Fields["scanner"] = field(values["scanner"], target.URL)
		} else {
			note("%s names the scanner %q, which is not here.", name, t)
		}
	} else if ok && locked {
		note(sessionLockedTxt)
	}
	if !haveTarget {
		if sc, ok := s.knownScanner(ctx, q.Get("scanner")); ok {
			target, haveTarget = sc, true
		}
	}
	var form scanFormView
	haveForm := false
	if haveTarget {
		if c, err := s.scannerClient(target.URL); err == nil {
			if caps, err := s.scannerCaps(ctx, c, target.URL, false); err == nil {
				form, haveForm = formFor(caps, s.uprightAvailable()), true
			}
		}
	}
	// notOffered puts a field to the form's default, with the note, when the
	// scanner cannot do what the preset asks for. Left alone, the field would
	// keep the value of the preset picked before.
	notOffered := func(key, what string) {
		note("%s asks for %s, which %s does not offer.", name, what, target.Name)
		ans.Fields[key] = field(presets.Resolved{}, "")
	}

	for _, rf := range resolved {
		t, set := text(rf)
		switch rf.Key {
		case "scanner":
			continue // above
		case "source":
			if !set {
				ans.Fields["source"] = field(rf, "")
				continue
			}
			v, ok := sourceForm[t]
			if !ok {
				ans.Fields["source"] = field(presets.Resolved{}, "")
				continue
			}
			if haveForm && !offers(form.Source, v) {
				notOffered("source", sourceAsked[t])
				continue
			}
			ans.Fields["source"] = field(rf, v)
		case "color":
			if !set {
				ans.Fields["color"] = field(rf, "")
				continue
			}
			v, ok := colorForm[t]
			if !ok {
				ans.Fields["color"] = field(presets.Resolved{}, "")
				continue
			}
			if haveForm && !offers(form.Color, v) {
				notOffered("color", colorWords[t])
				continue
			}
			ans.Fields["color"] = field(rf, v)
		case "size":
			if set && haveForm && !offers(form.Size, t) {
				notOffered("size", t)
				continue
			}
			ans.Fields["size"] = field(rf, t)
		case "turn":
			if !set {
				ans.Fields["turn"] = field(rf, "")
				continue
			}
			if t == turnUpright && !s.uprightAvailable() {
				note("%s", (&helper.Missing{Program: "tesseract"}).Error())
				ans.Fields["turn"] = field(presets.Resolved{}, "")
				continue
			}
			if haveForm && !offers(form.Turn, t) {
				notOffered("turn", turnLabel(t))
				continue
			}
			ans.Fields["turn"] = field(rf, t)
		case "resolution":
			if locked {
				if set {
					note(sessionLockedTxt)
				}
				continue
			}
			if set && haveForm && !offers(form.Resolution, t) {
				want, _ := strconv.Atoi(t)
				near, ok := nearestDPI(form.Resolution.Choices, want)
				if !ok {
					notOffered("resolution", t+" dpi")
					continue
				}
				note("%s asks for %s dpi, which %s does not offer. %d dpi is the nearest.", name, t, target.Name, near)
				t = strconv.Itoa(near)
			}
			ans.Fields["resolution"] = field(rf, t)
		case "destination":
			if set && t == "paperless" && d.paperless == nil {
				note(noPaperlessText)
			}
			ans.Fields["destination"] = field(rf, t)
		case "folder":
			if !set {
				ans.Fields["folder"] = field(rf, "")
				continue
			}
			folder, err := d.presetFolder(t)
			if err != nil {
				note("%s names the folder %q, which skrá cannot use: %s Pick the folder again.", name, t, err.Error())
				ans.Fields["folder"] = field(presets.Resolved{}, "")
				continue
			}
			ans.Fields["folder"] = field(rf, folder)
		case "title":
			if set {
				ans.Fields["title"] = field(rf, t)
			}
		case "split_name":
			if set || rf.Own {
				ans.Fields["split_name"] = field(rf, t)
			}
		case "searchable":
			if !set {
				ans.Fields["searchable"] = field(rf, "")
				continue
			}
			if t == "true" && !s.uprightAvailable() {
				note("%s", (&helper.Missing{Program: "tesseract"}).Error())
				ans.Fields["searchable"] = field(presets.Resolved{}, "")
				continue
			}
			ans.Fields["searchable"] = field(rf, t)
		default: // format, document_type, correspondent
			ans.Fields[rf.Key] = field(rf, t)
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(ans)
}

// field is the form's value v for rf. An unset rf, or one that holds null,
// is the default: a nil value.
func field(rf presets.Resolved, v string) presetField {
	if rf.Value == nil {
		return presetField{}
	}
	pf := presetField{Value: &v}
	switch {
	case rf.Own:
		pf.Own = true
	case len(rf.From.Path) == 0:
		pf.From = "scan"
	default:
		pf.From = presetLabel(rf.From.Path)
	}
	return pf
}

// --- saving ---

// presetFormText is a text from a posted form that goes into the file.
func presetFormText(f url.Values, key string) (string, *presetRefusal) {
	v := f.Get(key)
	switch {
	case !utf8.ValidString(v) || strings.ContainsFunc(v, unicode.IsControl):
		return "", refuse(http.StatusBadRequest, "The "+strings.ReplaceAll(key, "_", " ")+" holds a character that cannot be kept.")
	case utf8.RuneCountInString(v) > presetValueRunes:
		return "", refuse(http.StatusBadRequest, fmt.Sprintf("The %s is longer than %d characters.", strings.ReplaceAll(key, "_", " "), presetValueRunes))
	}
	return strings.TrimSpace(v), nil
}

func jsonText(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

// presetValues turns the fields the page posts into the values of a preset.
// With all, every field of the start row and the save row is wanted; without
// it only the keys that are posted, as an update posts the ones that were
// changed by hand.
func (s *Server) presetValues(ctx context.Context, d *desk, f url.Values, all bool) (presets.Values, *presetRefusal) {
	out := presets.Values{}
	bad := func(text string) (presets.Values, *presetRefusal) { return nil, refuse(http.StatusBadRequest, text) }

	if (all || f.Has("scanner")) && f.Get("scanner") != "" {
		sc, ok := s.knownScanner(ctx, f.Get("scanner"))
		if !ok {
			return bad(unknownScanner)
		}
		out["scanner"] = jsonText(sc.Name)
	}
	if all || f.Has("source") {
		req, problem := parseScanForm(url.Values{
			"source": f["source"], "duplex": f["duplex"],
			"color": {"RGB24"}, "resolution": {"300"}, "size": {"A4"},
		})
		if problem != "" {
			return bad(problem)
		}
		switch {
		case req.source == "Platen":
			out["source"] = jsonText("glass")
		case req.duplex:
			out["source"] = jsonText("feeder-duplex")
		default:
			out["source"] = jsonText("feeder")
		}
	}
	if all || f.Has("blank") {
		v := f.Get("blank")
		if v == "" && all {
			if f.Get("duplex") == "true" {
				v = "leave-out"
			} else {
				v = "keep"
			}
		}
		switch v {
		case "":
			if !all {
				out["blank"] = json.RawMessage("null")
			}
		case "leave-out", "keep":
			out["blank"] = jsonText(v)
		default:
			return bad("Pick leave out or keep for blank pages.")
		}
	}
	if all || f.Has("color") {
		word, ok := colorKey[f.Get("color")]
		if !ok {
			return bad("Pick color, gray or black and white.")
		}
		out["color"] = jsonText(word)
	}
	if all || f.Has("resolution") {
		dpi, err := strconv.Atoi(f.Get("resolution"))
		if err != nil || dpi < minDPI || dpi > maxDPI {
			return bad(fmt.Sprintf("Pick a resolution from %d to %d dpi.", minDPI, maxDPI))
		}
		out["resolution"] = json.RawMessage(strconv.Itoa(dpi))
	}
	if all || f.Has("size") {
		if !slices.ContainsFunc(scanSizes, func(p paperSize) bool { return p.Name == f.Get("size") }) {
			return bad("Pick automatic, A4, Letter or A3.")
		}
		out["size"] = jsonText(f.Get("size"))
	}
	if f.Has("turn") {
		v := f.Get("turn")
		if v == "" && all {
			v = "none"
		}
		switch v {
		case "":
			out["turn"] = json.RawMessage("null")
		case "none", "upright", "a3-90", "a3-180", "a3-270":
			out["turn"] = jsonText(v)
		default:
			return bad("Pick as scanned, upright or an A3 turn.")
		}
	}

	dest := f.Get("destination")
	if dest == "" && all {
		dest = "folder"
	}
	switch dest {
	case "", "folder":
	case "paperless":
		if d.paperless == nil {
			return bad(noPaperlessText)
		}
	default:
		return bad("Pick the folder or Paperless.")
	}
	if dest != "" {
		out["destination"] = jsonText(dest)
	}
	// The folder and the format belong to a save to a folder, the type and
	// the correspondent to a send. A save keeps only the ones its destination
	// uses; an update keeps what it is given.
	wantFolder := f.Has("folder") && !all || all && dest == "folder"
	if wantFolder {
		name := f.Get("folder")
		if name == "" && len(d.folders) == 1 {
			name = folderParam(d.folders[0].Path) // the save row has no folder select with one folder
		}
		folder, err := d.presetFolder(name)
		if err != nil {
			return bad(err.Error())
		}
		out["folder"] = jsonText(d.folderWord(folder))
	}
	if f.Has("format") && !all || all && dest == "folder" {
		switch f.Get("format") {
		case "pdf", "png", "jpeg":
			out["format"] = jsonText(f.Get("format"))
		default:
			return bad(pickFormatText)
		}
	}
	if f.Has("split_name") && !all || all && dest == "folder" {
		v, ref := presetFormText(f, "split_name")
		if ref != nil {
			return nil, ref
		}
		if v == "" {
			if !all {
				out["split_name"] = json.RawMessage("null")
			}
		} else {
			if err := scan.CheckSplitName(v); err != nil {
				return nil, refuse(http.StatusBadRequest, err.Error())
			}
			out["split_name"] = jsonText(v)
		}
	}
	if f.Has("searchable") && !all || all && dest == "folder" {
		switch v := f.Get("searchable"); v {
		case "":
			if !all {
				out["searchable"] = json.RawMessage("null")
			}
		case "true", "false":
			out["searchable"] = json.RawMessage(v)
		default:
			return bad("Searchable text is on or off.")
		}
	}
	for _, key := range []string{"document_type", "correspondent"} {
		// A key that is not posted is one the page could not show, as Paperless
		// gave no lists; an empty one is a choice, and clears what the folder
		// gives. Save leaves the null out when the folder gives nothing.
		if !f.Has(key) || all && dest != "paperless" {
			continue
		}
		v, ref := presetFormText(f, key)
		if ref != nil {
			return nil, ref
		}
		if v == "" {
			out[key] = json.RawMessage("null")
			continue
		}
		out[key] = jsonText(v)
	}
	if f.Get("keep_title") == "true" && f.Get("title") != "" {
		v, ref := presetFormText(f, "title")
		if ref != nil {
			return nil, ref
		}
		if v != "" {
			out["title"] = jsonText(v)
		}
	}
	return out, nil
}

// postedForm reads a posted form with a bound on its size.
func postedForm(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, presetFormLimit)
	if err := r.ParseForm(); err != nil {
		reply(w, http.StatusBadRequest, "That form is too big or not readable.")
		return nil, false
	}
	return r.PostForm, true
}

// presetFormValues is the values of a posted form for the tree. A print row
// has no folder and no fields that depend on a destination.
func (s *Server) presetFormValues(ctx context.Context, d *desk, tree presets.Tree, f url.Values, all bool) (presets.Values, *presetRefusal) {
	if tree == presets.Print {
		var has url.Values
		if !all {
			has = d.printPresetHas(f["p"])
		}
		return s.printValues(ctx, f, has, all)
	}
	return s.presetValues(ctx, d, f, all)
}

// askReplace turns the error about a taken name into the question whether to
// replace, when a yes can work: a preset has exactly that name, and replacing
// was not asked for yet. Any other error comes back as it is.
func askReplace(file *presets.File, target presets.Ref, replace bool, err error) error {
	if !errors.Is(err, presets.ErrNameTaken) || replace {
		return err
	}
	taken := isPreset(file, target.Path)
	if target.Tree == presets.Print {
		taken = isPrintPreset(file, target.Path)
	}
	if !taken {
		return err
	}
	e := refuse(http.StatusConflict, fmt.Sprintf("There is already a preset called %q here. Replace it?", target.Path[len(target.Path)-1]))
	e.Ask = "replace"
	return e
}

// presetSave saves the form as a new preset of the tree.
func (s *Server) presetSave(tree presets.Tree) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d := s.desk(r)
		if d.presetsOff(w) {
			return
		}
		f, ok := postedForm(w, r)
		if !ok {
			return
		}
		name := f.Get("name")
		if err := presets.CheckName(name); err != nil {
			reply(w, http.StatusBadRequest, err.Error())
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
		defer cancel()
		values, refusal := s.presetFormValues(ctx, d, tree, f, true)
		if refusal != nil {
			replyRefusal(w, refusal)
			return
		}
		folder := presets.Ref{Tree: tree, Path: f["p"]}
		if tree == presets.Print {
			folder.Path = nil // a print preset has no folder
		}
		replace := f.Get("replace") == "true"
		target := presets.Ref{Tree: tree, Path: append(slices.Clone(folder.Path), name)}
		_, refusal = d.editPresets(f.Get("stamp"), func(file *presets.File) error {
			err := file.Save(folder, name, values, replace)
			if errors.Is(err, presets.ErrNoEntry) {
				return refuse(http.StatusNotFound, goneFolderText)
			}
			return askReplace(file, target, replace, err)
		})
		if refusal != nil {
			if refusal.Failed {
				s.record(r, "preset.save", target.String(), "", refusal)
			}
			replyRefusal(w, refusal)
			return
		}
		s.record(r, "preset.save", target.String(), "", nil)
		reply(w, http.StatusOK, fmt.Sprintf("Saved the preset %q.", name))
	}
}

// presetUpdate writes the changed fields of the form into the preset.
func (s *Server) presetUpdate(tree presets.Tree) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d := s.desk(r)
		if d.presetsOff(w) {
			return
		}
		f, ok := postedForm(w, r)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
		defer cancel()
		values, refusal := s.presetFormValues(ctx, d, tree, f, false)
		if refusal != nil {
			replyRefusal(w, refusal)
			return
		}
		if len(values) == 0 {
			reply(w, http.StatusBadRequest, nothingToSaveTxt)
			return
		}
		target := presets.Ref{Tree: tree, Path: f["p"]}
		_, refusal = d.editPresets(f.Get("stamp"), func(file *presets.File) error {
			return file.Update(target, values)
		})
		if refusal != nil {
			if refusal.Failed {
				s.record(r, "preset.update", target.String(), "", refusal)
			}
			replyRefusal(w, refusal)
			return
		}
		s.record(r, "preset.update", target.String(), "", nil)
		reply(w, http.StatusOK, fmt.Sprintf("Updated the preset %q.", targetName(target.Path)))
	}
}

// --- the print row ---

// printPresetHas is what the print preset at path gives, by field, as a form
// would post it; nothing for one that cannot be read, which the update then
// says itself.
func (d *desk) printPresetHas(path []string) url.Values {
	has := url.Values{}
	f, _, sentence := d.readPresets()
	if sentence != "" {
		return has
	}
	resolved, err := f.Resolve(presets.Ref{Tree: presets.Print, Path: path})
	if err != nil {
		return has
	}
	for _, rf := range resolved {
		if text, ok := resolvedText(rf); ok {
			has.Set(rf.Key, text)
		}
	}
	return has
}

// resolvedText is the value of a preset's field as the row writes it.
func resolvedText(rf presets.Resolved) (string, bool) {
	if rf.Value == nil {
		return "", false
	}
	var v any
	if json.Unmarshal(rf.Value, &v) != nil {
		return "", false
	}
	switch v := v.(type) {
	case string:
		return v, true
	case float64:
		return strconv.Itoa(int(v)), true
	case bool:
		return strconv.FormatBool(v), true
	}
	return "", false
}

// isPrintPreset says the path names a print preset.
func isPrintPreset(f *presets.File, path []string) bool {
	if len(path) != 1 {
		return false
	}
	_, ok := f.Print[path[0]]
	return ok
}

// qualityEnum maps the word a preset keeps to the IPP enum, as a string.
var qualityEnum = map[string]string{"draft": "3", "normal": "4", "high": "5"}

// printPresetAt works out what the print preset at path comes to among the
// queues, for the queue named fallback (the one the row shows). It gives the
// fields and notes the print row shows, the queue the preset chose or the
// fallback, all queues, and whether there is a queue. A refusal is the
// sentence and status to answer with.
func (s *Server) printPresetAt(ctx context.Context, d *desk, path []string, fallback string) (ans presetPicked, target cups.Printer, haveTarget bool, all []cups.Printer, ref *presetRefusal) {
	if d.presets == "" {
		return ans, target, false, nil, refuse(http.StatusNotFound, presetsOffText)
	}
	f, stamp, sentence := d.readPresets()
	if sentence != "" {
		return ans, target, false, nil, refuse(http.StatusConflict, sentence)
	}
	if !isPrintPreset(f, path) {
		return ans, target, false, nil, refuse(http.StatusNotFound, noPresetText)
	}
	resolved, err := f.Resolve(presets.Ref{Tree: presets.Print, Path: path})
	if err != nil {
		return ans, target, false, nil, refuseEdit(err)
	}
	all, err = s.deps.CUPS.Printers(ctx)
	if err != nil {
		return ans, target, false, nil, refuse(http.StatusBadGateway, err.Error())
	}
	labels := shortNames(all)

	name := path[0]
	ans = presetPicked{Fields: map[string]presetField{}, Notes: []string{}, Stamp: stamp.String()}
	note := func(format string, a ...any) {
		n := fmt.Sprintf(format, a...)
		if !slices.Contains(ans.Notes, n) {
			ans.Notes = append(ans.Notes, n)
		}
	}
	values := map[string]presets.Resolved{}
	for _, rf := range resolved {
		values[rf.Key] = rf
		if rf.Warning != "" {
			note("%s: %s. The default is used.", name, rf.Warning)
		}
	}

	// The queue the row will have: the preset's, or the one it shows now.
	if t, ok := resolvedText(values["printer"]); ok {
		if p, found := findQueue(all, t); found {
			target, haveTarget = p, true
			ans.Fields["printer"] = field(values["printer"], p.Name)
		} else {
			ans.Gone = t
			note("%s names the printer %q, which is not here.", name, t)
		}
	}
	if !haveTarget {
		if p, found := findQueue(all, fallback); found && fallback != "" {
			target, haveTarget = p, true
		}
	}
	unlisted := func(what string) {
		note("%s asks for %s, which %s does not list. The default stays.", name, what, labels[target.Name])
	}
	var qo cups.QueueOptions
	paper := ""
	if haveTarget {
		qo = s.queueOptions(ctx, target.Name)
		paper = target.MediaDefault
	}
	sidesVal := ""

	for _, rf := range resolved {
		t, set := resolvedText(rf)
		switch rf.Key {
		case "printer":
			continue // above
		case "sides":
			switch {
			case !set:
				ans.Fields["sides"] = field(presets.Resolved{}, "")
			case haveTarget && !slices.Contains(target.SidesSupported, t):
				unlisted(words("sides", t))
				ans.Fields["sides"] = field(presets.Resolved{}, "")
			default:
				sidesVal = t
				ans.Fields["sides"] = field(rf, t)
			}
		case "color":
			if set && haveTarget && !slices.Contains(target.ColorSupported, t) {
				unlisted(t)
				ans.Fields["color"] = field(presets.Resolved{}, "")
				continue
			}
			ans.Fields["color"] = field(rf, t)
		case "quality":
			enum := qualityEnum[t]
			switch {
			case !set:
				ans.Fields["quality"] = field(rf, "")
			case enum == "":
				ans.Fields["quality"] = field(presets.Resolved{}, "")
			case haveTarget && !slices.ContainsFunc(target.QualitySupported, func(n int) bool { return qualityKey(n) == enum }):
				unlisted(t + " quality")
				ans.Fields["quality"] = field(presets.Resolved{}, "")
			default:
				ans.Fields["quality"] = field(rf, enum)
			}
		case "paper":
			if set && haveTarget && !slices.Contains(target.MediaSupported, t) {
				// Only the queue the preset names is known to have meant this size.
				var named cups.QueueOptions
				if _, ok := ans.Fields["printer"]; ok {
					named = qo
				}
				unlisted(paperWords(named, t) + " paper")
				ans.Fields["paper"] = field(presets.Resolved{}, "")
				continue
			}
			if set {
				paper = t
			}
			ans.Fields["paper"] = field(rf, t)
		case "tray":
			if set && haveTarget && !hasChoice(qo.Trays, t) {
				unlisted(t)
				ans.Fields["tray"] = field(presets.Resolved{}, "")
				continue
			}
			ans.Fields["tray"] = field(rf, t)
		case "type":
			if set && haveTarget && !hasChoice(qo.Types, t) {
				unlisted(t)
				ans.Fields["type"] = field(presets.Resolved{}, "")
				continue
			}
			ans.Fields["type"] = field(rf, t)
		case "borderless":
			switch {
			case !set:
				ans.Fields["borderless"] = field(presets.Resolved{}, "")
			case t != "true":
				ans.Fields["borderless"] = field(rf, "false")
			case edgePaper(qo, paper): // is borderless without being asked
				ans.Fields["borderless"] = field(presets.Resolved{}, "")
			case haveTarget && qo.BorderlessFor(paper) == "":
				note("%s asks for borderless, which %s cannot print on that paper. The default stays.", name, labels[target.Name])
				ans.Fields["borderless"] = field(presets.Resolved{}, "")
			case twoSided(sidesVal):
				note("%s asks for borderless on both sides, which %s cannot print. The default stays.", name, labels[target.Name])
				ans.Fields["borderless"] = field(presets.Resolved{}, "")
			default:
				ans.Fields["borderless"] = field(rf, "true")
			}
		case "pages":
			if set {
				if _, err := ParseRanges(t); err != nil {
					note("%s asks for pages %s, which is not like 1-3, 5. The default stays.", name, t)
					ans.Fields["pages"] = field(presets.Resolved{}, "")
					continue
				}
			}
			ans.Fields["pages"] = field(rf, t)
		case "per_sheet":
			if set {
				if n, err := strconv.Atoi(t); err != nil || !slices.Contains(perSheet, n) {
					ans.Fields["per_sheet"] = field(presets.Resolved{}, "")
					continue
				}
			}
			ans.Fields["per_sheet"] = field(rf, t)
		case "scaling":
			if set && t != "fit" && t != "actual" {
				ans.Fields["scaling"] = field(presets.Resolved{}, "")
				continue
			}
			ans.Fields["scaling"] = field(rf, t)
		default: // copies, hold
			ans.Fields[rf.Key] = field(rf, t)
		}
	}
	if twoSided(sidesVal) && edgePaper(qo, paper) {
		note("%s asks for %s on a borderless paper, which %s cannot print. It prints on one side.", name, words("sides", sidesVal), labels[target.Name])
		ans.Fields["sides"] = field(presets.Resolved{}, "")
	}
	return ans, target, haveTarget, all, nil
}

// printPresetPick says what the print row should show for a preset, in the
// row's own terms: the queue first, and for each other field the queue's
// default when the queue does not list what the preset asks for.
func (s *Server) printPresetPick(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	if d.presetsOff(w) {
		return
	}
	q := r.URL.Query()
	ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
	defer cancel()
	ans, _, _, _, ref := s.printPresetAt(ctx, d, q["p"], q.Get("printer"))
	if ref != nil {
		class := "need"
		if ref.Status >= 500 {
			class = "bad"
		}
		scanReply(w, ref.Status, ref.Text, class)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(ans)
}

// printFieldsOf turns the fields a print preset gives into the form values
// printJobOptions reads. A field left at the queue's default is left out.
func printFieldsOf(p presetPicked) url.Values {
	f := url.Values{}
	for k, pf := range p.Fields {
		if pf.Value != nil {
			f.Set(k, *pf.Value)
		}
	}
	return f
}

// printValues turns the fields the print row posts into the values of a
// preset: those that are posted and not empty, each checked against the queue
// the row shows (queue) or names (printer) when the page says which. An empty
// paper is the printer's default: a save leaves it out, and an update (not
// all) clears the paper the preset had. has is what the preset holds before an
// update, which posts only what changed: borderless depends on the paper and
// the sides, and these may be the preset's.
func (s *Server) printValues(ctx context.Context, f, has url.Values, all bool) (presets.Values, *presetRefusal) {
	out := presets.Values{}
	bad := func(text string) (presets.Values, *presetRefusal) { return nil, refuse(http.StatusBadRequest, text) }

	var target cups.Printer
	haveTarget := false
	for _, key := range []string{"printer", "queue"} {
		name := f.Get(key)
		if name == "" {
			continue
		}
		p, _, err := s.queue(ctx, name)
		switch {
		case errors.Is(err, errNoQueue):
			return nil, refuse(http.StatusNotFound, "There is no queue named "+name+".")
		case err != nil:
			return nil, refuse(http.StatusBadGateway, err.Error())
		}
		if key == "printer" {
			out["printer"] = jsonText(p.Name)
		}
		if key == "printer" || !haveTarget {
			target, haveTarget = p, true
		}
	}
	if v := f.Get("sides"); v != "" {
		if !optionValue.MatchString(v) || haveTarget && !slices.Contains(target.SidesSupported, v) || !slices.Contains(printSides, v) {
			return bad("Pick a sides option the printer offers.")
		}
		out["sides"] = jsonText(v)
	}
	var qo cups.QueueOptions
	if haveTarget {
		qo = s.queueOptions(ctx, target.Name)
	}
	if v := f.Get("color"); v != "" {
		if v != "color" && v != "monochrome" || haveTarget && !slices.Contains(target.ColorSupported, v) {
			return bad("Pick color or gray.")
		}
		out["color"] = jsonText(v)
	}
	if v := f.Get("quality"); v != "" {
		n, err := strconv.Atoi(v)
		word := words("quality", v)
		if err != nil || qualityEnum[word] != v || haveTarget && !slices.Contains(target.QualitySupported, n) {
			return bad(qualityText)
		}
		out["quality"] = jsonText(word)
	}
	if v := f.Get("paper"); v != "" {
		if !paperKeyword.MatchString(v) || haveTarget && !slices.Contains(target.MediaSupported, v) {
			return bad(paperText)
		}
		out["paper"] = jsonText(v)
	} else if !all && f.Has("paper") {
		out["paper"] = json.RawMessage("null")
	}
	if f.Has("tray") {
		v, ref := presetFormText(f, "tray")
		if ref != nil {
			return nil, ref
		}
		switch {
		case v == "":
			if !all {
				out["tray"] = json.RawMessage("null")
			}
		case haveTarget && !hasChoice(qo.Trays, v):
			return bad(trayText)
		default:
			out["tray"] = jsonText(v)
		}
	}
	if f.Has("type") {
		v, ref := presetFormText(f, "type")
		if ref != nil {
			return nil, ref
		}
		switch {
		case v == "":
			if !all {
				out["type"] = json.RawMessage("null")
			}
		case haveTarget && !hasChoice(qo.Types, v):
			return bad(typeText)
		default:
			out["type"] = jsonText(v)
		}
	}
	if f.Has("borderless") {
		switch v := f.Get("borderless"); v {
		case "":
			if !all {
				out["borderless"] = json.RawMessage("null")
			}
		case "true", "false", "yes", "no":
			out["borderless"] = json.RawMessage(strconv.FormatBool(v == "true" || v == "yes"))
		default:
			return bad("Pick borderless yes or no.")
		}
	}
	will := func(key string) string { // what the preset holds after this
		if f.Has(key) {
			return strings.TrimSpace(f.Get(key))
		}
		return has.Get(key)
	}
	paper := cmp.Or(will("paper"), target.MediaDefault)
	if (f.Has("paper") || f.Has("sides")) && twoSided(will("sides")) && edgePaper(qo, paper) {
		return bad(borderlessSidesText)
	}
	if b := will("borderless"); (b == "true" || b == "yes") && (f.Has("borderless") || f.Has("paper") || f.Has("sides")) {
		if twoSided(will("sides")) {
			return bad(borderlessSidesText)
		}
		if haveTarget && qo.BorderlessFor(paper) == "" {
			return bad(borderlessText)
		}
	}
	if f.Has("pages") {
		v, ref := presetFormText(f, "pages")
		if ref != nil {
			return nil, ref
		}
		switch {
		case v == "":
			if !all {
				out["pages"] = json.RawMessage("null")
			}
		default:
			if _, err := ParseRanges(v); err != nil {
				return bad(pagesText)
			}
			out["pages"] = jsonText(v)
		}
	}
	if f.Has("per_sheet") {
		v := strings.TrimSpace(f.Get("per_sheet"))
		switch v {
		case "":
			if !all {
				out["per_sheet"] = json.RawMessage("null")
			}
		default:
			n, err := strconv.Atoi(v)
			if err != nil || !slices.Contains(perSheet, n) {
				return bad(perSheetText)
			}
			out["per_sheet"] = json.RawMessage(strconv.Itoa(n))
		}
	}
	if f.Has("scaling") {
		v := strings.TrimSpace(f.Get("scaling"))
		switch v {
		case "":
			if !all {
				out["scaling"] = json.RawMessage("null")
			}
		case "fit", "actual":
			out["scaling"] = jsonText(v)
		default:
			return bad(scalingText)
		}
	}
	if v := f.Get("copies"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < minCopies || n > maxCopies {
			return bad(copiesText)
		}
		out["copies"] = json.RawMessage(strconv.Itoa(n))
	}
	switch f.Get("hold") {
	case "":
	case "true", "false":
		out["hold"] = json.RawMessage(f.Get("hold"))
	default:
		return bad("Pick whether the job waits in the queue.")
	}
	return out, nil
}

// printSides are the sides keywords a print preset keeps.
var printSides = []string{"one-sided", "two-sided-long-edge", "two-sided-short-edge"}

// paperKeyword is what a media keyword looks like.
var paperKeyword = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`)
