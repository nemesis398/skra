// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"errors"
	"html"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/escl"
	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/paperless"
	"github.com/nemesis398/skra/internal/scan"
)

// fakeCodes stands in for the helper programs and hands out codes by call.
type fakeCodes struct {
	mu      sync.Mutex
	calls   int
	ucalls  int
	wcalls  int
	next    func(n int, picture string) ([]helper.Code, error)
	upright func(n int, picture string) (int, bool, error)
	words   func(n int, picture string, dpi int) ([]helper.Word, error)
}

func (f *fakeCodes) Codes(ctx context.Context, picture string) ([]helper.Code, error) {
	f.mu.Lock()
	f.calls++
	n := f.calls
	next := f.next
	f.mu.Unlock()
	if next == nil {
		return nil, nil
	}
	return next(n, picture)
}

func (f *fakeCodes) Upright(ctx context.Context, picture string) (int, bool, error) {
	f.mu.Lock()
	f.ucalls++
	n := f.ucalls
	next := f.upright
	f.mu.Unlock()
	if next == nil {
		return 0, false, nil
	}
	return next(n, picture)
}

func (f *fakeCodes) Words(ctx context.Context, picture string, dpi int) ([]helper.Word, error) {
	f.mu.Lock()
	f.wcalls++
	n := f.wcalls
	next := f.words
	f.mu.Unlock()
	if next == nil {
		return nil, nil
	}
	return next(n, picture, dpi)
}

func (f *fakeCodes) wordsCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wcalls
}

func (f *fakeCodes) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeCodes) uprightCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ucalls
}

// countingPaperless counts the archive serial number lookups of another
// Paperless.
type countingPaperless struct {
	Paperless
	mu sync.Mutex
	n  int
}

func (c *countingPaperless) ByASN(ctx context.Context, asn int) (paperless.Document, bool, error) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return c.Paperless.ByASN(ctx, asn)
}

func (c *countingPaperless) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// lookSession makes a session of n pages at resolution res on the rig's
// scan store.
func lookSession(t *testing.T, rig *scanRig, n, res int) *scan.Session {
	t.Helper()
	sess, err := rig.s.deps.Scans.New(escl.Scanner{Name: fakeScannerName, URL: rig.url},
		escl.Settings{Source: "Feeder", Color: "Grayscale8", Resolution: res, Width: 2480, Height: 3507})
	if err != nil {
		t.Fatal(err)
	}
	for range n {
		if _, err := sess.AddPage(bytes.NewReader(tinyJPEG(t))); err != nil {
			t.Fatal(err)
		}
	}
	return sess
}

// waitLook waits until cond holds, failing after 3 s.
func waitLook(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// waitCodesRead waits until every page of sess has been read for codes.
func waitCodesRead(t *testing.T, sess *scan.Session) {
	t.Helper()
	waitLook(t, func() bool {
		for _, p := range sess.PageList() {
			if !p.CodesRead {
				return false
			}
		}
		return true
	}, "codes read")
}

func TestReadsASN(t *testing.T) {
	t.Run("after pages arrive", func(t *testing.T) {
		rig := newScanRig(t, 2, nil)
		rig.s.deps.Helpers = &fakeCodes{next: func(n int, _ string) ([]helper.Code, error) {
			if n == 1 {
				return []helper.Code{{Text: "ASN123"}}, nil
			}
			return []helper.Code{{Text: "PATCHT"}}, nil
		}}
		id := rig.start(t, rig.feeder(""))
		rig.waitDone(t, id)
		sess, err := rig.s.deps.Scans.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		waitCodesRead(t, sess)
		pages := sess.PageList()
		if pages[0].ASN != 123 || pages[0].CodeBroken || pages[0].Separator || !pages[0].CodesRead {
			t.Errorf("page 1 = %+v, want ASN 123 read", pages[0])
		}
		if pages[1].ASN != 0 || pages[1].CodeBroken || !pages[1].Separator || !pages[1].CodesRead {
			t.Errorf("page 2 = %+v, want a separator", pages[1])
		}
		frag, err := rig.s.scanFragment(own(rig.s))
		if err != nil || !strings.Contains(frag, `<div class="pgasn">ASN 123</div>`) {
			t.Errorf("scan fragment (%v) lacks the ASN under its page:\n%s", err, frag)
		}
	})
	t.Run("a smaller copy at 250 dpi", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		var got image.Point
		rig.s.deps.Helpers = &fakeCodes{next: func(_ int, picture string) ([]helper.Code, error) {
			f, err := os.Open(picture)
			if err != nil {
				return nil, err
			}
			defer f.Close()
			cfg, err := jpeg.DecodeConfig(f)
			if err != nil {
				return nil, err
			}
			got = image.Pt(cfg.Width, cfg.Height)
			return []helper.Code{{Text: "ASN7"}}, nil
		}}
		sess := lookSession(t, rig, 1, 500)
		own(rig.s).adopt(sess)
		waitCodesRead(t, sess)
		// tinyJPEG is 21 by 30 at 500 dpi, so 250 dpi is half.
		if got != image.Pt(11, 15) {
			t.Errorf("helper got a %dx%d copy, want 11x15", got.X, got.Y)
		}
		if p := sess.PageList()[0]; p.ASN != 7 {
			t.Errorf("page = %+v, want ASN 7", p)
		}
	})
}

