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
		typ, corr := f.AddDocumentType("Bescheid"), f.AddCorrespondent("Nordlicht Kasse")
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
		frag, err := rig.s.scanFragment(own(rig.s))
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
		{name: "existing", typed: "  nordlicht kasse ", want: "Nordlicht Kasse", count: 1},
		{name: "new", typed: "Neu GmbH", want: "Neu GmbH", count: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFake(t)
				f.AddCorrespondent("Nordlicht Kasse")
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
	own(rig.s).paperless = lostCorrespondent{own(rig.s).paperless}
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
func (stuckPaperless) ByASN(ctx context.Context, _ int) (paperless.Document, bool, error) {
	<-ctx.Done()
	return paperless.Document{}, false, ctx.Err()
}

func (stuckPaperless) HighestASN(ctx context.Context, _, _ int) (int, error) {
	<-ctx.Done()
	return 0, ctx.Err()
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
		frag, err := rig.s.scanFragment(own(rig.s))
		want := `<div class="filed">In Paperless: Brief · no ASN · 1 page · <a href="` + f.URL() + "/documents/" + strconv.Itoa(docs[0].ID) + `/details">open</a></div>`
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
	"Check them in Paperless: if nothing is missing, discard this scan; if something is, drop the pages that arrived and send the rest."

// partialChanged is the text once a page was added to or dropped from the
// scan, which a count of the pages cannot tell.
const partialChanged = "Paperless made 1 document with 2 of the 5 pages you sent. " +
	"This scan has changed since, so check which of its pages are still missing there before you send or discard it."

// scanMsg is the message under a scan in the scan fragment.
func scanMsg(text string) string { return `<div class="scanmsg need">` + text + `</div>` }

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
		frag, err := rig.s.scanFragment(own(rig.s))
		want := `<details class="filed"><summary>In Paperless: Stapel, 2 documents</summary>` +
			`<div class="fdoc"><a href="` + f.URL() + "/documents/" + strconv.Itoa(docs[0].ID) + `/details">Stapel</a> · no ASN · 2 pages</div>` +
			`<div class="fdoc"><a href="` + f.URL() + "/documents/" + strconv.Itoa(docs[1].ID) + `/details">Stapel</a> · no ASN · 3 pages</div></details>`
		if err != nil || !strings.Contains(frag, want) {
			t.Errorf("scan fragment (%v) lacks %s:\n%s", err, want, frag)
		}
		target := "Paperless #" + strconv.Itoa(docs[0].ID) + ", #" + strconv.Itoa(docs[1].ID)
		if ev := rig.sends(t); len(ev) != 1 || !ev[0].OK || ev[0].Target != target {
			t.Errorf("events = %+v, want the target %q", ev, target)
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
		if frag, _ := rig.s.scanFragment(own(rig.s)); strings.Contains(frag, "data-kept") {
			t.Errorf("a scan that waits has a line of the kept ones:\n%s", frag)
		}
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if gone(t, rig.scans, sess.ID) {
			t.Fatal("the scan went although a part never came")
		}
		if frag, err := rig.s.scanFragment(own(rig.s)); err != nil || !strings.Contains(frag, scanMsg(partialOne)) {
			t.Errorf("the message under the scan (%v) lacks the text:\n%s", err, frag)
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

// A cap reached with some of the documents there is partial.
func TestSplitStackCap(t *testing.T) {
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
}

// A token refused after some documents were seen makes the send partial with
// those: under the scan and in the record stands the token's sentence, then
// the partial text; the row of a server that starts later has the partial text.
func TestRefusedTokenAfterSomeDocumentsIsPartial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		f.SplitNext(fakepaperless.Part{Pages: 2}, fakepaperless.Part{Pages: 3, After: time.Hour})
		dir := t.TempDir()
		first := newSendRig(t, f, dir, "")
		sess := addPages(t, first.scans, scannerURL, 5)
		if rec := first.send(sess.ID, url.Values{"title": {"Stapel"}}); rec.Code != http.StatusOK {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(time.Minute)
		f.RefuseToken()
		time.Sleep(time.Minute)
		synctest.Wait()
		if send, _ := sess.Send(); send.State != scan.Partial || send.Docs != 1 || send.Filed != 2 || send.Sent != 5 {
			t.Fatalf("send = %+v, want a partial send of 1 document with 2 of 5 pages", send)
		}
		both := sentence(paperless.TokenRefused) + " " + partialOne
		if frag, err := first.s.scanFragment(own(first.s)); err != nil || !strings.Contains(frag, scanMsg(both)) {
			t.Errorf("the message under the scan (%v) lacks %q:\n%s", err, both, frag)
		}
		if ev := first.sends(t); len(ev) != 1 || ev[0].OK || !strings.HasSuffix(ev[0].Detail, ": "+both) {
			t.Errorf("events = %+v, want the error %q", ev, both)
		}
		first.stop()

		second := newSendRig(t, f, dir, "")
		body := get(second.h, "/scan").Body.String()
		if !strings.Contains(body, partialOne) || strings.Contains(body, sentence(paperless.TokenRefused)) {
			t.Errorf("the new server's row should have the partial text alone:\n%s", body)
		}
	})
}

// A page dropped from a partial scan, or added to it, changes the text; a turn
// does not; and the changed text is also there after a restart.
func TestPartialTextChangesWithThePages(t *testing.T) {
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
		check := func(rig *sendRig, want, notWant string) {
			t.Helper()
			body := get(rig.h, "/scan").Body.String()
			frag, err := rig.s.scanFragment(own(rig.s))
			if err != nil || !strings.Contains(body, want) || strings.Contains(body, notWant) ||
				!strings.Contains(frag, scanMsg(want)) || strings.Contains(frag, notWant) {
				t.Errorf("want %q and not %q (%v) in the row:\n%s\nand the fragment:\n%s", want, notWant, err, body, frag)
			}
		}
		check(first, partialOne, partialChanged)
		if rec := postTo(first.s, first.h, "/scan/"+sess.ID+"/page/1/rotate", url.Values{"by": {"90"}}); rec.Code != http.StatusOK {
			t.Fatalf("turn: %d %q", rec.Code, rec.Body.String())
		}
		check(first, partialOne, partialChanged)
		if rec := postTo(first.s, first.h, "/scan/"+sess.ID+"/page/1/drop", url.Values{}); rec.Code != http.StatusOK {
			t.Fatalf("drop: %d %q", rec.Code, rec.Body.String())
		}
		check(first, partialChanged, partialOne)
		first.stop()

		second := newSendRig(t, f, dir, "")
		check(second, partialChanged, partialOne)
	})
}

