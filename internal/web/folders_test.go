// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/config"
	"github.com/nemesis398/skra/internal/scan"
)

// rootRig is a save rig whose home is a folder root, with Documents/Tax
// already there, and the default scan folder in Scans.
func rootRig(t *testing.T) (rig *scanRig, home, picked string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	rig = newScanRig(t, 3, nil)
	rig.s.now = func() time.Time { return saveDay }
	scans := filepath.Join(home, "Scans")
	picked = filepath.Join(home, "Documents", "Tax")
	if err := os.MkdirAll(picked, 0o755); err != nil {
		t.Fatal(err)
	}
	rig.s.cfg.ScanFolder = scans
	rig.s.cfg.ScanFolders = []config.Folder{{Name: "Scans", Path: scans}}
	rig.s.cfg.FolderRoots = []config.Folder{{Name: "Home", Path: home}}
	own(rig.s).folders = configFolders(rig.s.cfg)
	own(rig.s).roots = configRoots(rig.s.cfg)
	return rig, home, picked
}

func TestSaveIntoAPickedFolder(t *testing.T) {
	rig, home, picked := rootRig(t)
	scans := filepath.Join(home, "Scans")

	var asked string
	saveScanFiles = func(s *scan.Session, folder, title, format string, docs [][]scan.Page, names []string, now time.Time, words func(scan.Page) ([]scan.Word, error)) ([]string, error) {
		asked = folder
		return scan.SaveSearchable(s, folder, title, format, docs, names, now, words)
	}
	t.Cleanup(func() { saveScanFiles = scan.SaveSearchable })

	sess := rig.session(t, 2)
	q := url.Values{"title": {"X"}, "format": {"pdf"}, "path": {"~/Documents/Tax"}}
	if rec := get(rig.h, "/scan/"+sess.ID+"/name?"+url.Values{"title": {"X"}, "format": {"pdf"}, "path": {"~/Documents/Tax"}}.Encode()); rec.Code != 200 ||
		rec.Body.String() != "~/Documents/Tax/2026-11-14 X.pdf" {
		t.Fatalf("name in the picked folder: %d %q", rec.Code, rec.Body.String())
	}
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", q)
	if rec.Code != 200 || rec.Body.String() != `Saved "2026-11-14 X.pdf" in ~/Documents/Tax.` || strings.Contains(rec.Body.String(), "/proc") {
		t.Fatalf("save: status %d, %q", rec.Code, rec.Body.String())
	}
	if !strings.HasPrefix(asked, "/proc/self/fd/") {
		t.Errorf("the save got %q, want the opened folder through /proc/self/fd", asked)
	}
	file := filepath.Join(picked, "2026-11-14 X.pdf")
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the saved file: %v, %v; want mode 0600", fi, err)
	}
	if _, err := os.Stat(scans); !os.IsNotExist(err) {
		t.Errorf("the default folder was written to: %v", err)
	}
	if e := lastEvent(t, rig.s); e.Action != "scan.save" || e.Target != file || strings.Contains(e.Target, "/proc") || !e.OK {
		t.Errorf("logged %+v, want scan.save of %s", e, file)
	}

	// Several pictures of a page each land in the picked folder, and the
	// preview names the picked path too.
	for _, format := range []string{"png", "jpeg"} {
		sess := rig.session(t, 2)
		form := url.Values{"title": {"Y"}, "format": {format}, "path": {filepath.Join(home, "Documents", "Tax")}}
		shown := get(rig.h, "/scan/"+sess.ID+"/name?"+url.Values{"title": {"Y"}, "format": {format}, "path": {"~/Documents/Tax"}}.Encode())
		if shown.Code != 200 || !strings.HasPrefix(shown.Body.String(), "~/Documents/Tax/2026-11-14 Y 1.") {
			t.Fatalf("name as %s: %d %q", format, shown.Code, shown.Body.String())
		}
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", form)
		if rec.Code != 200 || strings.Contains(rec.Body.String(), "/proc") {
			t.Fatalf("save as %s: %d %q", format, rec.Code, rec.Body.String())
		}
		ext := saveExts[format]
		for i := 1; i <= 2; i++ {
			name := filepath.Join(picked, "2026-11-14 Y "+string(rune('0'+i))+"."+ext)
			if _, err := os.Stat(name); err != nil {
				t.Errorf("missing %s: %v", name, err)
			}
		}
		if e := lastEvent(t, rig.s); e.Action != "scan.save" || e.Target != filepath.Join(picked, "2026-11-14 Y 1."+ext)+" and 1 more" {
			t.Errorf("logged %+v, want the first picked path and how many follow", e)
		}
	}

	// A folder outside the roots is refused; a link out of a root too.
	outside := t.TempDir()
	link := filepath.Join(home, "out-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{outside, "~/out-link", "~/Documents/.hidden"} {
		sess := rig.session(t, 1)
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{"title": {"Z"}, "format": {"pdf"}, "path": {path}})
		if rec.Code != 400 {
			t.Errorf("save to %q: status %d, %q; want 400", path, rec.Code, rec.Body.String())
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "2026-11-14 Z.pdf")); !os.IsNotExist(err) {
		t.Errorf("a save went outside the root: %v", err)
	}

	// A folder that cannot be written says so in one sentence that names it.
	if os.Geteuid() != 0 {
		locked := filepath.Join(home, "Documents", "Locked")
		if err := os.MkdirAll(locked, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(locked, 0o700) })
		sess := rig.session(t, 1)
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{"title": {"W"}, "format": {"pdf"}, "path": {"~/Documents/Locked"}})
		if rec.Code != http.StatusInternalServerError || rec.Body.String() != "skrá may not write in ~/Documents/Locked." {
			t.Errorf("a locked folder: status %d, %q", rec.Code, rec.Body.String())
		}
		if n := rig.pages(t, sess.ID); n != 1 {
			t.Errorf("the failed save kept %d pages, want 1", n)
		}
	}
}

func TestPresetWithAPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	rig := newScanRig(t, 3, nil)
	docs := filepath.Join(home, "Docs")
	picked := filepath.Join(home, "Picked")
	for _, d := range []string{docs, picked} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rig.s.cfg.ScanFolders = []config.Folder{{Name: "Scans", Path: filepath.Join(home, "Scans")}, {Name: "Docs", Path: docs}}
	rig.s.cfg.FolderRoots = []config.Folder{{Name: "Home", Path: home}}
	own(rig.s).folders = configFolders(rig.s.cfg)
	own(rig.s).roots = configRoots(rig.s.cfg)
	path := filepath.Join(t.TempDir(), "presets.json")
	own(rig.s).presets = path
	tree := `{"version": 1, "scan": {"settings": {}, "presets": {
  "Here": {"folder": "~/Picked"},
  "Configured": {"folder": "~/Docs"},
  "Named": {"folder": "Docs"},
  "NoFolder": {"folder": "Nowhere"},
  "Gone": {"folder": "~/Gone"},
  "Outside": {"folder": "` + t.TempDir() + `"}
}, "folders": {}}}`
	if err := os.WriteFile(path, []byte(tree), 0o600); err != nil {
		t.Fatal(err)
	}
	q := func(name string) url.Values { return url.Values{"p": {name}, "scanner": {rig.url}} }
	for name, want := range map[string]string{"Here": "~/Picked", "Configured": "~/Docs", "Named": "~/Docs"} {
		a := pickPreset(t, rig, q(name))
		if got := a.value("folder"); got != want || len(a.Notes) != 0 {
			t.Errorf("%s folder = %q, notes = %q; want %q and no notes", name, got, a.Notes, want)
		}
	}
	for name, what := range map[string]string{"NoFolder": "Nowhere", "Gone": "~/Gone", "Outside": ""} {
		a := pickPreset(t, rig, q(name))
		if got := a.value("folder"); got != "<default>" {
			t.Errorf("%s folder = %q, want the default", name, got)
		}
		if len(a.Notes) == 0 {
			t.Fatalf("%s gave no note", name)
		}
		note := strings.Join(a.Notes, "\n")
		if !strings.Contains(note, name) || !strings.Contains(note, what) {
			t.Errorf("%s note = %q, want it to name the preset and %q", name, note, what)
		}
	}

	// A preset saved from the form keeps the name of a folder of the config and
	// the path of any other, and refuses a path that is gone.
	withPaperless(rig)
	form := url.Values{
		"p": {}, "name": {"Steuer"}, "stamp": {""}, "scanner": {rig.url}, "source": {"Feeder"}, "duplex": {"false"},
		"color": {"Grayscale8"}, "resolution": {"300"}, "size": {"A4"}, "destination": {"folder"},
		"folder": {"~/Picked"}, "format": {"pdf"},
	}
	for _, bad := range []string{"Picked", "~/Gone", t.TempDir()} {
		f := url.Values{}
		for k, v := range form {
			f[k] = append([]string(nil), v...)
		}
		f.Set("stamp", fileStamp(t, path))
		f.Set("name", "Bad "+filepath.Base(bad))
		f.Set("folder", bad)
		if rec := postTo(rig.s, rig.h, "/presets/scan/save", f); rec.Code != 400 || rec.Body.String() == "" {
			t.Errorf("preset folder %q: status %d, %q; want 400 with a sentence", bad, rec.Code, rec.Body.String())
		}
	}
	form.Set("stamp", fileStamp(t, path))
	if rec := postTo(rig.s, rig.h, "/presets/scan/save", form); rec.Code != 200 {
		t.Fatalf("save preset with a path: %d %q", rec.Code, rec.Body.String())
	}
	if got := ownValues(t, path, "Steuer"); string(got["folder"]) != `"~/Picked"` {
		t.Errorf("stored folder = %s, want ~/Picked", got["folder"])
	}
	form.Set("name", "Named")
	form.Set("folder", "~/Docs")
	form.Set("replace", "true")
	form.Set("stamp", fileStamp(t, path))
	if rec := postTo(rig.s, rig.h, "/presets/scan/save", form); rec.Code != 200 {
		t.Fatalf("save preset with a folder of the config: %d %q", rec.Code, rec.Body.String())
	}
	if got := ownValues(t, path, "Named"); string(got["folder"]) != `"Docs"` {
		t.Errorf("stored folder = %s, want Docs", got["folder"])
	}
}

