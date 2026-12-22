// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/presets"
	"github.com/nemesis398/skra/internal/scan"
)

// The Settings tab. Its preset part reads presets.json on every request, as
// the Scan tab does, and changes it through editPresets with the stamp the
// page was drawn from. The tree and the edit panel are fragments that
// settings.js puts into the page.

const (
	treeAskText     = "Pick scan or print."
	noFieldText     = "skrá has no preset field called %q."
	shownDefault    = "the form's default"
	settingsMaxShow = 5
)

func (s *Server) settingsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /settings/presets", s.settingsTree)
	mux.HandleFunc("GET /settings/presets/edit", s.settingsEdit)
	mux.HandleFunc("POST /settings/presets/set", s.settingsSet)
	mux.HandleFunc("POST /settings/presets/new", s.settingsNew)
	mux.HandleFunc("POST /settings/presets/rename", s.settingsRename)
	mux.HandleFunc("GET /settings/presets/move", s.settingsMovePreview)
	mux.HandleFunc("POST /settings/presets/move", s.settingsMove)
	mux.HandleFunc("POST /settings/presets/duplicate", s.settingsDuplicate)
	mux.HandleFunc("POST /settings/presets/delete", s.settingsDelete)
	mux.HandleFunc("GET /settings/presets/export", s.settingsExport)
	mux.HandleFunc("POST /settings/presets/import", s.settingsImport)
	s.asnRoutes(mux)
}

// treeOf reads the tree a request is about.
func treeOf(t string) (presets.Tree, bool) {
	switch t {
	case "scan":
		return presets.Scan, true
	case "print":
		return presets.Print, true
	}
	return 0, false
}

// notWritable is the sentence for a presets file skrá cannot write, empty
// when it can. The file is replaced through a temporary file beside it, so
// the directory has to be writable, and a file that is there as well, as
// Write leaves a read-only one alone.
func (d *desk) notWritable() string {
	const write = 2 // W_OK of access(2)
	err := syscall.Access(filepath.Dir(d.presets), write)
	if err == nil {
		if err = syscall.Access(d.presets, write); errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	}
	if err == nil {
		return ""
	}
	return fmt.Sprintf("skrá cannot write %s.", d.presets)
}

// jsonPath is a path as a data attribute holds it.
func jsonPath(path []string) string {
	b, _ := json.Marshal(append([]string{}, path...))
	return string(b)
}

// --- the tree ---

type settingsRow struct {
	Name    string
	Path    string // the path as JSON
	Parent  string // the path of the folder it is in, as JSON
	Depth   int
	Folder  bool
	Facts   string
	Problem string
	Note    string
	Goes    string // what a delete takes with a folder, "3 presets and 1 folder"
}

type settingsTreeView struct {
	Tree     string
	Stamp    string
	Problem  string // the file cannot be read
	ReadOnly string
	Rows     []settingsRow
}

// paperQueues reads the PPD choices of the queues that print presets name
// beside a paper, as only these know the names of own paper sizes. The function
// it gives has the choices for one preset: none when it names no paper, no
// printer or one that is not here. It waits no longer than a page does.
func (s *Server) paperQueues(ctx context.Context, lists ...[]presets.Resolved) func([]presets.Resolved) cups.QueueOptions {
	all := s.known().Printers
	queueOf := func(rs []presets.Resolved) (cups.Printer, bool) {
		var printer, paper string
		for _, rf := range rs {
			switch rf.Key {
			case "printer":
				printer, _ = resolvedText(rf)
			case "paper":
				paper, _ = resolvedText(rf)
			}
		}
		if printer == "" || paper == "" {
			return cups.Printer{}, false
		}
		return findQueue(all, printer)
	}
	var named []cups.Printer
	for _, rs := range lists {
		if p, ok := queueOf(rs); ok {
			named = append(named, p)
		}
	}
	s.warmQueueOptions(ctx, named)
	return func(rs []presets.Resolved) cups.QueueOptions {
		p, ok := queueOf(rs)
		if !ok {
			return cups.QueueOptions{}
		}
		qo, _ := s.readQueueOptions(p.Name)
		return qo
	}
}

