// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/nemesis398/skra/internal/config"
	"github.com/nemesis398/skra/internal/paperless"
	"github.com/nemesis398/skra/internal/paperless/fakepaperless"
	"github.com/nemesis398/skra/internal/store"
)

// asnRig is a server with a store, an optional fake Paperless and an
// asn_range, so the Settings tab can hand out label sheets.
type asnRig struct {
	s    *Server
	h    http.Handler
	f    *fakepaperless.Fake
	db   *store.Store
	done bool
}

func newASNRig(t *testing.T, dir string, f *fakepaperless.Fake, ar *config.ASNRange, elsewhere bool) *asnRig {
	t.Helper()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Listen: "127.0.0.1:7631", User: "mika", ASNRange: ar, ASNElsewhere: elsewhere}
	deps := Deps{CUPS: &fakeCUPS{}, Store: db}
	if f != nil {
		tokenFile := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(tokenFile, []byte(f.Token()+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg.Paperless = &config.Paperless{URL: f.URL(), TokenFile: tokenFile}
		deps.Paperless = paperless.New(f.URL(), tokenFile, f.Client())
	}
	s := New(cfg, deps, NewToken())
	rig := &asnRig{s: s, h: s.Handler(), f: f, db: db}
	t.Cleanup(rig.stop)
	return rig
}

func (r *asnRig) stop() {
	if r.done {
		return
	}
	r.done = true
	r.s.waitStop()
	r.s.waits.Wait()
	r.db.Close()
}

var filenameRE = regexp.MustCompile(`filename="?([^";]+)"?`)

func pdfName(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/pdf" {
		t.Errorf("Content-Type = %q, want application/pdf", ct)
	}
	if !strings.HasPrefix(rec.Body.String(), "%PDF-") {
		t.Errorf("the answer is not a PDF: %q", rec.Body.String()[:min(len(rec.Body.String()), 20)])
	}
	m := filenameRE.FindStringSubmatch(rec.Header().Get("Content-Disposition"))
	if m == nil {
		t.Fatalf("Content-Disposition %q has no file name", rec.Header().Get("Content-Disposition"))
	}
	return m[1]
}

func TestNextSheetNeverRepeats(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	ar := &config.ASNRange{From: 1, To: 99999, Printed: 189}
	rig := newASNRig(t, dir, f, ar, false)

	recs := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for i := range recs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recs[i] = postTo(rig.s, rig.h, "/settings/asn/sheet", nil)
		}()
	}
	wg.Wait()
	got := map[string]bool{}
	for _, rec := range recs {
		got[pdfName(t, rec)] = true
	}
	for _, want := range []string{"asn-00190-00378.pdf", "asn-00379-00567.pdf"} {
		if !got[want] {
			t.Errorf("two sheets at once gave %v, want %s among them", got, want)
		}
	}

	// The last sheet again is the second range, without taking a new one.
	rec := postTo(rig.s, rig.h, "/settings/asn/again", nil)
	if name := pdfName(t, rec); name != "asn-00379-00567.pdf" {
		t.Errorf("the last sheet again = %s", name)
	}

	// A restart keeps the printed ranges.
	rig.stop()
	rig = newASNRig(t, dir, f, ar, false)
	if name := pdfName(t, postTo(rig.s, rig.h, "/settings/asn/sheet", nil)); name != "asn-00568-00756.pdf" {
		t.Errorf("after a restart the next sheet = %s, want asn-00568-00756.pdf", name)
	}

	// A number higher in Paperless moves the next sheet above it.
	f.AddDocument("Hoch", 1000)
	if name := pdfName(t, postTo(rig.s, rig.h, "/settings/asn/sheet", nil)); name != "asn-01001-01189.pdf" {
		t.Errorf("with ASN 1000 in Paperless the next sheet = %s, want asn-01001-01189.pdf", name)
	}
	body := html.UnescapeString(get(rig.h, "/settings").Body.String())
	if !strings.Contains(body, "1189") {
		t.Errorf("the Settings tab does not show the last printed number 1189:\n%s", body)
	}
}

