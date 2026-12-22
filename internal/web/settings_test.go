// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/presets"
)

// settingsTree is presetTree with a value at the top, an entry that cannot be
// read, and a print preset.
const settingsTree = `{
  "version": 1,
  "scan": {
    "settings": {"resolution": 150},
    "presets": {
      "Paperwork": {"source": "feeder-duplex", "color": "gray", "format": "pdf"},
      "Old scanner": {"resolution": "abc"}
    },
    "folders": {
      "Versicherungen": {
        "settings": {"source": "feeder-duplex", "resolution": 300, "destination": "paperless"},
        "presets": {
          "Nordlicht Kasse": {"correspondent": "Nordlicht Kasse", "resolution": 600},
          "Allianz": {"correspondent": "Allianz"}
        },
        "folders": {}
      }
    }
  },
  "print": {"presets": {"Draft": {"quality": "draft", "color": "monochrome"}}}
}
`

func settingsRig(t *testing.T) (*scanRig, string) {
	rig, path := presetRig(t, settingsTree)
	withPaperless(rig)
	return rig, path
}

func getQuery(rig *scanRig, route string, q url.Values) *httptest.ResponseRecorder {
	return get(rig.h, route+"?"+q.Encode())
}

func TestSettingsTabInTheBar(t *testing.T) {
	rig, _ := settingsRig(t)
	for route := range pages {
		rec := get(rig.h, route)
		if rec.Code != 200 {
			t.Fatalf("GET %s: %d", route, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `id="tab-settings" href="/settings"`) {
			t.Errorf("%s: the bar has no Settings tab", route)
		}
	}
	body := get(rig.h, "/settings").Body.String()
	if !strings.Contains(body, `class="tab on" id="tab-settings"`) {
		t.Error("the Settings tab is not marked on its own page")
	}
	for _, t2 := range []string{"scan", "print"} {
		if !strings.Contains(body, `data-src="/settings/presets?t=`+t2+`"`) {
			t.Errorf("the page does not load the %s tree", t2)
		}
	}
}

func TestSettingsWithoutPresets(t *testing.T) {
	rig, _ := settingsRig(t)
	own(rig.s).presets = ""
	body := get(rig.h, "/settings").Body.String()
	if !strings.Contains(body, "Presets are not set up.") || strings.Contains(body, "data-src") {
		t.Errorf("page without presets:\n%s", body)
	}
	if rec := getQuery(rig, "/settings/presets", url.Values{"t": {"scan"}}); rec.Code != 404 {
		t.Errorf("tree without presets: %d", rec.Code)
	}
	rec := postTo(rig.s, rig.h, "/settings/presets/new", url.Values{"t": {"scan"}, "name": {"X"}})
	if rec.Code != 404 {
		t.Errorf("new without presets: %d", rec.Code)
	}
}

func TestPresetTreeShowsSourcesAndProblems(t *testing.T) {
	rig, path := settingsRig(t)
	rec := getQuery(rig, "/settings/presets", url.Values{"t": {"scan"}})
	if rec.Code != 200 {
		t.Fatalf("tree: %d: %s", rec.Code, rec.Body.String())
	}
	body := html.UnescapeString(rec.Body.String())
	if !strings.Contains(body, `data-stamp="`+fileStamp(t, path)+`"`) {
		t.Errorf("no stamp in the tree:\n%s", body)
	}
	for _, want := range []string{"Versicherungen", "Nordlicht Kasse", "Allianz", "Paperwork", "feeder · both sides · gray · pdf"} {
		if !strings.Contains(body, want) {
			t.Errorf("the tree lacks %q:\n%s", want, body)
		}
	}
	i := strings.Index(body, "Old scanner")
	if i < 0 || !strings.Contains(body[i:], `⚠`) && !strings.Contains(body[max(0, i-200):i], `⚠`) || !strings.Contains(body, `"resolution" is not a number`) {
		t.Errorf("the unreadable entry shows no warning and problem:\n%s", body)
	}
	if strings.Contains(body, "Draft") {
		t.Error("the scan tree lists a print preset")
	}
	// An entry that cannot be read has no edit button.
	if m := regexp.MustCompile(`(?s)data-name="Old scanner".*?</div>`).FindString(body); strings.Contains(m, "data-act=\"edit\"") {
		t.Errorf("the unreadable entry can be edited: %s", m)
	}
	rec = getQuery(rig, "/settings/presets", url.Values{"t": {"print"}})
	body = html.UnescapeString(rec.Body.String())
	if rec.Code != 200 || !strings.Contains(body, "Draft") || !strings.Contains(body, "gray · draft") || strings.Contains(body, "Versicherungen") {
		t.Errorf("print tree: %d\n%s", rec.Code, body)
	}
	if rec := getQuery(rig, "/settings/presets", url.Values{"t": {"x"}}); rec.Code != 400 {
		t.Errorf("a bad tree: %d", rec.Code)
	}
}

// fieldRow cuts one field's row out of the edit fragment.
func fieldRow(t *testing.T, body, key string) string {
	t.Helper()
	i := strings.Index(body, `data-key="`+key+`"`)
	if i < 0 {
		t.Fatalf("no row for %s in:\n%s", key, body)
	}
	rest := body[i+1:]
	if j := strings.Index(rest, `data-key="`); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

func sourceOf(t *testing.T, body, key string) string {
	t.Helper()
	m := regexp.MustCompile(`class="src">([^<]*)<`).FindStringSubmatch(fieldRow(t, body, key))
	if m == nil {
		t.Fatalf("no source in the row of %s:\n%s", key, fieldRow(t, body, key))
	}
	return m[1]
}

func TestEditPanelShowsWhereEachValueComesFrom(t *testing.T) {
	rig, path := settingsRig(t)
	rec := getQuery(rig, "/settings/presets/edit", url.Values{"t": {"scan"}, "p": {"Versicherungen", "Nordlicht Kasse"}})
	if rec.Code != 200 {
		t.Fatalf("edit: %d: %s", rec.Code, rec.Body.String())
	}
	body := html.UnescapeString(rec.Body.String())
	for key, want := range map[string]string{
		"correspondent": "own", "resolution": "own", "source": "from Versicherungen", "destination": "from Versicherungen",
		"color": "default", "size": "default",
	} {
		if got := sourceOf(t, body, key); got != want {
			t.Errorf("source of %s = %q, want %q", key, got, want)
		}
	}
	if !strings.Contains(body, `data-stamp="`+fileStamp(t, path)+`"`) {
		t.Error("the panel carries no stamp")
	}
	// A value from the top of the tree reads "from scan".
	rec = getQuery(rig, "/settings/presets/edit", url.Values{"t": {"scan"}, "p": {"Paperwork"}})
	if got := sourceOf(t, html.UnescapeString(rec.Body.String()), "resolution"); got != "from scan" {
		t.Errorf("the top's value reads %q", got)
	}
	// A folder lists what its presets override.
	rec = getQuery(rig, "/settings/presets/edit", url.Values{"t": {"scan"}, "p": {"Versicherungen"}})
	body = html.UnescapeString(rec.Body.String())
	if row := fieldRow(t, body, "resolution"); !strings.Contains(row, "Nordlicht Kasse") || strings.Contains(row, "Allianz") {
		t.Errorf("the folder's override list for resolution:\n%s", row)
	}
	if row := fieldRow(t, body, "correspondent"); !strings.Contains(row, "Nordlicht Kasse") || !strings.Contains(row, "Allianz") {
		t.Errorf("the folder's override list for correspondent:\n%s", row)
	}
	// A print preset has no folder to take over from: its default is the form's.
	rec = getQuery(rig, "/settings/presets/edit", url.Values{"t": {"print"}, "p": {"Draft"}})
	body = html.UnescapeString(rec.Body.String())
	if rec.Code != 200 || sourceOf(t, body, "quality") != "own" || sourceOf(t, body, "copies") != "default" {
		t.Errorf("print edit: %d\n%s", rec.Code, body)
	}
	for _, p := range []url.Values{{"t": {"scan"}, "p": {"Nope"}}, {"t": {"scan"}, "p": {"Old scanner"}}} {
		if rec := getQuery(rig, "/settings/presets/edit", p); rec.Code < 400 {
			t.Errorf("edit %v: %d", p, rec.Code)
		}
	}
}

func setForm(t *testing.T, path string, kv ...string) url.Values {
	t.Helper()
	f := url.Values{"t": {"scan"}, "stamp": {fileStamp(t, path)}}
	for i := 0; i+1 < len(kv); i += 2 {
		f.Add(kv[i], kv[i+1])
	}
	return f
}

func TestSetInheritClear(t *testing.T) {
	rig, path := settingsRig(t)
	post := func(f url.Values) *httptest.ResponseRecorder {
		return postTo(rig.s, rig.h, "/settings/presets/set", f)
	}
	rec := post(setForm(t, path, "p", "Paperwork", "set.resolution", "200", "set.size", "Letter"))
	if rec.Code != 200 {
		t.Fatalf("set: %d: %s", rec.Code, rec.Body.String())
	}
	got := ownValues(t, path, "Paperwork")
	if string(got["resolution"]) != "200" || string(got["size"]) != `"Letter"` || string(got["color"]) != `"gray"` {
		t.Errorf("after set: %v", got)
	}
	if ev := lastEvent(t, rig.s); ev.Action != "preset.set" || ev.Target != "scan ▸ Paperwork" || !ev.OK || ev.Actor != "mika" {
		t.Errorf("event = %+v", ev)
	}
	// An empty value clears the field to the form's default.
	if rec := post(setForm(t, path, "p", "Paperwork", "set.size", "")); rec.Code != 200 {
		t.Fatalf("clear: %d: %s", rec.Code, rec.Body.String())
	}
	if got := ownValues(t, path, "Paperwork"); string(got["size"]) != "null" {
		t.Errorf("after clear: %v", got)
	}
	// Take over on a folder removes the key; the others stay.
	if rec := post(setForm(t, path, "p", "Versicherungen", "inherit", "resolution")); rec.Code != 200 {
		t.Fatalf("inherit: %d: %s", rec.Code, rec.Body.String())
	}
	file, _, err := presets.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := file.Scan.Folders["Versicherungen"].Settings; got["resolution"] != nil || string(got["source"]) != `"feeder-duplex"` {
		t.Errorf("after inherit: %v", got)
	}
	// A print preset takes the same route, and its copies stay a number.
	if rec := post(url.Values{"t": {"print"}, "p": {"Draft"}, "set.copies": {"3"}, "stamp": {fileStamp(t, path)}}); rec.Code != 200 {
		t.Fatalf("print set: %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(readFile(t, path), `"copies": 3`) {
		t.Errorf("no copies in:\n%s", readFile(t, path))
	}

	before := readFile(t, path)
	refused := map[string]struct {
		form url.Values
		code int
		want string
	}{
		"both":       {setForm(t, path, "p", "Paperwork", "set.color", "bw", "inherit", "color"), 400, "both"},
		"not a key":  {setForm(t, path, "p", "Paperwork", "set.nothing", "x"), 400, "nothing"},
		"not a dpi":  {setForm(t, path, "p", "Paperwork", "set.resolution", "9000"), 400, "100 to 600"},
		"not text":   {setForm(t, path, "p", "Paperwork", "set.source", "sideways"), 400, "source"},
		"nothing":    {setForm(t, path, "p", "Paperwork"), 400, "Nothing was changed."},
		"gone":       {setForm(t, path, "p", "Gone", "set.color", "bw"), 404, "gone from presets.json"},
		"unreadable": {setForm(t, path, "p", "Old scanner", "set.color", "bw"), 409, "Fix presets.json by hand"},
		"stale": {func() url.Values {
			f := setForm(t, path, "p", "Paperwork", "set.color", "bw")
			f.Set("stamp", "1.2.3")
			return f
		}(), 409, "The presets changed since you opened this."},
		"no stamp": {func() url.Values {
			f := setForm(t, path, "p", "Paperwork", "set.color", "bw")
			f.Del("stamp")
			return f
		}(), 400, "stamp"},
	}
	for name, c := range refused {
		rec := post(c.form)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d %q, want %d with %q", name, rec.Code, rec.Body.String(), c.code, c.want)
		}
	}
	if readFile(t, path) != before {
		t.Error("a refused write changed the file")
	}
}

func TestNewFolderAndPreset(t *testing.T) {
	rig, path := settingsRig(t)
	post := func(f url.Values) *httptest.ResponseRecorder {
		return postTo(rig.s, rig.h, "/settings/presets/new", f)
	}
	form := func(name string, kv ...string) url.Values {
		return setForm(t, path, append([]string{"p", "Versicherungen", "name", name}, kv...)...)
	}
	if rec := post(form("Neu ü 😀")); rec.Code != 200 {
		t.Fatalf("new preset: %d: %s", rec.Code, rec.Body.String())
	}
	if got := ownValues(t, path, "Versicherungen", "Neu ü 😀"); len(got) != 0 {
		t.Errorf("a new preset holds %v", got)
	}
	if ev := lastEvent(t, rig.s); ev.Action != "preset.save" || ev.Target != "scan ▸ Versicherungen ▸ Neu ü 😀" || !ev.OK {
		t.Errorf("event = %+v", ev)
	}
	if rec := post(setForm(t, path, "p", "Versicherungen", "name", "Kranken", "folder", "true")); rec.Code != 200 {
		t.Fatalf("new folder: %d: %s", rec.Code, rec.Body.String())
	}
	if ev := lastEvent(t, rig.s); ev.Action != "preset.folder" || ev.Target != "scan ▸ Versicherungen ▸ Kranken" {
		t.Errorf("event = %+v", ev)
	}
	// The new folder is in the tree, and a preset can go into it.
	if rec := post(setForm(t, path, "p", "Versicherungen", "p", "Kranken", "name", "Barmer")); rec.Code != 200 {
		t.Fatalf("preset in the new folder: %d: %s", rec.Code, rec.Body.String())
	}
	// At the top, and in the print list.
	if rec := post(setForm(t, path, "name", "Oben")); rec.Code != 200 {
		t.Fatalf("preset at the top: %d: %s", rec.Code, rec.Body.String())
	}
	if rec := post(url.Values{"t": {"print"}, "name": {"Photo"}, "stamp": {fileStamp(t, path)}}); rec.Code != 200 {
		t.Fatalf("print preset: %d: %s", rec.Code, rec.Body.String())
	}
	if rec := post(url.Values{"t": {"print"}, "name": {"Dir"}, "folder": {"true"}, "stamp": {fileStamp(t, path)}}); rec.Code != 400 || !strings.Contains(rec.Body.String(), "not kept in folders") {
		t.Errorf("a print folder: %d %q", rec.Code, rec.Body.String())
	}

	before := readFile(t, path)
	for name, c := range map[string]struct {
		form url.Values
		code int
		want string
	}{
		"empty":      {form(""), 400, "The name is empty."},
		"separator":  {form("a ▸ b"), 400, "separates folders"},
		"space":      {form(" x"), 400, "starts or ends with a space"},
		"control":    {form("a\tb"), 400, "control character"},
		"too long":   {form(strings.Repeat("x", 101)), 400, "longer than 100"},
		"case":       {form("nordlicht KASSE"), 409, "already in this folder"},
		"folder too": {setForm(t, path, "p", "Versicherungen", "name", "allianz", "folder", "true"), 409, "already in this folder"},
		"no parent":  {setForm(t, path, "p", "Gone", "name", "X"), 404, "gone from presets.json"},
		"stale": {func() url.Values {
			f := form("Spät")
			f.Set("stamp", "1.2.3")
			return f
		}(), 409, "The presets changed since you opened this."},
	} {
		rec := post(c.form)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d %q, want %d with %q", name, rec.Code, rec.Body.String(), c.code, c.want)
		}
	}
	if readFile(t, path) != before {
		t.Error("a refused name changed the file")
	}
}

func TestReadOnlyPresets(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may write anywhere")
	}
	rig, path := settingsRig(t)
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	rec := getQuery(rig, "/settings/presets", url.Values{"t": {"scan"}})
	body := html.UnescapeString(rec.Body.String())
	if !strings.Contains(body, "read-only") || !strings.Contains(body, path) || !strings.Contains(body, "Paperwork") {
		t.Errorf("the read-only tree:\n%s", body)
	}
	if strings.Contains(body, `data-act="new-`) {
		t.Error("a read-only tree offers to add")
	}
	before := readFile(t, path)
	want := "skrá cannot write " + path + "."
	for route, f := range map[string]url.Values{
		"/settings/presets/set": setForm(t, path, "p", "Paperwork", "set.color", "bw"),
		"/settings/presets/new": setForm(t, path, "name", "X"),
	} {
		rec := postTo(rig.s, rig.h, route, f)
		if rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("POST %s: %d %q, want 409 %q", route, rec.Code, rec.Body.String(), want)
		}
	}
	if readFile(t, path) != before {
		t.Error("a read-only write changed the file")
	}
}