func TestTakenASN(t *testing.T) {
	f := newFake(t)
	docID := f.AddDocument("Beitrag", 123)
	f.AddDocument("Andere", 456)
	rig := newSendRig(t, f, "", "")
	cp := &countingPaperless{Paperless: own(rig.s).paperless}
	own(rig.s).paperless = cp
	rig.s.deps.Helpers = &fakeCodes{next: func(int, string) ([]helper.Code, error) {
		return []helper.Code{{Text: "ASN123"}}, nil
	}}
	sess := addPages(t, rig.scans, scannerURL, 2)
	own(rig.s).adopt(sess)
	waitCodesRead(t, sess)
	frag, err := rig.s.scanFragment(own(rig.s))
	if err != nil {
		t.Fatal(err)
	}
	want := html.EscapeString(`ASN 123 is taken by "Beitrag" in Paperless. It would refuse this document.`)
	if !strings.Contains(frag, want) {
		t.Errorf("scan fragment lacks the taken ASN line %q:\n%s", want, frag)
	}
	url := f.URL() + "/documents/" + strconv.Itoa(docID) + "/details"
	if !strings.Contains(frag, `href="`+url+`"`) {
		t.Errorf("scan fragment lacks the link to %s:\n%s", url, frag)
	}
	if !strings.Contains(frag, `<div class="pgasn">ASN 123</div>`) {
		t.Errorf("scan fragment lacks ASN 123 under the page:\n%s", frag)
	}
	// Drawing the fragment again does not ask Paperless again.
	if _, err := rig.s.scanFragment(own(rig.s)); err != nil {
		t.Fatal(err)
	}
	if n := cp.count(); n != 1 {
		t.Errorf("ByASN was called %d times, want once per scan", n)
	}
}

func TestBrokenCode(t *testing.T) {
	f := newFake(t)
	rig := newSendRig(t, f, "", "")
	rig.s.deps.Helpers = &fakeCodes{next: func(n int, _ string) ([]helper.Code, error) {
		if n == 2 {
			return []helper.Code{{Broken: true}}, nil
		}
		return nil, nil
	}}
	sess := addPages(t, rig.scans, scannerURL, 2)
	own(rig.s).adopt(sess)
	waitCodesRead(t, sess)
	pages := sess.PageList()
	if pages[0].CodeBroken || !pages[1].CodeBroken {
		t.Errorf("pages = %+v, want page 2 broken only", pages)
	}
	frag, err := rig.s.scanFragment(own(rig.s))
	if err != nil {
		t.Fatal(err)
	}
	want := `<div class="scanmsg need">Page 2 has a code that skrá cannot read.</div>`
	if !strings.Contains(frag, want) {
		t.Errorf("scan fragment lacks %s:\n%s", want, frag)
	}
	rec := rig.send(sess.ID, url.Values{"title": {"Brief"}})
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "Page 2 has a code that skrá cannot read.") {
		t.Errorf("send: %d %q, want the broken code question", rec.Code, rec.Body.String())
	}
}

func TestSameASNTwice(t *testing.T) {
	f := newFake(t)
	rig := newSendRig(t, f, "", "")
	rig.s.deps.Helpers = &fakeCodes{next: func(int, string) ([]helper.Code, error) {
		return []helper.Code{{Text: "ASN123"}}, nil
	}}
	sess := addPages(t, rig.scans, scannerURL, 2)
	own(rig.s).adopt(sess)
	waitCodesRead(t, sess)
	frag, err := rig.s.scanFragment(own(rig.s))
	if err != nil {
		t.Fatal(err)
	}
	want := `<div class="scanmsg need">ASN 123 is on pages 1 and 2.</div>`
	if !strings.Contains(frag, want) {
		t.Errorf("scan fragment lacks %s:\n%s", want, frag)
	}
	if n := strings.Count(frag, `<div class="pgasn">ASN 123</div>`); n != 2 {
		t.Errorf("strip shows ASN 123 %d times, want 2:\n%s", n, frag)
	}
	rec := rig.send(sess.ID, url.Values{"title": {"Brief"}})
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "ASN 123 is on pages 1 and 2.") {
		t.Errorf("send: %d %q, want the duplicate question", rec.Code, rec.Body.String())
	}
}

