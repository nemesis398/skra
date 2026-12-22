// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nemesis398/skra/internal/scan"
)

func setTestPage(t *testing.T, sess *scan.Session, n int, fn func(*scan.Page)) {
	t.Helper()
	if err := sess.Update(n, "", func(p *scan.Page) error {
		fn(p)
		return nil
	}); err != nil {
		t.Fatalf("page %d: %v", n, err)
	}
}

// TestAsOneFile saves a scan with two documents as one file when the switch
// says so, while a plain save writes one file for each document.
func TestAsOneFile(t *testing.T) {
	rig, folder := newSaveRig(t, nil)
	sess := rig.session(t, 3)
	setTestPage(t, sess, 2, func(p *scan.Page) { p.ASN = 5 })
	own(rig.s).adopt(sess)

	q := url.Values{"title": {"X"}, "format": {"pdf"}, "one": {"true"}}
	shown := get(rig.h, "/scan/"+sess.ID+"/name?"+q.Encode())
	if shown.Code != http.StatusOK || shown.Body.String() != "~/Nextcloud/Documents/Scans/2026-11-14 X.pdf" {
		t.Fatalf("name as one file: %d %q", shown.Code, shown.Body.String())
	}
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", q)
	if rec.Code != http.StatusOK || rec.Body.String() != `Saved "2026-11-14 X.pdf" in ~/Nextcloud/Documents/Scans.` {
		t.Fatalf("save as one file: %d %q", rec.Code, rec.Body.String())
	}
	data, err := os.ReadFile(filepath.Join(folder, "2026-11-14 X.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(data, []byte("/Type /Page ")); n != 3 {
		t.Errorf("the one file has %d pages, want 3", n)
	}
	if ents, _ := os.ReadDir(folder); len(ents) != 1 {
		t.Errorf("the folder holds %d files, want 1", len(ents))
	}

	split := rig.session(t, 3)
	setTestPage(t, split, 2, func(p *scan.Page) { p.ASN = 5 })
	own(rig.s).adopt(split)
	form := url.Values{"title": {"Y"}, "format": {"pdf"}}
	shown = get(rig.h, "/scan/"+split.ID+"/name?"+form.Encode())
	if shown.Code != http.StatusOK || shown.Body.String() != "~/Nextcloud/Documents/Scans/2026-11-14 Y 1.pdf and 1 more" {
		t.Fatalf("split name: %d %q", shown.Code, shown.Body.String())
	}
	rec = postTo(rig.s, rig.h, "/scan/"+split.ID+"/save", form)
	if rec.Code != http.StatusOK || rec.Body.String() != `Saved "2026-11-14 Y 1.pdf" and 1 more in ~/Nextcloud/Documents/Scans.` {
		t.Fatalf("split save: %d %q", rec.Code, rec.Body.String())
	}
	ents, _ := os.ReadDir(folder)
	if len(ents) != 3 {
		t.Errorf("the folder holds %d files, want 3", len(ents))
	}
	for _, name := range []string{"2026-11-14 Y 1.pdf", "2026-11-14 Y 2.pdf"} {
		if _, err := os.Stat(filepath.Join(folder, name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}
	if e := lastEvent(t, rig.s); e.Action != "scan.save" || e.Target != filepath.Join(folder, "2026-11-14 Y 1.pdf")+" and 1 more" || !e.OK {
		t.Errorf("event = %+v", e)
	}
}

func TestSplitNameRoute(t *testing.T) {
	rig, folder := newSaveRig(t, nil)
	sess := rig.session(t, 3)
	setTestPage(t, sess, 2, func(p *scan.Page) { p.ASN = 12 })
	form := url.Values{"title": {"Rechnung"}, "format": {"pdf"}, "split_name": {"{asn} {title}"}}
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", form)
	if rec.Code != http.StatusOK || rec.Body.String() != `Saved "2026-11-14 Rechnung.pdf" and 1 more in ~/Nextcloud/Documents/Scans.` {
		t.Fatalf("save with split_name: %d %q", rec.Code, rec.Body.String())
	}
	for _, name := range []string{"2026-11-14 Rechnung.pdf", "2026-11-14 00012 Rechnung.pdf"} {
		if _, err := os.Stat(filepath.Join(folder, name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}

	bad := rig.session(t, 2)
	setTestPage(t, bad, 2, func(p *scan.Page) { p.ASN = 3 })
	form = url.Values{"title": {"X"}, "format": {"pdf"}, "split_name": {"{foo}"}}
	rec = postTo(rig.s, rig.h, "/scan/"+bad.ID+"/save", form)
	const unknown = "{foo} is not a part of a name. Use {title}, {date}, {n} or {asn}."
	if rec.Code != http.StatusBadRequest || rec.Body.String() != unknown || rec.Header().Get("X-Skra-Class") != "bad" {
		t.Errorf("unknown part: %d %q, class %q; want 400 %q bad", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"), unknown)
	}
	if _, err := os.Stat(filepath.Join(folder, "2026-11-14 X.pdf")); !os.IsNotExist(err) {
		t.Errorf("a refused save wrote a file: %v", err)
	}
}

func TestStartPageRoute(t *testing.T) {
	rig := newScanRig(t, 2, nil)
	sess := rig.session(t, 2)
	pages := sess.PageList()
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/2/start",
		url.Values{"file": {pages[1].File}, "start": {"true"}})
	if rec.Code != http.StatusOK || rec.Header().Get("X-Skra-Class") != "" {
		t.Fatalf("start: %d %q, class %q", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"))
	}
	if got := sess.PageList()[1].Mark; got != "start" {
		t.Errorf("mark = %q, want start", got)
	}
	if len(sess.Documents()) != 2 {
		t.Errorf("Documents = %d, want 2", len(sess.Documents()))
	}
	if ev := lastEvent(t, rig.s); ev.Action != "scan.mark" || ev.Target != fakeScannerName || !ev.OK {
		t.Errorf("event = %+v, want a good scan.mark", ev)
	}
	rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/2/start",
		url.Values{"file": {pages[1].File}, "start": {"false"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("join: %d %q", rec.Code, rec.Body.String())
	}
	if got := sess.PageList()[1].Mark; got != "join" {
		t.Errorf("mark = %q, want join", got)
	}
	if len(sess.Documents()) != 1 {
		t.Errorf("Documents = %d, want 1", len(sess.Documents()))
	}
	rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/2/start",
		url.Values{"file": {pages[1].File}, "start": {"perhaps"}})
	if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Skra-Class") != "bad" {
		t.Errorf("bad start: %d %q, class %q", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"))
	}
	rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/2/start",
		url.Values{"file": {"999.jpg"}, "start": {"true"}})
	if rec.Code != http.StatusConflict || rec.Header().Get("X-Skra-Class") != "need" {
		t.Errorf("moved page: %d %q, class %q", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"))
	}
}

func TestPaperlessSplitLines(t *testing.T) {
	rig := newScanRig(t, 3, nil)
	withPaperless(rig)
	page := get(rig.h, "/scan").Body.String()
	for _, want := range []string{
		"Paperless splits this at its stickers and separator sheets.",
		"Paperless does not see the marks you set here.",
		`id="scan-split-name"`, `id="scan-one"`, "as one file",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the scan page lacks %q", want)
		}
	}
	sess := rig.session(t, 3)
	setTestPage(t, sess, 2, func(p *scan.Page) { p.ASN = 7 })
	setTestPage(t, sess, 3, func(p *scan.Page) { p.Mark = "start" })
	own(rig.s).adopt(sess)
	frag, err := rig.s.scanFragment(own(rig.s))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`data-docs="3"`, `data-split="true"`, `data-marks="true"`, "starts a document", `data-starts="true"`} {
		if !strings.Contains(frag, want) {
			t.Errorf("the scan fragment lacks %q:\n%s", want, frag)
		}
	}
	starts := strings.Count(frag, "data-scan=\"mark\"")
	if starts != 2 {
		t.Errorf("the strip has %d mark buttons, want 2, none on the first page", starts)
	}
}

// A scan of nothing but a separator sheet is saved, not refused as empty.
func TestSaveOnlyASeparator(t *testing.T) {
	rig, folder := newSaveRig(t, nil)
	sess := rig.session(t, 1)
	setTestPage(t, sess, 1, func(p *scan.Page) { p.Separator = true })
	own(rig.s).adopt(sess)
	form := url.Values{"title": {"Trenner"}, "format": {"pdf"}}
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", form); rec.Code != http.StatusOK {
		t.Fatalf("save: %d %q", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(folder, "2026-11-14 Trenner.pdf")); err != nil {
		t.Error(err)
	}
}
