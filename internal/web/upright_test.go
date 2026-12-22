// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/escl"
	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/scan"
)

// turnSession makes a session of n pages at resolution res on the rig's scan
// store, adding each page with want.
func turnSession(t *testing.T, rig *scanRig, res int, pages [][2]int, want scan.Wants) *scan.Session {
	t.Helper()
	sess, err := rig.s.deps.Scans.New(escl.Scanner{Name: fakeScannerName, URL: rig.url},
		escl.Settings{Source: "Feeder", Color: "Grayscale8", Resolution: res, Width: 2480, Height: 3507})
	if err != nil {
		t.Fatal(err)
	}
	for _, sz := range pages {
		if sz[0] == 0 {
			sz = [2]int{21, 30}
		}
		if _, err := sess.AddPageFor(bytes.NewReader(editImage(t, sz[0], sz[1], func(int, int) uint8 { return 240 })), want); err != nil {
			t.Fatal(err)
		}
	}
	return sess
}

func waitTurned(t *testing.T, sess *scan.Session) {
	t.Helper()
	waitLook(t, func() bool {
		for _, p := range sess.PageList() {
			if p.Turn != "" && !p.Turned {
				return false
			}
		}
		return true
	}, "pages turned")
}

// TestTurnA3 checks the A3 turn choices of the form and of a preset, and that
// a turn for A3 pages turns only the pages that count as A3.
func TestTurnA3(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	rig.s.deps.Helpers = helper.Set{Tesseract: "tesseract"}
	body := get(rig.h, "/scan/form?scanner="+url.QueryEscape(rig.url)).Body.String()
	for _, want := range []string{
		`data-group="turn"`, `class="on" data-pick="none" aria-pressed="true">as scanned<`,
		`data-pick="upright" aria-pressed="false">upright<`,
		`data-pick="a3-90" aria-pressed="false">A3 90°<`,
		`data-pick="a3-180" aria-pressed="false">A3 180°<`,
		`data-pick="a3-270" aria-pressed="false">A3 270°<`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("form lacks %q:\n%s", want, body)
		}
	}
	small := newScanRig(t, 1, smallerGlass)
	small.s.deps.Helpers = helper.Set{Tesseract: "tesseract"}
	body = get(small.h, "/scan/form?scanner="+url.QueryEscape(small.url)).Body.String()
	if !strings.Contains(body, `data-pick="upright"`) {
		t.Errorf("without A3 the form lacks upright:\n%s", body)
	}
	for _, not := range []string{`data-pick="a3-90"`, `data-pick="a3-180"`, `data-pick="a3-270"`} {
		if strings.Contains(body, not) {
			t.Errorf("a scanner without A3 offers %s:\n%s", not, body)
		}
	}

	for _, c := range []struct {
		turn string
		deg  int
	}{
		{"a3-90", 90}, {"a3-180", 180}, {"a3-270", 270},
	} {
		t.Run(c.turn, func(t *testing.T) {
			rig := newScanRig(t, 1, nil)
			rig.s.deps.Helpers = helper.Set{Tesseract: "tesseract"}
			// At 100 dpi: 2000 px is 508 mm, A3; 1100 px is 279 mm, A4.
			sess := turnSession(t, rig, 100, [][2]int{{1600, 2000}, {800, 1100}}, scan.Wants{Turn: c.turn})
			own(rig.s).adopt(sess)
			waitTurned(t, sess)
			pages := sess.PageList()
			if pages[0].Rotate != c.deg || !pages[0].Turned {
				t.Errorf("A3 page = %+v, want Rotate %d and turned", pages[0], c.deg)
			}
			if pages[1].Rotate != 0 || !pages[1].Turned {
				t.Errorf("A4 page = %+v, want no turn and done", pages[1])
			}
		})
	}

	// A preset keeps the turn field.
	prig, path := presetRig(t, presetTree)
	withPaperless(prig)
	prig.s.deps.Helpers = helper.Set{Tesseract: "tesseract"}
	form := saveRow(prig, path, url.Values{"stamp": {fileStamp(t, path)}, "name": {"A3 quer"}, "turn": {"a3-90"}})
	if rec := postTo(prig.s, prig.h, "/presets/scan/save", form); rec.Code != 200 {
		t.Fatalf("save preset with turn: %d: %s", rec.Code, rec.Body.String())
	}
	got := ownValues(t, path, "Versicherungen", "A3 quer")
	if string(got["turn"]) != `"a3-90"` {
		t.Errorf("saved turn = %s, want \"a3-90\"", got["turn"])
	}
	a := pickPreset(t, prig, url.Values{"p": {"Versicherungen", "A3 quer"}, "scanner": {prig.url}})
	if v := a.value("turn"); v != "a3-90" {
		t.Errorf("picked turn = %q, want a3-90", v)
	}
}

