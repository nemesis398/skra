// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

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
          "IKK classic": {"correspondent": "IKK classic", "resolution": 600},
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
	rig.s.deps.Presets = ""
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
	for _, want := range []string{"Versicherungen", "IKK classic", "Allianz", "Paperwork", "feeder · both sides · gray · pdf"} {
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
	if rec.Code != 200 || !strings.Contains(body, "Draft") || !strings.Contains(body, "monochrome · draft") || strings.Contains(body, "Versicherungen") {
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
	rec := getQuery(rig, "/settings/presets/edit", url.Values{"t": {"scan"}, "p": {"Versicherungen", "IKK classic"}})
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
	if row := fieldRow(t, body, "resolution"); !strings.Contains(row, "IKK classic") || strings.Contains(row, "Allianz") {
		t.Errorf("the folder's override list for resolution:\n%s", row)
	}
	if row := fieldRow(t, body, "correspondent"); !strings.Contains(row, "IKK classic") || !strings.Contains(row, "Allianz") {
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
		"case":       {form("ikk CLASSIC"), 409, "already in this folder"},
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
