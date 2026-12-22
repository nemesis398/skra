// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nemesis398/skra/internal/config"
	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/escl"
	"github.com/nemesis398/skra/internal/presets"
)

// presetTree is a presets file with the built-ins at the top and two folders,
// one with a folder of its own.
const presetTree = `{
  "version": 1,
  "scan": {
    "settings": {},
    "presets": {
      "Paperwork": {"source": "feeder-duplex", "color": "gray", "resolution": 300, "format": "pdf"},
      "Text document": {"source": "glass", "color": "gray", "resolution": 300, "format": "pdf"},
      "Photo": {"source": "glass", "color": "color", "resolution": 600, "format": "jpeg"}
    },
    "folders": {
      "Versicherungen": {
        "settings": {"source": "feeder-duplex", "resolution": 300, "destination": "paperless", "document_type": "Letter"},
        "presets": {
          "Nordlicht Kasse": {"correspondent": "Nordlicht Kasse"},
          "Allianz": {"correspondent": "Allianz"}
        },
        "folders": {
          "Kranken": {"settings": {}, "presets": {"Barmer": {"correspondent": "Barmer"}}, "folders": {}}
        }
      },
      "Haushalt": {"settings": {"folder": "Haushalt"}, "presets": {"Miete": {"title": "Miete"}}, "folders": {}}
    }
  }
}
`