// TestUprightScan checks that a scan with turn upright turns its page with the
// helper, gives it a copy of at most 300 dpi, and leaves a page when the
// helper is not sure.
func TestUprightScan(t *testing.T) {
	t.Run("a page turns", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		fake := &fakeCodes{upright: func(_ int, picture string) (int, bool, error) {
			f, err := os.Open(picture)
			if err != nil {
				return 0, false, err
			}
			defer f.Close()
			if _, err := jpeg.DecodeConfig(f); err != nil {
				return 0, false, err
			}
			return 90, true, nil
		}}
		rig.s.deps.Helpers = fake
		form := rig.feeder("")
		form.Set("turn", "upright")
		id := rig.start(t, form)
		rig.waitDone(t, id)
		sess, err := rig.s.deps.Scans.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if !own(rig.s).waitLook(t.Context(), sess) {
			t.Fatal("looking did not end")
		}
		p := sess.PageList()[0]
		if p.Rotate != 90 || !p.Turned || p.Turn != "upright" {
			t.Errorf("page = %+v, want Rotate 90, Turn upright, Turned true", p)
		}
		if fake.uprightCount() != 1 {
			t.Errorf("Upright called %d times, want once", fake.uprightCount())
		}
		if needs := own(rig.s).scanNeeds(sess); len(needs) != 0 {
			t.Errorf("needs = %+v, want no message about the turn", needs)
		}
	})

	t.Run("a smaller copy at 300 dpi", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		var got image.Point
		rig.s.deps.Helpers = &fakeCodes{upright: func(_ int, picture string) (int, bool, error) {
			f, err := os.Open(picture)
			if err != nil {
				return 0, false, err
			}
			defer f.Close()
			cfg, err := jpeg.DecodeConfig(f)
			if err != nil {
				return 0, false, err
			}
			got = image.Pt(cfg.Width, cfg.Height)
			return 0, true, nil
		}}
		sess := turnSession(t, rig, 600, [][2]int{{21, 30}}, scan.Wants{Turn: "upright"})
		own(rig.s).adopt(sess)
		waitTurned(t, sess)
		// tiny at 600 dpi, so 300 dpi is half: 21x30 becomes 11x15.
		if got != image.Pt(11, 15) {
			t.Errorf("helper got a %dx%d copy, want 11x15", got.X, got.Y)
		}
	})

	t.Run("not sure leaves the page", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		rig.s.deps.Helpers = &fakeCodes{upright: func(int, string) (int, bool, error) {
			return 180, false, nil
		}}
		sess := turnSession(t, rig, 100, [][2]int{{21, 30}}, scan.Wants{Turn: "upright"})
		own(rig.s).adopt(sess)
		waitTurned(t, sess)
		p := sess.PageList()[0]
		if p.Rotate != 0 || !p.Turned {
			t.Errorf("page = %+v, want it left as it was and done", p)
		}
		if needs := own(rig.s).scanNeeds(sess); len(needs) != 0 {
			t.Errorf("needs = %+v, want no message", needs)
		}
	})

	t.Run("a missing or failing Tesseract holds up no other look", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		rig.s.deps.Helpers = &fakeCodes{
			next: func(int, string) ([]helper.Code, error) {
				return []helper.Code{{Text: "ASN7"}}, nil
			},
			upright: func(int, string) (int, bool, error) {
				return 0, false, errors.New("tesseract fell over")
			},
		}
		sess := turnSession(t, rig, 100, [][2]int{{21, 30}}, scan.Wants{Turn: "upright"})
		own(rig.s).adopt(sess)
		if !own(rig.s).waitLook(t.Context(), sess) {
			t.Fatal("looking did not end")
		}
		p := sess.PageList()[0]
		if !p.Turned || !p.CodesRead || p.ASN != 7 {
			t.Errorf("page = %+v, want the turn passed over and the codes read", p)
		}
	})
}

