// SPDX-License-Identifier: AGPL-3.0-or-later

package presets

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// put writes body to a presets.json in a directory of its own.
func put(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "presets.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func load(t *testing.T, path string) (*File, Stamp) {
	t.Helper()
	f, s, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return f, s
}

func content(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// onlyFile fails unless the directory of path holds that one file.
func onlyFile(t *testing.T, path string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Errorf("the directory holds %v, want only %s", entries, filepath.Base(path))
	}
}

// skipRoot skips a test that takes a permission away, which root ignores.
func skipRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root writes everywhere")
	}
}

// entry finds the entry of a path, such as "scan ▸ Paperwork".
func entry(t *testing.T, entries []Entry, path string) Entry {
	t.Helper()
	for _, e := range entries {
		if e.Ref.String() == path {
			return e
		}
	}
	t.Fatalf("no entry %s in %+v", path, entries)
	return Entry{}
}

func TestLoadKeepsUnknownKeys(t *testing.T) {
	path := put(t, `{
  "version": 1,
  "scan": {
    "presets": {"Z": {"title": "a < b & c", "future": 1.50, "color": "gray"}, "A": {}},
    "future": {"z": [1, 2], "a": "<&>", "a": 1e400},
    "folders": {"V": {"future": 1, "settings": {"future": null}}}
  },
  "print": {"future": 12345678901234567890, "presets": {"D": {"future": "üü"}}},
  "future": 1
}`)
	f, s := load(t, path)
	if _, err := Write(path, f, s); err != nil {
		t.Fatalf("Write: %v", err)
	}
	want := `{
  "future": 1,
  "print": {
    "future": 12345678901234567890,
    "presets": {
      "D": {
        "future": "üü"
      }
    }
  },
  "scan": {
    "folders": {
      "V": {
        "folders": {},
        "future": 1,
        "presets": {},
        "settings": {
          "future": null
        }
      }
    },
    "future": {
      "z": [
        1,
        2
      ],
      "a": "<&>",
      "a": 1e400
    },
    "presets": {
      "A": {},
      "Z": {
        "color": "gray",
        "future": 1.50,
        "title": "a < b & c"
      }
    },
    "settings": {}
  },
  "version": 1
}
`
	if got := content(t, path); got != want {
		t.Errorf("written:\n%s\nwant:\n%s", got, want)
	}
}

// A part of the file that has another shape than skrá expects is kept as it
// is, and the rest of the file still reads.
func TestWrongShapesAreKept(t *testing.T) {
	for _, tc := range []struct{ name, body, keep, path, problem string }{
		{"preset", `{"scan":{"presets":{"P":[1,2]}}}`, `"P":[1,2]`, "scan ▸ P", "not an object"},
		{"null preset", `{"scan":{"presets":{"P":null}}}`, `"P":null`, "scan ▸ P", "not an object"},
		{"folder", `{"scan":{"folders":{"F":"x"}}}`, `"F":"x"`, "scan ▸ F", "not an object"},
		{"settings", `{"scan":{"folders":{"F":{"settings":7}}}}`, `"settings":7`, "scan ▸ F", `"settings"`},
		{"presets", `{"scan":{"presets":["P"]}}`, `"presets":["P"]`, "scan", `"presets"`},
		{"scan", `{"scan":[3]}`, `"scan":[3]`, "scan", "not an object"},
		{"print", `{"print":[3]}`, `"print":[3]`, "print", "not an object"},
		{"print presets", `{"print":{"presets":[3]}}`, `"presets":[3]`, "print", `"presets"`},
		{"print preset", `{"print":{"presets":{"D":3}}}`, `"D":3`, "print ▸ D", "not an object"},
		{"preset beyond a float", `{"scan":{"presets":{"P":1e400}}}`, `"P":1e400`, "scan ▸ P", "not an object"},
		{"folder beyond a float", `{"scan":{"folders":{"F":-1e400}}}`, `"F":-1e400`, "scan ▸ F", "not an object"},
		{"settings beyond a float", `{"scan":{"settings":1e999}}`, `"settings":1e999`, "scan", `"settings"`},
		{"scan beyond a float", `{"scan":1e999}`, `"scan":1e999`, "scan", "not an object"},
		{"print beyond a float", `{"print":1e999}`, `"print":1e999`, "print", "not an object"},
		{"version", `{"version":"two","scan":{}}`, `"version":"two"`, "", ""},
		{"version 0", `{"version":0}`, `"version":0`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := put(t, tc.body)
			f, s := load(t, path)
			if tc.path != "" {
				all := append(f.Entries(Scan), f.Entries(Print)...)
				if e := entry(t, all, tc.path); !strings.Contains(e.Problem, tc.problem) {
					t.Errorf("Problem = %q, want it to name %q", e.Problem, tc.problem)
				}
			}
			if _, err := Write(path, f, s); err != nil {
				t.Fatalf("Write: %v", err)
			}
			got, err := compact(content(t, path))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got, tc.keep) {
				t.Errorf("written %s, want it to keep %s", got, tc.keep)
			}
		})
	}
}

