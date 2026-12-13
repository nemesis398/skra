// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nemesis398/skra/internal/config"
	"github.com/nemesis398/skra/internal/escl"
	"github.com/nemesis398/skra/internal/paperless"
	"github.com/nemesis398/skra/internal/paperless/fakepaperless"
	"github.com/nemesis398/skra/internal/scan"
	"github.com/nemesis398/skra/internal/store"
)

const scannerURL = "http://scanner.invalid/eSCL"

// sendRig is a server whose Paperless is the fake, and the scans it keeps.
type sendRig struct {
	s         *Server
	h         http.Handler
	f         *fakepaperless.Fake
	scans     *scan.Store
	db        *store.Store
	tokenFile string
}

// newFake is a fake Paperless that closes with the test.
func newFake(t *testing.T) *fakepaperless.Fake {
	f := fakepaperless.New()
	t.Cleanup(f.Close)
	return f
}

// newSendRig builds a server on the state directory dir (a new one when
// empty) that sends to f, or to base instead of f's address when set.
func newSendRig(t *testing.T, f *fakepaperless.Fake, dir, base string) *sendRig {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	if base == "" {
		base = f.URL()
	}
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(f.Token()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	scans, err := scan.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Listen: "127.0.0.1:7631", User: "mika",
		Paperless: &config.Paperless{URL: base, TokenFile: tokenFile}}
	s := New(cfg, Deps{CUPS: &fakeCUPS{}, Store: db, Scans: scans,
		Paperless: paperless.New(base, tokenFile, f.Client())}, NewToken())
	rig := &sendRig{s: s, h: s.Handler(), f: f, scans: scans, db: db, tokenFile: tokenFile}
	t.Cleanup(rig.stop)
	return rig
}

// stop ends the server's waits and closes its database, as a process that
// exits does. It may be called twice.
func (rig *sendRig) stop() {
	rig.s.waitStop()
	rig.s.waits.Wait()
	rig.db.Close()
}

func (rig *sendRig) send(id string, form url.Values) *httptest.ResponseRecorder {
	return postTo(rig.s, rig.h, "/scan/"+id+"/send", form)
}

// sends are the scan.send events, newest first.
func (rig *sendRig) sends(t *testing.T) []store.Event {
	t.Helper()
	all, err := rig.db.Recent(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.Event
	for _, e := range all {
		if e.Action == "scan.send" {
			out = append(out, e)
		}
	}
	return out
}

// testListener is a listener on 127.0.0.1 that never accepts, so Serve runs
// its idle clock inside a synctest bubble.
type testListener struct {
	done chan struct{}
	once sync.Once
}

func (l *testListener) Accept() (net.Conn, error) { <-l.done; return nil, net.ErrClosed }
func (l *testListener) Close() error              { l.once.Do(func() { close(l.done) }); return nil }
func (l *testListener) Addr() net.Addr            { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 7631} }

// serve runs Serve with idle and returns the channel its end comes on.
func (rig *sendRig) serve(t *testing.T, idle time.Duration) (chan error, *testListener) {
	ln := &testListener{done: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- rig.s.Serve(ln, idle) }()
	t.Cleanup(func() { ln.Close() })
	synctest.Wait()
	return done, ln
}

func ended(done chan error) bool {
	select {
	case err := <-done:
		done <- err
		return true
	default:
		return false
	}
}

func gone(t *testing.T, st *scan.Store, id string) bool {
	t.Helper()
	_, err := st.Get(id)
	return errors.Is(err, os.ErrNotExist)
}

func stateOf(sess *scan.Session) scan.SendState {
	send, _ := sess.Send()
	return send.State
}

func sentence(k paperless.Kind) string { return (&paperless.Error{Kind: k}).Error() }

func TestSendFilesAndDeletes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		f.FileAfter(10 * time.Second)
		typ, corr := f.AddDocumentType("Bescheid"), f.AddCorrespondent("IKK classic")
		rig := newSendRig(t, f, "", "")
		sess := addPages(t, rig.scans, scannerURL, 2)
		rec := rig.send(sess.ID, url.Values{"title": {"Beitragsbescheid"},
			"document_type": {strconv.Itoa(typ)}, "correspondent": {strconv.Itoa(corr)}})
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Sent to Paperless") {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		docs := f.Documents()
		if len(docs) != 1 || docs[0].Title != "Beitragsbescheid" || docs[0].DocumentType != typ || docs[0].Correspondent != corr {
			t.Fatalf("documents = %+v", docs)
		}
		if !gone(t, rig.scans, sess.ID) {
			t.Error("the filed scan is still kept")
		}
		ev := rig.sends(t)
		want := "Beitragsbescheid · 2 pages · scan " + sess.ID
		if len(ev) != 1 || !ev[0].OK || ev[0].Target != "Paperless #"+strconv.Itoa(docs[0].ID) || ev[0].Detail != want {
			t.Errorf("events = %+v", ev)
		}
		frag, err := rig.s.scanFragment()
		if err != nil || !strings.Contains(frag, "In Paperless: Beitragsbescheid") {
			t.Errorf("scan fragment (%v):\n%s", err, frag)
		}
	})
}