// factWords is a value in the short form of the tree. qo are the choices of the
// queue the preset names, for the name of an own paper size.
func factWords(key string, raw json.RawMessage, qo cups.QueueOptions) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		switch {
		case key == "source" && text == "feeder-duplex":
			return "feeder · both sides"
		case key == "color" && text == "bw":
			return "black and white"
		case key == "destination" && text == "paperless":
			return "Paperless"
		case key == "size" && text == "Auto":
			return "automatic"
		case key == "turn":
			return turnLabel(text)
		case key == "paper":
			return paperWords(qo, text)
		}
		return words(key, text)
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		if b {
			return key
		}
		return "no " + key
	}
	switch key {
	case "resolution":
		return string(raw) + " dpi"
	case "copies":
		if string(raw) == "1" {
			return "1 copy"
		}
		return string(raw) + " copies"
	}
	return string(raw)
}

// shortFacts lists the values an entry sets itself.
func shortFacts(rs []presets.Resolved, qo cups.QueueOptions) string {
	var parts, cleared []string
	for _, rf := range rs {
		switch {
		case !rf.Own:
		case rf.Value != nil:
			parts = append(parts, factWords(rf.Key, rf.Value, qo))
		case rf.Warning == "":
			cleared = append(cleared, strings.ReplaceAll(rf.Key, "_", " ")+": default")
		}
	}
	// An imported preset clears all that it does not set; a list of those would
	// push its values out of the row.
	if len(cleared) > 2 {
		cleared = []string{fmt.Sprintf("%d fields: default", len(cleared))}
	}
	return strings.Join(append(parts, cleared...), " · ")
}

func (s *Server) settingsTree(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	if d.presetsOff(w) {
		return
	}
	tree, ok := treeOf(r.URL.Query().Get("t"))
	if !ok {
		reply(w, http.StatusBadRequest, treeAskText)
		return
	}
	f, stamp, sentence := d.readPresets()
	v := settingsTreeView{Tree: tree.String(), Stamp: stamp.String(), Problem: sentence}
	if sentence == "" {
		v.ReadOnly = d.notWritable()
		entries := f.Entries(tree)
		below := countBelow(entries)
		values := make([][]presets.Resolved, len(entries))
		for i, e := range entries {
			if e.Problem == "" {
				values[i], _ = f.Resolve(e.Ref) // nil when it cannot be resolved
			}
		}
		queueOf := s.paperQueues(r.Context(), values...)
		for i, e := range entries {
			row := settingsRow{Folder: e.Folder, Problem: e.Problem, Note: strings.Join(e.Warnings, "; ")}
			n := len(e.Ref.Path)
			if n == 0 {
				// The top of the tree is listed only for a problem of its own.
				if e.Problem == "" {
					continue
				}
				row.Name = tree.String()
			} else {
				row.Name = e.Ref.Path[n-1]
				row.Depth = n - 1
				row.Parent = jsonPath(e.Ref.Path[:n-1])
			}
			row.Path = jsonPath(e.Ref.Path)
			if e.Folder {
				row.Goes = goesText(below[row.Path][0], below[row.Path][1])
			}
			if e.Problem != "" {
				row.Problem += " Fix it in presets.json."
			} else {
				row.Facts = shortFacts(values[i], queueOf(values[i]))
			}
			v.Rows = append(v.Rows, row)
		}
	}
	s.fragment(w, "presetTree", v, renderFailedText)
}

// countBelow counts, per folder, the presets and the folders below it, which
// is what a delete of the folder takes with it. The key is the folder's path
// as jsonPath writes it.
func countBelow(entries []presets.Entry) map[string][2]int {
	out := map[string][2]int{}
	for _, e := range entries {
		for i := 1; i < len(e.Ref.Path); i++ {
			k := jsonPath(e.Ref.Path[:i])
			c := out[k]
			if e.Folder {
				c[1]++
			} else {
				c[0]++
			}
			out[k] = c
		}
	}
	return out
}

// goesText names what a delete takes with a folder, empty when it is empty.
func goesText(presetCount, folderCount int) string {
	var parts []string
	if presetCount > 0 {
		parts = append(parts, plural(presetCount, "preset", "presets"))
	}
	if folderCount > 0 {
		parts = append(parts, plural(folderCount, "folder", "folders"))
	}
	return strings.Join(parts, " and ")
}

