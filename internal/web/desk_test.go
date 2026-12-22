// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"io"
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
	"github.com/nemesis398/skra/internal/paperless"
	"github.com/nemesis398/skra/internal/paperless/fakepaperless"
	"github.com/nemesis398/skra/internal/scan"
)

// own is the desk of the configured user, which New makes when Deps.Desk is
// not set.
func own(s *Server) *desk {
	s.deskMu.Lock()
	defer s.deskMu.Unlock()
	return s.desks[s.cfg.User]
}

// personHeader names the person of a request in these tests.
const personHeader = "X-Test-Person"

// as is h for a browser of the person name.
func as(h http.Handler, name string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(personHeader, name)
		h.ServeHTTP(w, r)
	})
}

// byHeader makes s take the person of a request from personHeader. The person
// anna is admin.
func byHeader(s *Server) {
	s.who = func(r *http.Request) Person {
		name := r.Header.Get(personHeader)
		return Person{Name: name, Admin: name == "anna"}
	}
}

// deskFor is a desk on a state directory of its own, with a preset and a
// folder that carry the name of the person, and f as the Paperless.
func deskFor(t *testing.T, name, dir string, f *fakepaperless.Fake) DeskDeps {
	t.Helper()
	scans, err := scan.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	dd := DeskDeps{Scans: scans, Presets: filepath.Join(dir, "presets.json"),
		Folders: []config.Folder{{Name: "Folder of " + name, Path: filepath.Join(dir, "folder")}}}
	tree := `{"version": 1, "scan": {"settings": {}, "presets": {"Preset of ` + name + `": {"color": "gray"}}}}`
	if err := os.WriteFile(dd.Presets, []byte(tree), 0o600); err != nil {
		t.Fatal(err)
	}
	if f != nil {
		tokenFile := filepath.Join(dir, "token")
		if err := os.WriteFile(tokenFile, []byte(f.Token()+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		dd.Paperless = paperless.New(f.URL(), tokenFile, f.Client())
	}
	return dd
}

// deskServer is the scan rig's server with the desks given, by person. The
// Scans the rig came with stay in its Deps, where no request may reach them.
func deskServer(t *testing.T, rig *scanRig, desks map[string]DeskDeps) (*Server, http.Handler) {
	t.Helper()
	deps := rig.s.deps
	deps.Desk = func(p Person) (DeskDeps, error) {
		dd, ok := desks[p.Name]
		if !ok {
			return DeskDeps{}, errors.New("no such person")
		}
		return dd, nil
	}
	s := New(rig.s.cfg, deps, NewToken())
	byHeader(s)
	t.Cleanup(func() { s.waitStop(); s.waits.Wait() })
	t.Cleanup(s.stopScans)
	return s, s.Handler()
}

// streamed is all that came over an event stream so far.
type streamed struct {
	mu  sync.Mutex
	all strings.Builder
}

func (s *streamed) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.all.Write(p)
}

// readAll keeps everything that c gets until it is closed.
func readAll(c *sseClient) *streamed {
	s := &streamed{}
	go io.Copy(s, c.r)
	return s
}

// until waits for want in the stream and gives all that came.
func (s *streamed) until(t *testing.T, want string) string {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		s.mu.Lock()
		got := s.all.String()
		s.mu.Unlock()
		if strings.Contains(got, want) {
			return got
		}
	}
	t.Fatalf("the stream never held %q", want)
	return ""
}