// TestUprightAll checks the strip's turn all upright: busy while it runs, a
// message at the end, pages already upright not turned twice, and blank pages
// left out.
func TestUprightAll(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var once bool
	fake := &fakeCodes{upright: func(n int, _ string) (int, bool, error) {
		if !once {
			once = true
			started <- struct{}{}
			<-release
		}
		if n <= 3 {
			return 90, true, nil
		}
		return 0, false, nil
	}}
	rig.s.deps.Helpers = fake
	sess := rig.session(t, 8)
	own(rig.s).adopt(sess)
	if !own(rig.s).waitLook(t.Context(), sess) {
		t.Fatal("looking did not end")
	}
	frag, err := rig.s.scanFragment(own(rig.s))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(frag, `data-scan="upright"`) || !strings.Contains(frag, `>turn all upright</button>`) {
		t.Errorf("the strip lacks turn all upright:\n%s", frag)
	}

	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/upright", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("turn all upright: %d %q", rec.Code, rec.Body.String())
	}
	<-started
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/rotate",
		url.Values{"file": {sess.PageList()[0].File}, "by": {"90"}}); rec.Code != http.StatusConflict ||
		rec.Body.String() != scanBusyText {
		t.Errorf("a page change while turning: %d %q, want 409 %q", rec.Code, rec.Body.String(), scanBusyText)
	}
	frag, err = rig.s.scanFragment(own(rig.s))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(frag, "Turning pages upright…") {
		t.Errorf("the strip does not show that it turns:\n%s", frag)
	}
	close(release)
	waitLook(t, func() bool {
		msg, _, running, ok := own(rig.s).scanState(sess.ID)
		return ok && !running && msg == "Turned 3 of 8 pages."
	}, "the turn to end")
	pages := sess.PageList()
	for i, p := range pages {
		want := 0
		if i < 3 {
			want = 90
		}
		if p.Rotate != want {
			t.Errorf("page %d Rotate = %d, want %d", i+1, p.Rotate, want)
		}
		if !p.Turned || p.Turn != "upright" {
			t.Errorf("page %d = %+v, want the turn kept as done", i+1, p)
		}
	}
	if ev := lastEvent(t, rig.s); ev.Action != "scan.upright" || !ev.OK {
		t.Errorf("event = %+v, want scan.upright", ev)
	}
	// A second run never turns a page twice.
	calls := fake.uprightCount()
	rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/upright", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("second turn all upright: %d %q", rec.Code, rec.Body.String())
	}
	waitLook(t, func() bool {
		msg, _, running, ok := own(rig.s).scanState(sess.ID)
		return ok && !running && msg == "Turned 0 of 8 pages."
	}, "the second turn to end")
	if fake.uprightCount() != calls {
		t.Errorf("the second turn called Upright %d times, want none", fake.uprightCount()-calls)
	}

	t.Run("a page left out as blank needs no turn", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		fake := &fakeCodes{upright: func(n int, _ string) (int, bool, error) { return 90, true, nil }}
		rig.s.deps.Helpers = fake
		sess := rig.session(t, 2)
		skipPages(t, sess, 2)
		own(rig.s).adopt(sess)
		if !own(rig.s).waitLook(t.Context(), sess) {
			t.Fatal("looking did not end")
		}
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/upright", nil)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("turn all upright: %d %q", rec.Code, rec.Body.String())
		}
		waitLook(t, func() bool {
			msg, _, running, ok := own(rig.s).scanState(sess.ID)
			return ok && !running && msg == "Turned 1 of 1 pages."
		}, "the turn to end")
		if fake.uprightCount() != 1 {
			t.Errorf("Upright called %d times, want once", fake.uprightCount())
		}
		pages := sess.PageList()
		if pages[0].Rotate != 90 || pages[1].Rotate != 0 {
			t.Errorf("pages = %+v, want only the shown page turned", pages)
		}
	})
}