// A scan whose pages were added to after a partial send has the changed text
// in its row, whatever its job last said.
func TestPartialTextAfterAnAddedPage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, rig, sess := splitFixture(t, fakepaperless.Part{Pages: 2}, fakepaperless.Part{Pages: 3, Never: true})
		time.Sleep(sendSettle + time.Minute)
		synctest.Wait()
		if _, err := sess.AddPage(bytes.NewReader(tinyJPEG(t))); err != nil {
			t.Fatal(err)
		}
		body := get(rig.h, "/scan").Body.String()
		if !strings.Contains(body, "Paperless made 1 document with 2 of the 5 pages you sent. This scan has changed since") || strings.Contains(body, partialOne) {
			t.Errorf("the row after an added page:\n%s", body)
		}
	})
}

// The scan fragment, which every tab gets, has a line for each kept scan whose
// send ended partial or overdue: the title, the text, and the buttons of the
// unsaved row. A scan that waits or was filed has none.
func TestUnfiledScansHaveALineForEveryTab(t *testing.T) {
	buttons := func(id, pages string) []string {
		return []string{
			`data-kept="` + id + `"`,
			`<button type="button" class="btn sm" data-scan="continue" data-session="` + id + `">continue</button>`,
			`<button type="button" class="btn sm" data-scan="discard" data-session="` + id + `" data-confirm-title="Discard this scan?" data-confirm="The scan and its ` +
				pages + ` are deleted, not saved." data-confirm-label="discard ` + pages + `">discard</button>`,
		}
	}
	t.Run("partial", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			_, rig, sess := splitFixture(t, fakepaperless.Part{Pages: 2}, fakepaperless.Part{Pages: 3, Never: true})
			time.Sleep(sendSettle + time.Minute)
			synctest.Wait()
			frag, err := rig.s.scanFragment(own(rig.s))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range append(buttons(sess.ID, "5 pages"), "Stapel: "+partialOne) {
				if !strings.Contains(frag, want) {
					t.Errorf("the fragment lacks %q:\n%s", want, frag)
				}
			}
			if n := strings.Count(frag, "data-kept="); n != 1 {
				t.Errorf("%d lines, want 1", n)
			}
			// The line follows the pages: a drop changes its text.
			if rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/drop", url.Values{}); rec.Code != http.StatusOK {
				t.Fatalf("drop: %d %q", rec.Code, rec.Body.String())
			}
			frag, _ = rig.s.scanFragment(own(rig.s))
			if !strings.Contains(frag, "Stapel: "+partialChanged) {
				t.Errorf("the line after a drop:\n%s", frag)
			}
		})
	})
	t.Run("overdue", func(t *testing.T) {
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
			frag, err := rig.s.scanFragment(own(rig.s))
			send, _ := sess.Send()
			for _, want := range append(buttons(sess.ID, "2 pages"), "Brief: "+overdueText(send)) {
				if err != nil || !strings.Contains(frag, want) {
					t.Errorf("the fragment lacks %q (%v):\n%s", want, err, frag)
				}
			}
		})
	})
	t.Run("a title with markup", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFake(t)
			f.NeverFile()
			rig := newSendRig(t, f, "", "")
			sess := addPages(t, rig.scans, scannerURL, 1)
			if rec := rig.send(sess.ID, url.Values{"title": {`<b>"x"</b>`}}); rec.Code != http.StatusOK {
				t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
			}
			time.Sleep(sendWaitCap + time.Minute)
			synctest.Wait()
			frag, _ := rig.s.scanFragment(own(rig.s))
			if strings.Contains(frag, "<b>") || !strings.Contains(frag, "&lt;b&gt;") {
				t.Errorf("the title is not escaped:\n%s", frag)
			}
		})
	})
	t.Run("filed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFake(t)
			rig := newSendRig(t, f, "", "")
			sess := addPages(t, rig.scans, scannerURL, 1)
			if rec := rig.send(sess.ID, url.Values{"title": {"Brief"}}); rec.Code != http.StatusOK {
				t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
			}
			time.Sleep(time.Minute)
			synctest.Wait()
			if frag, _ := rig.s.scanFragment(own(rig.s)); strings.Contains(frag, "data-kept") {
				t.Errorf("a filed scan has a line of the kept ones:\n%s", frag)
			}
		})
	})
}