func TestDesksAreApart(t *testing.T) {
	rig := newScanRig(t, 2, nil)
	annaDocs, benDocs := newFake(t), newFake(t)
	desks := map[string]DeskDeps{
		"anna": deskFor(t, "anna", t.TempDir(), annaDocs),
		"ben":  deskFor(t, "ben", t.TempDir(), benDocs),
	}
	s, h := deskServer(t, rig, desks)
	anna, ben := as(h, "anna"), as(h, "ben")
	hers := addPages(t, desks["anna"].Scans, rig.url, 2)
	his := addPages(t, desks["ben"].Scans, rig.url, 2)
	shared := addPages(t, rig.s.deps.Scans, rig.url, 1)

	// Both desks are there before ben asks for what is on the other one.
	get(anna, "/scan")
	get(ben, "/scan")

	// A scan that never was has the same answers as one of somebody else, so
	// nobody can tell from them which scans there are.
	never := addPages(t, desks["ben"].Scans, rig.url, 1)
	if err := desks["ben"].Scans.Discard(never.ID); err != nil {
		t.Fatal(err)
	}
	form := url.Values{"title": {"Taken"}, "format": {"pdf"}, "by": {"90"}}
	routes := []struct {
		method, path string
		code         int
	}{
		{"GET", "/page/1", 404},
		{"GET", "/name?title=a&format=pdf", 404},
		{"POST", "/page/1/rotate", 404},
		{"POST", "/page/1/drop", 404},
		{"POST", "/save", 404},
		{"POST", "/send", 404},
		{"POST", "/discard", 404},
		{"POST", "/stop", 409}, // nothing is scanning there
	}
	for _, rt := range routes {
		ask := func(id string) *httptest.ResponseRecorder {
			if rt.method == "GET" {
				return get(ben, "/scan/"+id+rt.path)
			}
			return postTo(s, ben, "/scan/"+id+rt.path, form)
		}
		want := ask(never.ID)
		for _, id := range []string{hers.ID, shared.ID} {
			rec := ask(id)
			if rec.Code != rt.code || rec.Code != want.Code || rec.Body.String() != want.Body.String() {
				t.Errorf("%s %s of another person: %d %q, of no scan %d %q", rt.method, rt.path,
					rec.Code, rec.Body.String(), want.Code, want.Body.String())
			}
		}
	}
	if sess, err := desks["anna"].Scans.Get(hers.ID); err != nil || len(sess.PageList()) != 2 {
		t.Fatalf("the scan of anna changed: %v", err)
	}
	if rec := get(anna, "/scan/"+hers.ID+"/page/1"); rec.Code != 200 {
		t.Errorf("anna does not get her own page: %d", rec.Code)
	}
	if rec := get(ben, "/scan/"+his.ID+"/page/1"); rec.Code != 200 {
		t.Errorf("ben does not get his own page: %d", rec.Code)
	}

	// Scanning more into the scan of somebody else begins a scan of one's own.
	rec := postTo(s, ben, "/scan/start", url.Values{"session": {hers.ID}, "scanner": {rig.url}, "source": {"Feeder"},
		"duplex": {"false"}, "color": {"Grayscale8"}, "resolution": {"300"}, "size": {"A4"}})
	started := strings.TrimSpace(rec.Body.String())
	if rec.Code != http.StatusAccepted || started == hers.ID {
		t.Fatalf("start: %d %q", rec.Code, started)
	}
	if _, err := desks["ben"].Scans.Get(started); err != nil {
		t.Errorf("the new scan is not on the desk of ben: %v", err)
	}

	// The pages, the presets, the folders and the account.
	for _, who := range []struct {
		h                    http.Handler
		name, other          string
		id, otherID, account string
	}{
		{anna, "anna", "ben", hers.ID, his.ID, "anna"},
		{ben, "ben", "anna", his.ID, hers.ID, "ben"},
	} {
		for _, path := range []string{"/scan", "/scan/presets", "/settings/presets?t=scan", "/settings/presets/export?t=scan"} {
			body := get(who.h, path).Body.String()
			for _, not := range []string{who.otherID, "Preset of " + who.other, "Folder of " + who.other, shared.ID} {
				if strings.Contains(body, not) {
					t.Errorf("%s of %s holds %q", path, who.name, not)
				}
			}
		}
		if body := get(who.h, "/scan").Body.String(); !strings.Contains(body, who.id) {
			t.Errorf("the Scan tab of %s lacks the own scan", who.name)
		}
		for _, path := range []string{"/scan/preset", "/settings/presets/edit"} {
			q := url.Values{"t": {"scan"}, "p": {"Preset of " + who.name}}
			if rec := get(who.h, path+"?"+q.Encode()); rec.Code != 200 {
				t.Errorf("%s: the own preset of %s: %d %q", path, who.name, rec.Code, rec.Body.String())
			}
			q.Set("p", "Preset of "+who.other)
			if rec := get(who.h, path+"?"+q.Encode()); rec.Code != 404 {
				t.Errorf("%s: the preset of %s for %s: %d", path, who.other, who.name, rec.Code)
			}
		}
		q := url.Values{"title": {"a"}, "format": {"pdf"}, "folder": {"Folder of " + who.other}}
		if rec := get(who.h, "/scan/"+who.id+"/name?"+q.Encode()); rec.Code != 400 {
			t.Errorf("the folder of %s for %s: %d", who.other, who.name, rec.Code)
		}
	}

	// The event streams, over scans that both send to their own Paperless.
	stream := func(name string) *sseClient {
		ts := httptest.NewServer(as(h, name))
		t.Cleanup(ts.Close)
		return openEventsAt(t, ts, "/events?page=scan")
	}
	annaSees, benSees := readAll(stream("anna")), readAll(stream("ben"))
	annaSees.until(t, hers.ID)
	benSees.until(t, his.ID)
	if rec := postTo(s, anna, "/scan/"+hers.ID+"/send", url.Values{"title": {"Brief an Anna"}}); rec.Code != 200 {
		t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
	}
	annaSees.until(t, "In Paperless: Brief an Anna")
	if rec := postTo(s, ben, "/scan/"+his.ID+"/send", url.Values{"title": {"Brief an Ben"}}); rec.Code != 200 {
		t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
	}
	gotBen := benSees.until(t, "In Paperless: Brief an Ben")
	// One more scan of anna, so her stream is read past what ben just did.
	last := addPages(t, desks["anna"].Scans, rig.url, 1)
	get(anna, "/scan")
	s.hub.Refresh()
	gotAnna := annaSees.until(t, last.ID)
	for _, not := range []string{hers.ID, "Brief an Anna", shared.ID} {
		if strings.Contains(gotBen, not) {
			t.Errorf("the stream of ben holds %q", not)
		}
	}
	for _, not := range []string{his.ID, started, "Brief an Ben", shared.ID} {
		if strings.Contains(gotAnna, not) {
			t.Errorf("the stream of anna holds %q", not)
		}
	}
	if docs := annaDocs.Documents(); len(docs) != 1 || docs[0].Title != "Brief an Anna" {
		t.Errorf("the Paperless of anna has %+v", docs)
	}
	if docs := benDocs.Documents(); len(docs) != 1 || docs[0].Title != "Brief an Ben" {
		t.Errorf("the Paperless of ben has %+v", docs)
	}
}