func TestSettingsSayTheFileIsBroken(t *testing.T) {
	rig, path := settingsRig(t)
	if err := os.WriteFile(path, []byte("{\n\"version\": 1,\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := getQuery(rig, "/settings/presets", url.Values{"t": {"scan"}})
	body := html.UnescapeString(rec.Body.String())
	if !strings.Contains(body, "presets.json is not valid at line") || !strings.Contains(body, "skrá will not overwrite it") {
		t.Errorf("the broken file:\n%s", body)
	}
	before := readFile(t, path)
	rec = postTo(rig.s, rig.h, "/settings/presets/new", url.Values{"t": {"scan"}, "name": {"X"}, "stamp": {"none"}})
	if rec.Code != 409 || readFile(t, path) != before {
		t.Errorf("write to a broken file: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSettingsWritesNeedTheGuard(t *testing.T) {
	rig, path := settingsRig(t)
	before := readFile(t, path)
	for _, route := range []string{"/settings/presets/set", "/settings/presets/new"} {
		f := setForm(t, path, "p", "Paperwork", "name", "X", "set.color", "bw")
		req := httptest.NewRequest("POST", route, strings.NewReader(f.Encode()))
		req.Host = "127.0.0.1:7631"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		rig.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s without the token: %d, want 403", route, rec.Code)
		}
	}
	if readFile(t, path) != before {
		t.Error("a refused request changed the file")
	}
}

// shareTree is a tree for moving, copying and sharing: a folder that sets the
// glass, a folder with a preset and a subfolder of its own.
const shareTree = `{
  "version": 1,
  "scan": {
    "presets": {"Loose": {"source": "feeder-duplex", "color": "gray"}},
    "folders": {
      "Glass": {"settings": {"source": "glass"}, "presets": {}, "folders": {}},
      "Versicherungen": {
        "settings": {"source": "feeder-duplex", "resolution": 300},
        "presets": {"Nordlicht Kasse": {"correspondent": "Nordlicht Kasse", "title": "Beitrag"}},
        "folders": {
          "Kranken": {
            "settings": {"color": "bw"},
            "presets": {"TK": {"correspondent": "TK"}, "Own": {"source": "glass", "resolution": 300}},
            "folders": {}
          }
        }
      }
    }
  },
  "print": {"presets": {"Draft": {"quality": "draft"}, "Fine": {"quality": "high"}}}
}
`

func shareRig(t *testing.T) (*scanRig, string) {
	rig, path := presetRig(t, shareTree)
	withPaperless(rig)
	return rig, path
}

// pathJSON is a path as the routes take the `to` of a move.
func pathJSON(names ...string) string {
	b, _ := json.Marshal(append([]string{}, names...))
	return string(b)
}

func postForm(rig *scanRig, route string, f url.Values) *httptest.ResponseRecorder {
	return postTo(rig.s, rig.h, route, f)
}

func resolved(t *testing.T, path string, tree presets.Tree, names ...string) map[string]string {
	t.Helper()
	f, _, err := presets.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := f.Resolve(presets.Ref{Tree: tree, Path: names})
	if err != nil {
		t.Fatalf("resolve %v: %v", names, err)
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r.Key] = string(r.Value)
	}
	return out
}

func TestMovePreviewAndMove(t *testing.T) {
	rig, path := shareRig(t)
	before := readFile(t, path)
	q := url.Values{"t": {"scan"}, "p": {"Versicherungen", "Nordlicht Kasse"}, "to": {pathJSON("Glass")}}
	rec := getQuery(rig, "/settings/presets/move", q)
	body := html.UnescapeString(rec.Body.String())
	if rec.Code != 200 || !strings.Contains(body, "source") || !strings.Contains(body, "feeder-duplex → glass") {
		t.Fatalf("preview: %d\n%s", rec.Code, body)
	}
	if !strings.Contains(body, `data-stamp="`+fileStamp(t, path)+`"`) {
		t.Errorf("the preview carries no stamp:\n%s", body)
	}
	if readFile(t, path) != before {
		t.Error("a preview changed the file")
	}
	// A move into the folder it is in changes nothing and says so.
	q.Set("to", pathJSON("Versicherungen"))
	if body := getQuery(rig, "/settings/presets/move", q).Body.String(); !strings.Contains(body, "already in that folder") {
		t.Errorf("same folder:\n%s", body)
	}
	for name, c := range map[string]struct {
		to   string
		code int
		want string
	}{
		"no target":  {"", 400, "folder"},
		"bad target": {"nonsense", 400, "folder"},
		"gone":       {pathJSON("Nowhere"), 404, "gone from presets.json"},
	} {
		q.Set("to", c.to)
		rec := getQuery(rig, "/settings/presets/move", q)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d %q", name, rec.Code, rec.Body.String())
		}
	}
	own := ownValues(t, path, "Versicherungen", "Nordlicht Kasse")

	form := setForm(t, path, "p", "Versicherungen", "p", "Nordlicht Kasse", "to", pathJSON("Glass"))
	if rec := postForm(rig, "/settings/presets/move", form); rec.Code != 200 {
		t.Fatalf("move: %d: %s", rec.Code, rec.Body.String())
	}
	if got := resolved(t, path, presets.Scan, "Glass", "Nordlicht Kasse")["source"]; got != `"glass"` {
		t.Errorf("source after the move = %s", got)
	}
	if got := ownValues(t, path, "Glass", "Nordlicht Kasse"); string(got["correspondent"]) != string(own["correspondent"]) || len(got) != len(own) {
		t.Errorf("own values changed: %v, was %v", got, own)
	}
	if ev := lastEvent(t, rig.s); ev.Action != "preset.move" || ev.Target != "scan ▸ Versicherungen ▸ Nordlicht Kasse" || !ev.OK || !strings.Contains(ev.Detail, "scan ▸ Glass") {
		t.Errorf("event = %+v", ev)
	}

	for name, c := range map[string]struct {
		form url.Values
		code int
		want string
	}{
		"same folder": {setForm(t, path, "p", "Glass", "p", "Nordlicht Kasse", "to", pathJSON("Glass")), 400, "already in that folder"},
		"taken":       {setForm(t, path, "p", "Loose", "to", pathJSON("Glass", "x")), 404, "gone from presets.json"},
		"into itself": {setForm(t, path, "p", "Versicherungen", "to", pathJSON("Versicherungen", "Kranken")), 400, "into itself"},
		"print":       {url.Values{"t": {"print"}, "p": {"Draft"}, "to": {"[]"}, "stamp": {fileStamp(t, path)}}, 400, "not kept in folders"},
	} {
		rec := postForm(rig, "/settings/presets/move", c.form)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d %q, want %d with %q", name, rec.Code, rec.Body.String(), c.code, c.want)
		}
	}
}