func TestFolderRoutes(t *testing.T) {
	rig, home, picked := rootRig(t)
	docs := filepath.Join(home, "Documents")
	if err := os.MkdirAll(filepath.Join(docs, ".hidden"), 0o755); err != nil {
		t.Fatal(err)
	}
	linkOut := filepath.Join(home, "out-link")
	if err := os.Symlink(t.TempDir(), linkOut); err != nil {
		t.Fatal(err)
	}

	rec := get(rig.h, "/folders?path="+url.QueryEscape("~/Documents"))
	if rec.Code != 200 {
		t.Fatalf("GET /folders: %d %q", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"Home", "Documents", "Tax", "new folder", "use this folder", `data-folder-use="~/Documents"`, `data-folder-go="~/Documents"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the folder fragment lacks %q:\n%s", want, body)
		}
	}
	for _, not := range []string{".hidden", "out-link", "/proc/self/fd"} {
		if strings.Contains(body, not) {
			t.Errorf("the folder fragment has %q:\n%s", not, body)
		}
	}
	for _, path := range []string{filepath.Join(home, "out-link"), "~/Documents/.hidden", "~/Gone"} {
		if rec := get(rig.h, "/folders?path="+url.QueryEscape(path)); rec.Code < 400 || rec.Body.String() == "" {
			t.Errorf("GET /folders?path=%q: status %d, %q; want a refusal", path, rec.Code, rec.Body.String())
		}
	}

	rec = postTo(rig.s, rig.h, "/folders/new", url.Values{"path": {"~/Documents"}, "name": {"New"}})
	if rec.Code != 200 || rec.Body.String() != `Made the folder "New".` {
		t.Fatalf("POST /folders/new: %d %q", rec.Code, rec.Body.String())
	}
	if fi, err := os.Stat(filepath.Join(docs, "New")); err != nil || !fi.IsDir() {
		t.Errorf("the folder was not made: %v, %v", fi, err)
	}
	if e := lastEvent(t, rig.s); e.Action != "folder.new" || e.Target != "~/Documents/New" || !e.OK {
		t.Errorf("logged %+v, want folder.new of ~/Documents/New", e)
	}
	for _, name := range []string{"New", ".hidden", "a/b", "", "a\nb"} {
		if rec := postTo(rig.s, rig.h, "/folders/new", url.Values{"path": {"~/Documents"}, "name": {name}}); rec.Code < 400 || strings.Contains(rec.Body.String(), "mkdir") {
			t.Errorf("new folder %q: status %d, %q; want a refusal in a sentence", name, rec.Code, rec.Body.String())
		}
	}

	// The save row has another folder and the panel, but not without roots.
	page := get(rig.h, "/scan").Body.String()
	for _, want := range []string{`id="scan-folder"`, `name="path"`, `data-more="1"`, "another folder …", `id="folder-panel"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the scan page lacks %q", want)
		}
	}
	if strings.Contains(page, picked) {
		t.Error("the scan page puts an absolute path where the home is short")
	}
	off := newScanRig(t, 1, nil)
	offpage := get(off.h, "/scan").Body.String()
	for _, not := range []string{"another folder", `id="folder-panel"`, `name="path"`} {
		if strings.Contains(offpage, not) {
			t.Errorf("without roots the scan page has %q", not)
		}
	}
	if rec := get(off.h, "/folders"); rec.Code != 400 {
		t.Errorf("GET /folders without roots: %d, want 400", rec.Code)
	}
	if rec := postTo(off.s, off.h, "/folders/new", url.Values{"path": {t.TempDir()}, "name": {"x"}}); rec.Code != 400 {
		t.Errorf("POST /folders/new without roots: %d, want 400", rec.Code)
	}
}

