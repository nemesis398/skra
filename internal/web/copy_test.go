// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/escl/fakescanner"
)

// scanPrintRig gives the rig's fake CUPS the Brother queue as its default, so
// a scan can be printed in the tests.
func scanPrintRig(rig *scanRig) *fakeCUPS {
	f := rig.s.deps.CUPS.(*fakeCUPS)
	f.printers = []cups.Printer{brother()}
	f.def = "Virtual-MFC"
	rig.s.now = func() time.Time { return saveDay }
	return f
}

// TestPrintScan: the print route sends the pages that go out as one PDF, with
// the edits and without the pages left out, and gives the print options of
// the print row to CUPS.
func TestPrintScan(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	f := scanPrintRig(rig)
	var got struct {
		printer, name, format string
		o                     cups.JobOptions
		doc                   []byte
	}
	f.print = func(printer, name, format string, o cups.JobOptions, doc io.Reader) (int, error) {
		b, err := io.ReadAll(doc)
		if err != nil {
			return 0, err
		}
		got.printer, got.name, got.format, got.o, got.doc = printer, name, format, o, b
		return 31, nil
	}
	sess := rig.session(t, 3)
	if err := sess.Rotate(1, 90); err != nil {
		t.Fatal(err)
	}
	skipPages(t, sess, 2)
	own(rig.s).adopt(sess)

	form := url.Values{"printer": {"Virtual-MFC"}, "sides": {"two-sided-long-edge"}, "color": {"monochrome"}, "copies": {"2"}, "title": {"2026-11-14 Muster"}}
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/print", form)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Brother") || !strings.Contains(rec.Body.String(), "as job 31.") {
		t.Fatalf("print: status %d, body %q", rec.Code, rec.Body.String())
	}
	if got.printer != "Virtual-MFC" || got.format != "application/pdf" {
		t.Errorf("CUPS was given printer %q and format %q", got.printer, got.format)
	}
	if got.name != "2026-11-14 Muster.pdf" {
		t.Errorf("the job is named %q, want the title of the scan", got.name)
	}
	if want := (cups.JobOptions{Sides: "two-sided-long-edge", Color: "monochrome", Copies: 2}); !reflect.DeepEqual(got.o, want) {
		t.Errorf("CUPS was given %+v, want %+v", got.o, want)
	}
	if n := bytes.Count(got.doc, []byte("/Type /Page ")); n != 2 || !bytes.Contains(got.doc, []byte("/Count 2 ")) {
		t.Errorf("the PDF has %d pages, want 2 without the page left out", n)
	}
	if !bytes.Contains(got.doc, []byte("/Rotate 90")) {
		t.Error("the PDF does not hold the turned page")
	}
	if _, err := rig.s.deps.Scans.Get(sess.ID); err != nil {
		t.Errorf("a printed scan that is not a copy is gone: %v", err)
	}
}

// TestPrintScanWithPreset: a print with preset=<name> takes the preset's
// values, checked against the queue, and says in its answer what fell back to
// the queue's default.
func TestPrintScanWithPreset(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	f := scanPrintRig(rig)
	main := withOptions()
	main.ColorSupported = []string{"monochrome", "color"}
	main.SidesSupported = []string{"one-sided", "two-sided-long-edge", "two-sided-short-edge"}
	f.printers = []cups.Printer{main, second()}
	var got struct {
		printer string
		o       cups.JobOptions
	}
	f.print = func(printer, _ string, _ string, o cups.JobOptions, doc io.Reader) (int, error) {
		io.Copy(io.Discard, doc)
		got.printer, got.o = printer, o
		return 33, nil
	}
	path := filepath.Join(t.TempDir(), "presets.json")
	tree := `{"version": 1, "print": {"presets": {
		"Draft": {"quality": "draft", "color": "monochrome"},
		"Small": {"paper": "iso_a6_105x148mm", "copies": 3}
	}}}`
	if err := os.WriteFile(path, []byte(tree), 0o600); err != nil {
		t.Fatal(err)
	}
	own(rig.s).presets = path
	sess := rig.session(t, 1)
	own(rig.s).adopt(sess)

	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/print", url.Values{"preset": {"Draft"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "as job 33.") {
		t.Fatalf("preset print: status %d, body %q", rec.Code, rec.Body.String())
	}
	if got.printer != "Virtual-MFC" {
		t.Errorf("printed on %q, want the default queue Virtual-MFC", got.printer)
	}
	if want := (cups.JobOptions{Quality: 3, Color: "monochrome"}); !reflect.DeepEqual(got.o, want) {
		t.Errorf("CUPS was given %+v, want %+v", got.o, want)
	}

	got = struct {
		printer string
		o       cups.JobOptions
	}{}
	rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/print", url.Values{"preset": {"Small"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("preset with an unlisted paper: status %d, body %q", rec.Code, rec.Body.String())
	}
	const note = `Small asks for A6 paper, which Brother does not list. The default stays.`
	if !strings.Contains(rec.Body.String(), note) {
		t.Errorf("the answer %q lacks the note %q", rec.Body.String(), note)
	}
	if want := (cups.JobOptions{Copies: 3}); !reflect.DeepEqual(got.o, want) {
		t.Errorf("CUPS was given %+v, want the queue's default paper and %+v", got.o, want)
	}
}