func TestFolderMoveCounts(t *testing.T) {
	rig, path := shareRig(t)
	q := url.Values{"t": {"scan"}, "p": {"Versicherungen", "Kranken"}, "to": {pathJSON("Glass")}}
	rec := getQuery(rig, "/settings/presets/move", q)
	body := html.UnescapeString(rec.Body.String())
	// TK takes the glass; Own sets source and resolution itself.
	if rec.Code != 200 || !strings.Contains(body, "1 preset below it changes values") {
		t.Fatalf("folder preview: %d\n%s", rec.Code, body)
	}
	if strings.Contains(body, "TK") || strings.Contains(body, "→") {
		t.Errorf("a folder's preview lists values or names:\n%s", body)
	}
	form := setForm(t, path, "p", "Versicherungen", "p", "Kranken", "to", pathJSON("Glass"))
	if rec := postForm(rig, "/settings/presets/move", form); rec.Code != 200 {
		t.Fatalf("move folder: %d: %s", rec.Code, rec.Body.String())
	}
	if got := resolved(t, path, presets.Scan, "Glass", "Kranken", "TK")["source"]; got != `"glass"` {
		t.Errorf("TK's source = %s", got)
	}
	// Moving a folder that changes nothing says so.
	q = url.Values{"t": {"scan"}, "p": {"Glass"}, "to": {pathJSON("Versicherungen")}}
	body = getQuery(rig, "/settings/presets/move", q).Body.String()
	if !strings.Contains(body, "No preset below it changes values") && !strings.Contains(body, "preset below it changes") {
		t.Errorf("empty folder preview:\n%s", body)
	}
}