// --- the edit panel ---

type editRow struct {
	Key, Label string
	Kind       string // text, enum, int, bool
	Value      string // what the control starts with
	Shown      string // what the field comes to, in words
	Source     string // own, from <folder> or default
	Own        bool
	Choices    []presetOption
	Min, Max   int
	Overrides  string
	Warning    string
}

type settingsEditView struct {
	Tree, Stamp, Path string
	Title, Sub        string
	Folder            bool
	ReadOnly          string
	Rows              []editRow
}

// valueText is a resolved value as a control holds it.
func valueText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return strings.Trim(string(raw), `"`)
}

func (s *Server) settingsEdit(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	if d.presetsOff(w) {
		return
	}
	q := r.URL.Query()
	tree, ok := treeOf(q.Get("t"))
	if !ok {
		reply(w, http.StatusBadRequest, treeAskText)
		return
	}
	path := q["p"]
	if len(path) == 0 {
		reply(w, http.StatusNotFound, noPresetText)
		return
	}
	f, stamp, sentence := d.readPresets()
	if sentence != "" {
		reply(w, http.StatusConflict, sentence)
		return
	}
	ref := presets.Ref{Tree: tree, Path: path}
	resolved, err := f.Resolve(ref)
	if err != nil {
		e := refuseEdit(err)
		reply(w, e.Status, e.Text)
		return
	}
	folder := tree == presets.Scan && !isPreset(f, path)
	v := settingsEditView{
		Tree: tree.String(), Stamp: stamp.String(), Path: jsonPath(path),
		Title: path[len(path)-1], Folder: folder, ReadOnly: d.notWritable(),
	}
	switch {
	case folder:
		v.Sub = "folder"
	case tree == presets.Print:
		v.Sub = "print preset"
	default:
		v.Sub = "scan preset"
	}
	over := map[string][]string{}
	if folder {
		over = s.overrides(f, ref)
	}
	var folderChoices []presetOption
	for _, fo := range d.folders {
		folderChoices = append(folderChoices, presetOption{fo.Name, fo.Name})
	}
	fields := presets.ScanFields
	if tree == presets.Print {
		fields = presets.PrintFields
	}
	qo := s.paperQueues(r.Context(), resolved)(resolved)
	for i, fd := range fields {
		rf := resolved[i]
		row := editRow{
			Key: fd.Key, Label: strings.ReplaceAll(fd.Key, "_", " "), Own: rf.Own, Min: fd.Min, Max: fd.Max,
			Source: "default", Overrides: overrideText(over[fd.Key]),
		}
		switch fd.Kind {
		case presets.Enum:
			row.Kind = "enum"
			for _, a := range fd.Allowed {
				row.Choices = append(row.Choices, presetOption{a, factWords(fd.Key, jsonText(a), qo)})
			}
		case presets.Int:
			row.Kind = "int"
		case presets.Bool:
			row.Kind = "bool"
			row.Choices = []presetOption{{"true", "yes"}, {"false", "no"}}
		default:
			row.Kind = "text"
			if fd.Key == "folder" && len(folderChoices) > 0 {
				row.Kind, row.Choices = "enum", folderChoices
			}
		}
		if rf.Value != nil {
			row.Value = valueText(rf.Value)
			row.Shown = factWords(fd.Key, rf.Value, qo)
		}
		switch {
		case rf.Own:
			row.Source = "own"
			if rf.Value == nil {
				row.Shown = shownDefault // cleared here
			}
		case rf.Value != nil && len(rf.From.Path) == 0:
			row.Source = "from scan"
		case rf.Value != nil:
			row.Source = "from " + presetLabel(rf.From.Path)
		}
		if rf.Warning != "" {
			row.Warning = rf.Warning + ". The form's default is used."
		}
		if row.Kind == "enum" && row.Value != "" && !slices.ContainsFunc(row.Choices, func(o presetOption) bool { return o.Value == row.Value }) {
			row.Choices = append(slices.Clone(row.Choices), presetOption{row.Value, row.Value})
		}
		v.Rows = append(v.Rows, row)
	}
	s.fragment(w, "presetEdit", v, renderFailedText)
}