func compact(s string) (string, error) {
	var b bytes.Buffer
	err := json.Compact(&b, []byte(s))
	return b.String(), err
}

// A number too big for a float64 is no reason to lose the presets beside it.
func TestAWrongShapeLeavesTheRestReadable(t *testing.T) {
	f, _ := load(t, put(t, `{"scan":{"presets":{"P":1e400,"Good":{}}}}`))
	if _, err := f.Resolve(Ref{Scan, []string{"Good"}}); err != nil {
		t.Errorf("Resolve(Good): %v", err)
	}
	if _, err := f.Resolve(Ref{Scan, []string{"P"}}); !errors.Is(err, ErrUnreadableEntry) {
		t.Errorf("Resolve(P): %v, want ErrUnreadableEntry", err)
	}
}

// A preset added where the file holds something skrá could not read would
// take that thing's place, so the write is refused.
func TestWriteRefusesToReplaceAWrongShape(t *testing.T) {
	for _, body := range []string{
		`{"scan":{"presets":["P"]}}`,
		`{"scan":"x"}`,
		`{"print":{"presets":["P"]}}`,
		`{"print":"x"}`,
	} {
		path := put(t, body)
		f, s := load(t, path)
		f.Scan.Presets["New"] = Values{}
		if strings.Contains(body, "print") {
			f.Print["New"] = Values{}
		}
		if _, err := Write(path, f, s); err == nil {
			t.Errorf("%s: Write went through: %s", body, content(t, path))
		}
		if got := content(t, path); got != body {
			t.Errorf("%s became %s", body, got)
		}
		onlyFile(t, path)
	}
}