func TestRenameRefusesCaseOnly(t *testing.T) {
	rig, path := shareRig(t)
	post := func(p, name string) *httptest.ResponseRecorder {
		return postForm(rig, "/settings/presets/rename", setForm(t, path, "p", p, "name", name))
	}
	before := readFile(t, path)
	for name, c := range map[string]struct {
		p, name string
		code    int
		want    string
	}{
		"case only": {"Loose", "loose", 400, "only in case"},
		"taken":     {"Loose", "glass", 409, "already in this folder"},
		"empty":     {"Loose", "", 400, "name is empty"},
		"arrow":     {"Loose", "a▸b", 400, "separates folders"},
		"same":      {"Loose", "Loose", 400, "Nothing was changed."},
		"gone":      {"Nobody", "X", 404, "gone from presets.json"},
	} {
		rec := post(c.p, c.name)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d %q, want %d with %q", name, rec.Code, rec.Body.String(), c.code, c.want)
		}
	}
	if readFile(t, path) != before {
		t.Error("a refused rename changed the file")
	}
	if rec := post("Loose", "Lose 😀"); rec.Code != 200 {
		t.Fatalf("rename: %d: %s", rec.Code, rec.Body.String())
	}
	if got := ownValues(t, path, "Lose 😀"); string(got["color"]) != `"gray"` {
		t.Errorf("a rename changed values: %v", got)
	}
	if ev := lastEvent(t, rig.s); ev.Action != "preset.rename" || ev.Target != "scan ▸ Loose" || !ev.OK || !strings.Contains(ev.Detail, "Lose 😀") {
		t.Errorf("event = %+v", ev)
	}
	// A folder and a print preset take the same route.
	if rec := post("Glass", "Gläser"); rec.Code != 200 {
		t.Errorf("rename folder: %d: %s", rec.Code, rec.Body.String())
	}
	f := setForm(t, path, "p", "Draft", "name", "Entwurf")
	f.Set("t", "print")
	if rec := postForm(rig, "/settings/presets/rename", f); rec.Code != 200 || !strings.Contains(readFile(t, path), "Entwurf") {
		t.Errorf("rename print: %d: %s", rec.Code, rec.Body.String())
	}
}