// overrides lists, per field, the presets below a folder that set it
// themselves, by their path below the folder.
func (s *Server) overrides(f *presets.File, folder presets.Ref) map[string][]string {
	out := map[string][]string{}
	n := len(folder.Path)
	for _, e := range f.Entries(folder.Tree) {
		if e.Folder || e.Problem != "" || len(e.Ref.Path) <= n || !slices.Equal(e.Ref.Path[:n], folder.Path) {
			continue
		}
		rs, err := f.Resolve(e.Ref)
		if err != nil {
			continue
		}
		for _, rf := range rs {
			if rf.Own {
				out[rf.Key] = append(out[rf.Key], presetLabel(e.Ref.Path[n:]))
			}
		}
	}
	return out
}

func overrideText(names []string) string {
	if len(names) == 0 {
		return ""
	}
	shown := names[:min(len(names), settingsMaxShow)]
	text := "set by " + strings.Join(shown, ", ")
	if more := len(names) - len(shown); more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	return text
}

// --- writing ---

// settingsWrite is what every write of the tab starts with: the form, the
// tree and the path, and the refusals that need no look at the file. It
// answers by itself when it refuses.
func (s *Server) settingsWrite(w http.ResponseWriter, r *http.Request) (url.Values, presets.Ref, bool) {
	d := s.desk(r)
	if d.presetsOff(w) {
		return nil, presets.Ref{}, false
	}
	f, ok := postedForm(w, r)
	if !ok {
		return nil, presets.Ref{}, false
	}
	tree, ok := treeOf(f.Get("t"))
	if !ok {
		reply(w, http.StatusBadRequest, treeAskText)
		return nil, presets.Ref{}, false
	}
	if sentence := d.notWritable(); sentence != "" {
		scanReply(w, http.StatusConflict, sentence, "need")
		return nil, presets.Ref{}, false
	}
	return f, presets.Ref{Tree: tree, Path: f["p"]}, true
}

// fieldOf finds a field of a tree by key.
func fieldOf(t presets.Tree, key string) (presets.Field, bool) {
	fields := presets.ScanFields
	if t == presets.Print {
		fields = presets.PrintFields
	}
	i := slices.IndexFunc(fields, func(fd presets.Field) bool { return fd.Key == key })
	if i < 0 {
		return presets.Field{}, false
	}
	return fields[i], true
}

// fieldValue turns what a control posted into the value of a field. An empty
// one clears the field to the form's default.
func fieldValue(fd presets.Field, v string) (json.RawMessage, string) {
	label := strings.ReplaceAll(fd.Key, "_", " ")
	if v == "" {
		return json.RawMessage("null"), ""
	}
	switch fd.Kind {
	case presets.Enum:
		if !slices.Contains(fd.Allowed, v) {
			return nil, fmt.Sprintf("Pick one of %s for the %s.", strings.Join(fd.Allowed, ", "), label)
		}
		return jsonText(v), ""
	case presets.Int:
		n, err := strconv.Atoi(v)
		if err != nil || n < fd.Min || n > fd.Max {
			return nil, fmt.Sprintf("The %s is a whole number from %d to %d.", label, fd.Min, fd.Max)
		}
		return json.RawMessage(strconv.Itoa(n)), ""
	case presets.Bool:
		if v != "true" && v != "false" {
			return nil, fmt.Sprintf("Pick yes or no for the %s.", label)
		}
		return json.RawMessage(v), ""
	}
	switch {
	case !utf8.ValidString(v) || strings.ContainsFunc(v, unicode.IsControl):
		return nil, fmt.Sprintf("The %s holds a character that cannot be kept.", label)
	case utf8.RuneCountInString(v) > presetValueRunes:
		return nil, fmt.Sprintf("The %s is longer than %d characters.", label, presetValueRunes)
	}
	if v = strings.TrimSpace(v); v == "" {
		return json.RawMessage("null"), ""
	}
	if fd.Key == "split_name" {
		if err := scan.CheckSplitName(v); err != nil {
			return nil, err.Error()
		}
	}
	return jsonText(v), ""
}

