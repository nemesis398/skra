// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nemesis398/skra/internal/paperless/fakepaperless"
	"github.com/nemesis398/skra/internal/scan"
)

// blankPageJPEG is a white page with only the slight noise of a scanner.
func blankPageJPEG(t *testing.T) []byte {
	t.Helper()
	return editImage(t, 210, 300, func(x, y int) uint8 {
		return uint8(249 + (x*7+y*3)%4)
	})
}

// inkedPageJPEG is a white page with one dark band across the middle.
func inkedPageJPEG(t *testing.T) []byte {
	t.Helper()
	return editImage(t, 210, 300, func(x, y int) uint8 {
		if y >= 100 && y < 140 {
			return 30
		}
		return 251
	})
}

// pagesOf replaces the pictures the fake scanner sends with pages, one after
// another; pages past the end are the fake's own.
func shownPages(pages ...[]byte) func(http.Handler) http.Handler {
	var mu sync.Mutex
	n := 0
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/NextDocument") {
				next.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			next.ServeHTTP(rec, r)
			if rec.Code == http.StatusOK {
				mu.Lock()
				i := n
				n++
				mu.Unlock()
				if i < len(pages) {
					w.Header().Set("Content-Type", "image/jpeg")
					_, _ = w.Write(pages[i])
					return
				}
			}
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
		})
	}
}