func TestDuplicateIntoAnotherFolder(t *testing.T) {
	rig, path := shareRig(t)
	own := ownValues(t, path, "Versicherungen", "Nordlicht Kasse")
	form := setForm(t, path, "p", "Versicherungen", "p", "Nordlicht Kasse", "to", pathJSON("Glass"), "name", "Nordlicht copy")
	if rec := postForm(rig, "/settings/presets/duplicate", form); rec.Code != 200 {
		t.Fatalf("duplicate: %d: %s", rec.Code, rec.Body.String())
	}
	if got := ownValues(t, path, "Versicherungen", "Nordlicht Kasse"); len(got) != len(own) || string(got["title"]) != string(own["title"]) {
		t.Errorf("the original changed: %v", got)
	}
	if got := ownValues(t, path, "Glass", "Nordlicht copy"); string(got["correspondent"]) != `"Nordlicht Kasse"` || string(got["title"]) != `"Beitrag"` {
		t.Errorf("the copy holds %v", got)
	}
	if got := resolved(t, path, presets.Scan, "Glass", "Nordlicht copy")["source"]; got != `"glass"` {
		t.Errorf("the copy did not take on the folder: source = %s", got)
	}
	if ev := lastEvent(t, rig.s); ev.Action != "preset.duplicate" || ev.Target != "scan ▸ Glass ▸ Nordlicht copy" || !ev.OK || !strings.Contains(ev.Detail, "scan ▸ Versicherungen ▸ Nordlicht Kasse") {
		t.Errorf("event = %+v", ev)
	}
	for name, c := range map[string]struct {
		form url.Values
		code int
		want string
	}{
		"taken":  {setForm(t, path, "p", "Loose", "to", pathJSON("Glass"), "name", "nordlicht COPY"), 409, "already in this folder"},
		"no to":  {setForm(t, path, "p", "Loose", "name", "X"), 400, "folder"},
		"gone":   {setForm(t, path, "p", "Loose", "to", pathJSON("Nowhere"), "name", "X"), 404, "gone from presets.json"},
		"nobody": {setForm(t, path, "p", "Nobody", "to", pathJSON("Glass"), "name", "X"), 404, "gone from presets.json"},
		"name":   {setForm(t, path, "p", "Loose", "to", pathJSON("Glass"), "name", " X"), 400, "starts or ends with a space"},
	} {
		rec := postForm(rig, "/settings/presets/duplicate", c.form)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d %q, want %d with %q", name, rec.Code, rec.Body.String(), c.code, c.want)
		}
	}
	// A folder is copied with what is in it; a print preset stays in print.
	form = setForm(t, path, "p", "Versicherungen", "to", pathJSON(), "name", "Versicherungen 2")
	if rec := postForm(rig, "/settings/presets/duplicate", form); rec.Code != 200 {
		t.Fatalf("duplicate folder: %d: %s", rec.Code, rec.Body.String())
	}
	if got := ownValues(t, path, "Versicherungen 2", "Kranken", "TK"); string(got["correspondent"]) != `"TK"` {
		t.Errorf("the copied folder lacks TK: %v", got)
	}
	f := url.Values{"t": {"print"}, "p": {"Draft"}, "to": {"[]"}, "name": {"Draft 2"}, "stamp": {fileStamp(t, path)}}
	if rec := postForm(rig, "/settings/presets/duplicate", f); rec.Code != 200 || !strings.Contains(readFile(t, path), "Draft 2") {
		t.Errorf("duplicate print: %d: %s", rec.Code, rec.Body.String())
	}
}