// targetName is the last name of a path, for a sentence.
func targetName(path []string) string {
	if len(path) == 0 {
		return ""
	}
	return path[len(path)-1]
}

func (s *Server) settingsSet(w http.ResponseWriter, r *http.Request) {
	f, ref, ok := s.settingsWrite(w, r)
	if !ok {
		return
	}
	if len(ref.Path) == 0 {
		reply(w, http.StatusNotFound, noPresetText)
		return
	}
	set := presets.Values{}
	var inherit []string
	for _, key := range slices.Sorted(maps.Keys(f)) {
		name, isSet := strings.CutPrefix(key, "set.")
		if !isSet {
			continue
		}
		fd, known := fieldOf(ref.Tree, name)
		if !known {
			reply(w, http.StatusBadRequest, fmt.Sprintf(noFieldText, name))
			return
		}
		raw, problem := fieldValue(fd, f.Get(key))
		if problem != "" {
			reply(w, http.StatusBadRequest, problem)
			return
		}
		set[name] = raw
	}
	for _, name := range f["inherit"] {
		if _, known := fieldOf(ref.Tree, name); !known {
			reply(w, http.StatusBadRequest, fmt.Sprintf(noFieldText, name))
			return
		}
		if !slices.Contains(inherit, name) {
			inherit = append(inherit, name)
		}
	}
	if len(set) == 0 && len(inherit) == 0 {
		reply(w, http.StatusBadRequest, nothingToSaveTxt)
		return
	}
	var did []string
	if len(set) > 0 {
		did = append(did, "set "+strings.Join(slices.Sorted(maps.Keys(set)), ", "))
	}
	if len(inherit) > 0 {
		slices.Sort(inherit)
		did = append(did, "take over "+strings.Join(inherit, ", "))
	}
	detail := strings.Join(did, "; ")
	_, refusal := s.desk(r).editPresets(f.Get("stamp"), func(file *presets.File) error {
		// An entry that cannot be read is kept as it is, so it is not edited.
		if _, err := file.Resolve(ref); err != nil {
			return err
		}
		return file.Set(ref, set, inherit)
	})
	if refusal != nil {
		if refusal.Failed {
			s.record(r, "preset.set", ref.String(), detail, refusal)
		}
		replyRefusal(w, refusal)
		return
	}
	s.record(r, "preset.set", ref.String(), detail, nil)
	reply(w, http.StatusOK, fmt.Sprintf("Saved %q.", targetName(ref.Path)))
}

func (s *Server) settingsNew(w http.ResponseWriter, r *http.Request) {
	f, parent, ok := s.settingsWrite(w, r)
	if !ok {
		return
	}
	name := f.Get("name")
	isFolder := f.Get("folder") == "true"
	target := presets.Ref{Tree: parent.Tree, Path: append(slices.Clone(parent.Path), name)}
	action := "preset.save"
	if isFolder {
		action = "preset.folder"
	}
	_, refusal := s.desk(r).editPresets(f.Get("stamp"), func(file *presets.File) error {
		var err error
		if isFolder {
			err = file.NewFolder(parent, name)
		} else {
			err = file.Save(parent, name, presets.Values{}, false)
		}
		if errors.Is(err, presets.ErrNoEntry) {
			return refuse(http.StatusNotFound, goneFolderText)
		}
		return err
	})
	if refusal != nil {
		if refusal.Failed {
			s.record(r, action, target.String(), "", refusal)
		}
		replyRefusal(w, refusal)
		return
	}
	s.record(r, action, target.String(), "", nil)
	kind := "preset"
	if isFolder {
		kind = "folder"
	}
	reply(w, http.StatusOK, fmt.Sprintf("Added the %s %q.", kind, name))
}

// --- rename, move, duplicate, delete ---

const (
	toAskText       = "Pick the folder it goes to."
	onlyPresetText  = "Only a preset can be exported. Pick a preset."
	alreadyHereText = "It is already in that folder."
	pickFileText    = "Pick a file to import."
	formUploadText  = "Send the file as a form upload."
	importMax       = 64 << 10
	importFieldMax  = 4 << 10
	importBodyMax   = importMax + 16<<10
)

