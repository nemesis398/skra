// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nemesis398/skra/internal/cups"
)

const twoSidesRefused = "The printer cannot print borderless on both sides."

// keepJobs makes the fake take every job and gives the options of the last.
func keepJobs(f *fakeCUPS) *cups.JobOptions {
	got := new(cups.JobOptions)
	f.set(func(f *fakeCUPS) {
		f.print = func(_, _, _ string, o cups.JobOptions, doc io.Reader) (int, error) {
			*got = o
			io.Copy(io.Discard, doc)
			return 5, nil
		}
	})
	return got
}

// presetsFor gives the person of the server a presets file with these print
// presets.
func presetsFor(t *testing.T, s *Server, print string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "presets.json")
	if err := os.WriteFile(path, []byte(`{"version": 1, "print": {"presets": {`+print+`}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	own(s).presets = path
	return path
}

// TestBorderlessPaperTwoSided: a paper that is borderless itself is printed on
// one side only, as with the borderless switch.
func TestBorderlessPaperTwoSided(t *testing.T) {
	f := sizesFake(t, cups.Size{Name: "Photo strip", Width: 99, Height: 210})
	got := keepJobs(f)
	s, h := actionServer(t, f)
	two := [2]string{"sides", "two-sided-long-edge"}

	rec := printWith(s, h, [2]string{"paper", cardPaper}, two)
	if rec.Code != 400 || rec.Body.String() != twoSidesRefused || f.prints() != 0 {
		t.Errorf("two-sided: %d %q, %d jobs", rec.Code, rec.Body.String(), f.prints())
	}
	if rec := printWith(s, h, [2]string{"paper", cardPaper}); rec.Code != 200 || got.Media != cardPaper || got.Sides != "one-sided" {
		t.Errorf("no sides given: %d %q, options %+v", rec.Code, rec.Body.String(), *got)
	}
	if o := printRowOf(t, h, "Virtual-MFC"); !slices.Equal(o.Edge, []string{cardPaper}) {
		t.Errorf("the row's borderless papers = %q", o.Edge)
	}

	// A preset with both keeps the paper, and cannot be saved like that.
	path := presetsFor(t, s, `"Strip": {"paper": "`+cardPaper+`", "sides": "two-sided-long-edge", "borderless": true}`)
	a := pickPrint(t, h, "Strip", "Virtual-MFC")
	if a.value("paper") != cardPaper || a.value("sides") != "<default>" || a.value("borderless") != "<default>" ||
		!slices.Equal(a.Notes, []string{"Strip asks for 2-sided, long edge on a borderless paper, which Brother cannot print. It prints on one side."}) {
		t.Errorf("Strip = %+v, notes %q", a.Fields, a.Notes)
	}
	form := printRow(url.Values{"stamp": {fileStamp(t, path)}, "name": {"New"}, "paper": {cardPaper}})
	if rec := postTo(s, h, "/presets/print/save", form); rec.Code != 400 || rec.Body.String() != twoSidesRefused {
		t.Errorf("save: %d %q", rec.Code, rec.Body.String())
	}

	// The same when it is the queue's default paper and the job names none.
	f.set(func(f *fakeCUPS) {
		f.printers = slices.Clone(f.printers)
		f.printers[1].MediaDefault = cardPaper
	})
	if rec := printWith(s, h, two); rec.Code != 400 || rec.Body.String() != twoSidesRefused {
		t.Errorf("as default paper: %d %q", rec.Code, rec.Body.String())
	}

	// A size with white edges prints on both sides.
	f = sizesFake(t, cups.Size{Name: "Gift card", Width: 99, Height: 210, Margin: 12})
	got = keepJobs(f)
	s, h = actionServer(t, f)
	if rec := printWith(s, h, [2]string{"paper", cardPaper}, two); rec.Code != 200 || got.Sides != two[1] {
		t.Errorf("with white edges: %d %q, options %+v", rec.Code, rec.Body.String(), *got)
	}
	if o := printRowOf(t, h, "Virtual-MFC"); len(o.Edge) != 0 {
		t.Errorf("a size with white edges is a borderless paper of the row: %q", o.Edge)
	}
}

// TestBorderlessWithoutSides: the queue's own default may be two-sided, so a
// borderless job says one-sided when the printer could do both.
func TestBorderlessWithoutSides(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	f := scanPrintRig(rig)
	p, qo := printQueueWithOptions()
	p.SidesDefault = "two-sided-long-edge"
	single := p
	single.Name, single.SidesSupported, single.SidesDefault = "Single", []string{"one-sided"}, "one-sided"
	f.printers = []cups.Printer{p, single}
	f.options = map[string]cups.QueueOptions{p.Name: qo, single.Name: qo}
	got := keepJobs(f)
	presetsFor(t, rig.s, `"Photo": {"borderless": true}`)
	sess := rig.session(t, 1)
	own(rig.s).adopt(sess)
	for queue, want := range map[string]string{p.Name: "one-sided", single.Name: ""} {
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/print", url.Values{"preset": {"Photo"}, "printer": {queue}})
		if rec.Code != 200 || got.PageSize != "A4.Borderless" || got.Sides != want {
			t.Errorf("%s: %d %q, options %+v, want sides %q", queue, rec.Code, rec.Body.String(), *got, want)
		}
	}
}

// TestPrintScanPresetPrinterGone: a preset that names a printer which is gone
// prints nowhere else, and the scan stays.
func TestPrintScanPresetPrinterGone(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	f := scanPrintRig(rig)
	keepJobs(f)
	presetsFor(t, rig.s, `"Labels": {"printer": "Old-Queue", "copies": 2}`)
	sess := rig.session(t, 1)
	own(rig.s).adopt(sess)
	const want = `Labels names the printer "Old-Queue", which is not here. Nothing was printed. Pick another preset or printer.`
	for _, form := range []url.Values{
		{"preset": {"Labels"}, "copy": {"true"}},
		{"preset": {"Labels"}, "printer": {"Virtual-MFC"}},
	} {
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/print", form)
		if rec.Code != http.StatusNotFound || rec.Body.String() != want || rec.Header().Get("X-Skra-Class") != "need" {
			t.Errorf("%v: %d %q class %q", form, rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"))
		}
	}
	if n := f.prints(); n != 0 {
		t.Errorf("%d jobs were sent", n)
	}
	if _, err := rig.s.deps.Scans.Get(sess.ID); err != nil {
		t.Errorf("the scan is gone: %v", err)
	}
	// The print row learns it too, so that a file that waits is not printed.
	if body := get(rig.h, "/print/preset?p=Labels&printer=Virtual-MFC").Body.String(); !strings.Contains(body, `"gone":"Old-Queue"`) {
		t.Errorf("the pick does not name the missing printer: %s", body)
	}
}

// TestPresetNamesOwnPaper: the Settings tab and the notes call an own size by
// the name the person gave it, as long as the preset's queue has it.
func TestPresetNamesOwnPaper(t *testing.T) {
	f := sizesFake(t, cups.Size{Name: "Gift card", Width: 99, Height: 210, Margin: 12})
	s, h := actionServer(t, f)
	presetsFor(t, s, `"Named": {"printer": "virtual-mfc", "paper": "`+cardPaper+`"},
		"Loose": {"paper": "`+cardPaper+`"},
		"Elsewhere": {"printer": "Hall", "paper": "`+cardPaper+`"}`)
	edit := func(name string) string {
		return fieldRow(t, html.UnescapeString(get(h, "/settings/presets/edit?t=print&p="+name).Body.String()), "paper")
	}
	tree := func() string { return html.UnescapeString(get(h, "/settings/presets?t=print").Body.String()) }
	if body := tree(); !strings.Contains(body, "virtual-mfc · Gift card") || strings.Count(body, "99 × 210 mm") != 2 {
		t.Errorf("tree:\n%s", body)
	}
	if row := edit("Named"); !strings.Contains(row, "Gift card") {
		t.Errorf("edit panel of Named:\n%s", row)
	}
	for _, name := range []string{"Loose", "Elsewhere"} {
		if row := edit(name); !strings.Contains(row, "99 × 210 mm") {
			t.Errorf("edit panel of %s:\n%s", name, row)
		}
	}
	note := func(name, paper, short string) {
		t.Helper()
		want := name + " asks for " + paper + " paper, which " + short + " does not list. The default stays."
		if a := pickPrint(t, h, name, "Virtual-MFC"); !contains(a.Notes, want) {
			t.Errorf("notes = %q, want %q", a.Notes, want)
		}
	}
	// CUPS no longer lists the keyword, but the queue still has the size.
	f.set(func(f *fakeCUPS) {
		f.printers = slices.Clone(f.printers)
		f.printers[1].MediaSupported = []string{f.printers[1].MediaDefault}
	})
	note("Named", "Gift card", "Brother")
	note("Loose", "99 × 210 mm", "Brother")
	note("Elsewhere", "99 × 210 mm", "Hall")

	// Once the size is removed, its dimensions are all there is.
	f.set(func(f *fakeCUPS) { f.ppds["Virtual-MFC"] = sizesPPD() })
	s.invalidateQueueOptions("Virtual-MFC")
	if body := tree(); strings.Contains(body, "Gift card") || strings.Count(body, "99 × 210 mm") != 3 {
		t.Errorf("tree after the size is gone:\n%s", body)
	}
}