func TestDeleteFolderCounts(t *testing.T) {
	rig, path := shareRig(t)
	body := html.UnescapeString(getQuery(rig, "/settings/presets", url.Values{"t": {"scan"}}).Body.String())
	row := regexp.MustCompile(`<div class="prow[^"]*" data-name="Versicherungen"[^>]*>`).FindString(body)
	if !strings.Contains(row, `data-goes="3 presets and 1 folder"`) {
		t.Errorf("the folder row does not name what goes: %s", row)
	}
	if row := regexp.MustCompile(`<div class="prow[^"]*" data-name="Loose"[^>]*>`).FindString(body); strings.Contains(row, "data-goes=\"") && !strings.Contains(row, `data-goes=""`) {
		t.Errorf("a preset row names what goes: %s", row)
	}
	rec := postForm(rig, "/settings/presets/delete", setForm(t, path, "p", "Versicherungen"))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "3 presets and 1 folder") {
		t.Fatalf("delete folder: %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(readFile(t, path), "Versicherungen") {
		t.Error("the folder is still in the file")
	}
	if ev := lastEvent(t, rig.s); ev.Action != "preset.delete" || ev.Target != "scan ▸ Versicherungen" || !ev.OK || !strings.Contains(ev.Detail, "3 presets and 1 folder") {
		t.Errorf("event = %+v", ev)
	}
	if rec := postForm(rig, "/settings/presets/delete", setForm(t, path, "p", "Loose")); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Loose") {
		t.Errorf("delete preset: %d: %s", rec.Code, rec.Body.String())
	}
	f := url.Values{"t": {"print"}, "p": {"Draft"}, "stamp": {fileStamp(t, path)}}
	if rec := postForm(rig, "/settings/presets/delete", f); rec.Code != 200 || strings.Contains(readFile(t, path), "Draft") {
		t.Errorf("delete print: %d: %s", rec.Code, rec.Body.String())
	}
	for name, c := range map[string]struct {
		p    []string
		code int
	}{"gone": {[]string{"Loose"}, 404}, "top": {nil, 404}} {
		f := setForm(t, path)
		for _, p := range c.p {
			f.Add("p", p)
		}
		if rec := postForm(rig, "/settings/presets/delete", f); rec.Code != c.code {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
}

func TestExportDownload(t *testing.T) {
	rig, path := shareRig(t)
	rec := getQuery(rig, "/settings/presets/export", url.Values{"t": {"scan"}, "p": {"Versicherungen", "Nordlicht Kasse"}})
	if rec.Code != 200 {
		t.Fatalf("export: %d: %s", rec.Code, rec.Body.String())
	}
	h := rec.Header()
	if h.Get("Content-Disposition") != `attachment; filename="Nordlicht Kasse.json"` || h.Get("Content-Type") != "application/json" || h.Get("Cache-Control") != "no-store" {
		t.Errorf("headers: %v", h)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, rec.Body.String())
	}
	if string(got["source"]) != `"feeder-duplex"` || string(got["correspondent"]) != `"Nordlicht Kasse"` || string(got["color"]) != "null" {
		t.Errorf("export body: %s", rec.Body.String())
	}
	if ev := lastEvent(t, rig.s); ev.Action != "preset.export" || ev.Target != "scan ▸ Versicherungen ▸ Nordlicht Kasse" || !ev.OK {
		t.Errorf("event = %+v", ev)
	}
	// A quote in the name is escaped as mime.FormatMediaType does.
	if rec := postForm(rig, "/settings/presets/new", setForm(t, path, "name", `say "hi"`)); rec.Code != 200 {
		t.Fatalf("new: %d: %s", rec.Code, rec.Body.String())
	}
	rec = getQuery(rig, "/settings/presets/export", url.Values{"t": {"scan"}, "p": {`say "hi"`}})
	if want := `attachment; filename="say \"hi\".json"`; rec.Header().Get("Content-Disposition") != want {
		t.Errorf("Content-Disposition = %q, want %q", rec.Header().Get("Content-Disposition"), want)
	}
	if rec := getQuery(rig, "/settings/presets/export", url.Values{"t": {"print"}, "p": {"Draft"}}); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"quality": "draft"`) {
		t.Errorf("export print: %d: %s", rec.Code, rec.Body.String())
	}
	for name, c := range map[string]struct {
		q    url.Values
		code int
		want string
	}{
		"folder": {url.Values{"t": {"scan"}, "p": {"Glass"}}, 400, "Only a preset"},
		"gone":   {url.Values{"t": {"scan"}, "p": {"Nobody"}}, 404, "gone from presets.json"},
		"no p":   {url.Values{"t": {"scan"}}, 404, "no such preset"},
		"tree":   {url.Values{"t": {"x"}, "p": {"Loose"}}, 400, "Pick scan or print"},
	} {
		rec := getQuery(rig, "/settings/presets/export", c.q)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) || rec.Header().Get("Content-Disposition") != "" {
			t.Errorf("%s: %d %q %v", name, rec.Code, rec.Body.String(), rec.Header())
		}
	}
}

// postImport sends a multipart import: the fields, then the file.
func postImport(rig *scanRig, fields url.Values, filename string, data []byte) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, vs := range fields {
		for _, v := range vs {
			mw.WriteField(k, v)
		}
	}
	if filename != "-" {
		fw, _ := mw.CreateFormFile("file", filename)
		fw.Write(data)
	}
	mw.Close()
	req := httptest.NewRequest("POST", "/settings/presets/import", &buf)
	req.Host = "127.0.0.1:7631"
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Skra-Token", rig.s.token)
	rec := httptest.NewRecorder()
	rig.h.ServeHTTP(rec, req)
	return rec
}

func TestImportRoundTrip(t *testing.T) {
	rig, path := shareRig(t)
	exp := getQuery(rig, "/settings/presets/export", url.Values{"t": {"scan"}, "p": {"Versicherungen", "Nordlicht Kasse"}}).Body.Bytes()
	rec := postImport(rig, setForm(t, path, "name", "Nordlicht copy"), "Nordlicht Kasse.json", exp)
	if rec.Code != 200 {
		t.Fatalf("import: %d: %s", rec.Code, rec.Body.String())
	}
	want := resolved(t, path, presets.Scan, "Versicherungen", "Nordlicht Kasse")
	got := resolved(t, path, presets.Scan, "Nordlicht copy")
	if !maps.Equal(want, got) {
		t.Errorf("the import means something else:\n got %v\nwant %v", got, want)
	}
	if got := rec.Header().Get("X-Skra-Name"); got != "Nordlicht%20copy" {
		t.Errorf("X-Skra-Name = %q", got)
	}
	if ev := lastEvent(t, rig.s); ev.Action != "preset.import" || ev.Target != "scan ▸ Nordlicht copy" || !ev.OK {
		t.Errorf("event = %+v", ev)
	}
	// Without a name the file's name, without .json, is taken; into a folder.
	rec = postImport(rig, setForm(t, path, "p", "Glass"), "Aus Datei.json", []byte(`{"color": "gray", "future": 1}`))
	if rec.Code != 200 {
		t.Fatalf("import without a name: %d: %s", rec.Code, rec.Body.String())
	}
	if got := ownValues(t, path, "Glass", "Aus Datei"); string(got["future"]) != "1" || string(got["color"]) != `"gray"` {
		t.Errorf("imported values: %v", got)
	}
	if got := rec.Header().Get("X-Skra-Name"); got != "Aus%20Datei" {
		t.Errorf("X-Skra-Name = %q", got)
	}
	// Print takes it too.
	f := url.Values{"t": {"print"}, "stamp": {fileStamp(t, path)}}
	if rec := postImport(rig, f, "Neu.json", []byte(`{"quality": "high"}`)); rec.Code != 200 || !strings.Contains(readFile(t, path), "Neu") {
		t.Errorf("import print: %d: %s", rec.Code, rec.Body.String())
	}
}

func TestImportRefusals(t *testing.T) {
	rig, path := shareRig(t)
	before := readFile(t, path)
	big := []byte(`{"title": "` + strings.Repeat("x", 65<<10) + `"}`)
	huge := bytes.Repeat([]byte("x"), 1<<20)
	for name, c := range map[string]struct {
		form     url.Values
		filename string
		data     []byte
		code     int
		want     string
	}{
		"65 KiB":        {setForm(t, path, "name", "Big"), "big.json", big, 413, "bigger than 64 KiB"},
		"over the body": {setForm(t, path, "name", "Big"), "big.json", huge, 413, "bigger than 64 KiB"},
		"array":         {setForm(t, path, "name", "A"), "a.json", []byte(`[1]`), 400, "not a JSON object"},
		"not json":      {setForm(t, path, "name", "A"), "a.json", []byte(`{"a":`), 400, "not valid at line"},
		"wrong type":    {setForm(t, path, "name", "A"), "a.json", []byte(`{"resolution": "x"}`), 400, "resolution"},
		"taken folder":  {setForm(t, path, "name", "glass"), "a.json", []byte(`{}`), 409, "already in this folder"},
		"empty pick":    {setForm(t, path, "name", "A"), "", nil, 400, "Pick a file"},
		"no file":       {setForm(t, path, "name", "A"), "-", nil, 400, "Pick a file"},
		"bad name":      {setForm(t, path, "name", "a▸b"), "a.json", []byte(`{}`), 400, "separates folders"},
		"no name":       {setForm(t, path), ".json", []byte(`{}`), 400, "name is empty"},
		"gone folder":   {setForm(t, path, "p", "Nowhere", "name", "A"), "a.json", []byte(`{}`), 404, "gone from presets.json"},
		"stale":         {url.Values{"t": {"scan"}, "name": {"A"}, "stamp": {"1.2.3"}}, "a.json", []byte(`{}`), 409, "The presets changed since you opened this."},
		"no tree":       {url.Values{"name": {"A"}, "stamp": {fileStamp(t, path)}}, "a.json", []byte(`{}`), 400, "Pick scan or print"},
	} {
		rec := postImport(rig, c.form, c.filename, c.data)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d %q, want %d with %q", name, rec.Code, rec.Body.String(), c.code, c.want)
		}
	}
	if readFile(t, path) != before {
		t.Error("a refused import changed the file")
	}
	// A name that a preset has asks to replace; with replace it does.
	rec := postImport(rig, setForm(t, path, "name", "Loose"), "a.json", []byte(`{"color": "bw"}`))
	if rec.Code != 409 || rec.Header().Get("X-Skra-Ask") != "replace" || !strings.Contains(rec.Body.String(), "Replace it?") {
		t.Fatalf("taken preset: %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
	rec = postImport(rig, setForm(t, path, "name", "Loose", "replace", "true"), "a.json", []byte(`{"color": "bw"}`))
	if rec.Code != 200 || string(ownValues(t, path, "Loose")["color"]) != `"bw"` {
		t.Errorf("replace: %d %s", rec.Code, rec.Body.String())
	}
	// A name that differs only in case is taken too, but not by a preset of
	// that name, so replacing cannot work and is not offered.
	for _, tc := range []struct{ tree, name string }{{"print", "draft"}, {"scan", "loose"}} {
		for _, replace := range []string{"", "true"} {
			f := setForm(t, path, "name", tc.name, "replace", replace)
			f.Set("t", tc.tree)
			rec := postImport(rig, f, "a.json", []byte(`{"color": "color"}`))
			if rec.Code != 409 || rec.Header().Get("X-Skra-Ask") != "" || strings.Contains(rec.Body.String(), "Replace it?") {
				t.Errorf("import of %q into %s, replace %q: %d %q, asks %q", tc.name, tc.tree, replace, rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Ask"))
			}
		}
	}
	f := setForm(t, path, "name", "Draft")
	f.Set("t", "print")
	if rec := postImport(rig, f, "a.json", []byte(`{"color": "color"}`)); rec.Code != 409 || rec.Header().Get("X-Skra-Ask") != "replace" {
		t.Errorf("import of a taken print preset: %d %q", rec.Code, rec.Body.String())
	}
	if rec := postTo(rig.s, rig.h, "/settings/presets/import", setForm(t, path, "name", "A")); rec.Code != 400 {
		t.Errorf("a form that is no upload: %d %s", rec.Code, rec.Body.String())
	}
}

// staleForms is one form per write route, each with a stamp that is old.
func staleForms(t *testing.T, path string) map[string]url.Values {
	old := "1.2.3"
	form := func(kv ...string) url.Values {
		f := setForm(t, path, kv...)
		f.Set("stamp", old)
		return f
	}
	return map[string]url.Values{
		"rename":    form("p", "Loose", "name", "Other"),
		"move":      form("p", "Loose", "to", pathJSON("Glass")),
		"duplicate": form("p", "Loose", "to", pathJSON("Glass"), "name", "Other"),
		"delete":    form("p", "Loose"),
		"set":       form("p", "Loose", "set.color", "bw"),
		"new":       form("name", "Other"),
	}
}

func TestStaleStampOnEveryWrite(t *testing.T) {
	rig, path := shareRig(t)
	before := readFile(t, path)
	for route, f := range staleForms(t, path) {
		rec := postForm(rig, "/settings/presets/"+route, f)
		if rec.Code != 409 || !strings.Contains(rec.Body.String(), "The presets changed since you opened this. Reload and try again.") {
			t.Errorf("%s: %d %q", route, rec.Code, rec.Body.String())
		}
	}
	rec := postImport(rig, url.Values{"t": {"scan"}, "name": {"Other"}, "stamp": {"1.2.3"}}, "a.json", []byte(`{}`))
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "The presets changed since you opened this.") {
		t.Errorf("import: %d %q", rec.Code, rec.Body.String())
	}
	if readFile(t, path) != before {
		t.Error("a stale write changed the file")
	}
}

func TestEveryWriteAnswersAReadOnlyFile(t *testing.T) {
	rig, path := shareRig(t)
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	before := readFile(t, path)
	want := "skrá cannot write " + path + "."
	for route, f := range staleForms(t, path) {
		f.Set("stamp", fileStamp(t, path))
		rec := postForm(rig, "/settings/presets/"+route, f)
		if rec.Code != 409 || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d %q", route, rec.Code, rec.Body.String())
		}
	}
	rec := postImport(rig, setForm(t, path, "name", "Other"), "a.json", []byte(`{}`))
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), want) {
		t.Errorf("import: %d %q", rec.Code, rec.Body.String())
	}
	// Reading and exporting still work.
	if rec := getQuery(rig, "/settings/presets/export", url.Values{"t": {"scan"}, "p": {"Loose"}}); rec.Code != 200 {
		t.Errorf("export from a read-only file: %d", rec.Code)
	}
	if readFile(t, path) != before {
		t.Error("a read-only write changed the file")
	}
}

func TestNewRoutesNeedTheGuard(t *testing.T) {
	rig, path := shareRig(t)
	before := readFile(t, path)
	for route, f := range staleForms(t, path) {
		req := httptest.NewRequest("POST", "/settings/presets/"+route, strings.NewReader(f.Encode()))
		req.Host = "127.0.0.1:7631"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		rig.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s without the token: %d, want 403", route, rec.Code)
		}
	}
	req := httptest.NewRequest("POST", "/settings/presets/import", strings.NewReader("x"))
	req.Host = "127.0.0.1:7631"
	rec := httptest.NewRecorder()
	rig.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("POST import without the token: %d, want 403", rec.Code)
	}
	if readFile(t, path) != before {
		t.Error("a refused request changed the file")
	}
}

func TestRefuseEditMapsEveryError(t *testing.T) {
	for _, c := range []struct {
		err    error
		status int
		want   string
	}{
		{presets.ErrNoEntry, 404, "gone from presets.json"},
		{presets.ErrUnreadableEntry, 409, "Fix presets.json by hand"},
		{fmt.Errorf("%w: key", presets.ErrUnreadableEntry), 409, "Fix presets.json by hand"},
		{presets.ErrNameTaken, 409, "already in this folder"},
		{presets.ErrChanged, 409, "The presets changed since you opened this."},
		{presets.ErrTooBig, 413, "bigger than 64 KiB"},
		{fmt.Errorf("%w: it is not a JSON object", presets.ErrBadImport), 400, "not a JSON object"},
		{presets.ErrCaseOnly, 400, "only in case"},
		{presets.ErrTooDeep, 400, "nest at most"},
		{presets.ErrIntoItself, 400, "into itself"},
		{presets.ErrNoFolders, 400, "not kept in folders"},
		{presets.ErrOtherTree, 400, "scan to print"},
		{presets.ErrTop, 400, "top folder"},
		{fmt.Errorf("%w: resolution", presets.ErrBadValues), 400, "resolution"},
		{presets.CheckName(""), 400, "name is empty"},
	} {
		e := refuseEdit(c.err)
		if e.Status != c.status || !strings.Contains(e.Text, c.want) {
			t.Errorf("%v: %d %q, want %d with %q", c.err, e.Status, e.Text, c.status, c.want)
		}
		if e.Text == "" || strings.Contains(e.Text, "—") {
			t.Errorf("%v: sentence %q", c.err, e.Text)
		}
	}
}

func TestShortFactsPutValuesFirst(t *testing.T) {
	null := func(key string) presets.Resolved { return presets.Resolved{Key: key, Own: true} }
	kasse := presets.Resolved{Key: "correspondent", Value: json.RawMessage(`"Nordlicht Kasse"`), Own: true}
	for _, c := range []struct {
		rs   []presets.Resolved
		want string
	}{
		{[]presets.Resolved{null("title"), kasse}, "Nordlicht Kasse · title: default"},
		{[]presets.Resolved{null("source"), null("color"), null("document_type"), kasse}, "Nordlicht Kasse · 3 fields: default"},
	} {
		if got := shortFacts(c.rs, cups.QueueOptions{}); got != c.want {
			t.Errorf("shortFacts = %q, want %q", got, c.want)
		}
	}
}