// After a restart the scan fragment says under a kept scan what its send
// ended in, so a scan continued from the row does not show an empty line; and
// a send that begins drops the message of the send before it.
func TestSendTextUnderTheScan(t *testing.T) {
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
		get(second.h, "/scan") // the row of the Scan tab takes the scan in
		if frag, err := second.s.scanFragment(own(second.s)); err != nil || !strings.Contains(frag, scanMsg(partialOne)) {
			t.Errorf("after the restart (%v) the message under the scan lacks the text:\n%s", err, frag)
		}
		// Sent again, the scan says nothing of the send before.
		if rec := second.send(sess.ID, url.Values{"title": {"Stapel"}}); rec.Code != http.StatusOK {
			t.Fatalf("send again: %d %q", rec.Code, rec.Body.String())
		}
		if frag, _ := second.s.scanFragment(own(second.s)); strings.Contains(frag, "Paperless made") {
			t.Errorf("the send before still speaks:\n%s", frag)
		}
	})
	t.Run("overdue", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFake(t)
			f.NeverFile()
			dir := t.TempDir()
			first := newSendRig(t, f, dir, "")
			sess := addPages(t, first.scans, scannerURL, 1)
			if rec := first.send(sess.ID, url.Values{"title": {"Brief"}}); rec.Code != http.StatusOK {
				t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
			}
			time.Sleep(sendWaitCap + time.Minute)
			synctest.Wait()
			send, _ := sess.Send()
			first.stop()
			second := newSendRig(t, f, dir, "")
			get(second.h, "/scan")
			if frag, err := second.s.scanFragment(own(second.s)); err != nil || !strings.Contains(frag, scanMsg(overdueText(send))) {
				t.Errorf("after the restart (%v) the message under the scan lacks the text:\n%s", err, frag)
			}
		})
	})
}

// waitRun is a wait that runs in the bubble: when and how it ended, and how
// many times it looked.
type waitRun struct {
	docs  []paperless.Document
	err   error
	at    time.Duration
	looks int
	done  bool
}

// startWait runs a wait for pages pages that looks with find, which is told
// the time since the start. It cancels the wait after a number of looks no
// wait should need, so a loop that does not sleep fails the test and does not
// hang it.
func startWait(t *testing.T, pages int, find func(elapsed time.Duration) ([]paperless.Document, error)) *waitRun {
	t.Helper()
	start := time.Now()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	w := &waitRun{}
	sw := sendWait{pages: pages, at: start, now: time.Now, find: func(context.Context) ([]paperless.Document, error) {
		w.looks++
		if w.looks > 5000 {
			cancel()
		}
		return find(time.Since(start))
	}}
	go func() {
		w.docs, w.err = sw.run(ctx)
		w.at, w.done = time.Since(start), true
	}()
	return w
}

