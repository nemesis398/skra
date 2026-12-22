// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/scan"
)

// addWanted adds pictures to sess as pages of a scan that leaves blanks out,
// not looked at yet.
func addWanted(t *testing.T, sess *scan.Session, pictures ...[]byte) {
	t.Helper()
	for _, pic := range pictures {
		if _, err := sess.AddPageFor(bytes.NewReader(pic), scan.Wants{Blank: true}); err != nil {
			t.Fatal(err)
		}
	}
}

// wantQuestion checks that rec is a question with this text, and returns the
// key that confirms it.
func wantQuestion(t *testing.T, rec *httptest.ResponseRecorder, want string) string {
	t.Helper()
	key := rec.Header().Get("X-Skra-Question")
	if rec.Code != http.StatusConflict || rec.Body.String() != want || rec.Header().Get("X-Skra-Class") != "need" || key == "" {
		t.Fatalf("answer: %d %q, class %q, key %q; want 409 %q need and a key",
			rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"), key, want)
	}
	return key
}

const blankAsked = "Page 2 was found blank and would be left out."

func TestSaveAsksForAPageFoundBlankMeanwhile(t *testing.T) {
	rig, folder := newSaveRig(t, nil)
	sess := rig.session(t, 0)
	addWanted(t, sess, inkedPageJPEG(t), blankPageJPEG(t))
	form := url.Values{"title": {"X"}, "format": {"pdf"}}
	save := func() *httptest.ResponseRecorder {
		return postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", form)
	}
	const want = blankAsked + " Save it anyway?"
	key := wantQuestion(t, save(), want)
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Errorf("the question wrote to %s: %v", folder, err)
	}
	if _, err := rig.s.deps.Scans.Get(sess.ID); err != nil {
		t.Fatalf("the scan is gone: %v", err)
	}
	// The question stands until it is answered, as nothing else tells whoever
	// pressed the button.
	if again := wantQuestion(t, save(), want); again != key {
		t.Errorf("the same question has the keys %q and %q", key, again)
	}
	form.Set("sure", "yes")
	wantQuestion(t, save(), want)
	form.Set("sure_key", key)
	if rec := save(); rec.Code != http.StatusOK || rec.Body.String() != `Saved "2026-11-14 X.pdf" in ~/Nextcloud/Documents/Scans. 1 blank page was left out.` {
		t.Fatalf("confirmed save: %d %q", rec.Code, rec.Body.String())
	}
	if e := lastEvent(t, rig.s); e.Action != "scan.save" || !strings.Contains(e.Detail, "1 page ") {
		t.Errorf("logged %+v, want a save of 1 page", e)
	}

	t.Run("kept", func(t *testing.T) {
		sess := rig.session(t, 0)
		addWanted(t, sess, inkedPageJPEG(t), blankPageJPEG(t))
		form := url.Values{"title": {"Y"}, "format": {"jpeg"}}
		wantQuestion(t, postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", form), want)
		if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/2/skip", url.Values{"skip": {"false"}}); rec.Code != http.StatusOK {
			t.Fatalf("keep it: %d %q", rec.Code, rec.Body.String())
		}
		if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", form); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "and 1 more") {
			t.Errorf("save with the page kept: %d %q", rec.Code, rec.Body.String())
		}
	})

	t.Run("seen before the save", func(t *testing.T) {
		sess := rig.session(t, 0)
		addWanted(t, sess, inkedPageJPEG(t), blankPageJPEG(t))
		if !own(rig.s).waitLook(t.Context(), sess) {
			t.Fatal("looking did not end")
		}
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{"title": {"Z"}, "format": {"pdf"}})
		if rec.Code != http.StatusOK {
			t.Errorf("save after the strip said so: %d %q", rec.Code, rec.Body.String())
		}
	})

	t.Run("an automatic size asks nothing", func(t *testing.T) {
		sess := rig.session(t, 2)
		setTestPage(t, sess, 2, func(p *scan.Page) { p.Sheet = sheetWant })
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{"title": {"A"}, "format": {"pdf"}})
		if rec.Code != http.StatusOK {
			t.Errorf("save: %d %q", rec.Code, rec.Body.String())
		}
	})
}