// Without Deps.Desk there is the one desk of the configured user, made from
// Deps and the config, and no desk for anybody else.
func TestOneDeskByDefault(t *testing.T) {
	rig, folder := newSaveRig(t, nil)
	deps := rig.s.deps
	deps.Presets = filepath.Join(t.TempDir(), "presets.json")
	s := New(rig.s.cfg, deps, NewToken())
	h := s.Handler()
	sess := rig.session(t, 1)

	var p Person
	var d *desk
	s.withPerson(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { p, d = s.person(r), s.desk(r) })).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if p != (Person{Name: "mika", Admin: true}) {
		t.Errorf("person = %+v", p)
	}
	if d != own(s) || d.scans != deps.Scans || d.presets != deps.Presets || len(d.folders) != 1 || d.folders[0].Path != folder {
		t.Errorf("desk = %+v", d)
	}
	if body := get(h, "/scan").Body.String(); !strings.Contains(body, sess.ID) || !strings.Contains(body, "/scan/presets") {
		t.Error("the Scan tab lacks the kept scan or the presets")
	}
	if rec := get(h, "/scan/"+sess.ID+"/page/1"); rec.Code != 200 {
		t.Errorf("page: %d", rec.Code)
	}

	byHeader(s)
	for _, name := range []string{"ben", ""} {
		if rec := get(as(h, name), "/scan/"+sess.ID+"/page/1"); rec.Code != 500 || rec.Body.String() != deskFailedText {
			t.Errorf("person %q: %d %q", name, rec.Code, rec.Body.String())
		}
	}
}