func TestLoadSyntaxError(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		line       int
		reason     string
	}{
		{"cut off", `{"scan": {`, 1, "end"},
		{"cut off before blank lines", "{\n\"scan\": {\n\n\n", 2, "end"},
		{"list", `[]`, 1, "top"},
		{"null", `null`, 1, "top"},
		{"number", "\n1e400", 2, "top"},
		{"empty", ``, 1, "empty"},
		{"blank", " \n\n", 1, "empty"},
		{"bad key", "{\n\"scan\": {},\nx\n}", 3, "invalid character 'x'"},
		{"open string", "{\n\"scan\": \"a\n}", 2, "invalid character"},
		{"trailing comma", "{\n\"scan\": {},\n}", 3, "invalid character '}'"},
		{"trailing data", "{\n\"scan\": {}\n}\n{\"print\": {}}", 4, "after top-level value"},
		{"not UTF-8", "{\n\"scan\": {\"presets\": {\"B\xfcro\": {}}}}", 2, "UTF-8"},
		{"key twice", "{\n\"scan\": {},\n\"scan\": {}}", 3, `"scan" comes twice`},
		{"preset twice", "{\"scan\": {\"presets\": {\n\"P\": {},\n\"Q\": {},\n\"P\": {\"title\": \"x\"}}}}", 4, `"P" comes twice`},
		{"value twice", "{\"scan\": {\"folders\": {\"F\": {\"settings\":\n{\"title\": \"a\",\n\n\"title\": \"b\"}}}}}", 4, `"title" comes twice`},
		{"half a pair in a name", "{\"scan\": {\"presets\": {\n\"a\\ud800\": {}}}}", 2, "half a character"},
		{"half a pair in an unknown key", "{\n\n\"future\\udfff\": 1}", 3, "half a character"},
		{"half a pair before another escape", `{"print": {"presets": {"\uD83D\u0041": {}}}}`, 1, "half a character"},
		{"a pair the wrong way round", `{"scan": {"folders": {"\udcce\ud83d": {}}}}`, 1, "half a character"},
		{"half a pair after a pair", `{"scan": {"settings": {"\ud83d\udcce\ud83d": 1}}}`, 1, "half a character"},
		{"print value twice", "{\"print\": {\"presets\": {\"D\":\n{\"copies\": 1,\n\"copies\": 2}}}}", 3, `"copies" comes twice`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := put(t, tc.body)
			_, s, err := Load(path)
			var syn *SyntaxError
			if !errors.As(err, &syn) {
				t.Fatalf("Load: %v, want a *SyntaxError", err)
			}
			if syn.Line != tc.line || !strings.Contains(syn.Reason, tc.reason) {
				t.Errorf("line %d: %q, want line %d naming %q", syn.Line, syn.Reason, tc.line, tc.reason)
			}
			if s != (Stamp{}) {
				t.Errorf("an unreadable file came with the stamp %v", s)
			}

			// Not even a caller with the right stamp gets to write over it.
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Write(path, builtins(), stampOf(info)); !errors.As(err, &syn) {
				t.Errorf("Write: %v, want a *SyntaxError", err)
			}
			if err := Init(path); err != nil {
				t.Errorf("Init: %v", err)
			}
			if got := content(t, path); got != tc.body {
				t.Errorf("the file became %q", got)
			}
		})
	}
}

func TestLoadMissing(t *testing.T) {
	_, s, err := Load(filepath.Join(t.TempDir(), "presets.json"))
	if !errors.Is(err, ErrNotExist) || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Load: %v, want ErrNotExist", err)
	}
	if s != (Stamp{}) {
		t.Errorf("stamp %v, want none", s)
	}
	if _, _, err := Load(t.TempDir()); err == nil || errors.Is(err, ErrNotExist) {
		t.Errorf("Load of a directory: %v", err)
	}
}

func TestStampRoundTrip(t *testing.T) {
	_, s := load(t, put(t, `{}`))
	for _, want := range []Stamp{
		{},
		s,
		{ModTime: time.Unix(0, 0).UTC(), Size: 0},
		{ModTime: time.Unix(-5, 7).UTC(), Size: 9},
	} {
		got, err := ParseStamp(want.String())
		if err != nil || got != want {
			t.Errorf("ParseStamp(%q) = %v, %v, want %v", want.String(), got, err, want)
		}
	}
	for _, bad := range []string{"", "x", "1", "1.2", "1.2.3.4", "1.-2.3", "1.2.-3", "1.1000000000.3", "+1.2.3", "01.2.3", " 1.2.3"} {
		if got, err := ParseStamp(bad); err == nil {
			t.Errorf("ParseStamp(%q) = %v, want an error", bad, got)
		}
	}
}