// A yes is for the pages that were asked about: another page that has the
// number of one of them by then is asked about in turn.
func TestAYesIsForThePagesAsked(t *testing.T) {
	rig, _ := newSaveRig(t, nil)
	sess := rig.session(t, 0)
	addWanted(t, sess, inkedPageJPEG(t), blankPageJPEG(t))
	form := url.Values{"title": {"X"}, "format": {"pdf"}}
	save := func() *httptest.ResponseRecorder {
		return postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", form)
	}
	const want = blankAsked + " Save it anyway?"
	form.Set("sure_key", wantQuestion(t, save(), want))
	form.Set("sure", "yes")
	if err := sess.Drop(2); err != nil {
		t.Fatal(err)
	}
	addWanted(t, sess, blankPageJPEG(t))
	form.Set("sure_key", wantQuestion(t, save(), want))
	if rec := save(); rec.Code != http.StatusOK {
		t.Errorf("the second yes: %d %q", rec.Code, rec.Body.String())
	}
}

// A request that ends while it waits for the looks, as when the page is loaded
// again, leaves its question to the next one.
func TestAnAbandonedSaveLeavesItsQuestion(t *testing.T) {
	rig, _ := newSaveRig(t, nil)
	looking, goOn := make(chan struct{}, 8), make(chan struct{})
	rig.s.deps.Helpers = &fakeCodes{next: func(call int, _ string) ([]helper.Code, error) {
		looking <- struct{}{}
		<-goOn
		if call == 2 {
			return []helper.Code{{Text: separatorCode}}, nil
		}
		return nil, nil
	}}
	sess := rig.session(t, 3)
	form := url.Values{"title": {"X"}, "format": {"pdf"}}
	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-looking; cancel() }()
	req := httptest.NewRequest("POST", "/scan/"+sess.ID+"/save", strings.NewReader(form.Encode())).WithContext(ctx)
	req.Host = "127.0.0.1:7631"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Skra-Token", rig.s.token)
	rig.h.ServeHTTP(httptest.NewRecorder(), req)
	close(goOn)
	if !own(rig.s).waitLook(t.Context(), sess) {
		t.Fatal("looking did not end")
	}
	wantQuestion(t, postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", form),
		"Page 2 was read as a separator sheet and would be left out. Save it anyway?")
}

func TestSendAsksForAPageFoundBlankMeanwhile(t *testing.T) {
	f := newFake(t)
	f.NeverFile()
	rig := newSendRig(t, f, "", "")
	sess := addPages(t, rig.scans, scannerURL, 0)
	addWanted(t, sess, inkedPageJPEG(t), blankPageJPEG(t), blankPageJPEG(t))
	form := url.Values{"title": {"Brief"}}
	key := wantQuestion(t, rig.send(sess.ID, form), "Pages 2 and 3 were found blank and would be left out. Send it anyway?")
	if docs := f.Documents(); len(docs) != 0 {
		t.Fatalf("the question uploaded %d documents", len(docs))
	}
	if _, ok := sess.Send(); ok {
		t.Error("the question began a send")
	}
	form.Set("sure", "yes")
	form.Set("sure_key", key)
	if rec := rig.send(sess.ID, form); rec.Code != http.StatusOK {
		t.Fatalf("confirmed send: %d %q", rec.Code, rec.Body.String())
	}
	if docs := f.Documents(); len(docs) != 1 || docs[0].Pages != 1 {
		t.Errorf("documents = %+v, want one of 1 page", docs)
	}
}

// separatorOn answers a separator code for page n of a scan.
func separatorOn(n int) *fakeCodes {
	return &fakeCodes{next: func(call int, _ string) ([]helper.Code, error) {
		if call == n {
			return []helper.Code{{Text: separatorCode}}, nil
		}
		return nil, nil
	}}
}