// An error while a desk is made answers 500 on every route, does nothing, and
// is asked again the next time.
func TestADeskThatCannotBeMade(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	desks := map[string]DeskDeps{"anna": deskFor(t, "anna", t.TempDir(), nil)}
	s, h := deskServer(t, rig, desks)
	hers := addPages(t, desks["anna"].Scans, rig.url, 1)
	if rec := get(as(h, "anna"), "/scan"); rec.Code != 200 {
		t.Fatalf("anna: %d", rec.Code)
	}
	for _, name := range []string{"ben", ""} {
		// An event stream that is answered would go on until the browser leaves.
		inner := as(h, name)
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			inner.ServeHTTP(w, r.WithContext(ctx))
		})
		for _, path := range []string{"/", "/scan", "/events?page=scan", "/settings", "/scan/" + hers.ID + "/page/1"} {
			if rec := get(h, path); rec.Code != 500 || rec.Body.String() != deskFailedText {
				t.Errorf("GET %s for %q: %d %q", path, name, rec.Code, rec.Body.String())
			}
		}
		if rec := postTo(s, h, "/scan/"+hers.ID+"/discard", nil); rec.Code != 500 {
			t.Errorf("discard for %q: %d", name, rec.Code)
		}
	}
	if gone(t, desks["anna"].Scans, hers.ID) {
		t.Error("the scan of anna went")
	}
	desks["ben"] = deskFor(t, "ben", t.TempDir(), nil)
	if rec := get(as(h, "ben"), "/scan"); rec.Code != 200 {
		t.Errorf("ben, once the desk can be made: %d", rec.Code)
	}
}

// Requests that come at once for a person without a desk get the same one.
func TestADeskIsMadeOnce(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	made := 0 // deskOf calls Desk with its lock held
	deps := rig.s.deps
	deps.Desk = func(Person) (DeskDeps, error) { made++; return DeskDeps{}, nil }
	s := New(rig.s.cfg, deps, NewToken())
	var wg sync.WaitGroup
	got := make([]*desk, 8)
	for i := range got {
		wg.Go(func() { got[i], _ = s.deskOf(Person{Name: "anna"}) })
	}
	wg.Wait()
	for _, d := range got {
		if d == nil || d != got[0] {
			t.Error("two desks of one person")
		}
	}
	if made != 1 {
		t.Errorf("Desk was called %d times", made)
	}
}