func TestWriteRefusesAChangedFile(t *testing.T) {
	path := put(t, `{"scan":{}}`)
	f, s := load(t, path)
	changed := `{"scan":{}} `
	if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(path, f, s); !errors.Is(err, ErrChanged) {
		t.Errorf("Write: %v, want ErrChanged", err)
	}
	if got := content(t, path); got != changed {
		t.Errorf("the file became %q", got)
	}

	// The same size at another time is a change too.
	f, s = load(t, path)
	if err := os.Chtimes(path, time.Time{}, s.ModTime.Add(time.Nanosecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(path, f, s); !errors.Is(err, ErrChanged) {
		t.Errorf("Write after a touch: %v, want ErrChanged", err)
	}

	// So is a file that was deleted, or that has come since.
	f, s = load(t, path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(path, f, s); !errors.Is(err, ErrChanged) {
		t.Errorf("Write of a deleted file: %v, want ErrChanged", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the deleted file came back: %v", err)
	}
	if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(path, f, Stamp{}); !errors.Is(err, ErrChanged) {
		t.Errorf("Write over a file that came since: %v, want ErrChanged", err)
	}
	if got := content(t, path); got != changed {
		t.Errorf("the file became %q", got)
	}
}

// A person can save the file while skrá is writing the temporary one.
func TestWriteRefusesAFileChangedWhileItWrites(t *testing.T) {
	t.Cleanup(func() { beforeSwap = func() {} })
	byHand := `{"scan": {"presets": {"By hand": {}}}}`
	for _, tc := range []struct {
		name, body string
		edit       func(path string) error
	}{
		{"changed in place", `{}`, func(path string) error { return os.WriteFile(path, []byte(byHand), 0o600) }},
		{"replaced", `{}`, func(path string) error {
			next := filepath.Join(t.TempDir(), "next")
			if err := os.WriteFile(next, []byte(byHand), 0o600); err != nil {
				return err
			}
			return os.Rename(next, path)
		}},
		{"created", "", func(path string) error { return os.WriteFile(path, []byte(byHand), 0o600) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "presets.json")
			f, s := builtins(), Stamp{}
			if tc.body != "" {
				if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
					t.Fatal(err)
				}
				f, s = load(t, path)
			}
			beforeSwap = func() {
				if err := tc.edit(path); err != nil {
					t.Error(err)
				}
			}
			if _, err := Write(path, f, s); !errors.Is(err, ErrChanged) {
				t.Errorf("Write: %v, want ErrChanged", err)
			}
			if got := content(t, path); got != byHand {
				t.Errorf("the hand edit became %q", got)
			}
			onlyFile(t, path)
		})
	}
}

func TestWriteIsAtomicAndPrivate(t *testing.T) {
	path := put(t, `{"scan":{}}`)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	f, s := load(t, path)
	s, err := Write(path, f, s)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode() != 0o600 {
		t.Errorf("mode %v, want 0600", info.Mode())
	}
	onlyFile(t, path)

	// The stamp Write gives is the one the next Load reads, so it can write
	// again.
	if _, now := load(t, path); now != s {
		t.Errorf("Write gave the stamp %v, Load %v", s, now)
	}
	if s, err = Write(path, f, s); err != nil {
		t.Fatalf("Write again: %v", err)
	}

	skipRoot(t)
	before := content(t, path)
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	f.Scan.Presets["New"] = Values{}
	if _, err := Write(path, f, s); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("Write in a read-only directory: %v, want a permission error", err)
	}
	onlyFile(t, path)
	if got := content(t, path); got != before {
		t.Errorf("the file became %q", got)
	}
}

// A rename needs no write permission on the file it replaces, but a person
// who took that permission away does not want the file replaced.
func TestWriteRefusesAReadOnlyFile(t *testing.T) {
	skipRoot(t)
	path := put(t, `{"scan":{}}`)
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	f, s := load(t, path)
	if _, err := Write(path, f, s); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("Write: %v, want a permission error", err)
	}
	if got := content(t, path); got != `{"scan":{}}` {
		t.Errorf("the file became %q", got)
	}
	onlyFile(t, path)
}

// A link, such as one into a folder of dotfiles, stays a link, and the file
// it leads to is the one that is written.
func TestWriteFollowsALink(t *testing.T) {
	real := put(t, `{"scan":{}}`)
	link := filepath.Join(t.TempDir(), "presets.json")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	f, s := load(t, link)
	f.Scan.Presets["New"] = Values{}
	if _, err := Write(link, f, s); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if to, err := os.Readlink(link); err != nil || to != real {
		t.Errorf("the link leads to %q (%v), want %q", to, err, real)
	}
	if !strings.Contains(content(t, real), `"New"`) {
		t.Errorf("the file behind the link holds %s", content(t, real))
	}
	onlyFile(t, link)
	onlyFile(t, real)

	// A link that leads nowhere may lead to a disk that is not there now.
	if err := os.Remove(real); err != nil {
		t.Fatal(err)
	}
	if err := Init(link); err == nil {
		t.Error("Init wrote through a link that leads nowhere")
	}
	if _, err := Write(link, f, Stamp{}); err == nil {
		t.Error("Write wrote through a link that leads nowhere")
	}
	if to, err := os.Readlink(link); err != nil || to != real {
		t.Errorf("the link leads to %q (%v), want %q", to, err, real)
	}
}