func TestSendCreatesANewCorrespondent(t *testing.T) {
	for _, tc := range []struct {
		name, typed, want string
		count             int
	}{
		{name: "existing", typed: "  ikk classic ", want: "IKK classic", count: 1},
		{name: "new", typed: "Neu GmbH", want: "Neu GmbH", count: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFake(t)
				f.AddCorrespondent("IKK classic")
				rig := newSendRig(t, f, "", "")
				sess := addPages(t, rig.scans, scannerURL, 1)
				if rec := rig.send(sess.ID, url.Values{"title": {"Brief"}, "correspondent_new": {tc.typed}}); rec.Code != http.StatusOK {
					t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
				}
				time.Sleep(time.Minute)
				synctest.Wait()
				corrs := f.Correspondents()
				if len(corrs) != tc.count {
					t.Fatalf("correspondents = %+v, want %d", corrs, tc.count)
				}
				docs := f.Documents()
				if len(docs) != 1 {
					t.Fatalf("documents = %+v", docs)
				}
				for _, c := range corrs {
					if c.Name == tc.want && docs[0].Correspondent != c.ID {
						t.Errorf("the document has correspondent %d, want %d (%s)", docs[0].Correspondent, c.ID, c.Name)
					}
				}
			})
		})
	}
}

func TestSendTwiceUploadsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		f.NeverFile()
		rig := newSendRig(t, f, "", "")
		sess := addPages(t, rig.scans, scannerURL, 2)
		recs := make([]*httptest.ResponseRecorder, 2)
		var wg sync.WaitGroup
		for i := range recs {
			wg.Go(func() { recs[i] = rig.send(sess.ID, url.Values{"title": {"Brief"}}) })
		}
		wg.Wait()
		codes := []int{recs[0].Code, recs[1].Code}
		other := recs[1]
		if codes[1] == http.StatusOK {
			other = recs[0]
		}
		if !(codes[0] == http.StatusOK) != (codes[1] == http.StatusOK) || other.Code != http.StatusConflict {
			t.Fatalf("codes = %v", codes)
		}
		if body := other.Body.String(); body != scan.ErrSending.Error() {
			t.Errorf("the second answer is %q", body)
		}
		if docs := f.Documents(); len(docs) != 1 {
			t.Errorf("documents = %+v", docs)
		}
	})
}

// jobScanner is a scanner with a feeder in gray at 100 dpi that counts the
// jobs it is given and has no paper.
type jobScanner struct {
	mu   sync.Mutex
	jobs int
}

func (*jobScanner) Capabilities(context.Context) (escl.Caps, error) {
	return escl.Caps{Sources: []escl.Source{{Name: "Feeder"}}, Colors: []string{"Grayscale8"}, Resolutions: []int{100}}, nil
}
func (*jobScanner) Status(context.Context) (escl.Status, error) { return escl.Status{}, nil }
func (c *jobScanner) Start(context.Context, escl.Settings) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.jobs++
	return "1", nil
}
func (*jobScanner) NextPage(context.Context, string) (io.ReadCloser, error) { return nil, io.EOF }
func (*jobScanner) Cancel(context.Context, string) error                    { return nil }

func (c *jobScanner) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.jobs
}

func TestWaitingScanIsLocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		f.NeverFile()
		rig := newSendRig(t, f, "", "")
		sc := &jobScanner{}
		rig.s.deps.Scanners = func(context.Context) ([]escl.Scanner, bool) {
			return []escl.Scanner{{Name: fakeScannerName, URL: scannerURL, Declared: true}}, false
		}
		rig.s.deps.Scanner = func(string) (ScannerClient, error) { return sc, nil }
		sess := addPages(t, rig.scans, scannerURL, 2)
		if rec := rig.send(sess.ID, url.Values{"title": {"Brief"}}); rec.Code != http.StatusOK {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		for _, tc := range []struct {
			name, path string
			form       url.Values
			want       string // the answer, when it must be this one
		}{
			{"rotate", "/scan/" + sess.ID + "/page/1/rotate", url.Values{"by": {"90"}}, ""},
			{"drop", "/scan/" + sess.ID + "/page/1/drop", nil, ""},
			{"save", "/scan/" + sess.ID + "/save", url.Values{"format": {"pdf"}}, ""},
			{"discard", "/scan/" + sess.ID + "/discard", nil, ""},
			{"send", "/scan/" + sess.ID + "/send", url.Values{"title": {"Brief"}}, ""},
			{"scan more", "/scan/start", url.Values{"session": {sess.ID}, "scanner": {scannerURL},
				"source": {"Feeder"}, "duplex": {"false"}, "color": {"Grayscale8"}, "resolution": {"100"},
				"size": {"A4"}}, scan.ErrSending.Error()},
		} {
			// No t.Run: a synctest bubble allows none.
			rec := postTo(rig.s, rig.h, tc.path, tc.form)
			if rec.Code != http.StatusConflict || (tc.want != "" && rec.Body.String() != tc.want) {
				t.Errorf("%s: %d %q, want 409", tc.name, rec.Code, rec.Body.String())
			}
		}
		synctest.Wait()
		if n := sc.count(); n != 0 {
			t.Errorf("the scanner got %d jobs while the scan waits for Paperless", n)
		}
		body := get(rig.h, "/scan").Body.String()
		if !strings.Contains(body, "waiting for Paperless") || strings.Contains(body, `data-scan="discard" data-session="`+sess.ID+`"`) {
			t.Errorf("the kept list does not show the scan as waiting:\n%s", body)
		}
		if gone(t, rig.scans, sess.ID) || len(sess.PageList()) != 2 {
			t.Error("the waiting scan changed")
		}
	})
}

func TestInDoubtWaitsAndNeverResends(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		f.FileAfter(time.Minute)
		f.DropAfterBody()
		rig := newSendRig(t, f, "", "")
		sess := addPages(t, rig.scans, scannerURL, 1)
		rec := rig.send(sess.ID, url.Values{"title": {"Brief"}})
		if rec.Code != http.StatusAccepted || rec.Body.String() != sentence(paperless.InDoubt) {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if !gone(t, rig.scans, sess.ID) {
			t.Error("the filed scan is still kept")
		}
		if docs := f.Documents(); len(docs) != 1 {
			t.Errorf("documents = %+v", docs)
		}
	})
}

func TestCleanRefusalKeepsTheScan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		base   string
		setup  func(f *fakepaperless.Fake)
		status int
		want   string
	}{
		{name: "unreachable", base: "https://127.0.0.1:9", setup: func(*fakepaperless.Fake) {},
			status: http.StatusBadGateway, want: sentence(paperless.Unreachable)},
		{name: "token refused", setup: (*fakepaperless.Fake).RefuseToken,
			status: http.StatusBadGateway, want: sentence(paperless.TokenRefused)},
		{name: "refused", setup: func(f *fakepaperless.Fake) { f.Answer400(`{"document":["File type text/plain not supported"]}`) },
			status: http.StatusBadGateway, want: "Paperless refused it and says: document: File type text/plain not supported."},
		{name: "too big", setup: (*fakepaperless.Fake).TooBig,
			status: http.StatusRequestEntityTooLarge, want: sentence(paperless.TooBig)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			tc.setup(f)
			rig := newSendRig(t, f, "", tc.base)
			sess := addPages(t, rig.scans, scannerURL, 2)
			rec := rig.send(sess.ID, url.Values{"title": {"Brief"}})
			if rec.Code != tc.status || rec.Body.String() != tc.want {
				t.Fatalf("send: %d %q, want %d %q", rec.Code, rec.Body.String(), tc.status, tc.want)
			}
			if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/rotate", url.Values{"by": {"90"}}); rec.Code != http.StatusOK {
				t.Errorf("rotate after the refusal: %d %q", rec.Code, rec.Body.String())
			}
			if ev := rig.sends(t); len(ev) != 1 || ev[0].OK || !strings.Contains(ev[0].Detail, tc.want) {
				t.Errorf("events = %+v", ev)
			}
			if docs := f.Documents(); len(docs) != 0 {
				t.Errorf("documents = %+v", docs)
			}
		})
	}
}