// toRef reads the folder an action goes to: a JSON list of names, empty for
// the top of the tree.
func toRef(t presets.Tree, raw string) (presets.Ref, bool) {
	var path []string
	if raw == "" || json.Unmarshal([]byte(raw), &path) != nil {
		return presets.Ref{}, false
	}
	return presets.Ref{Tree: t, Path: path}, true
}

// folderGone turns a missing entry into the sentence for the folder it was
// to go into, when that is what is missing.
func folderGone(file *presets.File, to presets.Ref, err error) error {
	if errors.Is(err, presets.ErrNoEntry) && to.Tree == presets.Scan {
		if _, rerr := file.Resolve(to); errors.Is(rerr, presets.ErrNoEntry) {
			return refuse(http.StatusNotFound, goneFolderText)
		}
	}
	return err
}

// settingsApply runs one edit with the stamp the form carries. It answers
// when the edit is refused, recording a write that went wrong, and says
// whether it was done; the caller records and answers the success.
func (s *Server) settingsApply(w http.ResponseWriter, r *http.Request, f url.Values, action string, target presets.Ref, detail string, edit func(*presets.File) error) bool {
	_, refusal := s.desk(r).editPresets(f.Get("stamp"), edit)
	if refusal == nil {
		return true
	}
	if refusal.Failed {
		s.record(r, action, target.String(), detail, refusal)
	}
	replyRefusal(w, refusal)
	return false
}

// settingsEntry is settingsWrite for an action on an entry: it also refuses
// the top of a tree, which has no name to act on.
func (s *Server) settingsEntry(w http.ResponseWriter, r *http.Request) (url.Values, presets.Ref, bool) {
	f, ref, ok := s.settingsWrite(w, r)
	if ok && len(ref.Path) == 0 {
		reply(w, http.StatusNotFound, noPresetText)
		return nil, presets.Ref{}, false
	}
	return f, ref, ok
}

func (s *Server) settingsRename(w http.ResponseWriter, r *http.Request) {
	f, ref, ok := s.settingsEntry(w, r)
	if !ok {
		return
	}
	name := f.Get("name")
	if name == targetName(ref.Path) {
		reply(w, http.StatusBadRequest, nothingToSaveTxt)
		return
	}
	detail := fmt.Sprintf("to %q", name)
	if !s.settingsApply(w, r, f, "preset.rename", ref, detail, func(file *presets.File) error {
		return file.Rename(ref, name)
	}) {
		return
	}
	s.record(r, "preset.rename", ref.String(), detail, nil)
	reply(w, http.StatusOK, fmt.Sprintf("Renamed %q to %q.", targetName(ref.Path), name))
}

type moveRow struct{ Label, From, To string }

type moveView struct {
	Stamp   string
	Summary string
	Same    bool
	Rows    []moveRow
}

// moveValue is one end of a change in words.
func moveValue(raw json.RawMessage) string {
	if raw == nil {
		return shownDefault
	}
	return valueText(raw)
}

func (s *Server) settingsMovePreview(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	if d.presetsOff(w) {
		return
	}
	q := r.URL.Query()
	tree, ok := treeOf(q.Get("t"))
	if !ok {
		reply(w, http.StatusBadRequest, treeAskText)
		return
	}
	path := q["p"]
	if len(path) == 0 {
		reply(w, http.StatusNotFound, noPresetText)
		return
	}
	to, ok := toRef(tree, q.Get("to"))
	if !ok {
		reply(w, http.StatusBadRequest, toAskText)
		return
	}
	file, stamp, sentence := d.readPresets()
	if sentence != "" {
		reply(w, http.StatusConflict, sentence)
		return
	}
	ref := presets.Ref{Tree: tree, Path: path}
	v := moveView{Stamp: stamp.String()}
	var err error
	switch {
	case slices.Equal(path[:len(path)-1], to.Path) && tree == presets.Scan:
		v.Same = true
		v.Summary = alreadyHereText
	case tree == presets.Scan && !isPreset(file, path):
		var refs []presets.Ref
		if refs, err = file.FolderMoveChanges(ref, to); err == nil {
			switch len(refs) {
			case 0:
				v.Summary = "No preset below it changes values."
			case 1:
				v.Summary = "1 preset below it changes values."
			default:
				v.Summary = fmt.Sprintf("%d presets below it change values.", len(refs))
			}
		}
	default:
		var list []presets.Change
		if list, err = file.MoveChanges(ref, to); err == nil {
			v.Summary = "No value changes."
			if len(list) > 0 {
				v.Summary = "It takes on the values of its new folder. These change:"
			}
			for _, c := range list {
				v.Rows = append(v.Rows, moveRow{strings.ReplaceAll(c.Key, "_", " "), moveValue(c.From), moveValue(c.To)})
			}
		}
	}
	if err != nil {
		var e *presetRefusal
		if err = folderGone(file, to, err); !errors.As(err, &e) {
			e = refuseEdit(err)
		}
		replyRefusal(w, e)
		return
	}
	s.fragment(w, "presetMove", v, renderFailedText)
}