// A send that an earlier process left goes on with the desk of its person, to
// the Paperless of that person, and nobody else sees it.
func TestSendsResumeOnTheirOwnDesk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		annaDocs, benDocs := newFake(t), newFake(t)
		annaDocs.NeverFile()
		dirs := map[string]string{"anna": t.TempDir(), "ben": t.TempDir()}
		start := func() (*sendRig, map[string]DeskDeps) {
			rig := newSendRig(t, annaDocs, "", "")
			desks := map[string]DeskDeps{"anna": deskFor(t, "anna", dirs["anna"], annaDocs), "ben": deskFor(t, "ben", dirs["ben"], benDocs)}
			deps := rig.s.deps
			deps.Desk = func(p Person) (DeskDeps, error) { return desks[p.Name], nil }
			rig.s = New(rig.s.cfg, deps, NewToken())
			byHeader(rig.s)
			rig.h = rig.s.Handler()
			return rig, desks
		}
		first, desks := start()
		sess := addPages(t, desks["anna"].Scans, scannerURL, 2)
		if rec := postTo(first.s, as(first.h, "anna"), "/scan/"+sess.ID+"/send", url.Values{"title": {"Brief"}}); rec.Code != 200 {
			t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
		}
		time.Sleep(time.Minute)
		first.stop()

		second, desks := start()
		annaDocs.ResumeFiling()
		done, ln := second.serve(t, 0)
		fragment := func(name string) string {
			d, err := second.s.deskOf(Person{Name: name})
			if err != nil {
				t.Fatal(err)
			}
			html, err := second.s.scanFragment(d)
			if err != nil {
				t.Fatal(err)
			}
			return html
		}
		if rec := get(as(second.h, "ben"), "/scan"); rec.Code != 200 || strings.Contains(rec.Body.String(), sess.ID) {
			t.Errorf("the Scan tab of ben: %d", rec.Code)
		}
		if rec := get(as(second.h, "anna"), "/scan"); rec.Code != 200 {
			t.Errorf("the Scan tab of anna: %d", rec.Code)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if !gone(t, desks["anna"].Scans, sess.ID) {
			t.Error("the filed scan of anna is still kept")
		}
		if html := fragment("anna"); !strings.Contains(html, "In Paperless: Brief") {
			t.Errorf("the fragment of anna lacks the filed send:\n%s", html)
		}
		if html := fragment("ben"); strings.Contains(html, "Brief") || strings.Contains(html, sess.ID) {
			t.Errorf("the fragment of ben holds the send of anna:\n%s", html)
		}
		if ev := second.sends(t); len(ev) != 1 || ev[0].Actor != "anna" || !ev[0].OK {
			t.Errorf("events = %+v", ev)
		}
		if docs := benDocs.Documents(); len(docs) != 0 {
			t.Errorf("the Paperless of ben has %+v", docs)
		}
		ln.Close()
		<-done
	})
}

// An action is logged under the name of the person who asked for it, and a job
// it sent is noted as theirs.
func TestRecordNamesThePerson(t *testing.T) {
	s, h := actionServer(t, queuesFake())
	if rec := postTo(s, h, "/printers/Virtual-MFC/testpage", nil); rec.Code != 200 {
		t.Fatalf("test page: %d %q", rec.Code, rec.Body.String())
	}
	if ev := lastEvent(t, s); ev.Actor != "mika" {
		t.Errorf("without Desk the actor is %q", ev.Actor)
	}

	deps := s.deps
	deps.Desk = func(Person) (DeskDeps, error) { return DeskDeps{}, nil }
	s = New(s.cfg, deps, NewToken())
	byHeader(s)
	h = s.Handler()
	for _, tc := range []struct {
		person, action string
		job            int
		do             func(h http.Handler) *httptest.ResponseRecorder
	}{
		{"ben", "print.testpage", 32, func(h http.Handler) *httptest.ResponseRecorder {
			return postTo(s, h, "/printers/Virtual-MFC/testpage", nil)
		}},
		{"anna", "print.file", 31, func(h http.Handler) *httptest.ResponseRecorder { return printWith(s, h) }},
		{"ben", "", 51, func(h http.Handler) *httptest.ResponseRecorder {
			return postTo(s, h, "/printers/Virtual-MFC/command", url.Values{"command": {"Clean"}})
		}},
	} {
		if rec := tc.do(as(h, tc.person)); rec.Code != 200 {
			t.Fatalf("job %d: %d %q", tc.job, rec.Code, rec.Body.String())
		}
		if ev := lastEvent(t, s); ev.Actor != tc.person || tc.action != "" && ev.Action != tc.action {
			t.Errorf("job %d is logged as %+v, want %s by %s", tc.job, ev, tc.action, tc.person)
		}
		if who, err := s.deps.Store.JobOwner(context.Background(), tc.job); err != nil || who != tc.person {
			t.Errorf("the owner of job %s is %q, %v, want %s", strconv.Itoa(tc.job), who, err, tc.person)
		}
	}

	// A job that CUPS refused is nobody's.
	f := queuesFake()
	f.actErr = errors.New("refused")
	s, h = actionServer(t, f)
	postTo(s, h, "/printers/Virtual-MFC/testpage", nil)
	if who, err := s.deps.Store.JobOwner(context.Background(), 32); err != nil || who != "" {
		t.Errorf("a refused job has the owner %q, %v", who, err)
	}
}