// TestUprightTurnsAKeptBlankPage: a blank page the person kept goes out, so it
// is turned like any other, by turn all upright and by the wish of its scan.
func TestUprightTurnsAKeptBlankPage(t *testing.T) {
	blank := func(t *testing.T, sess *scan.Session, skip bool) {
		t.Helper()
		if err := sess.Update(2, "", func(p *scan.Page) error {
			p.Blank, p.Skip = true, skip
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	turnAll := func(t *testing.T, rig *scanRig, sess *scan.Session, want string) {
		t.Helper()
		if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/upright", nil); rec.Code != http.StatusAccepted {
			t.Fatalf("turn all upright: %d %q", rec.Code, rec.Body.String())
		}
		rig.s.waits.Wait()
		if msg, _, _, _ := own(rig.s).scanState(sess.ID); msg != want {
			t.Errorf("message = %q, want %q", msg, want)
		}
		for i, p := range sess.PageList() {
			if p.Rotate != 90 {
				t.Errorf("page %d Rotate = %d, want 90", i+1, p.Rotate)
			}
		}
	}
	up := func(int, string) (int, bool, error) { return 90, true, nil }

	t.Run("turn all upright", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		rig.s.deps.Helpers = &fakeCodes{upright: up}
		sess := rig.session(t, 2)
		blank(t, sess, false)
		own(rig.s).adopt(sess)
		turnAll(t, rig, sess, "Turned 2 of 2 pages.")
	})
	t.Run("the wish of its scan", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		fake := &fakeCodes{upright: up}
		rig.s.deps.Helpers = fake
		sess := turnSession(t, rig, 100, [][2]int{{21, 30}, {21, 30}}, scan.Wants{Turn: "upright"})
		blank(t, sess, true)
		own(rig.s).adopt(sess)
		if !own(rig.s).waitLook(t.Context(), sess) {
			t.Fatal("looking did not end")
		}
		if pages := sess.PageList(); pages[0].Rotate != 90 || pages[1].Rotate != 0 || fake.uprightCount() != 1 {
			t.Fatalf("pages = %+v after %d calls, want only the first turned", pages, fake.uprightCount())
		}
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/2/skip",
			url.Values{"file": {sess.PageList()[1].File}, "skip": {"false"}})
		if rec.Code != http.StatusOK {
			t.Fatalf("keep it: %d %q", rec.Code, rec.Body.String())
		}
		// The page taken back is looked at, with no other step.
		rig.s.waits.Wait()
		if pages := sess.PageList(); pages[1].Rotate != 90 {
			t.Fatalf("the page taken back is not turned: %+v", pages[1])
		}
	})
}

// TestPresetAsksForUprightWithoutTesseract checks that the form hides upright
// without Tesseract and a preset asking for it gets a note with the missing
// program's text.
func TestPresetAsksForUprightWithoutTesseract(t *testing.T) {
	tree := `{"version": 1, "scan": {"settings": {}, "presets": {
  "Up": {"turn": "upright"}
}, "folders": {}}}`
	rig, _ := presetRig(t, tree)
	rig.s.deps.Helpers = helper.Set{} // no Tesseract
	body := get(rig.h, "/scan/form?scanner="+url.QueryEscape(rig.url)).Body.String()
	if !strings.Contains(body, `data-group="turn"`) || !strings.Contains(body, `data-pick="none"`) {
		t.Errorf("the form lacks the turn row:\n%s", body)
	}
	if strings.Contains(body, `data-pick="upright"`) {
		t.Errorf("without Tesseract the form offers upright:\n%s", body)
	}
	a := pickPreset(t, rig, url.Values{"p": {"Up"}, "scanner": {rig.url}})
	missing := (&helper.Missing{Program: "tesseract"}).Error()
	found := false
	for _, n := range a.Notes {
		if strings.Contains(n, missing) {
			found = true
		}
	}
	if !found {
		t.Errorf("notes = %q, want the text %q", a.Notes, missing)
	}
	if got := a.value("turn"); got != "<default>" {
		t.Errorf("turn = %q, want the default when Tesseract is missing", got)
	}

	rig.s.deps.Helpers = &fakeCodes{}
	a = pickPreset(t, rig, url.Values{"p": {"Up"}, "scanner": {rig.url}})
	if got := a.value("turn"); got != "upright" {
		t.Errorf("turn = %q with a helper, want upright", got)
	}
	if len(a.Notes) != 0 {
		t.Errorf("notes = %q with a helper, want none", a.Notes)
	}
}