func (s *Server) settingsMove(w http.ResponseWriter, r *http.Request) {
	f, ref, ok := s.settingsEntry(w, r)
	if !ok {
		return
	}
	to, ok := toRef(ref.Tree, f.Get("to"))
	if !ok {
		reply(w, http.StatusBadRequest, toAskText)
		return
	}
	if ref.Tree == presets.Scan && slices.Equal(ref.Path[:len(ref.Path)-1], to.Path) {
		reply(w, http.StatusBadRequest, alreadyHereText)
		return
	}
	detail := "to " + to.String()
	if !s.settingsApply(w, r, f, "preset.move", ref, detail, func(file *presets.File) error {
		return folderGone(file, to, file.Move(ref, to))
	}) {
		return
	}
	s.record(r, "preset.move", ref.String(), detail, nil)
	reply(w, http.StatusOK, fmt.Sprintf("Moved %q into %s.", targetName(ref.Path), to.String()))
}

func (s *Server) settingsDuplicate(w http.ResponseWriter, r *http.Request) {
	f, ref, ok := s.settingsEntry(w, r)
	if !ok {
		return
	}
	to, ok := toRef(ref.Tree, f.Get("to"))
	if !ok {
		reply(w, http.StatusBadRequest, toAskText)
		return
	}
	name := f.Get("name")
	target := presets.Ref{Tree: ref.Tree, Path: append(slices.Clone(to.Path), name)}
	detail := "copy of " + ref.String()
	if !s.settingsApply(w, r, f, "preset.duplicate", target, detail, func(file *presets.File) error {
		return folderGone(file, to, file.Duplicate(ref, to, name))
	}) {
		return
	}
	s.record(r, "preset.duplicate", target.String(), detail, nil)
	reply(w, http.StatusOK, fmt.Sprintf("Copied %q as %q.", targetName(ref.Path), name))
}

func (s *Server) settingsDelete(w http.ResponseWriter, r *http.Request) {
	f, ref, ok := s.settingsEntry(w, r)
	if !ok {
		return
	}
	var folder bool
	var goes string
	if !s.settingsApply(w, r, f, "preset.delete", ref, "", func(file *presets.File) error {
		folder = ref.Tree == presets.Scan && !isPreset(file, ref.Path)
		pc, fc, err := file.Delete(ref)
		goes = goesText(pc, fc)
		return err
	}) {
		return
	}
	kind, detail := "preset", ""
	if folder {
		kind = "folder"
		if goes != "" {
			detail = "with " + goes
		}
	}
	s.record(r, "preset.delete", ref.String(), detail, nil)
	text := fmt.Sprintf("Deleted the %s %q", kind, targetName(ref.Path))
	if goes != "" {
		text += " with " + goes + " in it"
	}
	reply(w, http.StatusOK, text+".")
}

// --- export and import ---