func TestWriteRefusesBrokenValues(t *testing.T) {
	path := put(t, `{"scan":{}}`)
	// The last one would add a key of its own.
	for _, raw := range []string{"", "{", `1,"x":2`} {
		f, s := load(t, path)
		f.Scan.Presets["New"] = Values{"title": json.RawMessage(raw)}
		if _, err := Write(path, f, s); err == nil {
			t.Errorf("Write of the value %q went through", raw)
		}
	}
	if got := content(t, path); got != `{"scan":{}}` {
		t.Errorf("the file became %q", got)
	}
}

func TestInitWritesBuiltinsOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skra", "presets.json")
	if err := Init(path); err != nil {
		t.Fatalf("Init: %v", err)
	}
	f, s := load(t, path)
	wantScan := map[string]Values{
		"Paperwork":     {"source": raw(`"feeder-duplex"`), "color": raw(`"gray"`), "resolution": raw(`300`), "format": raw(`"pdf"`)},
		"Text document": {"source": raw(`"glass"`), "color": raw(`"gray"`), "resolution": raw(`300`), "format": raw(`"pdf"`)},
		"Photo":         {"source": raw(`"glass"`), "color": raw(`"color"`), "resolution": raw(`600`), "format": raw(`"jpeg"`)},
	}
	wantPrint := map[string]Values{
		"Draft":           {"quality": raw(`"draft"`), "color": raw(`"monochrome"`)},
		"Both sides gray": {"sides": raw(`"two-sided-long-edge"`), "color": raw(`"monochrome"`)},
	}
	if !reflect.DeepEqual(f.Scan.Presets, wantScan) || !reflect.DeepEqual(f.Print, wantPrint) || f.Version != 1 {
		t.Errorf("built-ins: %s", content(t, path))
	}
	for _, e := range append(f.Entries(Scan), f.Entries(Print)...) {
		if e.Problem != "" || len(e.Warnings) > 0 {
			t.Errorf("a built-in has trouble: %+v", e)
		}
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode() != 0o600 {
		t.Errorf("mode %v (%v), want 0600", info.Mode(), err)
	}
	onlyFile(t, path)

	delete(f.Scan.Presets, "Photo")
	if _, err := Write(path, f, s); err != nil {
		t.Fatal(err)
	}
	before := content(t, path)
	if err := Init(path); err != nil {
		t.Fatalf("Init again: %v", err)
	}
	if got := content(t, path); got != before || strings.Contains(got, "Photo") {
		t.Errorf("Init changed the file: %s", got)
	}
}