func TestBadFieldEmptiesTheField(t *testing.T) {
	f := newFake(t)
	rig := newSendRig(t, f, "", "")
	if body := get(rig.h, "/scan/paperless").Body.String(); !strings.Contains(body, "let Paperless decide") {
		t.Fatalf("fragment:\n%s", body)
	}
	f.AddDocumentType("Rechnung")
	if body := get(rig.h, "/scan/paperless").Body.String(); strings.Contains(body, "Rechnung") {
		t.Fatalf("the lists were fetched again within 5 minutes:\n%s", body)
	}
	sess := addPages(t, rig.scans, scannerURL, 1)
	rec := rig.send(sess.ID, url.Values{"title": {"Brief"}, "document_type": {"999999"}})
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "no longer exists in Paperless") {
		t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
	}
	if body := get(rig.h, "/scan/paperless").Body.String(); !strings.Contains(body, ">Rechnung</option>") {
		t.Errorf("the lists were not fetched again after the bad field:\n%s", body)
	}
}

func TestWaitHoldsIdleUntilTheCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		f.NeverFile()
		rig := newSendRig(t, f, "", "")
		done, _ := rig.serve(t, 5*time.Minute)
		sess := addPages(t, rig.scans, scannerURL, 2)
		if rec := rig.send(sess.ID, url.Values{"title": {"Brief"}}); rec.Code != http.StatusOK {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if ended(done) {
			t.Fatal("the server exited at 10 minutes while a send waits")
		}
		time.Sleep(sendWaitCap - 10*time.Minute + time.Second)
		synctest.Wait()
		if stateOf(sess) != scan.Overdue {
			t.Errorf("state after the cap = %q", stateOf(sess))
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if !ended(done) {
			t.Error("the server did not exit 5 minutes after the wait ended")
		}
		body := get(rig.h, "/scan").Body.String()
		if !strings.Contains(body, "Paperless took the file at") || !strings.Contains(body, `data-scan="discard" data-session="`+sess.ID+`"`) {
			t.Errorf("the kept list lacks the overdue scan:\n%s", body)
		}
	})
}

func TestTokenRefusedDuringWaitStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		f.NeverFile()
		rig := newSendRig(t, f, "", "")
		sess := addPages(t, rig.scans, scannerURL, 1)
		if rec := rig.send(sess.ID, url.Values{"title": {"Brief"}}); rec.Code != http.StatusOK {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		f.RefuseToken()
		time.Sleep(time.Minute)
		synctest.Wait()
		if stateOf(sess) != scan.Overdue {
			t.Errorf("state = %q, want overdue", stateOf(sess))
		}
		if ev := rig.sends(t); len(ev) != 1 || ev[0].OK || !strings.Contains(ev[0].Detail, sentence(paperless.TokenRefused)) {
			t.Errorf("events = %+v", ev)
		}
	})
}

// A send pressed as the wait before it goes overdue gets a wait of its own.
func TestSendAgainAsTheWaitGoesOverdue(t *testing.T) {
	t.Cleanup(func() { waitEnding = nil })
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		f.NeverFile()
		rig := newSendRig(t, f, "", "")
		sess := addPages(t, rig.scans, scannerURL, 2)
		again := make(chan *httptest.ResponseRecorder, 1)
		var once sync.Once
		waitEnding = func() {
			once.Do(func() {
				f.ResumeFiling()
				again <- rig.send(sess.ID, url.Values{"title": {"Brief"}})
			})
		}
		if rec := rig.send(sess.ID, url.Values{"title": {"Brief"}}); rec.Code != http.StatusOK {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(sendWaitCap + time.Second)
		synctest.Wait()
		select {
		case rec := <-again:
			if rec.Code != http.StatusOK {
				t.Fatalf("send again: %d %q", rec.Code, rec.Body.String())
			}
		default:
			t.Fatal("the first wait did not go overdue")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if !gone(t, rig.scans, sess.ID) {
			t.Error("the scan sent again is still kept after Paperless filed it")
		}
		if ev := rig.sends(t); len(ev) != 2 || !ev[0].OK || ev[1].OK {
			t.Errorf("events = %+v", ev)
		}
	})
}

// lostCorrespondent is a Paperless whose answer to a new correspondent is
// lost on its way back.
type lostCorrespondent struct{ Paperless }

func (lostCorrespondent) CreateCorrespondent(context.Context, string) (paperless.Item, error) {
	return paperless.Item{}, &paperless.Error{Kind: paperless.InDoubt}
}