// TestCopyScansWhole: copy=true asks for whole pages, takes Auto as A4 or the
// scanner's largest smaller area, records the scan as a copy, and the copy is
// discarded once CUPS has the job.
func TestCopyScansWhole(t *testing.T) {
	rig := newSheetRig(t, &fakescanner.Sheet{Width: 80, Height: 200, Angle: -3, Lid: 60}, 1)
	f := scanPrintRig(rig)
	f.print = func(_ string, _ string, _ string, _ cups.JobOptions, doc io.Reader) (int, error) {
		if _, err := io.Copy(io.Discard, doc); err != nil {
			return 0, err
		}
		return 44, nil
	}
	form := autoForm(rig, "")
	form.Set("copy", "true")
	form.Set("blank", "leave-out")
	id := rig.start(t, form)
	rig.waitDone(t, id)
	set := rig.fake.LastSettings()
	if set.Width != 2480 || set.Height != 3507 {
		t.Errorf("a copy on Auto asked for %dx%d, want A4 2480x3507", set.Width, set.Height)
	}
	sess, err := rig.s.deps.Scans.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if !own(rig.s).waitLook(t.Context(), sess) {
		t.Fatal("waiting for the look did not end")
	}
	pages := sess.PageList()
	if len(pages) != 1 {
		t.Fatalf("pages = %d, want 1", len(pages))
	}
	p := pages[0]
	if p.Sheet != "" || p.Crop != nil || p.Straighten != 0 || p.Skip || p.Blank || p.BlankLook || p.Rotate != 0 {
		t.Errorf("a copy page was not left whole: %+v", p)
	}
	for _, j := range own(rig.s).scanViews() {
		if j.ID == id && !j.Complete {
			t.Error("the scan of the copy does not say that it is complete")
		}
	}

	rec := postTo(rig.s, rig.h, "/scan/"+id+"/print", url.Values{"printer": {"Virtual-MFC"}, "copy": {"true"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "as job 44.") {
		t.Fatalf("print of the copy: status %d, body %q", rec.Code, rec.Body.String())
	}
	if _, err := rig.s.deps.Scans.Get(id); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy is still kept after CUPS took the job: %v", err)
	}

	// Blank pages are not left out either, even when the form asks for it.
	t.Run("blank pages stay", func(t *testing.T) {
		b := newScanRig(t, 1, shownPages(blankPageJPEG(t), blankPageJPEG(t)))
		bf := b.feeder("")
		bf.Set("duplex", "true")
		bf.Set("blank", "leave-out")
		bf.Set("copy", "true")
		bid := b.start(t, bf)
		b.waitDone(t, bid)
		bsess, err := b.s.deps.Scans.Get(bid)
		if err != nil {
			t.Fatal(err)
		}
		if !own(b.s).waitLook(t.Context(), bsess) {
			t.Fatal("waiting for the look did not end")
		}
		got := bsess.PageList()
		if len(got) != 2 {
			t.Fatalf("pages = %d, want 2", len(got))
		}
		for i, page := range got {
			if page.Skip || page.Blank || page.BlankLook {
				t.Errorf("copy page %d = %+v, want it kept and not looked at for blank", i+1, page)
			}
		}
	})
}

// TestCopyKeepsTheScanWhenPrintingFails: when CUPS refuses the job the copy
// stays as a scan with its pages and the answer says why.
func TestCopyKeepsTheScanWhenPrintingFails(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	f := scanPrintRig(rig)
	const reason = "CUPS is busy. Try again in a moment."
	f.print = func(_ string, _ string, _ string, _ cups.JobOptions, doc io.Reader) (int, error) {
		io.Copy(io.Discard, doc)
		return 0, errors.New(reason)
	}
	form := rig.feeder("")
	form.Set("copy", "true")
	id := rig.start(t, form)
	rig.waitDone(t, id)

	rec := postTo(rig.s, rig.h, "/scan/"+id+"/print", url.Values{"printer": {"Virtual-MFC"}, "copy": {"true"}})
	if rec.Code != http.StatusBadGateway || rec.Body.String() != reason {
		t.Fatalf("failed print: status %d, body %q, want 502 %q", rec.Code, rec.Body.String(), reason)
	}
	sess, err := rig.s.deps.Scans.Get(id)
	if err != nil {
		t.Fatalf("the copy is gone after a failed print: %v", err)
	}
	if n := len(sess.PageList()); n != 1 {
		t.Errorf("the kept copy holds %d pages, want 1", n)
	}
	if ev := lastEvent(t, rig.s); ev.Action != "scan.print" || ev.OK || !strings.Contains(ev.Detail, reason) {
		t.Errorf("event = %+v, want a failed scan.print with the reason", ev)
	}

	// From then on it is a scan like any other: printed by hand it stays.
	f.print = func(_ string, _ string, _ string, _ cups.JobOptions, doc io.Reader) (int, error) {
		io.Copy(io.Discard, doc)
		return 45, nil
	}
	if rec := postTo(rig.s, rig.h, "/scan/"+id+"/print", url.Values{"printer": {"Virtual-MFC"}}); rec.Code != http.StatusOK {
		t.Fatalf("printing the kept copy: %d %q", rec.Code, rec.Body.String())
	}
	if _, err := rig.s.deps.Scans.Get(id); err != nil {
		t.Errorf("the kept copy is gone after a print by hand: %v", err)
	}
}

// TestPrintScanNotesTheJob: the person who asked for the print owns the job
// CUPS made, and the action is logged under their name.
func TestPrintScanNotesTheJob(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	f := scanPrintRig(rig)
	f.print = func(_ string, _ string, _ string, _ cups.JobOptions, doc io.Reader) (int, error) {
		io.Copy(io.Discard, doc)
		return 42, nil
	}
	sess := rig.session(t, 1)
	own(rig.s).adopt(sess)

	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/print", url.Values{"printer": {"Virtual-MFC"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "as job 42.") {
		t.Fatalf("print: status %d, body %q", rec.Code, rec.Body.String())
	}
	if who, err := rig.s.deps.Store.JobOwner(t.Context(), 42); err != nil || who != "mika" {
		t.Errorf("the owner of job 42 is %q, %v; want mika", who, err)
	}
	ev := lastEvent(t, rig.s)
	if ev.Action != "scan.print" || ev.Actor != "mika" || ev.Target != "Virtual-MFC" || !ev.OK || !strings.Contains(ev.Detail, "42") || !strings.Contains(ev.Detail, sess.ID) {
		t.Errorf("event = %+v", ev)
	}
}