func TestSendAsksOnce(t *testing.T) {
	f := newFake(t)
	f.AddDocument("Beitrag", 123)
	rig := newSendRig(t, f, "", "")
	rig.s.deps.Helpers = &fakeCodes{next: func(n int, _ string) ([]helper.Code, error) {
		if n == 1 {
			return []helper.Code{{Text: "ASN123"}}, nil
		}
		return []helper.Code{{Broken: true}}, nil
	}}
	sess := addPages(t, rig.scans, scannerURL, 2)
	own(rig.s).adopt(sess)
	waitCodesRead(t, sess)
	// Wait for the Paperless lookup too, so the first send sees every question.
	waitLook(t, func() bool {
		_, ok := own(rig.s).asnAnswer(sess.ID, 123)
		return ok
	}, "ASN lookup")
	form := url.Values{"title": {"Brief"}}
	rec := rig.send(sess.ID, form)
	taken := `ASN 123 is taken by "Beitrag" in Paperless. It would refuse this document.`
	broken := "Page 2 has a code that skrá cannot read."
	if rec.Code != 409 || rec.Header().Get("X-Skra-Class") != "need" {
		t.Fatalf("send with a taken ASN: %d %q", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, taken) || !strings.Contains(body, broken) {
		t.Errorf("one question should hold both: %q", body)
	}
	if docs := f.Documents(); len(docs) != 1 {
		t.Fatalf("the first send uploaded a document: %d documents", len(docs))
	}
	form.Set("sure", "yes")
	form.Set("sure_key", rec.Header().Get("X-Skra-Question"))
	rec = rig.send(sess.ID, form)
	if rec.Code != 200 {
		t.Fatalf("send with sure=yes: %d %q", rec.Code, rec.Body.String())
	}
	if docs := f.Documents(); len(docs) != 2 {
		t.Fatalf("send with sure=yes uploaded %d documents, want 2", len(docs))
	}
}

func TestNoReaderNoQuestion(t *testing.T) {
	f := newFake(t)
	rig := newSendRig(t, f, "", "")
	rig.s.deps.Helpers = helper.Set{}
	sess := addPages(t, rig.scans, scannerURL, 2)
	own(rig.s).adopt(sess)
	// Let the look worker find that ZXingReader is missing and stop.
	waitLook(t, func() bool {
		d := own(rig.s)
		d.scanMu.Lock()
		defer d.scanMu.Unlock()
		j := d.jobOf(sess)
		return !j.looking
	}, "the look worker to stop")
	frag, err := rig.s.scanFragment(own(rig.s))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(frag, "pgasn") || strings.Contains(frag, "cannot read") || strings.Contains(frag, "ASN") {
		t.Errorf("without ZXingReader something shows:\n%s", frag)
	}
	for _, p := range sess.PageList() {
		if p.CodesRead || p.ASN != 0 || p.CodeBroken || p.Separator {
			t.Errorf("page = %+v, want nothing read", p)
		}
	}
	rec := rig.send(sess.ID, url.Values{"title": {"Brief"}})
	if rec.Code != 200 {
		t.Fatalf("send without a reader: %d %q", rec.Code, rec.Body.String())
	}
	if docs := f.Documents(); len(docs) != 1 {
		t.Fatalf("documents = %d, want 1", len(docs))
	}
}

// TestReadsASNWithRealReader draws a code with ZXingWriter and reads it with
// the real ZXingReader through the scan tab.
func TestReadsASNWithRealReader(t *testing.T) {
	for _, prog := range []string{"ZXingReader", "ZXingWriter"} {
		if _, err := exec.LookPath(prog); err != nil {
			t.Skipf("%s is not installed; skipping", prog)
		}
	}
	dir := t.TempDir()
	codePath := filepath.Join(dir, "code.png")
	if out, err := exec.Command("ZXingWriter", "-scale", "6", "QRCode", "ASN123", codePath).CombinedOutput(); err != nil {
		t.Fatalf("ZXingWriter: %v: %s", err, out)
	}
	codeFile, err := os.Open(codePath)
	if err != nil {
		t.Fatal(err)
	}
	codeImg, _, err := image.Decode(codeFile)
	codeFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	page := image.NewGray(image.Rect(0, 0, 600, 800))
	for i := range page.Pix {
		page.Pix[i] = 255
	}
	cb := codeImg.Bounds()
	ox, oy := (600-cb.Dx())/2, (800-cb.Dy())/2
	for y := 0; y < cb.Dy(); y++ {
		for x := 0; x < cb.Dx(); x++ {
			r, g, b, _ := codeImg.At(cb.Min.X+x, cb.Min.Y+y).RGBA()
			l := uint8((r + g + b) / 3 >> 8)
			page.SetGray(ox+x, oy+y, color.Gray{Y: l})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, page, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	rig := newScanRig(t, 1, nil)
	rig.s.deps.Helpers = helper.Find()
	sess, err := rig.s.deps.Scans.New(escl.Scanner{Name: fakeScannerName, URL: rig.url},
		escl.Settings{Source: "Feeder", Color: "Grayscale8", Resolution: 300, Width: 600, Height: 800})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.AddPage(bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatal(err)
	}
	own(rig.s).adopt(sess)
	waitCodesRead(t, sess)
	if p := sess.PageList()[0]; p.ASN != 123 || p.CodeBroken || !p.CodesRead {
		t.Fatalf("page = %+v, want ASN 123 read", p)
	}
}

// TestAnEditedPageIsReadAgain: what a code said counts for the page as it was
// read. A page changed since, even while it was read, is read again.
func TestAnEditedPageIsReadAgain(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := lookSession(t, rig, 1, 100)
	box := func(p *scan.Page) error {
		p.Boxes = append(p.Boxes, scan.Quad{{X: 0, Y: 0}, {X: 0.5, Y: 0}, {X: 0.5, Y: 0.5}, {X: 0, Y: 0.5}})
		return nil
	}
	reader := &fakeCodes{next: func(n int, _ string) ([]helper.Code, error) {
		if n == 1 { // the black box comes while the code is read
			if err := sess.Update(1, "", box); err != nil {
				t.Error(err)
			}
		}
		if n <= 2 {
			return []helper.Code{{Text: "ASN" + strconv.Itoa(n)}}, nil
		}
		return nil, nil
	}}
	rig.s.deps.Helpers = reader
	own(rig.s).adopt(sess)
	waitCodesRead(t, sess)
	if got := sess.PageList()[0].ASN; got != 2 {
		t.Errorf("a page changed while it was read has ASN %d, want the 2 of the second reading", got)
	}
	if err := sess.Update(1, "", box); err != nil {
		t.Fatal(err)
	}
	if p := sess.PageList()[0]; p.CodesRead || p.ASN != 0 {
		t.Errorf("after a change the page still says %+v", p)
	}
	if !own(rig.s).waitLook(t.Context(), sess) {
		t.Fatal("the reading did not end")
	}
	if p := sess.PageList()[0]; !p.CodesRead || p.ASN != 0 || reader.count() != 3 {
		t.Errorf("page = %+v after %d readings, want no code after 3", p, reader.count())
	}
}

// TestALeftOutPageAsksNothing: only the pages that go out raise a question.
func TestALeftOutPageAsksNothing(t *testing.T) {
	f := newFake(t)
	rig := newSendRig(t, f, "", "")
	rig.s.deps.Helpers = &fakeCodes{next: func(n int, _ string) ([]helper.Code, error) {
		return []helper.Code{{Broken: n == 2, Text: "ASN7"}}, nil
	}}
	sess := addPages(t, rig.scans, scannerURL, 3)
	own(rig.s).adopt(sess)
	waitCodesRead(t, sess)
	for n := 2; n <= 3; n++ {
		if err := sess.Update(n, "", func(p *scan.Page) error { p.Skip = true; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if needs := own(rig.s).codeNeeds(sess); len(needs) != 0 {
		t.Errorf("needs = %+v, want none for pages that are left out", needs)
	}
	if rec := rig.send(sess.ID, url.Values{"title": {"Brief"}}); rec.Code != 200 {
		t.Errorf("send: %d %q", rec.Code, rec.Body.String())
	}
}

// downPaperless cannot look a number up until up is set.
type downPaperless struct {
	Paperless
	up atomic.Bool
}

func (d *downPaperless) ByASN(ctx context.Context, asn int) (paperless.Document, bool, error) {
	if !d.up.Load() {
		return paperless.Document{}, false, errors.New("no answer")
	}
	return d.Paperless.ByASN(ctx, asn)
}

// TestAFailedLookupIsNoAnswer: a number Paperless could not be asked for is
// asked again by the send, and does not keep the pages after it unread.
func TestAFailedLookupIsNoAnswer(t *testing.T) {
	f := newFake(t)
	f.AddDocument("Beitrag", 123)
	rig := newSendRig(t, f, "", "")
	down := &downPaperless{Paperless: own(rig.s).paperless}
	own(rig.s).paperless = down
	rig.s.deps.Helpers = &fakeCodes{next: func(n int, _ string) ([]helper.Code, error) {
		if n == 1 {
			return []helper.Code{{Text: "ASN123"}}, nil
		}
		return nil, nil
	}}
	sess := addPages(t, rig.scans, scannerURL, 2)
	own(rig.s).adopt(sess)
	waitCodesRead(t, sess)
	down.up.Store(true)
	rec := rig.send(sess.ID, url.Values{"title": {"Brief"}})
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), `ASN 123 is taken by "Beitrag"`) {
		t.Errorf("send: %d %q, want the question about the taken number", rec.Code, rec.Body.String())
	}
}

// TestOnePageThatFailsHoldsUpNoOther: a page whose codes cannot be read is
// passed over, and the pages after it are read.
func TestOnePageThatFailsHoldsUpNoOther(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := lookSession(t, rig, 3, 100)
	first := sess.PageList()[0].File
	rig.s.deps.Helpers = &fakeCodes{next: func(_ int, picture string) ([]helper.Code, error) {
		if filepath.Base(picture) == first {
			return nil, errors.New("the reader fell over")
		}
		return []helper.Code{{Text: "ASN5"}}, nil
	}}
	if !own(rig.s).waitLook(t.Context(), sess) {
		t.Fatal("the reading did not end")
	}
	pages := sess.PageList()
	if pages[0].CodesRead || pages[1].ASN != 5 || pages[2].ASN != 5 {
		t.Errorf("pages = %+v, want the second and third read", pages)
	}
}

// TestLookPicturesGoWithTheScan: the picture a helper reads may show what a
// black box covers later, so a kill during a look must leave it nowhere but in
// the scan's own directory, where the next load of the scan removes it.
func TestLookPicturesGoWithTheScan(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	rig := newScanRig(t, 1, nil)
	var sess *scan.Session
	killed := func(what, picture string) {
		if ents, err := os.ReadDir(temp); err != nil || len(ents) != 0 {
			t.Errorf("%s: the temp folder holds %v (%v), want nothing", what, ents, err)
		}
		page, err := sess.PagePath(1)
		if err != nil {
			t.Error(err)
			return
		}
		dir := filepath.Dir(page)
		if filepath.Dir(picture) != dir {
			t.Errorf("%s: the picture is %s, want it in %s", what, picture, dir)
		}
		if picture == page {
			t.Errorf("%s: the helper got the page itself, want a copy", what)
		}
		// Another store on the same directory is the service after a kill.
		st, err := scan.Open(filepath.Dir(filepath.Dir(dir)))
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := st.Get(sess.ID); err != nil {
			t.Errorf("%s: loading the scan again: %v", what, err)
		}
		if _, err := os.Stat(picture); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %s is still there after a load: %v", what, picture, err)
		}
	}
	fake := &fakeCodes{
		next:    func(_ int, picture string) ([]helper.Code, error) { killed("codes", picture); return nil, nil },
		upright: func(_ int, picture string) (int, bool, error) { killed("upright", picture); return 90, true, nil },
		words:   func(_ int, picture string, _ int) ([]helper.Word, error) { killed("words", picture); return nil, nil },
	}
	rig.s.deps.Helpers = fake
	sess = turnSession(t, rig, 600, [][2]int{{21, 30}}, scan.Wants{Turn: "upright"})
	own(rig.s).adopt(sess)
	waitTurned(t, sess)
	waitCodesRead(t, sess)
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/title", nil); rec.Code != http.StatusOK {
		t.Errorf("title: %d %q", rec.Code, rec.Body.String())
	}
	if fake.count() != 1 || fake.uprightCount() != 1 || fake.wordsCount() != 1 {
		t.Errorf("helpers called %d, %d and %d times, want once each", fake.count(), fake.uprightCount(), fake.wordsCount())
	}
}