// presetRig is the scan rig with a presets file holding tree (none when
// empty), and the two scan folders Scans and Haushalt.
func presetRig(t *testing.T, tree string) (rig *scanRig, path string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	rig = newScanRig(t, 3, nil)
	path = filepath.Join(t.TempDir(), "presets.json")
	if tree != "" {
		if err := os.WriteFile(path, []byte(tree), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	own(rig.s).presets = path
	rig.s.cfg.ScanFolders = []config.Folder{
		{Name: "Scans", Path: filepath.Join(home, "Scans")},
		{Name: "Haushalt", Path: filepath.Join(home, "Haushalt")},
	}
	own(rig.s).folders = configFolders(rig.s.cfg)
	return rig, path
}

// withPaperless gives the rig a Paperless that no test calls: the presets
// routes only ask whether there is one.
func withPaperless(rig *scanRig) { own(rig.s).paperless = struct{ Paperless }{} }

func fileStamp(t *testing.T, path string) string {
	t.Helper()
	_, st, err := presets.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.String()
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var optionTag = regexp.MustCompile(`<option value="([^"]*)"[^>]*>([^<]*)</option>`)

// presetOptions are the options of the preset select of the fragment, as
// value and label pairs.
func presetOptions(t *testing.T, body string) [][2]string {
	t.Helper()
	return presetOptionsOf(t, body, "scan-preset")
}

func presetOptionsOf(t *testing.T, body, id string) [][2]string {
	t.Helper()
	i := strings.Index(body, `id="`+id+`"`)
	if i < 0 {
		t.Fatalf("no preset select in:\n%s", body)
	}
	body = body[i:]
	if j := strings.Index(body, "</select>"); j >= 0 {
		body = body[:j]
	}
	var out [][2]string
	for _, m := range optionTag.FindAllStringSubmatch(body, -1) {
		out = append(out, [2]string{m[1], m[2]})
	}
	return out
}

func TestPresetRowListsPresets(t *testing.T) {
	rig, path := presetRig(t, presetTree)
	page := get(rig.h, "/scan").Body.String()
	for _, want := range []string{`data-src="/scan/presets"`, `data-scan="preset"`, `id="preset-panel"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the scan page lacks %q", want)
		}
	}
	rec := get(rig.h, "/scan/presets")
	if rec.Code != 200 {
		t.Fatalf("GET /scan/presets: %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	got := presetOptions(t, body)
	sep := "\x1f"
	want := [][2]string{
		{"", "no preset"},
		{"Haushalt" + sep + "Miete", "Haushalt ▸ Miete"},
		{"Versicherungen" + sep + "Kranken" + sep + "Barmer", "Versicherungen ▸ Kranken ▸ Barmer"},
		{"Versicherungen" + sep + "Allianz", "Versicherungen ▸ Allianz"},
		{"Versicherungen" + sep + "Nordlicht Kasse", "Versicherungen ▸ Nordlicht Kasse"},
		{"Paperwork", "Paperwork"},
		{"Photo", "Photo"},
		{"Text document", "Text document"},
	}
	if len(got) != len(want) {
		t.Fatalf("options = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("option %d = %q, want %q", i, got[i], want[i])
		}
	}
	if !strings.Contains(body, `data-stamp="`+fileStamp(t, path)+`"`) {
		t.Errorf("the select lacks the file's stamp %q:\n%s", fileStamp(t, path), body)
	}
	// The folders the save panel offers: the top first, then every folder.
	folders := body[strings.Index(body, `id="scan-preset-folders"`):]
	for _, w := range []string{`<option value="">scan</option>`, `>Haushalt</option>`, `>Versicherungen</option>`, `>Versicherungen ▸ Kranken</option>`} {
		if !strings.Contains(folders, w) {
			t.Errorf("the folder list lacks %q:\n%s", w, folders)
		}
	}

	// Without a presets path there is no row, no panel and no route.
	none := newScanRig(t, 1, nil)
	page = get(none.h, "/scan").Body.String()
	for _, not := range []string{"/scan/presets", "scan-preset", "preset-panel", `data-scan="preset"`} {
		if strings.Contains(page, not) {
			t.Errorf("without presets the scan page has %q", not)
		}
	}
	if rec := get(none.h, "/scan/presets"); rec.Code != http.StatusNotFound {
		t.Errorf("GET /scan/presets without presets: %d, want 404", rec.Code)
	}
}

func TestScanTabStartsWithoutPreset(t *testing.T) {
	rig, _ := presetRig(t, presetTree)
	for range 2 { // every load, whatever the last one picked
		body := get(rig.h, "/scan/presets").Body.String()
		opts := presetOptions(t, body)
		if len(opts) < 2 || opts[0] != [2]string{"", "no preset"} {
			t.Fatalf("the first option is %q", opts)
		}
		sel := body[strings.Index(body, `id="scan-preset"`):]
		sel = sel[:strings.Index(sel, "</select>")]
		if strings.Count(sel, "selected") != 1 || !strings.Contains(sel, `<option value="" selected>no preset</option>`) {
			t.Errorf("no preset is not the one selected option:\n%s", sel)
		}
	}
	scripts, err := filepath.Glob("../../web/static/*.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range scripts {
		js, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(js), "skra.scan.preset") || strings.Contains(string(js), "skra.print.preset") {
			t.Errorf("%s keeps the preset pick in localStorage", filepath.Base(path))
		}
	}
}

// The print row starts at "no preset" on every load too: the select is drawn
// by the server, with that option the selected one.
func TestPrintRowStartsWithoutPreset(t *testing.T) {
	_, h, _ := printRig(t, printTree)
	for range 2 {
		body := get(h, "/print/presets").Body.String()
		sel := body[strings.Index(body, `id="print-preset"`):]
		sel = sel[:strings.Index(sel, "</select>")]
		if strings.Count(sel, "selected") != 1 || !strings.Contains(sel, `<option value="" selected>no preset</option>`) {
			t.Errorf("no preset is not the one selected option:\n%s", sel)
		}
	}
}

func TestPresetRowSaysTheFileIsBroken(t *testing.T) {
	rig, path := presetRig(t, `{"scan": {`)
	rec := get(rig.h, "/scan/presets")
	if rec.Code != 200 {
		t.Fatalf("GET /scan/presets: %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "presets.json is not valid at line 1:") || !strings.Contains(body, "Fix it by hand; skrá will not overwrite it.") {
		t.Errorf("the row does not say the file is broken:\n%s", body)
	}
	if strings.Contains(body, "<select") || strings.Contains(body, "<option") {
		t.Errorf("the row has a select for a broken file:\n%s", body)
	}
	if rec := get(rig.h, "/scan/form?scanner="+url.QueryEscape(rig.url)); rec.Code != 200 || !strings.Contains(rec.Body.String(), `data-group="source"`) {
		t.Errorf("the scan form: %d %s", rec.Code, rec.Body.String())
	}
	if got := readFile(t, path); got != `{"scan": {` {
		t.Errorf("the file was changed: %q", got)
	}
}

// presetAnswer is /scan/preset's JSON.
type presetAnswer struct {
	Fields map[string]struct {
		Value *string
		From  string
		Own   bool
	}
	Notes []string
	Stamp string
}

func pickPreset(t *testing.T, rig *scanRig, query url.Values) presetAnswer {
	t.Helper()
	rec := get(rig.h, "/scan/preset?"+query.Encode())
	if rec.Code != 200 {
		t.Fatalf("GET /scan/preset?%s: %d: %s", query.Encode(), rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q", ct)
	}
	var a presetAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		t.Fatalf("%v:\n%s", err, rec.Body.String())
	}
	return a
}

func (a presetAnswer) value(key string) string {
	f, ok := a.Fields[key]
	if !ok || f.Value == nil {
		return "<" + map[bool]string{true: "default", false: "absent"}[ok] + ">"
	}
	return *f.Value
}

func TestResolvePresetInFormTerms(t *testing.T) {
	rig, path := presetRig(t, presetTree)
	withPaperless(rig)
	a := pickPreset(t, rig, url.Values{"p": {"Paperwork"}, "scanner": {rig.url}})
	for key, want := range map[string]string{"source": "Duplex", "color": "Grayscale8", "resolution": "300", "format": "pdf"} {
		if got := a.value(key); got != want {
			t.Errorf("Paperwork %s = %q, want %q", key, got, want)
		}
		if f := a.Fields[key]; !f.Own || f.From != "" {
			t.Errorf("Paperwork %s: own %v from %q, want own", key, f.Own, f.From)
		}
	}
	if a.Stamp != fileStamp(t, path) {
		t.Errorf("stamp = %q, want %q", a.Stamp, fileStamp(t, path))
	}
	// What the preset does not set is the form's default, or left alone.
	if got := a.value("size"); got != "<default>" {
		t.Errorf("Paperwork size = %q, want the default", got)
	}
	for _, key := range []string{"scanner", "title"} {
		if got := a.value(key); got != "<absent>" {
			t.Errorf("Paperwork %s = %q, want it left alone", key, got)
		}
	}

	photo := pickPreset(t, rig, url.Values{"p": {"Photo"}, "scanner": {rig.url}})
	for key, want := range map[string]string{"source": "Platen", "color": "RGB24", "resolution": "600", "format": "jpeg"} {
		if got := photo.value(key); got != want {
			t.Errorf("Photo %s = %q, want %q", key, got, want)
		}
	}

	kasse := pickPreset(t, rig, url.Values{"p": {"Versicherungen", "Nordlicht Kasse"}, "scanner": {rig.url}})
	for key, want := range map[string]string{"source": "Duplex", "resolution": "300", "destination": "paperless", "document_type": "Letter", "correspondent": "Nordlicht Kasse"} {
		if got := kasse.value(key); got != want {
			t.Errorf("Nordlicht Kasse %s = %q, want %q", key, got, want)
		}
	}
	if f := kasse.Fields["source"]; f.From != "Versicherungen" || f.Own {
		t.Errorf("Nordlicht Kasse source: from %q own %v, want Versicherungen", f.From, f.Own)
	}
	if f := kasse.Fields["correspondent"]; !f.Own {
		t.Errorf("Nordlicht Kasse correspondent is not its own")
	}
	barmer := pickPreset(t, rig, url.Values{"p": {"Versicherungen", "Kranken", "Barmer"}, "scanner": {rig.url}})
	if f := barmer.Fields["resolution"]; f.From != "Versicherungen" {
		t.Errorf("Barmer resolution from %q", f.From)
	}

	// A folder, a missing preset and a broken file are refused with a sentence.
	for _, q := range []url.Values{{"p": {"Versicherungen"}}, {"p": {"Nothing"}}, {}} {
		if rec := get(rig.h, "/scan/preset?"+q.Encode()); rec.Code != http.StatusNotFound {
			t.Errorf("GET /scan/preset?%s: %d, want 404", q.Encode(), rec.Code)
		}
	}
}

func TestResolvePresetNotes(t *testing.T) {
	tree := `{"version": 1, "scan": {"settings": {}, "presets": {
  "Elsewhere": {"scanner": "Brother MFC-J6975DW", "resolution": 300},
  "Remote": {"destination": "paperless", "folder": "Nowhere"},
  "Five hundred": {"resolution": 500},
  "Strange": {"source": "adf", "color": "gray"},
  "Here": {"scanner": "` + fakeScannerName + `", "folder": "Haushalt"}
}, "folders": {}}}`
	rig, _ := presetRig(t, tree)
	q := func(name string) url.Values { return url.Values{"p": {name}, "scanner": {rig.url}} }

	a := pickPreset(t, rig, q("Elsewhere"))
	if want := `Elsewhere names the scanner "Brother MFC-J6975DW", which is not here.`; !contains(a.Notes, want) {
		t.Errorf("notes = %q, want %q", a.Notes, want)
	}
	if got := a.value("scanner"); got != "<absent>" {
		t.Errorf("an unlisted scanner is set: %q", got)
	}

	a = pickPreset(t, rig, q("Remote"))
	for _, want := range []string{"Paperless is not set up in skrá's config.", `Remote names the folder "Nowhere", which skrá cannot use:`} {
		if !containsPrefix(a.Notes, want) {
			t.Errorf("notes = %q, want %q", a.Notes, want)
		}
	}
	if got := a.value("destination"); got != "paperless" {
		t.Errorf("destination = %q, nothing falls back to the folder", got)
	}
	if got := a.value("folder"); got != "<default>" {
		t.Errorf("an unknown folder = %q, want the default: the folder of an earlier pick must not stay", got)
	}

	a = pickPreset(t, rig, q("Five hundred"))
	if got := a.value("resolution"); got != "600" {
		t.Errorf("resolution = %q, want the nearest, 600", got)
	}
	if want := `Five hundred asks for 500 dpi, which ` + fakeScannerName + ` does not offer. 600 dpi is the nearest.`; !contains(a.Notes, want) {
		t.Errorf("notes = %q, want %q", a.Notes, want)
	}

	a = pickPreset(t, rig, q("Strange"))
	if got := a.value("source"); got != "<default>" {
		t.Errorf("an unknown source = %q, want the default", got)
	}
	if len(a.Notes) != 1 || !strings.Contains(a.Notes[0], `"source" has the value "adf", which skrá does not know`) {
		t.Errorf("notes = %q", a.Notes)
	}

	a = pickPreset(t, rig, q("Here"))
	if len(a.Notes) != 0 {
		t.Errorf("a preset that fits has notes %q", a.Notes)
	}
	if got := a.value("scanner"); got != rig.url {
		t.Errorf("scanner = %q, want %q", got, rig.url)
	}
	if got := a.value("folder"); got != "~/Haushalt" {
		t.Errorf("folder = %q", got)
	}
}

// containsPrefix reports whether a note starts with s.
func containsPrefix(list []string, s string) bool {
	for _, x := range list {
		if strings.HasPrefix(x, s) {
			return true
		}
	}
	return false
}

// What the scanner does not offer goes to the form's default, so that nothing
// of an earlier pick stays in the form.
func TestResolvePresetDefaultsWhatTheScannerLacks(t *testing.T) {
	rig, _ := presetRig(t, `{"version": 1, "scan": {"settings": {}, "presets": {
  "Rich": {"source": "feeder-duplex", "color": "color", "resolution": 600, "size": "A3", "format": "png"}
}, "folders": {}}}`)
	q := url.Values{"p": {"Rich"}, "scanner": {rig.url}}
	rig.s.scanCaps[rig.url] = escl.Caps{Sources: []escl.Source{{Name: "Platen"}}, Colors: []string{"Grayscale8"}, MaxWidth: 2480, MaxHeight: 3508}
	a := pickPreset(t, rig, q)
	for _, key := range []string{"source", "color", "resolution", "size"} {
		if got := a.value(key); got != "<default>" {
			t.Errorf("%s = %q, want the default", key, got)
		}
	}
	if got := a.value("format"); got != "png" {
		t.Errorf("format = %q, want png: it is no matter of the scanner", got)
	}
	for _, what := range []string{"both sides from the feeder", "color", "600 dpi", "A3"} {
		if want := "Rich asks for " + what + ", which " + fakeScannerName + " does not offer."; !contains(a.Notes, want) {
			t.Errorf("notes = %q, want %q", a.Notes, want)
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// A scan with pages keeps its scanner and resolution: the pick fills the rest
// and says so.
func TestResolvePresetWhileAScanHasPages(t *testing.T) {
	rig, _ := presetRig(t, presetTree)
	sess := addPages(t, rig.s.deps.Scans, rig.url, 2)
	a := pickPreset(t, rig, url.Values{"p": {"Photo"}, "scanner": {rig.url}, "session": {sess.ID}})
	for _, key := range []string{"scanner", "resolution"} {
		if _, ok := a.Fields[key]; ok {
			t.Errorf("%s is filled while the scan has pages", key)
		}
	}
	if got := a.value("source"); got != "Platen" {
		t.Errorf("source = %q, want Platen", got)
	}
	if !contains(a.Notes, "Scanner and resolution stay as this scan started.") {
		t.Errorf("notes = %q", a.Notes)
	}
	// A session that is gone, or one with no page, fixes nothing.
	a = pickPreset(t, rig, url.Values{"p": {"Photo"}, "scanner": {rig.url}, "session": {strings.Repeat("0", 32)}})
	if got := a.value("resolution"); got != "600" || len(a.Notes) != 0 {
		t.Errorf("a gone session: resolution %q, notes %q", got, a.Notes)
	}
}

// saveRow is what the save row posts for a feeder scan in gray at 300 dpi to
// Paperless, with the folder half of the row left as the page had it.
func saveRow(rig *scanRig, path string, extra url.Values) url.Values {
	f := url.Values{
		"p": {"Versicherungen"}, "name": {"Neu"}, "stamp": {""},
		"scanner": {rig.url}, "source": {"Feeder"}, "duplex": {"true"}, "color": {"Grayscale8"},
		"resolution": {"300"}, "size": {"A4"}, "destination": {"paperless"},
		"folder": {"~/Scans"}, "format": {"pdf"}, "document_type": {"Letter"}, "correspondent": {"Neu GmbH"},
		"title": {"Rechnung"},
	}
	for k, v := range extra {
		f[k] = v
	}
	return f
}

func ownValues(t *testing.T, path string, ref ...string) presets.Values {
	t.Helper()
	f, _, err := presets.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	d := f.Scan
	for _, n := range ref[:len(ref)-1] {
		d = d.Folders[n]
	}
	v, ok := d.Presets[ref[len(ref)-1]]
	if !ok {
		t.Fatalf("no preset %v in:\n%s", ref, readFile(t, path))
	}
	return v
}

func keysOf(v presets.Values) []string {
	var out []string
	for k := range v {
		out = append(out, k)
	}
	return sortedStrings(out)
}

func sortedStrings(s []string) []string {
	for i := range s {
		for j := i + 1; j < len(s); j++ {
			if s[j] < s[i] {
				s[i], s[j] = s[j], s[i]
			}
		}
	}
	return s
}

func TestSaveAsPresetFromTheSaveRow(t *testing.T) {
	t.Run("Paperless", func(t *testing.T) {
		rig, path := presetRig(t, presetTree)
		withPaperless(rig)
		form := saveRow(rig, path, url.Values{"stamp": {fileStamp(t, path)}})
		rec := postTo(rig.s, rig.h, "/presets/scan/save", form)
		if rec.Code != 200 {
			t.Fatalf("save: %d: %s", rec.Code, rec.Body.String())
		}
		got := ownValues(t, path, "Versicherungen", "Neu")
		// The folder gives the source, the resolution, the destination and the
		// type; the folder half of the row is not stored for Paperless, and
		// the title only with keep_title.
		if want := []string{"blank", "color", "correspondent", "scanner", "size"}; strings.Join(keysOf(got), " ") != strings.Join(want, " ") {
			t.Errorf("stored keys = %v, want %v\n%s", keysOf(got), want, readFile(t, path))
		}
		if string(got["blank"]) != `"leave-out"` || string(got["color"]) != `"gray"` || string(got["correspondent"]) != `"Neu GmbH"` || string(got["scanner"]) != `"`+fakeScannerName+`"` || string(got["size"]) != `"A4"` {
			t.Errorf("stored values = %v", got)
		}
		ev := lastEvent(t, rig.s)
		if ev.Action != "preset.save" || ev.Target != "scan ▸ Versicherungen ▸ Neu" || !ev.OK || ev.Actor != "mika" {
			t.Errorf("event = %+v", ev)
		}
	})
	t.Run("keep the title", func(t *testing.T) {
		rig, path := presetRig(t, presetTree)
		withPaperless(rig)
		form := saveRow(rig, path, url.Values{"stamp": {fileStamp(t, path)}, "keep_title": {"true"}})
		if rec := postTo(rig.s, rig.h, "/presets/scan/save", form); rec.Code != 200 {
			t.Fatalf("save: %d: %s", rec.Code, rec.Body.String())
		}
		if got := ownValues(t, path, "Versicherungen", "Neu"); string(got["title"]) != `"Rechnung"` {
			t.Errorf("stored = %v, want the title", got)
		}
	})
	t.Run("Folder", func(t *testing.T) {
		rig, path := presetRig(t, presetTree)
		withPaperless(rig)
		form := saveRow(rig, path, url.Values{"p": {}, "name": {"Büro 📎"}, "stamp": {fileStamp(t, path)}, "destination": {"folder"},
			"folder": {"~/Haushalt"}, "format": {"png"}, "document_type": {"Letter"}})
		if rec := postTo(rig.s, rig.h, "/presets/scan/save", form); rec.Code != 200 {
			t.Fatalf("save: %d: %s", rec.Code, rec.Body.String())
		}
		got := ownValues(t, path, "Büro 📎")
		// Nothing above gives anything at the top, so every field is stored,
		// the form's defaults too; the type and correspondent are not.
		want := []string{"blank", "color", "destination", "folder", "format", "resolution", "scanner", "size", "source"}
		if strings.Join(keysOf(got), " ") != strings.Join(want, " ") {
			t.Errorf("stored keys = %v, want %v", keysOf(got), want)
		}
		if string(got["blank"]) != `"leave-out"` || string(got["source"]) != `"feeder-duplex"` || string(got["resolution"]) != `300` || string(got["folder"]) != `"Haushalt"` || string(got["format"]) != `"png"` {
			t.Errorf("stored values = %v", got)
		}
		if ev := lastEvent(t, rig.s); ev.Target != "scan ▸ Büro 📎" {
			t.Errorf("target = %q", ev.Target)
		}
	})
	t.Run("one folder and no folder posted", func(t *testing.T) {
		rig, path := presetRig(t, presetTree)
		rig.s.cfg.ScanFolders = rig.s.cfg.ScanFolders[:1]
		own(rig.s).folders = configFolders(rig.s.cfg)
		form := saveRow(rig, path, url.Values{"stamp": {fileStamp(t, path)}, "destination": {"folder"}})
		form.Del("folder")
		if rec := postTo(rig.s, rig.h, "/presets/scan/save", form); rec.Code != 200 {
			t.Fatalf("save: %d: %s", rec.Code, rec.Body.String())
		}
		if got := ownValues(t, path, "Versicherungen", "Neu"); string(got["folder"]) != `"Scans"` {
			t.Errorf("stored folder = %s, want the one folder", got["folder"])
		}
	})
	t.Run("an empty type clears the folder's", func(t *testing.T) {
		rig, path := presetRig(t, presetTree)
		withPaperless(rig)
		form := saveRow(rig, path, url.Values{"stamp": {fileStamp(t, path)}, "document_type": {""}, "correspondent": {""}})
		if rec := postTo(rig.s, rig.h, "/presets/scan/save", form); rec.Code != 200 {
			t.Fatalf("save: %d: %s", rec.Code, rec.Body.String())
		}
		got := ownValues(t, path, "Versicherungen", "Neu")
		if string(got["document_type"]) != "null" {
			t.Errorf("stored = %v, want document_type null", got)
		}
		if _, ok := got["correspondent"]; ok {
			t.Errorf("an empty correspondent is stored: %v", got)
		}
	})
	withCorrespondent := strings.Replace(presetTree, `"document_type": "Letter"}`, `"document_type": "Letter", "correspondent": "Nordlicht Kasse"}`, 1)
	t.Run("an empty correspondent clears the folder's", func(t *testing.T) {
		rig, path := presetRig(t, withCorrespondent)
		withPaperless(rig)
		form := saveRow(rig, path, url.Values{"stamp": {fileStamp(t, path)}, "correspondent": {""}})
		if rec := postTo(rig.s, rig.h, "/presets/scan/save", form); rec.Code != 200 {
			t.Fatalf("save: %d: %s", rec.Code, rec.Body.String())
		}
		if got := ownValues(t, path, "Versicherungen", "Neu"); string(got["correspondent"]) != "null" {
			t.Errorf("stored = %v, want correspondent null, or the preset sends as the folder's", got)
		}
	})
	t.Run("without the Paperless lists the folder's values stay", func(t *testing.T) {
		rig, path := presetRig(t, withCorrespondent)
		withPaperless(rig)
		form := saveRow(rig, path, url.Values{"stamp": {fileStamp(t, path)}})
		form.Del("document_type")
		form.Del("correspondent")
		if rec := postTo(rig.s, rig.h, "/presets/scan/save", form); rec.Code != 200 {
			t.Fatalf("save: %d: %s", rec.Code, rec.Body.String())
		}
		got := ownValues(t, path, "Versicherungen", "Neu")
		for _, key := range []string{"document_type", "correspondent"} {
			if v, ok := got[key]; ok {
				t.Errorf("%s = %s is stored, though the form could not show it", key, v)
			}
		}
	})
}

func TestSaveAsPresetRefusals(t *testing.T) {
	post := func(rig *scanRig, form url.Values) *httptest.ResponseRecorder {
		return postTo(rig.s, rig.h, "/presets/scan/save", form)
	}
	t.Run("a taken name", func(t *testing.T) {
		rig, path := presetRig(t, presetTree)
		withPaperless(rig)
		before := readFile(t, path)
		form := saveRow(rig, path, url.Values{"stamp": {fileStamp(t, path)}, "name": {"Nordlicht Kasse"}})
		rec := post(rig, form)
		if want := `There is already a preset called "Nordlicht Kasse" here. Replace it?`; rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
			t.Fatalf("taken name: %d %q, want 409 %q", rec.Code, rec.Body.String(), want)
		}
		if rec.Header().Get("X-Skra-Ask") != "replace" {
			t.Errorf("X-Skra-Ask = %q, want replace", rec.Header().Get("X-Skra-Ask"))
		}
		if readFile(t, path) != before {
			t.Error("a refused save changed the file")
		}
		form.Set("replace", "true")
		if rec := post(rig, form); rec.Code != 200 {
			t.Fatalf("replace: %d %s", rec.Code, rec.Body.String())
		}
		if got := ownValues(t, path, "Versicherungen", "Nordlicht Kasse"); string(got["correspondent"]) != `"Neu GmbH"` {
			t.Errorf("the preset was not replaced: %v", got)
		}
	})
	t.Run("a stale stamp", func(t *testing.T) {
		rig, path := presetRig(t, presetTree)
		withPaperless(rig)
		stamp := fileStamp(t, path)
		if err := os.WriteFile(path, []byte(presetTree+" "), 0o600); err != nil {
			t.Fatal(err)
		}
		before := readFile(t, path)
		rec := post(rig, saveRow(rig, path, url.Values{"stamp": {stamp}}))
		if want := "The presets changed since you opened this. Reload and try again."; rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
			t.Fatalf("stale stamp: %d %q, want 409 %q", rec.Code, rec.Body.String(), want)
		}
		if readFile(t, path) != before {
			t.Error("a stale save changed the file")
		}
	})
	t.Run("a broken file", func(t *testing.T) {
		rig, path := presetRig(t, `{"scan": {`)
		withPaperless(rig)
		rec := post(rig, saveRow(rig, path, url.Values{"stamp": {"none"}}))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "presets.json is not valid at line 1:") {
			t.Fatalf("broken file: %d %q", rec.Code, rec.Body.String())
		}
		if got := readFile(t, path); got != `{"scan": {` {
			t.Errorf("the broken file was changed: %q", got)
		}
	})
	t.Run("a bad name, folder, value or stamp", func(t *testing.T) {
		rig, path := presetRig(t, presetTree)
		withPaperless(rig)
		before := readFile(t, path)
		stamp := fileStamp(t, path)
		for name, form := range map[string]url.Values{
			"name":       saveRow(rig, path, url.Values{"stamp": {stamp}, "name": {"a▸b"}}),
			"empty name": saveRow(rig, path, url.Values{"stamp": {stamp}, "name": {""}}),
			"folder":     saveRow(rig, path, url.Values{"stamp": {stamp}, "p": {"Nowhere"}}),
			"resolution": saveRow(rig, path, url.Values{"stamp": {stamp}, "resolution": {"50"}}),
			"source":     saveRow(rig, path, url.Values{"stamp": {stamp}, "source": {"Tray"}}),
			"scanner":    saveRow(rig, path, url.Values{"stamp": {stamp}, "scanner": {"http://127.0.0.1:1/eSCL"}}),
			"stamp":      saveRow(rig, path, url.Values{"stamp": {"x"}}),
		} {
			rec := post(rig, form)
			if rec.Code < 400 || rec.Code >= 500 || strings.TrimSpace(rec.Body.String()) == "" {
				t.Errorf("%s: %d %q, want a 4xx with a sentence", name, rec.Code, rec.Body.String())
			}
		}
		if readFile(t, path) != before {
			t.Error("a refused save changed the file")
		}
	})
	t.Run("Paperless that is not set up", func(t *testing.T) {
		rig, path := presetRig(t, presetTree)
		rec := post(rig, saveRow(rig, path, url.Values{"stamp": {fileStamp(t, path)}}))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Paperless is not set up in skrá's config.") {
			t.Errorf("no Paperless: %d %q", rec.Code, rec.Body.String())
		}
	})
	t.Run("a file that is not there", func(t *testing.T) {
		rig, path := presetRig(t, "")
		withPaperless(rig)
		rec := post(rig, saveRow(rig, path, url.Values{"p": {}, "stamp": {"none"}}))
		if rec.Code != 200 {
			t.Fatalf("save into no file: %d %s", rec.Code, rec.Body.String())
		}
		ownValues(t, path, "Neu")
	})
}

func TestUpdatePresetWritesOnlyThePreset(t *testing.T) {
	rig, path := presetRig(t, presetTree)
	withPaperless(rig)
	f, _, err := presets.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	folderBefore, _ := json.Marshal(f.Scan.Folders["Versicherungen"].Settings)

	form := url.Values{"p": {"Versicherungen", "Nordlicht Kasse"}, "stamp": {fileStamp(t, path)},
		"resolution": {"200"}, "source": {"Platen"}, "duplex": {"false"}, "document_type": {""}}
	rec := postTo(rig.s, rig.h, "/presets/scan/update", form)
	if rec.Code != 200 {
		t.Fatalf("update: %d: %s", rec.Code, rec.Body.String())
	}
	got := ownValues(t, path, "Versicherungen", "Nordlicht Kasse")
	if want := []string{"correspondent", "document_type", "resolution", "source"}; strings.Join(keysOf(got), " ") != strings.Join(want, " ") {
		t.Errorf("keys = %v, want %v", keysOf(got), want)
	}
	if string(got["resolution"]) != "200" || string(got["source"]) != `"glass"` || string(got["document_type"]) != "null" || string(got["correspondent"]) != `"Nordlicht Kasse"` {
		t.Errorf("values = %v", got)
	}
	f, _, err = presets.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if after, _ := json.Marshal(f.Scan.Folders["Versicherungen"].Settings); string(after) != string(folderBefore) {
		t.Errorf("the folder changed: %s, was %s", after, folderBefore)
	}
	if ev := lastEvent(t, rig.s); ev.Action != "preset.update" || ev.Target != "scan ▸ Versicherungen ▸ Nordlicht Kasse" || !ev.OK {
		t.Errorf("event = %+v", ev)
	}

	// A preset that is gone, and a stale stamp, are refused.
	form.Set("p", "Nothing")
	form.Set("stamp", fileStamp(t, path))
	if rec := postTo(rig.s, rig.h, "/presets/scan/update", form); rec.Code != http.StatusNotFound {
		t.Errorf("update of a missing preset: %d %q", rec.Code, rec.Body.String())
	}
	form = url.Values{"p": {"Photo"}, "stamp": {"1.2.3"}, "resolution": {"200"}}
	if rec := postTo(rig.s, rig.h, "/presets/scan/update", form); rec.Code != http.StatusConflict {
		t.Errorf("update with a stale stamp: %d %q", rec.Code, rec.Body.String())
	}
}

func TestPresetsNeedTheGuard(t *testing.T) {
	rig, path := presetRig(t, presetTree)
	withPaperless(rig)
	before := readFile(t, path)
	for _, route := range []string{"/presets/scan/save", "/presets/scan/update"} {
		form := saveRow(rig, path, url.Values{"stamp": {fileStamp(t, path)}})
		req := httptest.NewRequest("POST", route, strings.NewReader(form.Encode()))
		req.Host = "127.0.0.1:7631"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		rig.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s without the token: %d, want 403", route, rec.Code)
		}
		req.Header.Set("X-Skra-Token", "wrong")
		rec = httptest.NewRecorder()
		rig.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s with a wrong token: %d, want 403", route, rec.Code)
		}
	}
	if readFile(t, path) != before {
		t.Error("a refused request changed the file")
	}
}

// --- print presets ---

const printTree = `{
  "version": 1,
  "print": {"presets": {
    "Draft": {"quality": "draft", "color": "monochrome"},
    "Both sides gray": {"sides": "two-sided-long-edge", "color": "monochrome"},
    "Gone": {"printer": "Nowhere", "sides": "two-sided-long-edge", "copies": 2},
    "Other A5": {"printer": "Other-Queue", "paper": "iso_a5_148x210mm", "quality": "high", "hold": true, "sides": "one-sided"},
    "Small": {"paper": "iso_a6_105x148mm", "copies": 3},
    "Short": {"sides": "two-sided-short-edge"}
  }}
}
`

// printRig is a server over two queues with a presets file holding tree
// (none when empty): Virtual-MFC lists everything, Other-Queue next to nothing.
func printRig(t *testing.T, tree string) (s *Server, h http.Handler, path string) {
	t.Helper()
	main := withOptions()
	main.SidesSupported = []string{"one-sided", "two-sided-long-edge", "two-sided-short-edge"}
	main.ColorSupported = []string{"monochrome", "color"}
	other := brother()
	other.Name, other.Info = "Other-Queue", "Other"
	other.SidesSupported = []string{"one-sided"}
	other.ColorSupported = []string{"monochrome"}
	var qo cups.QueueOptions
	_, qo = printQueueWithOptions()
	s, h = actionServer(t, &fakeCUPS{printers: []cups.Printer{main, other}, def: "Virtual-MFC",
		options: map[string]cups.QueueOptions{main.Name: qo}})
	path = filepath.Join(t.TempDir(), "presets.json")
	if tree != "" {
		if err := os.WriteFile(path, []byte(tree), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	own(s).presets = path
	return s, h, path
}

func TestPrintPresetRow(t *testing.T) {
	s, h, path := printRig(t, printTree)
	page := get(h, "/").Body.String()
	for _, want := range []string{`id="print-presets"`, `data-src="/print/presets"`, `data-preset="save"`, `id="preset-panel"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the overview lacks %q", want)
		}
	}
	rec := get(h, "/print/presets")
	if rec.Code != 200 {
		t.Fatalf("GET /print/presets: %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	want := [][2]string{{"", "no preset"}, {"Both sides gray", "Both sides gray"}, {"Draft", "Draft"}, {"Gone", "Gone"},
		{"Other A5", "Other A5"}, {"Short", "Short"}, {"Small", "Small"}}
	got := presetOptionsOf(t, body, "print-preset")
	if len(got) != len(want) {
		t.Fatalf("options = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("option %d = %q, want %q", i, got[i], want[i])
		}
	}
	if !strings.Contains(body, `data-stamp="`+fileStamp(t, path)+`"`) {
		t.Errorf("no stamp in:\n%s", body)
	}
	if strings.Contains(body, "folders") || strings.Contains(body, `id="scan-preset`) {
		t.Errorf("the print row has folders or the scan select:\n%s", body)
	}

	// A file that cannot be read says so, in place of the select.
	if err := os.WriteFile(path, []byte(`{"print": {`), 0o600); err != nil {
		t.Fatal(err)
	}
	body = get(h, "/print/presets").Body.String()
	if !strings.Contains(body, "line 1") || strings.Contains(body, "<select") {
		t.Errorf("a broken file gives:\n%s", body)
	}

	// Without presets there is no row, and the route is off.
	own(s).presets = ""
	if page := get(h, "/").Body.String(); strings.Contains(page, `id="print-presets"`) || strings.Contains(page, `id="preset-panel"`) {
		t.Error("the overview has a preset row without presets")
	}
	if rec := get(h, "/print/presets"); rec.Code != 404 {
		t.Errorf("GET /print/presets without presets: %d", rec.Code)
	}
}

type printPick struct {
	presetAnswer
	code int
}

func pickPrint(t *testing.T, h http.Handler, name, printer string) printPick {
	t.Helper()
	q := url.Values{"p": {name}, "printer": {printer}}
	rec := get(h, "/print/preset?"+q.Encode())
	if rec.Code != 200 {
		return printPick{code: rec.Code, presetAnswer: presetAnswer{Notes: []string{rec.Body.String()}}}
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q", ct)
	}
	var a presetAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		t.Fatalf("%v:\n%s", err, rec.Body.String())
	}
	return printPick{presetAnswer: a, code: 200}
}

func TestResolvePrintPreset(t *testing.T) {
	_, h, path := printRig(t, printTree)
	a := pickPrint(t, h, "Draft", "Virtual-MFC")
	if a.code != 200 {
		t.Fatalf("pick: %d %v", a.code, a.Notes)
	}
	for k, want := range map[string]string{"quality": "3", "color": "monochrome", "sides": "<default>", "paper": "<default>", "printer": "<absent>", "copies": "<default>", "hold": "<default>"} {
		if got := a.value(k); got != want {
			t.Errorf("Draft %s = %q, want %q", k, got, want)
		}
	}
	if f := a.Fields["quality"]; !f.Own || f.From != "" {
		t.Errorf("quality = %+v, want own", f)
	}
	if len(a.Notes) != 0 || a.Stamp != fileStamp(t, path) {
		t.Errorf("notes %q, stamp %q", a.Notes, a.Stamp)
	}

	// A preset's own queue is switched to, and what that queue lists decides.
	a = pickPrint(t, h, "Other A5", "Virtual-MFC")
	if a.value("printer") != "Other-Queue" || a.value("hold") != "true" || a.value("sides") != "one-sided" {
		t.Errorf("Other A5 = %+v", a.Fields)
	}
	if a.value("paper") != "<default>" || a.value("quality") != "<default>" {
		t.Errorf("Other A5 keeps paper %q and quality %q, which Other does not list", a.value("paper"), a.value("quality"))
	}
	if !contains(a.Notes, `Other A5 asks for A5 paper, which Other does not list. The default stays.`) ||
		!contains(a.Notes, `Other A5 asks for high quality, which Other does not list. The default stays.`) {
		t.Errorf("notes = %q", a.Notes)
	}
}

func TestResolvePrintPresetNotes(t *testing.T) {
	_, h, _ := printRig(t, printTree)
	// A queue that is gone: the pick fills for the queue the row shows.
	a := pickPrint(t, h, "Gone", "Virtual-MFC")
	if a.code != 200 || a.value("printer") != "<absent>" || a.value("sides") != "two-sided-long-edge" || a.value("copies") != "2" {
		t.Errorf("Gone = %+v (%d)", a.Fields, a.code)
	}
	if !contains(a.Notes, `Gone names the printer "Nowhere", which is not here.`) {
		t.Errorf("notes = %q", a.Notes)
	}
	// Paper the printer does not list stays at its default.
	a = pickPrint(t, h, "Small", "Virtual-MFC")
	if a.value("paper") != "<default>" || a.value("copies") != "3" {
		t.Errorf("Small = %+v", a.Fields)
	}
	if !contains(a.Notes, `Small asks for A6 paper, which Brother does not list. The default stays.`) {
		t.Errorf("notes = %q", a.Notes)
	}
	// The row offers both 2-sided choices, so the short edge stands as asked.
	a = pickPrint(t, h, "Short", "Virtual-MFC")
	if a.value("sides") != "two-sided-short-edge" || len(a.Notes) != 0 {
		t.Errorf("Short = %q, notes %q", a.value("sides"), a.Notes)
	}
	// The same words from the other queue: it lists one-sided only.
	a = pickPrint(t, h, "Both sides gray", "Other-Queue")
	if a.value("sides") != "<default>" || !contains(a.Notes, `Both sides gray asks for 2-sided, long edge, which Other does not list. The default stays.`) {
		t.Errorf("Both sides gray on Other = %q, notes %q", a.value("sides"), a.Notes)
	}
	if a.value("color") != "monochrome" {
		t.Errorf("color = %q", a.value("color"))
	}
	// A name that is not there, and a path that is a folder of the scan tree.
	if a := pickPrint(t, h, "Nothing", "Virtual-MFC"); a.code != 404 {
		t.Errorf("a missing preset: %d", a.code)
	}
}

func TestPrintPresetWithTheNewFields(t *testing.T) {
	const tree = `{"version": 1, "print": {"presets": {
		"Full": {"tray": "Auto", "type": "Glossy", "borderless": true, "paper": "iso_a4_210x297mm", "pages": "1-3, 5", "per_sheet": 4, "scaling": "actual"},
		"Lacks": {"tray": "Tray9", "type": "Card", "borderless": true, "paper": "iso_a5_148x210mm", "pages": "0-2", "per_sheet": 4, "scaling": "actual"}
	}}}`
	s, h, path := printRig(t, tree)
	a := pickPrint(t, h, "Full", "Virtual-MFC")
	if a.code != 200 {
		t.Fatalf("pick Full: %d %v", a.code, a.Notes)
	}
	for k, want := range map[string]string{
		"tray": "Auto", "type": "Glossy", "borderless": "true", "pages": "1-3, 5",
		"per_sheet": "4", "scaling": "actual",
	} {
		if got := a.value(k); got != want {
			t.Errorf("Full %s = %q, want %q", k, got, want)
		}
	}
	if len(a.Notes) != 0 {
		t.Errorf("Full notes = %q", a.Notes)
	}

	// What the queue lacks goes back to the default with a note.
	a = pickPrint(t, h, "Lacks", "Virtual-MFC")
	for k, want := range map[string]string{
		"tray": "<default>", "type": "<default>", "borderless": "<default>", "pages": "<default>",
		"per_sheet": "4", "scaling": "actual",
	} {
		if got := a.value(k); got != want {
			t.Errorf("Lacks %s = %q, want %q", k, got, want)
		}
	}
	for _, want := range []string{
		`Lacks asks for Tray9, which Brother does not list. The default stays.`,
		`Lacks asks for Card, which Brother does not list. The default stays.`,
		`Lacks asks for borderless, which Brother cannot print on that paper. The default stays.`,
		`Lacks asks for pages 0-2, which is not like 1-3, 5. The default stays.`,
	} {
		if !contains(a.Notes, want) {
			t.Errorf("notes = %q, want %q", a.Notes, want)
		}
	}

	// The new fields are saved and refused when the queue does not offer them.
	form := printRow(url.Values{
		"stamp": {fileStamp(t, path)}, "name": {"New"}, "paper": {"iso_a4_210x297mm"},
		"sides": {"one-sided"},
		"tray":  {"Auto"}, "type": {"Glossy"}, "borderless": {"true"}, "pages": {"1-3, 5"},
		"per_sheet": {"4"}, "scaling": {"actual"},
	})
	if rec := postTo(s, h, "/presets/print/save", form); rec.Code != 200 {
		t.Fatalf("save: %d: %s", rec.Code, rec.Body.String())
	}
	got := printValuesOf(t, path, "New")
	for k, want := range map[string]string{
		"tray": `"Auto"`, "type": `"Glossy"`, "borderless": "true", "pages": `"1-3, 5"`,
		"per_sheet": "4", "scaling": `"actual"`,
	} {
		if got[k] != want {
			t.Errorf("stored %s = %s, want %s", k, got[k], want)
		}
	}
	before := readFile(t, path)
	for name, tc := range map[string]struct {
		field [2]string
		text  string
	}{
		"tray":       {[2]string{"tray", "Tray9"}, "That tray is not one this printer offers."},
		"type":       {[2]string{"type", "Card"}, "That paper type is not one this printer offers."},
		"borderless": {[2]string{"borderless", "true"}, "This printer cannot print borderless on that paper."},
		"pages":      {[2]string{"pages", "0-2"}, "Write the pages like 1-3, 5."},
		"per_sheet":  {[2]string{"per_sheet", "17"}, "Pages per sheet are 1, 2, 4, 6, 9 or 16."},
		"scaling":    {[2]string{"scaling", "stretch"}, "Pick fit to page or actual size."},
	} {
		bad := printRow(url.Values{"stamp": {fileStamp(t, path)}, "name": {"Bad"}, "sides": {"one-sided"},
			"paper": {"iso_a5_148x210mm"}, tc.field[0]: {tc.field[1]}})
		rec := postTo(s, h, "/presets/print/save", bad)
		if rec.Code != 400 || rec.Body.String() != tc.text {
			t.Errorf("%s: %d %q, want 400 %q", name, rec.Code, rec.Body.String(), tc.text)
		}
	}
	if readFile(t, path) != before {
		t.Error("a refused save changed the file")
	}
}

func TestPrintPresetPickNeedsAReadableFile(t *testing.T) {
	_, h, path := printRig(t, printTree)
	if err := os.WriteFile(path, []byte(`{"print": {`), 0o600); err != nil {
		t.Fatal(err)
	}
	if a := pickPrint(t, h, "Draft", "Virtual-MFC"); a.code != 409 || !contains(a.Notes, "presets.json is not valid at line 1: ") && !strings.Contains(a.Notes[0], "line 1") {
		t.Errorf("a broken file: %d %q", a.code, a.Notes)
	}
}

func printRow(extra url.Values) url.Values {
	f := url.Values{
		"name": {"Fine"}, "stamp": {""}, "printer": {"Virtual-MFC"}, "sides": {"two-sided-long-edge"}, "color": {"monochrome"},
		"quality": {"5"}, "paper": {"iso_a5_148x210mm"}, "copies": {"3"}, "hold": {"false"},
	}
	for k, v := range extra {
		f[k] = v
	}
	return f
}

func printValuesOf(t *testing.T, path, name string) map[string]string {
	t.Helper()
	f, _, err := presets.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	v, ok := f.Print[name]
	if !ok {
		t.Fatalf("no print preset %q in:\n%s", name, readFile(t, path))
	}
	out := map[string]string{}
	for k, raw := range v {
		out[k] = string(raw)
	}
	return out
}

func TestSaveAndUpdatePrintPreset(t *testing.T) {
	s, h, path := printRig(t, printTree)
	f := printRow(url.Values{"stamp": {fileStamp(t, path)}, "p": {"ignored"}})
	rec := postTo(s, h, "/presets/print/save", f)
	if rec.Code != 200 {
		t.Fatalf("save: %d: %s", rec.Code, rec.Body.String())
	}
	got := printValuesOf(t, path, "Fine")
	want := map[string]string{"printer": `"Virtual-MFC"`, "sides": `"two-sided-long-edge"`, "color": `"monochrome"`, "quality": `"high"`,
		"paper": `"iso_a5_148x210mm"`, "copies": "3", "hold": "false"}
	if len(got) != len(want) {
		t.Errorf("stored %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %s, want %s", k, got[k], v)
		}
	}
	if ev := lastEvent(t, s); ev.Action != "preset.save" || ev.Target != "print ▸ Fine" || !ev.OK {
		t.Errorf("event = %+v", ev)
	}

	// A taken name asks; replace writes.
	f = printRow(url.Values{"stamp": {fileStamp(t, path)}, "copies": {"5"}})
	rec = postTo(s, h, "/presets/print/save", f)
	if rec.Code != 409 || rec.Header().Get("X-Skra-Ask") != "replace" || !strings.Contains(rec.Body.String(), `There is already a preset called "Fine" here. Replace it?`) {
		t.Errorf("a taken name: %d %q", rec.Code, rec.Body.String())
	}
	f.Set("replace", "true")
	if rec = postTo(s, h, "/presets/print/save", f); rec.Code != 200 || printValuesOf(t, path, "Fine")["copies"] != "5" {
		t.Errorf("replace: %d %s", rec.Code, rec.Body.String())
	}

	// An update writes the keys that were posted and nothing else.
	before := printValuesOf(t, path, "Draft")
	u := url.Values{"p": {"Draft"}, "stamp": {fileStamp(t, path)}, "printer": {"Virtual-MFC"}, "quality": {"4"}, "copies": {"2"}}
	if rec = postTo(s, h, "/presets/print/update", u); rec.Code != 200 {
		t.Fatalf("update: %d: %s", rec.Code, rec.Body.String())
	}
	after := printValuesOf(t, path, "Draft")
	if after["quality"] != `"normal"` || after["copies"] != "2" || after["color"] != before["color"] || len(after) != 4 {
		t.Errorf("after the update: %v (before %v)", after, before)
	}
	if ev := lastEvent(t, s); ev.Action != "preset.update" || ev.Target != "print ▸ Draft" {
		t.Errorf("event = %+v", ev)
	}

	// An empty paper is "printer's default": an update takes the paper away.
	u = url.Values{"p": {"Fine"}, "stamp": {fileStamp(t, path)}, "queue": {"Virtual-MFC"}, "paper": {""}}
	if rec = postTo(s, h, "/presets/print/update", u); rec.Code != 200 || printValuesOf(t, path, "Fine")["paper"] != "null" {
		t.Errorf("no paper: %d %s, paper %s", rec.Code, rec.Body.String(), printValuesOf(t, path, "Fine")["paper"])
	}
	if a := pickPrint(t, h, "Fine", "Virtual-MFC"); a.value("paper") != "<default>" {
		t.Errorf("picked paper = %q, want the default", a.value("paper"))
	}
}

// A write that goes wrong says what to check, the disk too.
func TestFailedPresetWriteSaysWhatToCheck(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	s, h, path := printRig(t, printTree)
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	rec := postTo(s, h, "/presets/print/save", printRow(url.Values{"stamp": {fileStamp(t, path)}}))
	if rec.Code != 500 || !strings.HasSuffix(strings.TrimSpace(rec.Body.String()), ". Check that skrá may write there and that the disk has room, then try again.") {
		t.Errorf("a failed write: %d %q", rec.Code, rec.Body.String())
	}
}

func TestSaveAndUpdatePrintPresetRefusals(t *testing.T) {
	s, h, path := printRig(t, printTree)
	before := readFile(t, path)
	stamp := fileStamp(t, path)
	for name, tc := range map[string]struct {
		route string
		form  url.Values
		code  int
		text  string
	}{
		"copies":     {"/presets/print/save", printRow(url.Values{"stamp": {stamp}, "copies": {"100"}}), 400, "Copies are 1 to 99."},
		"paper":      {"/presets/print/save", printRow(url.Values{"stamp": {stamp}, "paper": {"iso_a3_297x420mm"}}), 400, "That paper is not one this printer offers."},
		"quality":    {"/presets/print/save", printRow(url.Values{"stamp": {stamp}, "quality": {"9"}}), 400, "That quality is not one this printer offers."},
		"sides":      {"/presets/print/save", printRow(url.Values{"stamp": {stamp}, "sides": {"three-sided"}}), 400, "Pick a sides option the printer offers."},
		"printer":    {"/presets/print/save", printRow(url.Values{"stamp": {stamp}, "printer": {"Nowhere"}}), 404, "There is no queue named Nowhere."},
		"name":       {"/presets/print/save", printRow(url.Values{"stamp": {stamp}, "name": {" x"}}), 400, "space"},
		"stale":      {"/presets/print/save", printRow(url.Values{"stamp": {"1.2.3"}}), 409, "The presets changed since you opened this."},
		"gone":       {"/presets/print/update", url.Values{"p": {"Nothing"}, "stamp": {stamp}, "copies": {"2"}}, 404, "That preset is gone"},
		"empty":      {"/presets/print/update", url.Values{"p": {"Draft"}, "stamp": {stamp}}, 400, "Nothing was changed."},
		"hold":       {"/presets/print/update", url.Values{"p": {"Draft"}, "stamp": {stamp}, "hold": {"maybe"}}, 400, "Pick whether the job waits in the queue."},
		"color":      {"/presets/print/update", url.Values{"p": {"Draft"}, "stamp": {stamp}, "color": {"sepia"}}, 400, "Pick color or gray."},
		"zerocopies": {"/presets/print/update", url.Values{"p": {"Draft"}, "stamp": {stamp}, "copies": {"0"}}, 400, "Copies are 1 to 99."},
	} {
		rec := postTo(s, h, tc.route, tc.form)
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.text) {
			t.Errorf("%s: %d %q, want %d with %q", name, rec.Code, rec.Body.String(), tc.code, tc.text)
		}
	}
	if readFile(t, path) != before {
		t.Error("a refused request changed the file")
	}
	// A file that cannot be read is never written.
	if err := os.WriteFile(path, []byte(`{"print": {`), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := postTo(s, h, "/presets/print/save", printRow(url.Values{"stamp": {stamp}}))
	if rec.Code != 409 && rec.Code != 400 || !strings.Contains(rec.Body.String(), "line 1") {
		t.Errorf("a broken file: %d %q", rec.Code, rec.Body.String())
	}
	if readFile(t, path) != `{"print": {` {
		t.Error("a broken file was written over")
	}
	// The guard.
	req := httptest.NewRequest("POST", "/presets/print/save", strings.NewReader(printRow(nil).Encode()))
	req.Host = "127.0.0.1:7631"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("without the token: %d", rec.Code)
	}
}

func TestPrintTreeHasNoFolders(t *testing.T) {
	s, h, path := printRig(t, printTree)
	before := readFile(t, path)
	rec := postTo(s, h, "/settings/presets/new", url.Values{"t": {"print"}, "name": {"Dir"}, "folder": {"true"}, "stamp": {fileStamp(t, path)}})
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "not kept in folders") {
		t.Errorf("a print folder: %d %q", rec.Code, rec.Body.String())
	}
	if readFile(t, path) != before {
		t.Error("the file changed")
	}
	body := get(h, "/settings/presets?t=print").Body.String()
	if strings.Contains(body, `data-folder="true"`) || strings.Contains(body, "+ folder") {
		t.Errorf("the print part offers folders:\n%s", body)
	}
}

// TestUpdateOfBorderlessLooksAtThePreset: an update posts only what changed,
// so the paper and the sides borderless depends on are the preset's own.
func TestUpdateOfBorderlessLooksAtThePreset(t *testing.T) {
	main := withOptions()
	var with, without string // a paper with a borderless size and one without
	_, qo := printQueueWithOptions()
	for _, m := range main.MediaSupported {
		if qo.BorderlessFor(m) != "" {
			with = m
		} else {
			without = m
		}
	}
	s, h, path := printRig(t, `{"version": 1, "print": {"presets": {
		"Photo": {"paper": "`+with+`", "sides": "one-sided"},
		"Small": {"paper": "`+without+`", "sides": "one-sided"},
		"Both": {"paper": "`+with+`", "sides": "two-sided-long-edge"},
		"Edge": {"paper": "`+with+`", "sides": "one-sided", "borderless": true}
	}}}`)
	for _, tc := range []struct {
		name string
		form url.Values
		code int
	}{
		{"Photo", url.Values{"borderless": {"true"}}, 200},
		{"Small", url.Values{"borderless": {"true"}}, 400},
		{"Both", url.Values{"borderless": {"true"}}, 400},
		{"Edge", url.Values{"paper": {without}}, 400},
		{"Edge", url.Values{"copies": {"2"}}, 200},
		{"Edge", url.Values{"paper": {without}, "borderless": {"false"}}, 200},
	} {
		tc.form.Set("p", tc.name)
		tc.form.Set("stamp", fileStamp(t, path))
		tc.form.Set("queue", main.Name)
		if rec := postTo(s, h, "/presets/print/update", tc.form); rec.Code != tc.code {
			t.Errorf("%s %v: %d %s, want %d", tc.name, tc.form, rec.Code, rec.Body.String(), tc.code)
		}
	}
}