func skipPages(t *testing.T, sess *scan.Session, ns ...int) {
	t.Helper()
	for _, n := range ns {
		p := sess.PageList()[n-1]
		if err := sess.Update(n, p.File, func(q *scan.Page) error {
			q.Skip = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDuplexLeavesBlanksOut(t *testing.T) {
	blank, inked := blankPageJPEG(t), inkedPageJPEG(t)

	rig := newScanRig(t, 2, shownPages(inked, blank, blank, inked))
	form := rig.feeder("")
	form.Set("duplex", "true")
	// No blank field: the default for the feeder on both sides is leave out.
	id := rig.start(t, form)
	if msg, _ := rig.waitDone(t, id); msg != "4 pages scanned." {
		t.Fatalf("scan ended with %q", msg)
	}
	sess, err := rig.s.deps.Scans.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if !own(rig.s).waitLook(t.Context(), sess) {
		t.Fatal("looking did not end")
	}
	pages := sess.PageList()
	if len(pages) != 4 {
		t.Fatalf("pages = %d, want 4", len(pages))
	}
	for i, wantBlank := range []bool{false, true, true, false} {
		p := pages[i]
		if p.Blank != wantBlank || p.Skip != wantBlank {
			t.Errorf("page %d: Blank %t, Skip %t; want both %t", i+1, p.Blank, p.Skip, wantBlank)
		}
	}
	frag, err := rig.s.scanFragment(own(rig.s))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(frag, `data-left-out="true"`); n != 2 {
		t.Errorf("the strip marks %d pages pale, want 2:\n%s", n, frag)
	}
	if n := strings.Count(frag, "blank, left out"); n != 2 {
		t.Errorf("the strip says blank, left out %d times, want 2:\n%s", n, frag)
	}
	if n := strings.Count(frag, "keep it</button>"); n != 2 {
		t.Errorf("the strip offers keep it %d times, want 2:\n%s", n, frag)
	}

	t.Run("keep chosen", func(t *testing.T) {
		keep := newScanRig(t, 1, shownPages(blank, inked))
		kf := keep.feeder("")
		kf.Set("duplex", "true")
		kf.Set("blank", "keep")
		kid := keep.start(t, kf)
		keep.waitDone(t, kid)
		ksess, err := keep.s.deps.Scans.Get(kid)
		if err != nil {
			t.Fatal(err)
		}
		if !own(keep.s).waitLook(t.Context(), ksess) {
			t.Fatal("looking did not end")
		}
		for i, p := range ksess.PageList() {
			if p.Skip || p.Blank {
				t.Errorf("with keep, page %d is %+v", i+1, p)
			}
		}
	})

	t.Run("single side keeps by default", func(t *testing.T) {
		one := newScanRig(t, 1, shownPages(blank, inked))
		oid := one.start(t, one.feeder(""))
		one.waitDone(t, oid)
		osess, err := one.s.deps.Scans.Get(oid)
		if err != nil {
			t.Fatal(err)
		}
		if !own(one.s).waitLook(t.Context(), osess) {
			t.Fatal("looking did not end")
		}
		for i, p := range osess.PageList() {
			if p.Skip || p.Blank {
				t.Errorf("single side page %d is %+v, want kept", i+1, p)
			}
		}
	})
}

func TestKeepIt(t *testing.T) {
	blank, inked := blankPageJPEG(t), inkedPageJPEG(t)
	rig := newScanRig(t, 1, shownPages(blank, inked))
	form := rig.feeder("")
	form.Set("duplex", "true")
	id := rig.start(t, form)
	rig.waitDone(t, id)
	sess, err := rig.s.deps.Scans.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if !own(rig.s).waitLook(t.Context(), sess) {
		t.Fatal("looking did not end")
	}
	pages := sess.PageList()
	if !pages[0].Blank || !pages[0].Skip || pages[1].Blank || pages[1].Skip {
		t.Fatalf("pages = %+v, want page 1 blank and left out", pages)
	}
	postSkip := func(n int, file, skip string) *httptest.ResponseRecorder {
		return postTo(rig.s, rig.h, fmt.Sprintf("/scan/%s/page/%d/skip", id, n),
			url.Values{"file": {file}, "skip": {skip}})
	}
	if rec := postSkip(1, pages[0].File, "false"); rec.Code != http.StatusOK {
		t.Fatalf("keep it: status %d, %q", rec.Code, rec.Body.String())
	}
	p := sess.PageList()[0]
	if p.Skip || !p.Blank {
		t.Errorf("after keep it page 1 = %+v, want kept and still known blank", p)
	}
	if !own(rig.s).waitLook(t.Context(), sess) {
		t.Fatal("looking did not end")
	}
	if p := sess.PageList()[0]; p.Skip {
		t.Errorf("a page kept by hand was left out again: %+v", p)
	}
	frag, err := rig.s.scanFragment(own(rig.s))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(frag, "blank, left out") {
		t.Errorf("the kept page still says blank, left out:\n%s", frag)
	}

	if rec := postSkip(2, pages[1].File, "true"); rec.Code != http.StatusOK {
		t.Fatalf("leave out: status %d, %q", rec.Code, rec.Body.String())
	}
	p2 := sess.PageList()[1]
	if !p2.Skip || p2.Blank {
		t.Errorf("after leave out page 2 = %+v, want left out and not blank", p2)
	}
	frag, _ = rig.s.scanFragment(own(rig.s))
	if !strings.Contains(frag, ">left out<") || !strings.Contains(frag, "take back</button>") {
		t.Errorf("a page left out by hand is not marked:\n%s", frag)
	}
	if e := lastEvent(t, rig.s); e.Action != "scan.skip" || !e.OK {
		t.Errorf("logged %+v, want scan.skip", e)
	}

	if rec := postSkip(2, pages[1].File, "false"); rec.Code != http.StatusOK {
		t.Fatalf("take back: status %d, %q", rec.Code, rec.Body.String())
	}
	if p := sess.PageList()[1]; p.Skip {
		t.Errorf("after take back page 2 = %+v, want kept", p)
	}
	frag, _ = rig.s.scanFragment(own(rig.s))
	if !strings.Contains(frag, "leave out</button>") {
		t.Errorf("the strip offers no leave out:\n%s", frag)
	}
	if rec := postSkip(1, "999.jpg", "true"); rec.Code != http.StatusConflict ||
		rec.Body.String() != scan.ErrMoved.Error() {
		t.Errorf("skip of a moved page: %d %q", rec.Code, rec.Body.String())
	}
	if rec := postSkip(1, pages[0].File, "maybe"); rec.Code != http.StatusBadRequest {
		t.Errorf("skip with maybe: %d %q", rec.Code, rec.Body.String())
	}

	t.Run("kept by hand before it is looked at", func(t *testing.T) {
		sub := newScanRig(t, 1, nil)
		sess := sub.session(t, 0)
		p, err := sess.AddPageFor(bytes.NewReader(blank), scan.Wants{Blank: true})
		if err != nil {
			t.Fatal(err)
		}
		rec := postTo(sub.s, sub.h, "/scan/"+sess.ID+"/page/1/skip",
			url.Values{"file": {p.File}, "skip": {"false"}})
		if rec.Code != http.StatusOK {
			t.Fatalf("keep it before looking: status %d, %q", rec.Code, rec.Body.String())
		}
		if !own(sub.s).waitLook(t.Context(), sess) {
			t.Fatal("looking did not end")
		}
		if got := sess.PageList()[0]; got.Skip || got.Blank || got.BlankLook {
			t.Errorf("a page kept by hand was looked at: %+v", got)
		}
	})
}

func TestPaperlessCountsWhatGoesOut(t *testing.T) {
	t.Run("save row", func(t *testing.T) {
		rig, folder := newSaveRig(t, nil)
		sess := rig.session(t, 4)
		own(rig.s).adopt(sess)
		skipPages(t, sess, 2, 4)
		rec := get(rig.h, "/scan/"+sess.ID+"/name?format=jpeg&title=X")
		if rec.Code != http.StatusOK || !strings.HasSuffix(rec.Body.String(), " X 1.jpg and 1 more") {
			t.Errorf("name for 2 of 4 pages: %d %q", rec.Code, rec.Body.String())
		}
		frag, err := rig.s.scanFragment(own(rig.s))
		if err != nil || !strings.Contains(frag, `data-out="2"`) {
			t.Errorf("the save row counts (%v):\n%s", err, frag)
		}
		rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save",
			url.Values{"title": {"X"}, "format": {"jpeg"}})
		if rec.Code != http.StatusOK || rec.Body.String() != `Saved "2026-11-14 X 1.jpg" and 1 more in ~/Nextcloud/Documents/Scans.` {
			t.Fatalf("save: %d %q", rec.Code, rec.Body.String())
		}
		ents, err := os.ReadDir(folder)
		if err != nil || len(ents) != 2 {
			t.Errorf("saved %d files (%v), want 2", len(ents), err)
		}
		if e := lastEvent(t, rig.s); e.Action != "scan.save" || !strings.Contains(e.Detail, "2 pages") {
			t.Errorf("logged %+v, want 2 pages", e)
		}
	})

	t.Run("send uploads and waits for what goes out", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFake(t)
			rig := newSendRig(t, f, "", "")
			sess := addPages(t, rig.scans, scannerURL, 4)
			skipPages(t, sess, 2, 4)
			if rec := rig.send(sess.ID, url.Values{"title": {"Brief"}}); rec.Code != http.StatusOK {
				t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
			}
			time.Sleep(time.Minute)
			synctest.Wait()
			docs := f.Documents()
			if len(docs) != 1 || docs[0].Pages != 2 {
				t.Fatalf("documents = %+v, want one of 2 pages", docs)
			}
			if !gone(t, rig.scans, sess.ID) {
				t.Error("Paperless filed the 2 pages sent, but the scan is kept")
			}
			ev := rig.sends(t)
			if want := "Brief · 2 pages · scan " + sess.ID; len(ev) != 1 || !ev[0].OK || ev[0].Detail != want {
				t.Errorf("events = %+v, want %q", ev, want)
			}
		})
	})

	t.Run("partial text counts what goes out", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFake(t)
			f.SplitNext(fakepaperless.Part{Pages: 1}, fakepaperless.Part{Pages: 1, Never: true})
			rig := newSendRig(t, f, "", "")
			sess := addPages(t, rig.scans, scannerURL, 5)
			skipPages(t, sess, 2, 3)
			if rec := rig.send(sess.ID, url.Values{"title": {"Stapel"}}); rec.Code != http.StatusOK {
				t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
			}
			time.Sleep(sendSettle + time.Minute)
			synctest.Wait()
			send, _ := sess.Send()
			if send.State != scan.Partial || send.Docs != 1 || send.Filed != 1 || send.Sent != 3 {
				t.Errorf("send = %+v, want a partial send of 1 document with 1 of 3 pages", send)
			}
			want := "Paperless made 1 document with 1 of the 3 pages you sent."
			if body := get(rig.h, "/scan").Body.String(); !strings.Contains(body, want) {
				t.Errorf("the scan tab lacks %q:\n%s", want, body)
			}
			frag, err := rig.s.scanFragment(own(rig.s))
			if err != nil || !strings.Contains(frag, `<div class="scanmsg need">`+want) {
				t.Errorf("the fragment lacks %q (%v):\n%s", want, err, frag)
			}
			ev := rig.sends(t)
			if len(ev) != 1 || ev[0].OK || !strings.Contains(ev[0].Detail, "Stapel · 3 pages · scan "+sess.ID) {
				t.Errorf("events = %+v, want 3 pages", ev)
			}
		})
	})
}