// Init removes old temporary files the writer left beside presets.json, but
// leaves young ones, a directory of that name and files that are not of its
// pattern.
func TestInitSweepsOldTemps(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "presets.json")
	if err := os.WriteFile(path, []byte(`{"scan":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, ".presets-old.tmp")
	young := filepath.Join(dir, ".presets-young.tmp")
	dirTmp := filepath.Join(dir, ".presets-dir.tmp")
	foreign := filepath.Join(dir, "foreign.tmp")
	for _, p := range []string{old, young, foreign} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(dirTmp, 0o700); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	for _, p := range []string{old, dirTmp, foreign} {
		if err := os.Chtimes(p, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}
	if err := Init(path); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, err := os.Lstat(old); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the old temp file is still there: %v", err)
	}
	for _, p := range []string{path, young, dirTmp, foreign} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s went away: %v", filepath.Base(p), err)
		}
	}
}

func raw(s string) json.RawMessage { return json.RawMessage(s) }

func TestEntriesOrderAndProblems(t *testing.T) {
	f, _ := load(t, put(t, `{"scan": {
  "folders": {
    "Versicherungen": {"presets": {"Nordlicht Kasse": {}}, "folders": {"Kranken": {"presets": {"Barmer": {}}}}},
    "auto": {}
  },
  "presets": {
    "Zebra": {"source": "adf", "future": 1, "resolution": 700},
    "ä": {"resolution": "300"},
    "Ä": {},
    "apfel": {"resolution": null}
  }
}}`))
	entries := f.Entries(Scan)
	var got []string
	for _, e := range entries {
		kind := "preset"
		if e.Folder {
			kind = "folder"
		}
		got = append(got, kind+" "+e.Ref.String())
	}
	want := []string{
		"folder scan ▸ auto",
		"folder scan ▸ Versicherungen",
		"folder scan ▸ Versicherungen ▸ Kranken",
		"preset scan ▸ Versicherungen ▸ Kranken ▸ Barmer",
		"preset scan ▸ Versicherungen ▸ Nordlicht Kasse",
		"preset scan ▸ apfel",
		"preset scan ▸ Zebra",
		"preset scan ▸ Ä",
		"preset scan ▸ ä",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("entries:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	if e := entry(t, entries, "scan ▸ ä"); !strings.Contains(e.Problem, "resolution") {
		t.Errorf("Problem = %q, want it to name resolution", e.Problem)
	}
	e := entry(t, entries, "scan ▸ Zebra")
	if e.Problem != "" {
		t.Errorf("Problem = %q, want none", e.Problem)
	}
	if all := strings.Join(e.Warnings, "\n"); len(e.Warnings) != 3 || !strings.Contains(all, "adf") ||
		!strings.Contains(all, "future") || !strings.Contains(all, "700") {
		t.Errorf("Warnings = %q, want adf, 700 and future", e.Warnings)
	}
	if e := entry(t, entries, "scan ▸ apfel"); e.Problem != "" || len(e.Warnings) > 0 {
		t.Errorf("a clear has trouble: %+v", e)
	}
}

// What is wrong with the top folder has no entry of its own to stand on, so
// the top is listed when there is something to say.
func TestEntriesListATroubledTop(t *testing.T) {
	f, _ := load(t, put(t, `{"scan": {"settings": {"color": 1}, "presets": {"P": {}}}, "print": {"future": 1}}`))
	top := entry(t, f.Entries(Scan), "scan")
	if !top.Folder || !strings.Contains(top.Problem, "color") {
		t.Errorf("top = %+v", top)
	}
	// A preset that would miss what its folder says is no preset to pick.
	if p := entry(t, f.Entries(Scan), "scan ▸ P"); !strings.Contains(p.Problem, "color") {
		t.Errorf("Problem = %q, want the folder's", p.Problem)
	}
	if top := entry(t, f.Entries(Print), "print"); len(top.Warnings) != 1 || top.Problem != "" {
		t.Errorf("print top = %+v", top)
	}
}

// Names a person wrote against the rules are listed and kept.
func TestEntriesWithNamesAgainstTheRules(t *testing.T) {
	path := put(t, `{"scan": {
  "folders": {"Same": {"presets": {"Inside": {}}}},
  "presets": {"": {}, "a ▸ b": {}, " x": {}, "Nordlicht Kasse": {}, "Nordlicht kasse": {}, "Same": {}}
}}`)
	f, s := load(t, path)
	entries := f.Entries(Scan)
	for _, name := range []string{"", "a ▸ b", " x", "Nordlicht Kasse", "Nordlicht kasse"} {
		e := entry(t, entries, Ref{Scan, []string{name}}.String())
		if e.Problem != "" || len(e.Warnings) != 1 {
			t.Errorf("%q: %+v, want one warning", name, e)
		}
		if _, err := f.Resolve(e.Ref); err != nil {
			t.Errorf("%q: Resolve: %v", name, err)
		}
	}

	// One path for two entries names neither of them.
	same := 0
	for _, e := range entries {
		if e.Ref.String() == "scan ▸ Same" {
			same++
			if e.Problem == "" {
				t.Errorf("%+v has no problem", e)
			}
		}
	}
	if same != 2 {
		t.Errorf("%d entries named Same, want 2", same)
	}
	if _, err := f.Resolve(Ref{Scan, []string{"Same"}}); !errors.Is(err, ErrUnreadableEntry) {
		t.Errorf("Resolve: %v, want ErrUnreadableEntry", err)
	}
	// What is inside the folder has a path of its own.
	if e := entry(t, entries, "scan ▸ Same ▸ Inside"); e.Problem != "" {
		t.Errorf("%+v, want no problem", e)
	}
	if _, err := f.Resolve(Ref{Scan, []string{"Same", "Inside"}}); err != nil {
		t.Errorf("Resolve inside: %v", err)
	}

	if _, err := Write(path, f, s); err != nil {
		t.Fatal(err)
	}
	if again, _ := load(t, path); !reflect.DeepEqual(again, f) {
		t.Errorf("the file became %s", content(t, path))
	}
}

func TestCheckName(t *testing.T) {
	for _, name := range []string{"Nordlicht Kasse", "Büro 📎", strings.Repeat("ü", 100), "x"} {
		if err := CheckName(name); err != nil {
			t.Errorf("CheckName(%q): %v", name, err)
		}
	}
	for _, name := range []string{"", strings.Repeat("ü", 101), " x", "x ", " ", "a▸b", "a\tb", "a\x7fb", "a\u0085b", "B\xfcro", notObject} {
		if err := CheckName(name); err == nil {
			t.Errorf("CheckName(%q) passed", name)
		}
	}

	f := &Folder{Presets: map[string]Values{"Nordlicht Kasse": {}}}
	if !f.NameTaken("nordlicht Kasse") || f.NameTaken("Nordlicht") {
		t.Error("NameTaken beside a preset")
	}
	f = &Folder{Folders: map[string]*Folder{"Nordlicht Kasse": {}}}
	if !f.NameTaken("nordlicht Kasse") || f.NameTaken("Nordlicht") {
		t.Error("NameTaken beside a folder")
	}
}

func TestNamesRoundTrip(t *testing.T) {
	path := put(t, `{}`)
	f, s := load(t, path)
	names := []string{"Büro 📎", "ü", "a<b>&c", `"\`, strings.Repeat("ü", 100)}
	for _, n := range names {
		f.Scan.Presets[n] = Values{}
	}
	if _, err := Write(path, f, s); err != nil {
		t.Fatal(err)
	}
	if again, _ := load(t, path); !reflect.DeepEqual(again.Scan.Presets, f.Scan.Presets) {
		t.Errorf("names became %v", again.Scan.Presets)
	}
	if !strings.Contains(content(t, path), `"Büro 📎"`) || !strings.Contains(content(t, path), `"a<b>&c"`) {
		t.Errorf("names are escaped: %s", content(t, path))
	}
}

// Only a key that would come back as another one is refused. A value is
// written back as it was, whatever it holds.
func TestEscapedNamesRoundTrip(t *testing.T) {
	path := put(t, `{"scan":{"presets":{"B\u00fcro \ud83d\udcce":{"title":"a\ud800"},"a\\ud800":{},"\ufffd":{}}},"future":{"b\udfff":1}}`)
	f, s := load(t, path)
	for _, n := range []string{"Büro 📎", `a\ud800`, "\ufffd"} {
		if _, ok := f.Scan.Presets[n]; !ok {
			t.Errorf("no preset %q in %v", n, f.Scan.Presets)
		}
	}
	if _, err := Write(path, f, s); err != nil {
		t.Fatal(err)
	}
	if got := content(t, path); !strings.Contains(got, `"a\ud800"`) || !strings.Contains(got, `"b\udfff"`) {
		t.Errorf("the values became %s", got)
	}
	if again, _ := load(t, path); !reflect.DeepEqual(again.Scan.Presets, f.Scan.Presets) {
		t.Errorf("names became %v", again.Scan.Presets)
	}
}

// A document that nests deeper than skrá ever writes is refused while it is
// read, before its levels multiply: 4900 folders in 85 KB took more than 2 GB
// to write back. What nests to the limit still reads and writes.
func TestLoadRefusesDeepNesting(t *testing.T) {
	folders := func(n int) string {
		return `{"scan":` + strings.Repeat(`{"folders":{"F":`, n) + `{}` + strings.Repeat(`}}`, n) + `}`
	}
	lists := func(n int) string {
		return `{"future":` + strings.Repeat("[", n) + strings.Repeat("]", n) + `}`
	}
	for name, doc := range map[string]string{
		"folders":          folders(4900),
		"one too many":     lists(32),
		"an unknown value": "{\n\"future\":" + strings.Repeat(`{"a":`, 9000) + "1" + strings.Repeat("}", 9001),
	} {
		path := put(t, doc)
		var syn *SyntaxError
		if _, _, err := Load(path); !errors.As(err, &syn) || !strings.Contains(syn.Reason, "nests") {
			t.Errorf("%s: Load = %.200v, want a SyntaxError about the nesting", name, err)
		}
		if got := content(t, path); got != doc {
			t.Errorf("%s: the file changed", name)
		}
	}
	// Brackets in a text are no nesting, also after an escaped quote.
	for name, doc := range map[string]string{
		"at the limit": lists(31),
		"in a text":    `{"future":"\"\\` + strings.Repeat("[{", 500) + `"}`,
	} {
		path := put(t, doc)
		f, s := load(t, path)
		if _, err := Write(path, f, s); err != nil {
			t.Errorf("%s: Write: %v", name, err)
		}
	}
}

// limit is the size of the biggest file skrá reads and writes.
const limit = 512 << 10

func TestLoadRefusesAHugeFile(t *testing.T) {
	path := put(t, `{}`)
	if err := os.Truncate(path, limit+1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(path); err == nil || !strings.Contains(err.Error(), "bigger than 512 KiB. Make it smaller by hand") {
		t.Errorf("Load = %v, want the size refused", err)
	}
}

// The size a file reports is no bound: it can grow after the look at it, and
// the files of the kernel report none.
func TestReadStopsAtTheLimit(t *testing.T) {
	path := put(t, ``)
	if err := os.Truncate(path, 8*limit); err != nil {
		t.Fatal(err)
	}
	data, _, _, err := readOnce(path)
	if err != nil || len(data) != limit+1 {
		t.Errorf("readOnce gave %d bytes (%v), want %d", len(data), err, limit+1)
	}

	const big = "/proc/kallsyms" // some megabytes
	info, err := os.Stat(big)
	if err != nil || info.Size() != 0 {
		t.Skip("no file here reports a size of 0 and holds more")
	}
	if _, _, err := Load(big); err == nil || !strings.Contains(err.Error(), "bigger than") {
		t.Errorf("Load = %v, want the size refused", err)
	}
}

// The indent can make a small file many times bigger. What Load would refuse
// for its size is not written, as the presets would then be lost for good.
func TestWriteRefusesWhatLoadWouldRefuse(t *testing.T) {
	doc := `{"future":` + strings.Repeat("[", 31) + strings.Repeat("1,", 100_000) + "1" + strings.Repeat("]", 31) + `}`
	if len(doc) >= limit {
		t.Fatalf("the file has %d bytes, too many for Load", len(doc))
	}
	path := put(t, doc)
	f, s := load(t, path)
	if _, err := Write(path, f, s); err == nil || !strings.Contains(err.Error(), "bigger than 512 KiB") ||
		!strings.Contains(err.Error(), "Delete") {
		t.Errorf("Write = %v, want the size refused and what to do", err)
	}
	if content(t, path) != doc {
		t.Error("the file changed")
	}
	onlyFile(t, path)
}

func TestWriteToTheLimit(t *testing.T) {
	path := put(t, `{"future":""}`)
	f, s := load(t, path)
	data, err := f.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	fill := func(n int) { f.Extra["future"] = raw(`"` + strings.Repeat("x", n) + `"`) }
	room := limit - len(data) - 1 // the final newline

	fill(room + 1)
	if _, err := Write(path, f, s); err == nil {
		t.Error("Write of one byte too many went through")
	}
	if got := content(t, path); got != `{"future":""}` {
		t.Errorf("the file became %.200q", got)
	}
	onlyFile(t, path)

	fill(room)
	if _, err := Write(path, f, s); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if n := len(content(t, path)); n != limit {
		t.Errorf("the file has %d bytes, want %d", n, limit)
	}
	if again, _ := load(t, path); !reflect.DeepEqual(again, f) {
		t.Error("the file reads back as something else")
	}
}