func TestSaveIntoAPickedFolderNeedsRoots(t *testing.T) {
	rig, _ := newSaveRig(t, nil)
	other := t.TempDir()
	sess := rig.session(t, 1)
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{"title": {"X"}, "format": {"pdf"}, "path": {other}})
	if rec.Code != 400 || rec.Body.String() == "" {
		t.Errorf("save outside any root: status %d, %q", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(other, "2026-11-14 X.pdf")); !os.IsNotExist(err) {
		t.Errorf("a save went into a folder with no root: %v", err)
	}
}

// The save row values and the panel are in the page even when only one scan
// folder is configured, as long as the picker has a root.
func TestFolderPickerWithOneScanFolder(t *testing.T) {
	rig, _, _ := rootRig(t)
	body := get(rig.h, "/scan").Body.String()
	if !strings.Contains(body, `<option value="~/Scans">Scans</option>`) {
		t.Errorf("the save row lacks the configured folder by path:\n%s", body)
	}
}

// Only a refusal that is about the folder carries X-Skra-Folder, as the page
// holds the save on it until a person picks another folder.
func TestFolderRefusalsAreMarked(t *testing.T) {
	rig, home, _ := rootRig(t)
	ask := func(id, how, format, path string) (int, string) {
		q := url.Values{"title": {"X"}, "format": {format}, "path": {path}}
		rec := get(rig.h, "/scan/"+id+"/name?"+q.Encode())
		if how == "save" {
			rec = postTo(rig.s, rig.h, "/scan/"+id+"/save", q)
		}
		return rec.Code, rec.Header().Get("X-Skra-Folder")
	}
	full, empty := rig.session(t, 1), rig.session(t, 0)
	for _, how := range []string{"name", "save"} {
		for _, c := range []struct {
			what, id, format, path, want string
			code                         int
		}{
			{"a folder that is gone", full.ID, "pdf", "~/Gone", "gone", 400},
			{"a folder outside", full.ID, "pdf", t.TempDir(), "gone", 400},
			{"no path at all", full.ID, "pdf", "Elsewhere", "gone", 400},
			{"another format", full.ID, "docx", "~/Documents/Tax", "", 400},
			{"a scan without pages", empty.ID, "pdf", "~/Documents/Tax", "", 400},
			{"a scan that is gone", "20000101-000000-0000", "pdf", "~/Documents/Tax", "", 404},
		} {
			if code, got := ask(c.id, how, c.format, c.path); code != c.code || got != c.want {
				t.Errorf("%s, %s: status %d, X-Skra-Folder %q; want %d, %q", how, c.what, code, got, c.code, c.want)
			}
		}
	}
	for path, want := range map[string]string{"~/Gone": "gone", t.TempDir(): "gone", home: ""} {
		if got := get(rig.h, "/folders?path="+url.QueryEscape(path)).Header().Get("X-Skra-Folder"); got != want {
			t.Errorf("GET /folders?path=%s: X-Skra-Folder %q, want %q", path, got, want)
		}
	}
}