// TestPrintScanNeedsPages: a scan with nothing to print is refused with the
// sentences a save uses, before CUPS is asked.
func TestPrintScanNeedsPages(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	f := scanPrintRig(rig)
	empty := rig.session(t, 0)
	rec := postTo(rig.s, rig.h, "/scan/"+empty.ID+"/print", url.Values{"printer": {"Virtual-MFC"}})
	if rec.Code != http.StatusBadRequest || rec.Body.String() != "There are no pages to save." || rec.Header().Get("X-Skra-Class") != "need" {
		t.Errorf("empty scan: %d %q class %q", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"))
	}
	skipped := rig.session(t, 2)
	skipPages(t, skipped, 1, 2)
	rec = postTo(rig.s, rig.h, "/scan/"+skipped.ID+"/print", url.Values{"printer": {"Virtual-MFC"}})
	if rec.Code != http.StatusBadRequest || rec.Body.String() != "Every page is left out. Keep one first." || rec.Header().Get("X-Skra-Class") != "need" {
		t.Errorf("all left out: %d %q class %q", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"))
	}
	if n := f.prints(); n != 0 {
		t.Errorf("Print was called %d times for scans with nothing to print", n)
	}
}

// A page found blank while the print waited for the look is not printed, and
// the answer says so.
func TestPrintNamesAPageFoundBlank(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	scanPrintRig(rig).print = func(string, string, string, cups.JobOptions, io.Reader) (int, error) { return 31, nil }
	sess := rig.session(t, 0)
	addWanted(t, sess, inkedPageJPEG(t), blankPageJPEG(t))
	form := url.Values{"printer": {"Virtual-MFC"}}
	for i, want := range []bool{true, false} { // the second time the strip has said it
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/print", form)
		if rec.Code != http.StatusOK || strings.HasSuffix(rec.Body.String(), " Left out as blank: page 2.") != want {
			t.Errorf("print %d: %d %q", i+1, rec.Code, rec.Body.String())
		}
	}
}