// A page read as a separator sheet while the save waits goes out of the files,
// so the save asks. A send takes it along, so it does not.
func TestSaveAsksForASeparatorFoundMeanwhile(t *testing.T) {
	rig, _ := newSaveRig(t, nil)
	rig.s.deps.Helpers = separatorOn(2)
	sess := rig.session(t, 3)
	wantQuestion(t, postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{"title": {"X"}, "format": {"pdf"}}),
		"Page 2 was read as a separator sheet and would be left out. Save it anyway?")

	f := newFake(t)
	f.NeverFile()
	send := newSendRig(t, f, "", "")
	send.s.deps.Helpers = separatorOn(2)
	sess = addPages(t, send.scans, scannerURL, 3)
	if rec := send.send(sess.ID, url.Values{"title": {"Brief"}}); rec.Code != http.StatusOK {
		t.Errorf("send with a separator: %d %q", rec.Code, rec.Body.String())
	}
}

func TestSeparatorShows(t *testing.T) {
	rig, folder := newSaveRig(t, nil)
	sess := rig.session(t, 3)
	setTestPage(t, sess, 2, func(p *scan.Page) { p.Separator = true })
	own(rig.s).adopt(sess)
	fragment := func() string {
		t.Helper()
		frag, err := rig.s.scanFragment(own(rig.s))
		if err != nil {
			t.Fatal(err)
		}
		return frag
	}
	skip := func(v string) {
		t.Helper()
		if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/2/skip", url.Values{"skip": {v}}); rec.Code != http.StatusOK {
			t.Fatalf("skip=%s: %d %q", v, rec.Code, rec.Body.String())
		}
	}
	marked := []string{">separator, not saved</div>", `data-left-out="true"`, `data-skip="false">keep it</button>`, `data-out="2"`, `data-send="3"`, `data-docs="2"`}
	check := func(want bool, texts ...string) {
		t.Helper()
		frag := fragment()
		for _, text := range texts {
			if strings.Contains(frag, text) != want {
				t.Errorf("the strip has %q: %t, want %t:\n%s", text, !want, want, frag)
			}
		}
	}
	check(true, marked...)

	skip("false")
	check(false, marked[:3]...)
	check(true, `data-out="3"`, `data-docs="1"`)
	// A new edit reads the codes again and does not undo what the person said.
	setTestPage(t, sess, 2, func(p *scan.Page) { p.MirrorX = true })
	setTestPage(t, sess, 2, func(p *scan.Page) { p.Separator = true })
	check(true, `data-out="3"`)

	// Left out and taken back, it is the separator it was.
	skip("true")
	check(true, `data-out="2"`, `data-send="2"`, `data-docs="1"`, ">left out</div>")
	skip("false")
	check(true, marked...)

	for i, one := range []string{"", "true"} {
		s := rig.session(t, 3)
		setTestPage(t, s, 2, func(p *scan.Page) { p.Separator = true })
		rec := postTo(rig.s, rig.h, "/scan/"+s.ID+"/save", url.Values{"title": {"X"}, "format": {"pdf"}, "one": {one}})
		want := []string{`Saved "2026-11-14 X 1.pdf" and 1 more in ~/Nextcloud/Documents/Scans. 1 separator sheet was left out.`,
			`Saved "2026-11-14 X.pdf" in ~/Nextcloud/Documents/Scans. 1 separator sheet was left out.`}[i]
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Errorf("save with one=%q: %d %q, want %q", one, rec.Code, rec.Body.String(), want)
		}
		if e := lastEvent(t, rig.s); e.Action != "scan.save" || !strings.HasPrefix(e.Detail, "PDF, 2 pages ") {
			t.Errorf("logged %+v, want 2 pages", e)
		}
	}
	data, err := os.ReadFile(filepath.Join(folder, "2026-11-14 X.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(data, []byte("/Type /Page ")); n != 2 {
		t.Errorf("the one file has %d pages, want 2", n)
	}
}