func TestRangeEnds(t *testing.T) {
	f := newFake(t)
	rig := newASNRig(t, t.TempDir(), f, &config.ASNRange{From: 1, To: 378, Printed: 189}, false)
	first := postTo(rig.s, rig.h, "/settings/asn/sheet", nil)
	if name := pdfName(t, first); name != "asn-00190-00378.pdf" {
		t.Errorf("the sheet = %s, want asn-00190-00378.pdf", name)
	}
	again := postTo(rig.s, rig.h, "/settings/asn/again", nil)
	if name := pdfName(t, again); name != "asn-00190-00378.pdf" {
		t.Errorf("the last sheet again = %s", name)
	}
	if again.Body.String() != first.Body.String() {
		t.Error("the last sheet again is not the same PDF")
	}
	rec := postTo(rig.s, rig.h, "/settings/asn/sheet", nil)
	if rec.Code == http.StatusOK || rec.Header().Get("Content-Type") == "application/pdf" {
		t.Fatalf("a sheet past the end was made: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), "378") || !strings.Contains(strings.ToLower(rec.Body.String()), "end of the range") {
		t.Errorf("the refusal %q does not name the end of the range 378", rec.Body.String())
	}

	f2 := newFake(t)
	rig2 := newASNRig(t, t.TempDir(), f2, &config.ASNRange{From: 1, To: 300, Printed: 189}, false)
	rec = postTo(rig2.s, rig2.h, "/settings/asn/sheet", nil)
	if rec.Code == http.StatusOK || !strings.Contains(rec.Body.String(), "300") {
		t.Errorf("a sheet passing 300: %d %q", rec.Code, rec.Body.String())
	}
}

func TestNoRangeNoSection(t *testing.T) {
	f := newFake(t)
	rig := newASNRig(t, t.TempDir(), f, nil, false)
	body := html.UnescapeString(get(rig.h, "/settings").Body.String())
	if strings.Contains(body, "ASN labels") || strings.Contains(body, "make the next sheet") || strings.Contains(body, "Labels are made on another skrá.") {
		t.Errorf("without asn_range the page has a label section:\n%s", body)
	}
	rig2 := newASNRig(t, t.TempDir(), f, nil, true)
	body = html.UnescapeString(get(rig2.h, "/settings").Body.String())
	if !strings.Contains(body, "Labels are made on another skrá.") {
		t.Errorf("asn_elsewhere with Paperless is not said:\n%s", body)
	}
	if strings.Contains(body, "ASN labels") || strings.Contains(body, "make the next sheet") {
		t.Errorf("without asn_range asn_elsewhere shows a label section:\n%s", body)
	}
	rig3 := newASNRig(t, t.TempDir(), nil, nil, true)
	body = html.UnescapeString(get(rig3.h, "/settings").Body.String())
	if strings.Contains(body, "Labels are made on another skrá.") {
		t.Errorf("asn_elsewhere is said without Paperless:\n%s", body)
	}
}

func TestASNSettingsSection(t *testing.T) {
	f := newFake(t)
	f.AddDocument("Doc", 500)
	rig := newASNRig(t, t.TempDir(), f, &config.ASNRange{From: 1, To: 9999, Printed: 189}, false)
	body := html.UnescapeString(get(rig.h, "/settings").Body.String())
	for _, want := range []string{"ASN labels", "189", `Print the sheet at actual size, never "fit to page".`, "make the next sheet"} {
		if !strings.Contains(body, want) {
			t.Errorf("the Settings tab lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "the last sheet again") {
		t.Error("the last sheet again is offered before any sheet was made")
	}
	rec := get(rig.h, "/settings/asn")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "501") {
		t.Errorf("next free = %d %q, want 501", rec.Code, rec.Body.String())
	}
	if name := pdfName(t, postTo(rig.s, rig.h, "/settings/asn/sheet", nil)); name != "asn-00501-00689.pdf" {
		t.Errorf("sheet = %s", name)
	}
	body = html.UnescapeString(get(rig.h, "/settings").Body.String())
	for _, want := range []string{"689", "the last sheet again"} {
		if !strings.Contains(body, want) {
			t.Errorf("after a sheet the Settings tab lacks %q:\n%s", want, body)
		}
	}

	f.RefuseToken()
	rec = postTo(rig.s, rig.h, "/settings/asn/sheet", nil)
	if rec.Code == http.StatusOK || rec.Body.String() != "Paperless did not answer, so skrá cannot tell which numbers are free." {
		t.Errorf("with Paperless down: %d %q", rec.Code, rec.Body.String())
	}
	if cls := rec.Header().Get("X-Skra-Class"); cls != "away" {
		t.Errorf("with Paperless down the class is %q, want away", cls)
	}
	rec = get(rig.h, "/settings/asn")
	if !strings.Contains(rec.Body.String(), "Paperless did not answer") {
		t.Errorf("the next free fragment with Paperless down: %q", rec.Body.String())
	}
}

// A range that starts high needs no printed number: the first sheet starts at
// its start, and a full range says so instead of a number outside it.
func TestASNRangeStartsAtFrom(t *testing.T) {
	f := newFake(t)
	rig := newASNRig(t, t.TempDir(), f, &config.ASNRange{From: 5000, To: 5400}, false)
	if body := get(rig.h, "/settings").Body.String(); !strings.Contains(body, "none yet") {
		t.Errorf("before the first sheet the page does not say none yet:\n%s", body)
	}
	if body := get(rig.h, "/settings/asn").Body.String(); !strings.Contains(body, "5000") {
		t.Errorf("next free = %q, want 5000", body)
	}
	if name := pdfName(t, postTo(rig.s, rig.h, "/settings/asn/sheet", nil)); name != "asn-05000-05188.pdf" {
		t.Errorf("the first sheet = %s, want asn-05000-05188.pdf", name)
	}
	f.AddDocument("Last", 5400)
	if body := get(rig.h, "/settings/asn").Body.String(); strings.Contains(body, "5401") || !strings.Contains(body, "no free number") {
		t.Errorf("next free in a full range = %q", body)
	}
}

// The next free number for a sticker by hand is above every label that was
// printed, not only above what Paperless holds: a printed label is taken.
func TestASNNextSkipsPrintedLabels(t *testing.T) {
	f := newFake(t)
	rig := newASNRig(t, t.TempDir(), f, &config.ASNRange{From: 1, To: 567, Printed: 189}, false)
	next := func() string { return strings.TrimSpace(get(rig.h, "/settings/asn").Body.String()) }
	if got := next(); got != "190" {
		t.Errorf("with 189 labels printed and an empty Paperless the next free number = %q, want 190", got)
	}
	pdfName(t, postTo(rig.s, rig.h, "/settings/asn/sheet", nil))
	if got := next(); got != "379" {
		t.Errorf("after the sheet to 378 the next free number = %q, want 379", got)
	}
	f.AddDocument("Hand", 400)
	if got := next(); got != "401" {
		t.Errorf("with ASN 400 in Paperless the next free number = %q, want 401", got)
	}
	f2 := newFake(t)
	rig2 := newASNRig(t, t.TempDir(), f2, &config.ASNRange{From: 1, To: 378, Printed: 189}, false)
	pdfName(t, postTo(rig2.s, rig2.h, "/settings/asn/sheet", nil))
	if got := get(rig2.h, "/settings/asn").Body.String(); !strings.Contains(got, "no free number") || strings.Contains(got, "379") {
		t.Errorf("with every label printed the next free number = %q", got)
	}
	body := html.UnescapeString(get(rig2.h, "/settings").Body.String())
	if !strings.Contains(body, "The next sheet starts at this number too") {
		t.Errorf("the panel does not warn that the next sheet uses the number again:\n%s", body)
	}
}