func (s *Server) settingsExport(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	if d.presetsOff(w) {
		return
	}
	q := r.URL.Query()
	tree, ok := treeOf(q.Get("t"))
	if !ok {
		reply(w, http.StatusBadRequest, treeAskText)
		return
	}
	path := q["p"]
	if len(path) == 0 {
		reply(w, http.StatusNotFound, noPresetText)
		return
	}
	file, _, sentence := d.readPresets()
	if sentence != "" {
		reply(w, http.StatusConflict, sentence)
		return
	}
	ref := presets.Ref{Tree: tree, Path: path}
	if tree == presets.Scan && file.Scan != nil && !isPreset(file, path) {
		if _, err := file.Resolve(ref); err == nil {
			reply(w, http.StatusBadRequest, onlyPresetText)
			return
		}
	}
	data, err := file.Export(ref)
	if err != nil {
		e := refuseEdit(err)
		reply(w, e.Status, e.Text)
		return
	}
	name := strings.NewReplacer("/", "_", `\`, "_").Replace(targetName(path)) + ".json"
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Write(data)
	s.record(r, "preset.export", ref.String(), "", nil)
}

// readImport reads the multipart body of an import part by part, so that
// nothing of it goes to disk and nothing beyond the limits is read: the
// fields, which stay small, and the file, of which one byte more than may be
// kept is taken so that the presets package can refuse it.
func readImport(w http.ResponseWriter, r *http.Request) (form url.Values, data []byte, filename string, refusal *presetRefusal) {
	r.Body = http.MaxBytesReader(w, r.Body, importBodyMax)
	bad := func(err error) *presetRefusal {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			return refuse(http.StatusRequestEntityTooLarge, presets.ErrTooBig.Error())
		}
		return refuse(http.StatusBadRequest, "That upload is not readable. Pick the file again.")
	}
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, nil, "", refuse(http.StatusBadRequest, formUploadText)
	}
	form = url.Values{}
	haveFile := false
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, "", bad(err)
		}
		if part.FormName() == "file" {
			filename = part.FileName()
			if data, err = io.ReadAll(io.LimitReader(part, importMax+1)); err != nil {
				return nil, nil, "", bad(err)
			}
			// A browser sends an empty part with no file name for a field
			// nothing was picked in.
			haveFile = filename != "" || len(data) > 0
			continue
		}
		b, err := io.ReadAll(io.LimitReader(part, importFieldMax+1))
		if err != nil {
			return nil, nil, "", bad(err)
		}
		if len(b) > importFieldMax {
			return nil, nil, "", refuse(http.StatusBadRequest, "A field of that form is too long.")
		}
		form.Add(part.FormName(), string(b))
	}
	if !haveFile {
		return nil, nil, "", refuse(http.StatusBadRequest, pickFileText)
	}
	return form, data, filename, nil
}

// importName is the name an import takes without one: the file's, without
// .json.
func importName(filename string) string {
	name := path.Base(strings.ReplaceAll(filename, `\`, "/"))
	if name == "." || name == "/" {
		return ""
	}
	if strings.EqualFold(path.Ext(name), ".json") {
		name = name[:len(name)-len(".json")]
	}
	return name
}

func (s *Server) settingsImport(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	if d.presetsOff(w) {
		return
	}
	f, data, filename, refusal := readImport(w, r)
	if refusal != nil {
		replyRefusal(w, refusal)
		return
	}
	tree, ok := treeOf(f.Get("t"))
	if !ok {
		reply(w, http.StatusBadRequest, treeAskText)
		return
	}
	if sentence := d.notWritable(); sentence != "" {
		scanReply(w, http.StatusConflict, sentence, "need")
		return
	}
	folder := presets.Ref{Tree: tree, Path: f["p"]}
	name := f.Get("name")
	if name == "" {
		name = importName(filename)
	}
	replace := f.Get("replace") == "true"
	target := presets.Ref{Tree: tree, Path: append(slices.Clone(folder.Path), name)}
	detail := ""
	if filename != "" {
		detail = fmt.Sprintf("from %q", filename)
	}
	if !s.settingsApply(w, r, f, "preset.import", target, detail, func(file *presets.File) error {
		err := file.Import(folder, name, data, replace)
		return folderGone(file, folder, askReplace(file, target, replace, err))
	}) {
		return
	}
	s.record(r, "preset.import", target.String(), detail, nil)
	// The page has no other way to know the name a file without one was given.
	w.Header().Set("X-Skra-Name", url.PathEscape(name))
	reply(w, http.StatusOK, fmt.Sprintf("Imported the preset %q.", name))
}