func TestLostCorrespondentSendsNothing(t *testing.T) {
	f := newFake(t)
	rig := newSendRig(t, f, "", "")
	rig.s.deps.Paperless = lostCorrespondent{rig.s.deps.Paperless}
	sess := addPages(t, rig.scans, scannerURL, 1)
	want := "Paperless may not have made the correspondent: send again, and skrá looks the name up first."
	rec := rig.send(sess.ID, url.Values{"title": {"Brief"}, "correspondent_new": {"Neu GmbH"}})
	if rec.Code != http.StatusBadGateway || rec.Body.String() != want {
		t.Fatalf("send: %d %q, want 502 %q", rec.Code, rec.Body.String(), want)
	}
	if ev := rig.sends(t); len(ev) != 1 || ev[0].OK || !strings.HasSuffix(ev[0].Detail, ": "+want) {
		t.Errorf("events = %+v", ev)
	}
	if docs := f.Documents(); len(docs) != 0 {
		t.Errorf("documents = %+v", docs)
	}
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/rotate", url.Values{"by": {"90"}}); rec.Code != http.StatusOK {
		t.Errorf("rotate after the lost answer: %d %q", rec.Code, rec.Body.String())
	}
}

func TestTwoScansWaitAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		f.FileAfter(3 * time.Minute)
		rig := newSendRig(t, f, "", "")
		done, _ := rig.serve(t, time.Minute)
		a, b := addPages(t, rig.scans, scannerURL, 1), addPages(t, rig.scans, scannerURL, 2)
		if rec := rig.send(a.ID, url.Values{"title": {"A"}}); rec.Code != http.StatusOK {
			t.Fatalf("send a: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(2 * time.Minute)
		if rec := rig.send(b.ID, url.Values{"title": {"B"}}); rec.Code != http.StatusOK {
			t.Fatalf("send b: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(2*time.Minute + 30*time.Second) // 4:30
		synctest.Wait()
		if !gone(t, rig.scans, a.ID) || gone(t, rig.scans, b.ID) || ended(done) {
			t.Fatalf("at 4:30: a gone %t, b gone %t, exited %t", gone(t, rig.scans, a.ID), gone(t, rig.scans, b.ID), ended(done))
		}
		time.Sleep(4 * time.Minute) // 8:30
		synctest.Wait()
		if !gone(t, rig.scans, b.ID) || !ended(done) {
			t.Errorf("at 8:30: b gone %t, exited %t", gone(t, rig.scans, b.ID), ended(done))
		}
		if docs := f.Documents(); len(docs) != 2 {
			t.Errorf("documents = %+v", docs)
		}
	})
}

func TestWaitResumesAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		f.NeverFile()
		dir := t.TempDir()
		first := newSendRig(t, f, dir, "")
		sess := addPages(t, first.scans, scannerURL, 2)
		if rec := first.send(sess.ID, url.Values{"title": {"Brief"}}); rec.Code != http.StatusOK {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(time.Minute)
		first.stop()
		if gone(t, first.scans, sess.ID) {
			t.Fatal("the scan went before it was filed")
		}

		second := newSendRig(t, f, dir, "")
		f.ResumeFiling()
		done, ln := second.serve(t, 0)
		time.Sleep(time.Minute)
		synctest.Wait()
		if !gone(t, second.scans, sess.ID) {
			t.Error("the new server did not delete the filed scan")
		}
		if docs := f.Documents(); len(docs) != 1 {
			t.Errorf("documents = %+v", docs)
		}
		ln.Close()
		<-done
	})
}

// stuckPaperless answers nothing until the request's context ends.
type stuckPaperless struct{}