// A scan of nothing but separator sheets is saved whole, so no page of it says
// that it is not.
func TestOnlySeparatorsAreNotMarked(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := rig.session(t, 1)
	setTestPage(t, sess, 1, func(p *scan.Page) { p.Separator = true })
	own(rig.s).adopt(sess)
	frag, err := rig.s.scanFragment(own(rig.s))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(frag, "not saved") || !strings.Contains(frag, `data-out="1"`) {
		t.Errorf("the strip of one separator:\n%s", frag)
	}
}

// Paperless drops a separator sheet whatever was said of it here, so a send
// of one that is kept asks.
func TestSendAsksForAKeptSeparator(t *testing.T) {
	f := newFake(t)
	rig := newSendRig(t, f, "", "")
	sess := addPages(t, rig.scans, scannerURL, 3)
	setTestPage(t, sess, 2, func(p *scan.Page) { p.Separator, p.KeepSeparator = true, true })
	wantQuestion(t, rig.send(sess.ID, url.Values{"title": {"Brief"}}),
		"You kept page 2, but it has the code of a separator sheet. Paperless splits there and drops such a page. Send it anyway?")
}

// A yes confirms the questions it was shown with, and no others.
func TestSureConfirmsOnlyWhatWasShown(t *testing.T) {
	f := newFake(t)
	f.NeverFile()
	rig := newSendRig(t, f, "", "")
	sess := addPages(t, rig.scans, scannerURL, 2)
	black := func(p *scan.Page) {
		p.Boxes = []scan.Quad{{{X: 0.2, Y: 0.2}, {X: 0.4, Y: 0.2}, {X: 0.4, Y: 0.4}, {X: 0.2, Y: 0.4}}}
	}
	setTestPage(t, sess, 1, black)
	const tail = " blacked out areas. What is under them will be missing in Paperless. Send it anyway?"
	form := url.Values{"title": {"Brief"}}
	key := wantQuestion(t, rig.send(sess.ID, form), "Page 1 has"+tail)
	form.Set("sure", "yes")
	wantQuestion(t, rig.send(sess.ID, form), "Page 1 has"+tail)

	setTestPage(t, sess, 2, black) // another tab, while the question is open
	form.Set("sure_key", key)
	next := wantQuestion(t, rig.send(sess.ID, form), "Pages 1 and 2 have"+tail)
	if next == key {
		t.Error("another question has the same key")
	}
	if docs := f.Documents(); len(docs) != 0 {
		t.Fatalf("a question uploaded %d documents", len(docs))
	}
	form.Set("sure_key", next)
	if rec := rig.send(sess.ID, form); rec.Code != http.StatusOK {
		t.Fatalf("confirmed send: %d %q", rec.Code, rec.Body.String())
	}
}

// A send says nothing of a separator sheet the strip marks, and so a save after
// a send that was called off has nothing to ask either.
func TestACanceledSendLeavesNoQuestion(t *testing.T) {
	f := newFake(t)
	rig := newSendRig(t, f, "", "")
	sess := addPages(t, rig.scans, scannerURL, 3)
	setTestPage(t, sess, 1, func(p *scan.Page) {
		p.Boxes = []scan.Quad{{{X: 0.1, Y: 0.1}, {X: 0.4, Y: 0.1}, {X: 0.4, Y: 0.2}, {X: 0.1, Y: 0.2}}}
	})
	setTestPage(t, sess, 2, func(p *scan.Page) { p.Separator = true })
	wantQuestion(t, rig.send(sess.ID, url.Values{"title": {"Brief"}}),
		"Page 1 has blacked out areas. What is under them will be missing in Paperless. Send it anyway?")
	if qs := own(rig.s).lostQuestions(sess, false); len(qs) != 0 {
		t.Errorf("a save after it asks %q", qs)
	}
}