// TestUprightWithRealTesseract turns a sideways text page with the real
// Tesseract through the scan tab's worker.
func TestUprightWithRealTesseract(t *testing.T) {
	for _, prog := range []string{"tesseract", "pdftoppm"} {
		if _, err := exec.LookPath(prog); err != nil {
			t.Skipf("%s is not installed; skipping", prog)
		}
	}
	pdf := writeTextPDF(t, []string{
		"The quick brown fox jumps over the lazy dog",
		"Pack my box with five dozen liquor jugs",
		"How vexingly quick daft zebras jump",
		"Sphinx of black quartz judge my vow",
		"The five boxing wizards jump quickly",
	})
	dir := t.TempDir()
	out := filepath.Join(dir, "page")
	cmd := exec.Command("pdftoppm", "-f", "1", "-l", "1", "-r", "150", "-jpeg", "-singlefile", pdf, out)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pdftoppm: %v: %s", err, b)
	}
	f, err := os.Open(out + ".jpg")
	if err != nil {
		t.Fatal(err)
	}
	base, err := jpeg.Decode(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, rotateTestCW(base, 90), &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	rig := newScanRig(t, 1, nil)
	rig.s.deps.Helpers = helper.Find()
	sess, err := rig.s.deps.Scans.New(escl.Scanner{Name: fakeScannerName, URL: rig.url},
		escl.Settings{Source: "Feeder", Color: "Grayscale8", Resolution: 150, Width: 2480, Height: 3507})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.AddPageFor(bytes.NewReader(buf.Bytes()), scan.Wants{Turn: "upright"}); err != nil {
		t.Fatal(err)
	}
	own(rig.s).adopt(sess)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if p := sess.PageList()[0]; p.Turned {
			if p.Rotate != 270 {
				t.Errorf("Rotate = %d, want 270 to turn the page upright", p.Rotate)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the page was not turned within 30 s")
}

// writeTextPDF writes a one-page PDF with lines of Helvetica text.
func writeTextPDF(t *testing.T, lines []string) string {
	t.Helper()
	var content strings.Builder
	for i, line := range lines {
		fmt.Fprintf(&content, "BT /F1 28 Tf 72 %d Td (%s) Tj ET\n", 700-i*80, line)
	}
	c := content.String()
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	var offsets []int
	obj := func(s string) {
		offsets = append(offsets, b.Len())
		b.WriteString(s)
	}
	obj("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	obj("2 0 obj\n<< /Type /Pages /Kids [4 0 R] /Count 1 >>\nendobj\n")
	obj("3 0 obj\n<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>\nendobj\n")
	obj("4 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents 5 0 R >>\nendobj\n")
	obj(fmt.Sprintf("5 0 obj\n<< /Length %s >>\nstream\n%sendstream\nendobj\n", strconv.Itoa(len(c)), c))
	xref := b.Len()
	n := len(offsets) + 1
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", n)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", n, xref)
	path := filepath.Join(t.TempDir(), "page.pdf")
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func rotateTestCW(src image.Image, deg int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	switch deg {
	case 90:
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(h-1-y, x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 180:
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(w-1-x, h-1-y, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 270:
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(y, w-1-x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	}
	return src
}

// TestUprightLeavesAHandTurn: a page that somebody turns while Tesseract looks
// at it stays as they left it.
func TestUprightLeavesAHandTurn(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	var sess *scan.Session
	ready := make(chan struct{})
	rig.s.deps.Helpers = &fakeCodes{upright: func(int, string) (int, bool, error) {
		<-ready
		if err := sess.Rotate(1, -90); err != nil {
			t.Error(err)
		}
		return 90, true, nil
	}}
	sess = turnSession(t, rig, 100, [][2]int{{800, 1100}}, scan.Wants{Turn: "upright"})
	close(ready)
	own(rig.s).adopt(sess)
	waitTurned(t, sess)
	if p := sess.PageList()[0]; p.Rotate != 270 || !p.Turned {
		t.Errorf("page = %+v, want the hand turn to 270 to stay", p)
	}
}

// TestUprightNeedsTesseract: without it the strip has no button for it, and the
// route says what is missing.
func TestUprightNeedsTesseract(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	rig.s.deps.Helpers = helper.Set{}
	sess := rig.session(t, 1)
	own(rig.s).adopt(sess)
	for _, j := range own(rig.s).scanViews() {
		if j.Upright {
			t.Error("the strip offers to turn all upright without Tesseract")
		}
	}
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/upright", nil)
	if rec.Code != http.StatusConflict || !strings.Contains(strings.ToLower(rec.Body.String()), "tesseract") {
		t.Errorf("turn all upright without Tesseract: %d %q", rec.Code, rec.Body.String())
	}
}