func (stuckPaperless) Account(ctx context.Context) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}
func (stuckPaperless) DocumentTypes(ctx context.Context) ([]paperless.Item, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (stuckPaperless) Correspondents(ctx context.Context) ([]paperless.Item, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (stuckPaperless) CreateCorrespondent(ctx context.Context, _ string) (paperless.Item, error) {
	<-ctx.Done()
	return paperless.Item{}, ctx.Err()
}
func (stuckPaperless) Upload(ctx context.Context, _ paperless.Upload, _ io.Reader, _ int64) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}
func (stuckPaperless) FindByFileName(ctx context.Context, _ string) ([]paperless.Document, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (stuckPaperless) DocumentURL(int) string { return "" }

func TestScanTabDoesNotWaitOnPaperless(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	scans, err := scan.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	addPages(t, scans, scannerURL, 1)
	cfg := config.Config{Listen: "127.0.0.1:7631", User: "mika",
		Paperless: &config.Paperless{URL: "https://paperless.invalid", TokenFile: "/nonexistent"}}
	s := New(cfg, Deps{CUPS: &fakeCUPS{}, Store: db, Scans: scans, Paperless: stuckPaperless{}}, NewToken())
	start := time.Now()
	rec := get(s.Handler(), "/scan")
	if d := time.Since(start); rec.Code != http.StatusOK || d > 50*time.Millisecond {
		t.Errorf("GET /scan: %d after %v", rec.Code, d)
	}
}

func TestNoPaperlessNoChange(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := rig.session(t, 2)
	if rec := get(rig.h, "/scan/paperless"); rec.Code != http.StatusNotFound {
		t.Errorf("GET /scan/paperless: %d", rec.Code)
	}
	if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/send", url.Values{"title": {"Brief"}}); rec.Code != http.StatusNotFound {
		t.Errorf("POST send: %d %q", rec.Code, rec.Body.String())
	}
	if body := get(rig.h, "/scan").Body.String(); strings.Contains(strings.ToLower(body), "paperless") {
		t.Errorf("the scan tab speaks of Paperless:\n%s", body)
	}
}

func TestTitleCutAndDefault(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		rig := newSendRig(t, f, "", "")
		want := []string{"Scan " + time.Now().Format("2006-01-02 15:04"), strings.Repeat("ä", 128)}
		for _, title := range []string{"   ", strings.Repeat("ä", 300)} {
			sess := addPages(t, rig.scans, scannerURL, 1)
			if rec := rig.send(sess.ID, url.Values{"title": {title}}); rec.Code != http.StatusOK {
				t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
			}
		}
		docs := f.Documents()
		if len(docs) != 2 || docs[0].Title != want[0] || docs[1].Title != want[1] {
			t.Errorf("titles = %+v, want %q", docs, want)
		}
	})
}

// lockedBuffer is a log output that a test may read while the log writes.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestTokenNeverLeaves(t *testing.T) {
	var logged lockedBuffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		rig := newSendRig(t, f, "", "")
		wrong := "0123456789abcdef0123456789abcdef01234567"
		if err := os.WriteFile(rig.tokenFile, []byte(wrong), 0o600); err != nil {
			t.Fatal(err)
		}
		sess := addPages(t, rig.scans, scannerURL, 1)
		var bodies []string
		rec := rig.send(sess.ID, url.Values{"title": {"Brief"}})
		bodies = append(bodies, rec.Body.String()+rec.Header().Get("X-Skra-Class"))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("send with the wrong token: %d %q", rec.Code, rec.Body.String())
		}
		if err := os.WriteFile(rig.tokenFile, []byte(f.Token()), 0o600); err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, get(rig.h, "/scan/paperless").Body.String())
		rec = rig.send(sess.ID, url.Values{"title": {"Brief"}})
		bodies = append(bodies, rec.Body.String())
		if rec.Code != http.StatusOK {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		bodies = append(bodies, get(rig.h, "/scan").Body.String())
		all, err := rig.db.Recent(context.Background(), 100)
		if err != nil {
			t.Fatal(err)
		}
		var events []string
		for _, e := range all {
			events = append(events, e.Target+" "+e.Detail)
		}
		for _, secret := range []string{f.Token(), wrong} {
			for what, text := range map[string]string{"events": strings.Join(events, "\n"),
				"log": logged.String(), "answers": strings.Join(bodies, "\n")} {
				if strings.Contains(text, secret) {
					t.Errorf("the %s hold a token", what)
				}
			}
		}
		if len(events) == 0 {
			t.Error("no events were recorded")
		}
	})
}

// The Scan tab has a slot of its own for the sends Paperless filed, and the
// scan fragment brings the line of a filed send, linked to its document.
func TestFiledLineShowsInTheScanTab(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		rig := newSendRig(t, f, "", "")
		if body := get(rig.h, "/scan").Body.String(); !strings.Contains(body, `id="scan-filed"`) {
			t.Errorf("the scan tab has no slot for the filed sends:\n%s", body)
		}
		sess := addPages(t, rig.scans, scannerURL, 1)
		if rec := rig.send(sess.ID, url.Values{"title": {"Brief"}}); rec.Code != http.StatusOK {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		docs := f.Documents()
		if len(docs) != 1 {
			t.Fatalf("documents = %+v", docs)
		}
		frag, err := rig.s.scanFragment()
		want := `<div class="filed">In Paperless: Brief · <a href="` + f.URL() + "/documents/" + strconv.Itoa(docs[0].ID) + `/details">open</a></div>`
		if err != nil || !strings.Contains(frag, want) {
			t.Errorf("scan fragment (%v) lacks %s:\n%s", err, want, frag)
		}
	})
	t.Run("no paperless", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		if body := get(rig.h, "/scan").Body.String(); strings.Contains(body, "scan-filed") {
			t.Errorf("the scan tab without Paperless has the slot:\n%s", body)
		}
	})
}

