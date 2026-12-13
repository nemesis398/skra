// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/nemesis398/skra/internal/presets"
)

// The Settings tab. Its preset part reads presets.json on every request, as
// the Scan tab does, and changes it through editPresets with the stamp the
// page was drawn from. The tree and the edit panel are fragments that
// skra.js puts into the page.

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
func (s *Server) notWritable() string {
	const write = 2 // W_OK of access(2)
	err := syscall.Access(filepath.Dir(s.deps.Presets), write)
	if err == nil {
		if err = syscall.Access(s.deps.Presets, write); errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	}
	if err == nil {
		return ""
	}
	return fmt.Sprintf("skrá cannot write %s.", s.deps.Presets)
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
}

type settingsTreeView struct {
	Tree     string
	Stamp    string
	Problem  string // the file cannot be read
	ReadOnly string
	Rows     []settingsRow
}

// factWords is a value in the short form of the tree.
func factWords(key string, raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		switch {
		case key == "source" && text == "feeder-duplex":
			return "feeder · both sides"
		case key == "color" && text == "bw":
			return "black and white"
		case key == "destination" && text == "paperless":
			return "Paperless"
		}
		return text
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
		return string(raw) + " copies"
	}
	return string(raw)
}

// shortFacts lists the values an entry sets itself.
func shortFacts(rs []presets.Resolved) string {
	var parts []string
	for _, rf := range rs {
		switch {
		case !rf.Own:
		case rf.Value != nil:
			parts = append(parts, factWords(rf.Key, rf.Value))
		case rf.Warning == "":
			parts = append(parts, rf.Key+": default")
		}
	}
	return strings.Join(parts, " · ")
}

func (s *Server) settingsTree(w http.ResponseWriter, r *http.Request) {
	if s.deps.Presets == "" {
		reply(w, http.StatusNotFound, presetsOffText)
		return
	}
	tree, ok := treeOf(r.URL.Query().Get("t"))
	if !ok {
		reply(w, http.StatusBadRequest, treeAskText)
		return
	}
	f, stamp, sentence := s.readPresets()
	v := settingsTreeView{Tree: tree.String(), Stamp: stamp.String(), Problem: sentence}
	if sentence == "" {
		v.ReadOnly = s.notWritable()
		for _, e := range f.Entries(tree) {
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
			if e.Problem != "" {
				row.Problem += " Fix it in presets.json."
			} else if rs, err := f.Resolve(e.Ref); err == nil {
				row.Facts = shortFacts(rs)
			}
			v.Rows = append(v.Rows, row)
		}
	}
	s.fragment(w, "presetTree", v, renderFailedText)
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
	if s.deps.Presets == "" {
		reply(w, http.StatusNotFound, presetsOffText)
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
	f, stamp, sentence := s.readPresets()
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
		Title: path[len(path)-1], Folder: folder, ReadOnly: s.notWritable(),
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
	for _, fo := range s.folders() {
		folderChoices = append(folderChoices, presetOption{fo.Name, fo.Name})
	}
	fields := presets.ScanFields
	if tree == presets.Print {
		fields = presets.PrintFields
	}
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
				row.Choices = append(row.Choices, presetOption{a, factWords(fd.Key, jsonText(a))})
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
			row.Shown = factWords(fd.Key, rf.Value)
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
	if s.deps.Presets == "" {
		reply(w, http.StatusNotFound, presetsOffText)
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
	if sentence := s.notWritable(); sentence != "" {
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
	_, refusal := s.editPresets(f.Get("stamp"), func(file *presets.File) error {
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
	_, refusal := s.editPresets(f.Get("stamp"), func(file *presets.File) error {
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