func TestAllLeftOut(t *testing.T) {
	const want = "Every page is left out. Keep one first."
	t.Run("save", func(t *testing.T) {
		rig, folder := newSaveRig(t, nil)
		sess := rig.session(t, 2)
		skipPages(t, sess, 1, 2)
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{"title": {"X"}, "format": {"pdf"}})
		if rec.Code != http.StatusBadRequest || rec.Body.String() != want || rec.Header().Get("X-Skra-Class") != "need" {
			t.Errorf("save: %d %q, class %q; want 400 %q need", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"), want)
		}
		if _, err := os.Stat(folder); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the save wrote to %s: %v", folder, err)
		}
		rec = get(rig.h, "/scan/"+sess.ID+"/name?format=pdf")
		if rec.Code != http.StatusBadRequest || rec.Body.String() != want {
			t.Errorf("name: %d %q, want 400 %q", rec.Code, rec.Body.String(), want)
		}
	})

	t.Run("send", func(t *testing.T) {
		f := newFake(t)
		rig := newSendRig(t, f, "", "")
		sess := addPages(t, rig.scans, scannerURL, 2)
		skipPages(t, sess, 1, 2)
		rec := rig.send(sess.ID, url.Values{"title": {"Brief"}})
		if rec.Code != http.StatusBadRequest || rec.Body.String() != want || rec.Header().Get("X-Skra-Class") != "need" {
			t.Errorf("send: %d %q, class %q; want 400 %q need", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"), want)
		}
		if docs := f.Documents(); len(docs) != 0 {
			t.Errorf("documents = %+v, want none", docs)
		}
	})

	t.Run("save waits for the blank look", func(t *testing.T) {
		rig, _ := newSaveRig(t, nil)
		sess := rig.session(t, 0)
		for range 2 {
			if _, err := sess.AddPageFor(bytes.NewReader(blankPageJPEG(t)), scan.Wants{Blank: true}); err != nil {
				t.Fatal(err)
			}
		}
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{"title": {"X"}, "format": {"pdf"}})
		if rec.Code != http.StatusBadRequest || rec.Body.String() != want {
			t.Errorf("save: %d %q, want 400 %q", rec.Code, rec.Body.String(), want)
		}
		for i, p := range sess.PageList() {
			if !p.Blank || !p.Skip {
				t.Errorf("page %d = %+v, want blank and left out", i+1, p)
			}
		}
	})

	t.Run("send waits for the blank look", func(t *testing.T) {
		f := newFake(t)
		rig := newSendRig(t, f, "", "")
		sess := addPages(t, rig.scans, scannerURL, 0)
		for range 2 {
			if _, err := sess.AddPageFor(bytes.NewReader(blankPageJPEG(t)), scan.Wants{Blank: true}); err != nil {
				t.Fatal(err)
			}
		}
		rec := rig.send(sess.ID, url.Values{"title": {"Brief"}})
		if rec.Code != http.StatusBadRequest || rec.Body.String() != want {
			t.Errorf("send: %d %q, want 400 %q", rec.Code, rec.Body.String(), want)
		}
		if docs := f.Documents(); len(docs) != 0 {
			t.Errorf("documents = %+v, want none", docs)
		}
	})
}
