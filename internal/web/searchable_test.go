// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/escl"
	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/scan"
)

// TestNoTextUnderBlack saves a page with a black box over one line of text as
// a searchable PDF. The word under the box must be in neither the text nor
// the picture.
func TestNoTextUnderBlack(t *testing.T) {
	for _, prog := range []string{"tesseract", "pdftoppm", "pdftotext"} {
		if _, err := exec.LookPath(prog); err != nil {
			t.Skipf("%s is not installed; skipping", prog)
		}
	}
	pdf := writeTextPDF(t, []string{"SECRET WORD", "OPEN LETTER"})
	dir := t.TempDir()
	out := filepath.Join(dir, "page")
	cmd := exec.Command("pdftoppm", "-f", "1", "-l", "1", "-r", "150", "-jpeg", "-singlefile", pdf, out)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pdftoppm: %v: %s", err, b)
	}
	jpeg, err := os.ReadFile(out + ".jpg")
	if err != nil {
		t.Fatal(err)
	}
	rig, folder := newSaveRig(t, nil)
	rig.s.deps.Helpers = helper.Find()
	sess, err := rig.s.deps.Scans.New(escl.Scanner{Name: fakeScannerName, URL: rig.url},
		escl.Settings{Source: "Feeder", Color: "Grayscale8", Resolution: 150, Width: 1275, Height: 1650})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.AddPage(bytes.NewReader(jpeg)); err != nil {
		t.Fatal(err)
	}
	// The first line lies about 0.08 to 0.16 from the top; the second is below.
	box := scan.Quad{{X: 0.05, Y: 0.07}, {X: 0.95, Y: 0.07}, {X: 0.95, Y: 0.17}, {X: 0.05, Y: 0.17}}
	if err := sess.Update(1, "", func(p *scan.Page) error {
		p.Boxes = []scan.Quad{box}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	own(rig.s).adopt(sess)
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{
		"title": {"Black"}, "format": {"pdf"}, "searchable": {"true"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save: status %d, %q", rec.Code, rec.Body.String())
	}
	file := filepath.Join(folder, "2026-11-14 Black.pdf")
	outPDF := exec.Command("pdftotext", "-layout", file, "-")
	text, err := outPDF.Output()
	if err != nil {
		t.Fatalf("pdftotext: %v", err)
	}
	got := string(text)
	if strings.Contains(got, "SECRET") || strings.Contains(got, "WORD") {
		t.Errorf("text under the black box is in the PDF text:\n%s", got)
	}
	if !strings.Contains(got, "OPEN") && !strings.Contains(got, "LETTER") {
		t.Errorf("the visible text is not in the PDF text:\n%s", got)
	}
	img := pdfImage(t, file)
	if !isDark(img, 0.5, 0.12) {
		t.Errorf("the picture under the box is %d, want black", shade(img, 0.5, 0.12))
	}
}

func TestSearchableSwitchAndRefusal(t *testing.T) {
	rig, folder := newSaveRig(t, nil)
	// Without Tesseract the switch is not there and a request that asks for
	// it is refused.
	body := get(rig.h, "/scan").Body.String()
	if strings.Contains(body, `name="searchable"`) {
		t.Errorf("without Tesseract the scan page offers searchable text:\n%s", body)
	}
	sess := rig.session(t, 1)
	missing := (&helper.Missing{Program: "tesseract"}).Error()
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{
		"title": {"X"}, "format": {"pdf"}, "searchable": {"true"},
	})
	if rec.Code != http.StatusConflict || rec.Body.String() != missing || rec.Header().Get("X-Skra-Class") != "need" {
		t.Fatalf("without Tesseract: status %d, %q, class %q; want 409 %q need",
			rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"), missing)
	}
	if _, err := rig.s.deps.Scans.Get(sess.ID); err != nil {
		t.Errorf("the refused save discarded the scan: %v", err)
	}

	// With a helper the switch is there, the words are read and the save says
	// searchable in its event.
	rig.s.deps.Helpers = &fakeCodes{words: func(_ int, picture string, _ int) ([]helper.Word, error) {
		f, err := os.Open(picture)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		img, err := jpeg.Decode(f)
		if err != nil {
			return nil, err
		}
		b := img.Bounds()
		return []helper.Word{{
			Text: "Hello", Line: 1, Conf: 90,
			Box: image.Rect(b.Dx()/5, b.Dy()/5, b.Dx()*3/5, b.Dy()*3/10),
		}}, nil
	}}
	body = get(rig.h, "/scan").Body.String()
	for _, want := range []string{`name="searchable"`, `value="true"`, "searchable text", `id="scan-searchable"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the scan page lacks %q", want)
		}
	}
	own(rig.s).adopt(sess)
	rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{
		"title": {"X"}, "format": {"pdf"}, "searchable": {"true"},
	})
	if rec.Code != http.StatusOK || rec.Body.String() != `Saved "2026-11-14 X.pdf" in ~/Nextcloud/Documents/Scans.` {
		t.Fatalf("save: status %d, %q", rec.Code, rec.Body.String())
	}
	data, err := os.ReadFile(filepath.Join(folder, "2026-11-14 X.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("/BaseFont /Helvetica")) || !bytes.Contains(data, []byte("3 Tr")) {
		t.Errorf("the saved PDF has no hidden text")
	}
	if e := lastEvent(t, rig.s); e.Action != "scan.save" || !strings.Contains(e.Detail, "searchable") {
		t.Errorf("event = %+v, want searchable in the detail", e)
	}
}

func TestSearchableReadingFailures(t *testing.T) {
	rig, _ := newSaveRig(t, nil)
	sess := rig.session(t, 2)
	rig.s.deps.Helpers = &fakeCodes{words: func(n int, _ string, _ int) ([]helper.Word, error) {
		if n == 2 {
			return nil, errors.New("read failed")
		}
		return []helper.Word{{Text: "Hello", Box: image.Rect(2, 2, 8, 6)}}, nil
	}}
	own(rig.s).adopt(sess)
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{
		"title": {"One"}, "format": {"pdf"}, "searchable": {"true"},
	})
	want := `Saved "2026-11-14 One.pdf" in ~/Nextcloud/Documents/Scans. Page 2 could not be read, so it has no searchable text.`
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Errorf("one failed page: status %d, %q; want %q", rec.Code, rec.Body.String(), want)
	}

	rig2, _ := newSaveRig(t, nil)
	sess2 := rig2.session(t, 3)
	rig2.s.deps.Helpers = &fakeCodes{words: func(int, string, int) ([]helper.Word, error) {
		return nil, errors.New("read failed")
	}}
	own(rig2.s).adopt(sess2)
	rec = postTo(rig2.s, rig2.h, "/scan/"+sess2.ID+"/save", url.Values{
		"title": {"Two"}, "format": {"pdf"}, "searchable": {"true"},
	})
	want = `Saved "2026-11-14 Two.pdf" in ~/Nextcloud/Documents/Scans. 3 pages could not be read, so they have no searchable text.`
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Errorf("several failed pages: status %d, %q; want %q", rec.Code, rec.Body.String(), want)
	}
}

func TestSearchableProgressLine(t *testing.T) {
	rig, _ := newSaveRig(t, nil)
	sess := rig.session(t, 8)
	own(rig.s).adopt(sess)
	atThird := make(chan struct{})
	release := make(chan struct{})
	rig.s.deps.Helpers = &fakeCodes{words: func(n int, _ string, _ int) ([]helper.Word, error) {
		if n == 3 {
			close(atThird)
			<-release
		}
		return []helper.Word{{Text: "Hello", Box: image.Rect(2, 2, 8, 6)}}, nil
	}}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{
			"title": {"Long"}, "format": {"pdf"}, "searchable": {"true"},
		})
	}()
	select {
	case <-atThird:
	case <-time.After(3 * time.Second):
		t.Fatal("the save did not reach page 3")
	}
	msg, _, running, ok := own(rig.s).scanState(sess.ID)
	if !ok || running || msg != "Reading page 3 of 8." {
		t.Errorf("while reading page 3: msg %q running %v ok %v, want Reading page 3 of 8.", msg, running, ok)
	}
	close(release)
	rec := <-done
	if rec.Code != http.StatusOK {
		t.Fatalf("save: status %d, %q", rec.Code, rec.Body.String())
	}
}

func TestSearchablePreset(t *testing.T) {
	rig, path := presetRig(t, presetTree)
	rig.s.deps.Helpers = &fakeCodes{}
	f := saveRow(rig, path, url.Values{
		"stamp": {fileStamp(t, path)}, "destination": {"folder"}, "folder": {"~/Scans"},
		"format": {"pdf"}, "searchable": {"true"},
	})
	if rec := postTo(rig.s, rig.h, "/presets/scan/save", f); rec.Code != 200 {
		t.Fatalf("save preset: %d: %s", rec.Code, rec.Body.String())
	}
	if got := ownValues(t, path, "Versicherungen", "Neu")["searchable"]; string(got) != "true" {
		t.Errorf("stored searchable = %s, want true", got)
	}
	a := pickPreset(t, rig, url.Values{"p": {"Versicherungen", "Neu"}, "scanner": {rig.url}})
	if got := a.value("searchable"); got != "true" {
		t.Errorf("picked searchable = %q, want true", got)
	}
	// Without Tesseract the pick gives a note and the rest applies.
	rig.s.deps.Helpers = helper.Set{}
	a = pickPreset(t, rig, url.Values{"p": {"Versicherungen", "Neu"}, "scanner": {rig.url}})
	if got := a.value("searchable"); got != "<default>" {
		t.Errorf("without Tesseract searchable = %q, want default", got)
	}
	missing := (&helper.Missing{Program: "tesseract"}).Error()
	if !contains(a.Notes, missing) {
		t.Errorf("notes = %q, want %q", a.Notes, missing)
	}
	if got := a.value("format"); got != "pdf" {
		t.Errorf("the rest of the preset did not apply: format = %q", got)
	}
	// Update to false stores false; a value that is neither is refused.
	rig.s.deps.Helpers = &fakeCodes{}
	f = saveRow(rig, path, url.Values{"stamp": {fileStamp(t, path)}, "destination": {"folder"}, "p": {"Versicherungen", "Neu"}, "searchable": {"false"}})
	if rec := postTo(rig.s, rig.h, "/presets/scan/update", f); rec.Code != 200 {
		t.Fatalf("update preset: %d: %s", rec.Code, rec.Body.String())
	}
	if got := ownValues(t, path, "Versicherungen", "Neu")["searchable"]; string(got) != "false" {
		t.Errorf("updated searchable = %s, want false", got)
	}
	f = saveRow(rig, path, url.Values{"stamp": {fileStamp(t, path)}, "destination": {"folder"}, "searchable": {"maybe"}})
	if rec := postTo(rig.s, rig.h, "/presets/scan/save", f); rec.Code != 400 || !strings.Contains(rec.Body.String(), "Searchable") {
		t.Errorf("bad searchable: %d %q", rec.Code, rec.Body.String())
	}
}

// TestNoBoxDuringASearchableSave: the words of a page go into the file with the
// picture they were read from, as the scan is held until the save is done.
func TestNoBoxDuringASearchableSave(t *testing.T) {
	rig, _ := newSaveRig(t, nil)
	sess := rig.session(t, 1)
	rig.s.deps.Helpers = &fakeCodes{words: func(int, string, int) ([]helper.Word, error) {
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/black", url.Values{
			"file": {sess.PageList()[0].File}, "view": {viewOf(sess, 1)},
			"x": {"0.1"}, "y": {"0.1"}, "w": {"0.5"}, "h": {"0.2"}})
		if rec.Code != http.StatusConflict || rec.Body.String() != scanBusyText {
			t.Errorf("a box during the save: %d %q, want 409 %q", rec.Code, rec.Body.String(), scanBusyText)
		}
		return nil, nil
	}}
	own(rig.s).adopt(sess)
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{
		"title": {"Held"}, "format": {"pdf"}, "searchable": {"true"}})
	if rec.Code != http.StatusOK {
		t.Errorf("save: %d %q", rec.Code, rec.Body.String())
	}
}