// A send left waiting when paperless was taken out of the config has no wait
// to run, so the start marks it overdue, and the scan can be saved.
func TestNoPaperlessFreesAWaitingScan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		accept bool
	}{
		{name: "sending"},
		{name: "accepted", accept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, _ := newSaveRig(t, nil)
			sess := rig.session(t, 2)
			if _, err := sess.BeginSend("Brief", 0, 0, saveDay); err != nil {
				t.Fatal(err)
			}
			if tc.accept {
				if err := sess.Accept("task"); err != nil {
					t.Fatal(err)
				}
			}
			ln := &testListener{done: make(chan struct{})}
			done := make(chan error, 1)
			go func() { done <- rig.s.Serve(ln, 0) }()
			ln.Close()
			<-done
			if stateOf(sess) != scan.Overdue {
				t.Errorf("state after start = %q, want overdue", stateOf(sess))
			}
			if body := get(rig.h, "/scan").Body.String(); !strings.Contains(body, "Paperless took the file at") {
				t.Errorf("the kept list lacks the overdue note:\n%s", body)
			}
			rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/save", url.Values{"title": {"X"}, "format": {"pdf"}})
			if rec.Code != http.StatusOK {
				t.Errorf("save: %d %q", rec.Code, rec.Body.String())
			}
		})
	}
}

// splitFixture is a send of five pages to a Paperless that splits the next
// upload into parts, and the rig and the scan it works on.
func splitFixture(t *testing.T, parts ...fakepaperless.Part) (*fakepaperless.Fake, *sendRig, *scan.Session) {
	t.Helper()
	f := newFake(t)
	f.SplitNext(parts...)
	rig := newSendRig(t, f, "", "")
	sess := addPages(t, rig.scans, scannerURL, 5)
	if rec := rig.send(sess.ID, url.Values{"title": {"Stapel"}}); rec.Code != http.StatusOK {
		t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
	}
	return f, rig, sess
}

const partialOne = "Paperless made 1 document with 2 of the 5 pages you sent. Separator sheets do not count. " +
	"Check them in Paperless, then discard this scan: sending it again would file them twice."

// A stack that Paperless split into documents that hold all the pages is
// filed: the scan goes, and one line names the documents.
func TestSplitStackCompleteIsFiled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, rig, sess := splitFixture(t, fakepaperless.Part{Pages: 2}, fakepaperless.Part{Pages: 3})
		time.Sleep(time.Minute)
		synctest.Wait()
		if !gone(t, rig.scans, sess.ID) {
			t.Error("the scan is still kept after Paperless filed all its pages")
		}
		docs := f.Documents()
		if len(docs) != 2 {
			t.Fatalf("documents = %+v", docs)
		}
		frag, err := rig.s.scanFragment()
		want := `<div class="filed">In Paperless: Stapel, 2 documents · <a href="` + f.URL() + "/documents/" + strconv.Itoa(docs[0].ID) + `/details">open</a></div>`
		if err != nil || !strings.Contains(frag, want) {
			t.Errorf("scan fragment (%v) lacks %s:\n%s", err, want, frag)
		}
		if ev := rig.sends(t); len(ev) != 1 || !ev[0].OK {
			t.Errorf("events = %+v", ev)
		}
	})
}

// A part that Paperless never files leaves the scan, which is freed and says
// what arrived, so a failed part is never only on paper.
func TestSplitStackKeepsTheScanWhenAPartIsMissing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, rig, sess := splitFixture(t, fakepaperless.Part{Pages: 2}, fakepaperless.Part{Pages: 3, Never: true})
		time.Sleep(sendSettle - time.Minute)
		synctest.Wait()
		if stateOf(sess) != scan.Accepted {
			t.Errorf("state before the settle time = %q, want accepted", stateOf(sess))
		}
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if gone(t, rig.scans, sess.ID) {
			t.Fatal("the scan went although a part never came")
		}
		if stateOf(sess) != scan.Partial {
			t.Errorf("state = %q, want partial", stateOf(sess))
		}
		if err := sess.Rotate(1, 90); err != nil {
			t.Errorf("the partial scan is not free: %v", err)
		}
		if body := get(rig.h, "/scan").Body.String(); !strings.Contains(body, partialOne) {
			t.Errorf("the scan tab lacks the text:\n%s", body)
		}
		if ev := rig.sends(t); len(ev) != 1 || ev[0].OK || ev[0].Target != "Paperless" || !strings.HasSuffix(ev[0].Detail, ": "+partialOne) {
			t.Errorf("events = %+v", ev)
		}
	})
}