// The settle time ends a wait only after a look that answered, and exactly at
// its end, not a poll later.
func TestSettleEndsAtItsTime(t *testing.T) {
	two := []paperless.Document{{ID: 1, Pages: 2}}
	t.Run("not a poll later", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			// The first look finds nothing, the second one document, so the
			// settle time ends between two polls.
			w := startWait(t, 5, func(el time.Duration) ([]paperless.Document, error) {
				if el < time.Second {
					return nil, nil
				}
				return two, nil
			})
			time.Sleep(sendWaitCap)
			synctest.Wait()
			if !w.done || !errors.Is(w.err, errPartial) || len(w.docs) != 1 || w.at != 2*time.Second+sendSettle {
				t.Errorf("done %v, err %v, docs %v, after %v; want errPartial with 1 document after %v", w.done, w.err, w.docs, w.at, 2*time.Second+sendSettle)
			}
		})
	})
	t.Run("away in the middle", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			// One look answers, then Paperless is away for 20 minutes.
			away := &paperless.Error{Kind: paperless.Unreachable}
			w := startWait(t, 5, func(el time.Duration) ([]paperless.Document, error) {
				if el > time.Second && el < 20*time.Minute {
					return nil, away
				}
				return two, nil
			})
			time.Sleep(15 * time.Minute)
			synctest.Wait()
			if w.done || w.looks > 100 {
				t.Fatalf("after 15 minutes of failed looks: done %v (%v), %d looks; want it polling on", w.done, w.err, w.looks)
			}
			time.Sleep(6 * time.Minute)
			synctest.Wait()
			// The first look that answers again ends it: nothing new came
			// in all that time.
			if !w.done || !errors.Is(w.err, errPartial) || w.at < 20*time.Minute || w.at > 21*time.Minute {
				t.Errorf("done %v, err %v, after %v; want errPartial as Paperless answered again", w.done, w.err, w.at)
			}
		})
	})
	t.Run("away to the cap", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			away := &paperless.Error{Kind: paperless.Unreachable}
			w := startWait(t, 5, func(el time.Duration) ([]paperless.Document, error) {
				if el > time.Second {
					return nil, away
				}
				return two, nil
			})
			time.Sleep(sendWaitCap + time.Minute)
			synctest.Wait()
			if !w.done || !errors.Is(w.err, errPartial) || len(w.docs) != 1 || w.at != sendWaitCap || w.looks > 200 {
				t.Errorf("done %v, err %v, docs %v, after %v, %d looks; want errPartial at the cap", w.done, w.err, w.docs, w.at, w.looks)
			}
		})
	})
	t.Run("never answered", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			away := &paperless.Error{Kind: paperless.Unreachable}
			w := startWait(t, 5, func(time.Duration) ([]paperless.Document, error) { return nil, away })
			time.Sleep(sendWaitCap + time.Minute)
			synctest.Wait()
			if !w.done || !errors.Is(w.err, errOverdue) || w.at != sendWaitCap || w.looks > 200 {
				t.Errorf("done %v, err %v, after %v, %d looks; want errOverdue at the cap", w.done, w.err, w.at, w.looks)
			}
		})
	})
}

// asnPaperless gives the documents a find returns the archive serial numbers
// asns, in order, so a test can choose what Paperless filed.
type asnPaperless struct {
	Paperless
	asns []int
}

func (p *asnPaperless) FindByFileName(ctx context.Context, name string) ([]paperless.Document, error) {
	docs, err := p.Paperless.FindByFileName(ctx, name)
	for i := range docs {
		if i < len(p.asns) {
			docs[i].ASN = p.asns[i]
		}
	}
	return docs, err
}