// A folder of the config may be a link, also one that leads out of the roots.
// A save goes to where it led when the save began, all files of it, even when
// the link is swapped meanwhile.
func TestSaveStaysInTheConfiguredFolder(t *testing.T) {
	rig, home, _ := rootRig(t)
	was, other, link := t.TempDir(), t.TempDir(), filepath.Join(home, "Scans")
	if err := os.Symlink(was, link); err != nil {
		t.Fatal(err)
	}
	saveScanFiles = func(s *scan.Session, folder, title, format string, docs [][]scan.Page, names []string, now time.Time, words func(scan.Page) ([]scan.Word, error)) ([]string, error) {
		if err := os.Remove(link); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(other, link); err != nil {
			t.Error(err)
		}
		return scan.SaveSearchable(s, folder, title, format, docs, names, now, words)
	}
	t.Cleanup(func() { saveScanFiles = scan.SaveSearchable })
	sess := rig.session(t, 2)
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{"title": {"X"}, "format": {"jpeg"}, "path": {"~/Scans"}})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "in ~/Scans.") {
		t.Fatalf("save: status %d, %q", rec.Code, rec.Body.String())
	}
	for dir, want := range map[string]int{was: 2, other: 0} {
		if got, err := os.ReadDir(dir); err != nil || len(got) != want {
			t.Errorf("%s holds %v, %v; want %d files", dir, got, err, want)
		}
	}
}

// A failed save removes the folders it made, and neither the log nor the
// answer names the descriptor it wrote through.
func TestFailedSaveLeavesNoFolder(t *testing.T) {
	rig, home, picked := rootRig(t)
	deep := filepath.Join(home, "New", "Scans")
	own(rig.s).folders = []config.Folder{{Name: "Scans", Path: deep}}
	saveScanFiles = func(_ *scan.Session, folder, _, _ string, _ [][]scan.Page, _ []string, _ time.Time, _ func(scan.Page) ([]scan.Word, error)) ([]string, error) {
		if fi, err := os.Stat(folder); err != nil || !fi.IsDir() {
			t.Errorf("the save got %q: %v, %v; want a folder that is there", folder, fi, err)
		}
		return nil, fmt.Errorf("scan: write %s/x.tmp: disk full", folder)
	}
	t.Cleanup(func() { saveScanFiles = scan.SaveSearchable })
	for _, dir := range []string{deep, picked} {
		sess := rig.session(t, 1)
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{"title": {"X"}, "format": {"pdf"}, "path": {dir}})
		if rec.Code != 500 || strings.Contains(rec.Body.String(), "/proc") {
			t.Errorf("save to %s: status %d, %q", dir, rec.Code, rec.Body.String())
		}
		if e := lastEvent(t, rig.s); e.OK || strings.Contains(e.Detail, "/proc") || !strings.Contains(e.Detail, dir+"/x.tmp: disk full") {
			t.Errorf("logged %+v, want the reason with %s", e, dir)
		}
	}
	if _, err := os.Lstat(filepath.Join(home, "New")); !os.IsNotExist(err) {
		t.Errorf("the failed save left the folders it made: %v", err)
	}
	if _, err := os.Stat(picked); err != nil {
		t.Errorf("the failed save took a folder it did not make: %v", err)
	}

	// The save that works makes them, and they stay.
	saveScanFiles = scan.SaveSearchable
	sess := rig.session(t, 1)
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{"title": {"X"}, "format": {"pdf"}}); rec.Code != 200 {
		t.Fatalf("save: status %d, %q", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(deep, "2026-11-14 X.pdf")); err != nil {
		t.Error(err)
	}
	if fi, err := os.Stat(deep); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("the folder made: %v, %v; want mode 0700", fi, err)
	}
}

// A drop folder that may be written to but not read still takes a scan.
func TestSaveIntoAFolderThatCannotBeRead(t *testing.T) {
	rig, home, _ := rootRig(t)
	drop := filepath.Join(home, "Scans")
	if err := os.Mkdir(drop, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(drop, 0o700) })
	sess := rig.session(t, 1)
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{"title": {"X"}, "format": {"pdf"}, "path": {"~/Scans"}}); rec.Code != 200 {
		t.Fatalf("save: status %d, %q", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(drop, "2026-11-14 X.pdf")); err != nil {
		t.Error(err)
	}
}