// A part that comes minutes after the first is waited for, inside the settle
// time.
func TestSplitStackWaitsForALatePart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, rig, sess := splitFixture(t, fakepaperless.Part{Pages: 2}, fakepaperless.Part{Pages: 3, After: 4 * time.Minute})
		time.Sleep(3 * time.Minute)
		synctest.Wait()
		if gone(t, rig.scans, sess.ID) || stateOf(sess) != scan.Accepted {
			t.Errorf("after 3 minutes: gone %v, state %q; want it kept and waiting", gone(t, rig.scans, sess.ID), stateOf(sess))
		}
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if !gone(t, rig.scans, sess.ID) {
			t.Errorf("the scan is kept after the late part came, state %q", stateOf(sess))
		}
		if ev := rig.sends(t); len(ev) != 1 || !ev[0].OK {
			t.Errorf("events = %+v", ev)
		}
	})
}

// The text of a partial send is on the Scan tab of a server that starts
// later, and the scan can be discarded there.
func TestPartialSendSurvivesARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		f.SplitNext(fakepaperless.Part{Pages: 2}, fakepaperless.Part{Pages: 3, Never: true})
		dir := t.TempDir()
		first := newSendRig(t, f, dir, "")
		sess := addPages(t, first.scans, scannerURL, 5)
		if rec := first.send(sess.ID, url.Values{"title": {"Stapel"}}); rec.Code != http.StatusOK {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(sendSettle + time.Minute)
		synctest.Wait()
		first.stop()

		second := newSendRig(t, f, dir, "")
		done, ln := second.serve(t, 0)
		if body := get(second.h, "/scan").Body.String(); !strings.Contains(body, partialOne) {
			t.Errorf("the new server's scan tab lacks the text:\n%s", body)
		}
		rec := postTo(second.s, second.h, "/scan/"+sess.ID+"/discard", url.Values{})
		if rec.Code != http.StatusOK {
			t.Errorf("discard: %d %q", rec.Code, rec.Body.String())
		}
		if !gone(t, second.scans, sess.ID) {
			t.Error("the partial scan was not discarded")
		}
		if docs := f.Documents(); len(docs) != 2 {
			t.Errorf("documents = %+v, want the two parts and no new upload", docs)
		}
		ln.Close()
		<-done
	})
}

// With no document at all the wait ends as it did, overdue.
func TestNoDocumentStaysOverdue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		f.NeverFile()
		rig := newSendRig(t, f, "", "")
		sess := addPages(t, rig.scans, scannerURL, 2)
		if rec := rig.send(sess.ID, url.Values{"title": {"Brief"}}); rec.Code != http.StatusOK {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(sendWaitCap + time.Minute)
		synctest.Wait()
		if stateOf(sess) != scan.Overdue {
			t.Errorf("state = %q, want overdue", stateOf(sess))
		}
	})
}

// A cap reached with some of the documents there is partial, and a token
// refused after some of them ends the wait as it does without any.
func TestSplitStackCapAndRefusedToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// A part every four minutes never lets the settle time pass, so the
		// cap ends the wait.
		parts := []fakepaperless.Part{{Pages: 1}}
		for i := 1; i <= 7; i++ {
			parts = append(parts, fakepaperless.Part{After: time.Duration(4*i) * time.Minute})
		}
		_, _, sess := splitFixture(t, parts...)
		time.Sleep(sendWaitCap - time.Minute)
		synctest.Wait()
		if stateOf(sess) != scan.Accepted {
			t.Errorf("state before the cap = %q, want accepted", stateOf(sess))
		}
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if send, _ := sess.Send(); send.State != scan.Partial || send.Docs != 8 || send.Filed != 1 {
			t.Errorf("send = %+v, want 8 documents with 1 page", send)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		f, rig, sess := splitFixture(t, fakepaperless.Part{Pages: 2}, fakepaperless.Part{Pages: 3, After: time.Hour})
		time.Sleep(time.Minute)
		f.RefuseToken()
		time.Sleep(time.Minute)
		synctest.Wait()
		if stateOf(sess) != scan.Overdue {
			t.Errorf("state = %q, want overdue", stateOf(sess))
		}
		if ev := rig.sends(t); len(ev) != 1 || ev[0].OK || !strings.Contains(ev[0].Detail, sentence(paperless.TokenRefused)) {
			t.Errorf("events = %+v", ev)
		}
	})
}