// setPageASN writes asn on page n of sess, as the code reader would have.
func setPageASN(t *testing.T, sess *scan.Session, n, asn int) {
	t.Helper()
	p := sess.PageList()[n-1]
	if err := sess.Update(n, p.File, func(q *scan.Page) error {
		q.ASN, q.CodesRead = asn, true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// One filed document stands in the line itself with its number and pages, and
// its record holds the document's id and number.
func TestReceiptOneDocument(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		rig := newSendRig(t, f, "", "")
		own(rig.s).paperless = &asnPaperless{Paperless: own(rig.s).paperless, asns: []int{123}}
		sess := addPages(t, rig.scans, scannerURL, 4)
		setPageASN(t, sess, 1, 123)
		if rec := rig.send(sess.ID, url.Values{"title": {"Brief"}}); rec.Code != http.StatusOK {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		docs := f.Documents()
		if len(docs) != 1 || docs[0].Pages != 4 {
			t.Fatalf("documents = %+v", docs)
		}
		frag, err := rig.s.scanFragment(own(rig.s))
		want := `<div class="filed">In Paperless: Brief · ASN 123 · 4 pages · <a href="` +
			f.URL() + "/documents/" + strconv.Itoa(docs[0].ID) + `/details">open</a></div>`
		if err != nil || !strings.Contains(frag, want) {
			t.Errorf("scan fragment (%v) lacks %s:\n%s", err, want, frag)
		}
		if strings.Contains(frag, "no ASN") || strings.Contains(frag, "was on the scan") {
			t.Errorf("the receipt of the one document has stray text:\n%s", frag)
		}
		ev := rig.sends(t)
		target := "Paperless #" + strconv.Itoa(docs[0].ID) + " ASN 123"
		if len(ev) != 1 || !ev[0].OK || ev[0].Target != target {
			t.Errorf("events = %+v, want the target %q", ev, target)
		}
	})
}

// Several filed documents are a list that opens, one row each with title,
// link, number and pages.
func TestReceiptSplit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		f.SplitNext(fakepaperless.Part{Pages: 2}, fakepaperless.Part{Pages: 2})
		rig := newSendRig(t, f, "", "")
		own(rig.s).paperless = &asnPaperless{Paperless: own(rig.s).paperless, asns: []int{111, 0}}
		sess := addPages(t, rig.scans, scannerURL, 4)
		setPageASN(t, sess, 1, 111)
		if rec := rig.send(sess.ID, url.Values{"title": {"Stapel"}}); rec.Code != http.StatusOK {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		docs := f.Documents()
		if len(docs) != 2 {
			t.Fatalf("documents = %+v", docs)
		}
		frag, err := rig.s.scanFragment(own(rig.s))
		url := func(i int) string {
			return f.URL() + "/documents/" + strconv.Itoa(docs[i].ID) + "/details"
		}
		for _, want := range []string{
			`<details class="filed"><summary>In Paperless: Stapel, 2 documents</summary>`,
			`<div class="fdoc"><a href="` + url(0) + `">Stapel</a> · ASN 111 · 2 pages</div>`,
			`<div class="fdoc"><a href="` + url(1) + `">Stapel</a> · no ASN · 2 pages</div>`,
		} {
			if err != nil || !strings.Contains(frag, want) {
				t.Errorf("scan fragment (%v) lacks %s:\n%s", err, want, frag)
			}
		}
		ev := rig.sends(t)
		target := "Paperless #" + strconv.Itoa(docs[0].ID) + " ASN 111, #" + strconv.Itoa(docs[1].ID)
		if len(ev) != 1 || !ev[0].OK || ev[0].Target != target {
			t.Errorf("events = %+v, want the target %q", ev, target)
		}
	})
}

// A number skrá read on a page that was sent, which no document got, is
// named; a number on a page left out is not missed.
func TestReceiptMissingASN(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake(t)
		rig := newSendRig(t, f, "", "")
		sess := addPages(t, rig.scans, scannerURL, 3)
		setPageASN(t, sess, 1, 123)
		setPageASN(t, sess, 3, 999)
		p := sess.PageList()[2]
		if err := sess.Update(3, p.File, func(q *scan.Page) error { q.Skip = true; return nil }); err != nil {
			t.Fatal(err)
		}
		if rec := rig.send(sess.ID, url.Values{"title": {"Brief"}}); rec.Code != http.StatusOK {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		docs := f.Documents()
		if len(docs) != 1 || docs[0].Pages != 2 {
			t.Fatalf("documents = %+v, want one of 2 pages", docs)
		}
		frag, err := rig.s.scanFragment(own(rig.s))
		want := "ASN 123 was on the scan, but no document has it."
		if err != nil || !strings.Contains(frag, want) {
			t.Errorf("scan fragment (%v) lacks %q:\n%s", err, want, frag)
		}
		if strings.Contains(frag, "ASN 999") {
			t.Errorf("a number on a page left out was missed:\n%s", frag)
		}
		ev := rig.sends(t)
		if len(ev) != 1 || !strings.Contains(ev[0].Detail, want) {
			t.Errorf("events = %+v, want the record to name the missing number", ev)
		}
	})
}
