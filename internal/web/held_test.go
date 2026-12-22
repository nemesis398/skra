// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/config"
	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/store"
)

const (
	heldLockedNote     = "This PDF is locked with a password, so it cannot be shown."
	heldUnreadableNote = "The pages of this file could not be shown."
)

// fakePDF stands in for pdfinfo and pdftoppm in tests of the held preview.
type fakePDF struct {
	helper.Set

	mu    sync.Mutex
	err   error
	pages int
	draws []drawCall
	draw  func(ctx context.Context, pdf string, page, dpi int) (io.ReadCloser, error)
}

type drawCall struct {
	pdf, page, dpi any
}

func (f *fakePDF) PDFPages(ctx context.Context, pdf string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	if f.pages > 0 {
		return f.pages, nil
	}
	return 1, nil
}

func (f *fakePDF) DrawPDF(ctx context.Context, pdf string, page, dpi int) (io.ReadCloser, error) {
	f.mu.Lock()
	f.draws = append(f.draws, drawCall{pdf: pdf, page: page, dpi: dpi})
	fn := f.draw
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, pdf, page, dpi)
	}
	return io.NopCloser(bytes.NewReader(tinyJPEGBytes())), nil
}

func (f *fakePDF) drawCalls() []drawCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]drawCall(nil), f.draws...)
}

func (f *fakePDF) setErr(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

// tinyJPEGBytes is a small gray JPEG, without a *testing.T.
func tinyJPEGBytes() []byte {
	img := image.NewGray(image.Rect(0, 0, 2, 2))
	for i := range img.Pix {
		img.Pix[i] = uint8(i)
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, nil)
	return buf.Bytes()
}

// heldServer is a server over f with a real event store and a state directory
// of its own for held files.
func heldServer(t *testing.T, f *fakeCUPS, h Helpers) (*Server, http.Handler, string) {
	t.Helper()
	state := t.TempDir()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := New(config.Config{Listen: "127.0.0.1:7631", User: "mika", StateDir: state}, Deps{CUPS: f, Store: db, Helpers: h}, NewToken())
	handler := s.Handler()
	if rec := get(handler, "/"); rec.Code != 200 {
		t.Fatalf("GET /: %d", rec.Code)
	}
	return s, handler, filepath.Join(state, "prints")
}

// postHeldUpload sends one file to POST /print/file.
func postHeldUpload(t *testing.T, s *Server, h http.Handler, name string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/print/file", &buf)
	req.Host = "127.0.0.1:7631"
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Skra-Token", s.token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

type heldReplyJSON struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Pages  int    `json:"pages"`
	Format string `json:"format"`
	Note   string `json:"note"`
}

func parseHeldReply(t *testing.T, rec *httptest.ResponseRecorder) heldReplyJSON {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /print/file: status %d, body %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("POST /print/file: Content-Type %q, want JSON", ct)
	}
	var out heldReplyJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("POST /print/file answered %q: %v", rec.Body.String(), err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(out.ID) {
		t.Fatalf("held id %q is not 32 hex digits", out.ID)
	}
	return out
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func pngBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestHeldFilePrints(t *testing.T) {
	f := twoJobs()
	var got struct {
		printer, name, format string
		o                     cups.JobOptions
		doc                   string
	}
	f.print = func(printer, name, format string, o cups.JobOptions, doc io.Reader) (int, error) {
		b, err := io.ReadAll(doc)
		if err != nil {
			return 0, err
		}
		got.printer, got.name, got.format, got.o, got.doc = printer, name, format, o, string(b)
		return 41, nil
	}
	pdf := &fakePDF{pages: 3}
	s, h, prints := heldServer(t, f, pdf)
	content := "%PDF-1.4\nsmall document\n"
	rep := parseHeldReply(t, postHeldUpload(t, s, h, "Karte.pdf", []byte(content)))
	if rep.Name != "Karte.pdf" || rep.Pages != 3 || rep.Format != "application/pdf" || rep.Note != "" {
		t.Fatalf("reply = %+v", rep)
	}
	path := filepath.Join(prints, rep.ID)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("held file: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("held file mode = %o, want 0600", fi.Mode().Perm())
	}

	// A plain form prints the held file and deletes it.
	form := url.Values{"printer": {"Virtual-MFC"}, "sides": {"two-sided-long-edge"}, "held": {rep.ID}}
	rec := postTo(s, h, "/print", form)
	if rec.Code != http.StatusOK || rec.Body.String() != `Sent "Karte.pdf" to Brother as job 41.` {
		t.Fatalf("POST /print held: status %d, body %q", rec.Code, rec.Body.String())
	}
	if got.printer != "Virtual-MFC" || got.name != "Karte.pdf" || got.format != "application/pdf" || got.doc != content {
		t.Errorf("CUPS got %+v", got)
	}
	if got.o.Sides != "two-sided-long-edge" {
		t.Errorf("CUPS options = %+v", got.o)
	}
	if ev := lastEvent(t, s); ev.Action != "print.file" || ev.Target != "Virtual-MFC" || !ev.OK ||
		!strings.Contains(ev.Detail, "Karte.pdf") || !strings.Contains(ev.Detail, "41") {
		t.Errorf("event = %+v", ev)
	}
	if exists(path) {
		t.Error("the printed held file is still in prints")
	}
	if rec := get(h, "/print/file/"+rep.ID+"/page/1"); rec.Code != http.StatusNotFound {
		t.Errorf("page of printed held file: status %d, want 404", rec.Code)
	}

	// The same multipart form without a file works too.
	rep2 := parseHeldReply(t, postHeldUpload(t, s, h, "Second.pdf", []byte("%PDF-1.4\nsecond\n")))
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("printer", "Virtual-MFC")
	mw.WriteField("held", rep2.ID)
	mw.Close()
	req := httptest.NewRequest("POST", "/print", &buf)
	req.Host = "127.0.0.1:7631"
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Skra-Token", s.token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != `Sent "Second.pdf" to Brother as job 41.` {
		t.Errorf("multipart held: status %d, body %q", rec.Code, rec.Body.String())
	}

	// A file part beside held is refused.
	rep3 := parseHeldReply(t, postHeldUpload(t, s, h, "Third.pdf", []byte("%PDF-1.4\nthird\n")))
	buf.Reset()
	mw = multipart.NewWriter(&buf)
	mw.WriteField("printer", "Virtual-MFC")
	mw.WriteField("held", rep3.ID)
	part, _ := mw.CreateFormFile("file", "other.pdf")
	io.WriteString(part, "%PDF-1.4\nother\n")
	mw.Close()
	req = httptest.NewRequest("POST", "/print", &buf)
	req.Host = "127.0.0.1:7631"
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Skra-Token", s.token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("held with file: status %d, want 400", rec.Code)
	}
	if exists(filepath.Join(prints, rep3.ID)) == false {
		t.Error("a refused print deleted the held file")
	}

	// A failed print keeps the held file so it can be tried again.
	f.set(func(f *fakeCUPS) { f.print = nil; f.actErr = errors.New("CUPS is busy. Try again in a moment.") })
	rec = postTo(s, h, "/print", url.Values{"printer": {"Virtual-MFC"}, "held": {rep3.ID}})
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("failed print: status %d, body %q", rec.Code, rec.Body.String())
	}
	if !exists(filepath.Join(prints, rep3.ID)) {
		t.Fatal("a failed print deleted the held file")
	}
	f.set(func(f *fakeCUPS) { f.actErr = nil; f.print = nil })
	rec = postTo(s, h, "/print", url.Values{"printer": {"Virtual-MFC"}, "held": {rep3.ID}})
	if rec.Code != http.StatusOK {
		t.Fatalf("retry: status %d, body %q", rec.Code, rec.Body.String())
	}
	if exists(filepath.Join(prints, rep3.ID)) {
		t.Error("the retried held file is still there")
	}
}

func TestHeldFileGoes(t *testing.T) {
	t.Run("dropped", func(t *testing.T) {
		s, h, prints := heldServer(t, twoJobs(), &fakePDF{})
		rep := parseHeldReply(t, postHeldUpload(t, s, h, "Drop.png", pngBytes(t)))
		path := filepath.Join(prints, rep.ID)
		rec := postTo(s, h, "/print/file/"+rep.ID+"/drop", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("drop: status %d, body %q", rec.Code, rec.Body.String())
		}
		if exists(path) {
			t.Error("the dropped file is still in prints")
		}
		if rec := postTo(s, h, "/print/file/"+rep.ID+"/drop", nil); rec.Code != http.StatusNotFound {
			t.Errorf("second drop: status %d, want 404", rec.Code)
		}
	})

	t.Run("after thirty minutes without use", func(t *testing.T) {
		s, h, prints := heldServer(t, twoJobs(), &fakePDF{})
		now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
		s.now = func() time.Time { return now }
		rep := parseHeldReply(t, postHeldUpload(t, s, h, "Late.png", pngBytes(t)))
		path := filepath.Join(prints, rep.ID)

		now = now.Add(20 * time.Minute)
		if rec := get(h, "/print/file/"+rep.ID+"/page/1"); rec.Code != http.StatusOK {
			t.Fatalf("page 20 minutes later: status %d", rec.Code)
		}
		now = now.Add(20 * time.Minute) // 20 minutes after the last use
		if rec := get(h, "/print/file/"+rep.ID+"/page/1"); rec.Code != http.StatusOK {
			t.Fatalf("page 20 minutes after use: status %d", rec.Code)
		}
		if !exists(path) {
			t.Fatal("the file went before 30 minutes without use")
		}
		now = now.Add(31 * time.Minute)
		if rec := get(h, "/print/file/"+rep.ID+"/page/1"); rec.Code != http.StatusNotFound {
			t.Errorf("page after 30 minutes: status %d, want 404", rec.Code)
		}
		if exists(path) {
			t.Error("the expired file is still in prints")
		}
	})

	t.Run("at the start, only regular held files", func(t *testing.T) {
		state := t.TempDir()
		prints := filepath.Join(state, "prints")
		if err := os.MkdirAll(prints, 0o700); err != nil {
			t.Fatal(err)
		}
		heldName := strings.Repeat("a", 32)
		linkName := strings.Repeat("b", 32)
		heldPath := filepath.Join(prints, heldName)
		if err := os.WriteFile(heldPath, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		otherPath := filepath.Join(prints, "notes.txt")
		if err := os.WriteFile(otherPath, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(state, "target")
		if err := os.WriteFile(target, []byte("target"), 0o600); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(prints, linkName)
		if err := os.Symlink(target, linkPath); err != nil {
			t.Fatal(err)
		}
		db, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		New(config.Config{Listen: "127.0.0.1:7631", User: "mika", StateDir: state}, Deps{CUPS: twoJobs(), Store: db}, NewToken())
		if exists(heldPath) {
			t.Error("a held file from before is still there")
		}
		if !exists(otherPath) {
			t.Error("a file whose name is not a held id was removed")
		}
		if data, err := os.ReadFile(target); err != nil || string(data) != "target" {
			t.Errorf("the target of a link was changed: %q, %v", data, err)
		}
	})

	t.Run("at the end", func(t *testing.T) {
		state := t.TempDir()
		db, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		s := New(config.Config{Listen: "127.0.0.1:7631", User: "mika", StateDir: state}, Deps{CUPS: twoJobs(), Store: db, Helpers: &fakePDF{}}, NewToken())
		h := s.Handler()
		rep := parseHeldReply(t, postHeldUpload(t, s, h, "End.png", pngBytes(t)))
		path := filepath.Join(state, "prints", rep.ID)
		if !exists(path) {
			t.Fatal("the upload left no file")
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- s.Serve(ln, 0) }()
		ln.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("Serve did not return after its listener closed")
		}
		if exists(path) {
			t.Error("the held file stayed after Serve ended")
		}
	})

	t.Run("the sixth replaces the oldest not being printed", func(t *testing.T) {
		f := twoJobs()
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		var once sync.Once
		f.print = func(_, _, _ string, _ cups.JobOptions, doc io.Reader) (int, error) {
			io.Copy(io.Discard, doc)
			once.Do(func() { started <- struct{}{} })
			<-release
			return 51, nil
		}
		s, h, prints := heldServer(t, f, &fakePDF{})
		var ids []string
		for i := range 5 {
			rep := parseHeldReply(t, postHeldUpload(t, s, h, fmt.Sprintf("%d.png", i), pngBytes(t)))
			ids = append(ids, rep.ID)
		}
		// Start printing the oldest and wait until CUPS has it in hand.
		printDone := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			printDone <- postTo(s, h, "/print", url.Values{"printer": {"Virtual-MFC"}, "held": {ids[0]}})
		}()
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("the print did not reach CUPS")
		}
		sixth := parseHeldReply(t, postHeldUpload(t, s, h, "sixth.png", pngBytes(t)))
		if exists(filepath.Join(prints, ids[0])) == false {
			t.Error("the file being printed was evicted")
		}
		if exists(filepath.Join(prints, ids[1])) {
			t.Error("the oldest file not being printed was not evicted")
		}
		for _, id := range ids[2:] {
			if !exists(filepath.Join(prints, id)) {
				t.Errorf("held file %s was evicted too", id)
			}
		}
		if !exists(filepath.Join(prints, sixth.ID)) {
			t.Error("the sixth file is not held")
		}
		close(release)
		if rec := <-printDone; rec.Code != http.StatusOK {
			t.Errorf("print: status %d, body %q", rec.Code, rec.Body.String())
		}
		if exists(filepath.Join(prints, ids[0])) {
			t.Error("the printed file stayed after CUPS took it")
		}
	})
}

// A second print of a held file while the first is on its way to CUPS, as two
// tabs or a repeated request send it, prints nothing.
func TestHeldFilePrintsOnce(t *testing.T) {
	f := twoJobs()
	var calls atomic.Int32
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	f.print = func(_, _, _ string, _ cups.JobOptions, doc io.Reader) (int, error) {
		io.Copy(io.Discard, doc)
		calls.Add(1)
		started <- struct{}{}
		<-release
		return 51, nil
	}
	s, h, _ := heldServer(t, f, &fakePDF{})
	id := parseHeldReply(t, postHeldUpload(t, s, h, "once.png", pngBytes(t))).ID
	form := url.Values{"printer": {"Virtual-MFC"}, "held": {id}}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- postTo(s, h, "/print", form) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("the print did not reach CUPS")
	}
	second := make(chan *httptest.ResponseRecorder, 1)
	go func() { second <- postTo(s, h, "/print", form) }()
	var rec *httptest.ResponseRecorder
	select {
	case rec = <-second:
	case <-time.After(3 * time.Second):
		t.Error("the second print was sent to CUPS too")
	}
	close(release)
	if rec == nil {
		rec = <-second
	}
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "being printed") {
		t.Errorf("the second print: %d %q, want 409", rec.Code, rec.Body.String())
	}
	if rec := <-first; rec.Code != http.StatusOK {
		t.Errorf("the first print: %d %q", rec.Code, rec.Body.String())
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("CUPS got the file %d times, want once", n)
	}
}

// A page too large to draw at the preview's resolution is drawn at the lower
// one that fits, and one that never fits says so.
func TestPreviewOfAHugePage(t *testing.T) {
	// The reader of a PDF and the drawing of one bound a page alike.
	if helper.MaxPixels != pdfMaxPixels {
		t.Errorf("helper.MaxPixels = %d, pdfMaxPixels = %d", helper.MaxPixels, pdfMaxPixels)
	}
	fits := 36
	pdf := &fakePDF{draw: func(_ context.Context, _ string, page, dpi int) (io.ReadCloser, error) {
		if dpi > fits || fits == 0 {
			return nil, &helper.PageTooLarge{Page: page, Fits: fits}
		}
		return io.NopCloser(bytes.NewReader(tinyJPEGBytes())), nil
	}}
	s, h, _ := heldServer(t, twoJobs(), pdf)
	id := parseHeldReply(t, postHeldUpload(t, s, h, "poster.pdf", []byte("%PDF-1.4\nposter\n"))).ID
	if rec := get(h, "/print/file/"+id+"/page/1"); rec.Code != http.StatusOK {
		t.Errorf("a huge page: %d %q", rec.Code, rec.Body.String())
	}
	if calls := pdf.drawCalls(); len(calls) != 2 || calls[1].dpi != 36 {
		t.Errorf("DrawPDF calls = %+v, want a second one at 36 dpi", calls)
	}
	fits = 0
	rec := get(h, "/print/file/"+id+"/page/1")
	if rec.Code != http.StatusUnprocessableEntity || rec.Body.String() != "This page is too large to show." {
		t.Errorf("a page that never fits: %d %q", rec.Code, rec.Body.String())
	}
}

func TestHeldFileBelongsToItsPerson(t *testing.T) {
	state := t.TempDir()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	deps := Deps{
		CUPS: twoJobs(), Store: db, Helpers: &fakePDF{},
		Desk: func(p Person) (DeskDeps, error) {
			if p.Name == "anna" || p.Name == "ben" {
				return DeskDeps{}, nil
			}
			return DeskDeps{}, errors.New("no such person")
		},
	}
	s := New(config.Config{Listen: "127.0.0.1:7631", User: "mika", StateDir: state}, deps, NewToken())
	byHeader(s)
	h := s.Handler()
	anna, ben := as(h, "anna"), as(h, "ben")

	rep := parseHeldReply(t, postHeldUpload(t, s, anna, "Anna.png", pngBytes(t)))
	if rec := get(anna, "/print/file/"+rep.ID+"/page/1"); rec.Code != http.StatusOK {
		t.Errorf("anna cannot read her own held page: %d", rec.Code)
	}

	unknown := strings.Repeat("0", 32)
	compare := func(name string, ask func(id string) *httptest.ResponseRecorder) {
		t.Helper()
		want := ask(unknown)
		got := ask(rep.ID)
		if got.Code != http.StatusNotFound || got.Code != want.Code || got.Body.String() != want.Body.String() {
			t.Errorf("%s of another person: %d %q, unknown: %d %q", name, got.Code, got.Body.String(), want.Code, want.Body.String())
		}
	}
	compare("page", func(id string) *httptest.ResponseRecorder {
		return get(ben, "/print/file/"+id+"/page/1")
	})
	compare("drop", func(id string) *httptest.ResponseRecorder {
		return postTo(s, ben, "/print/file/"+id+"/drop", nil)
	})
	compare("print", func(id string) *httptest.ResponseRecorder {
		return postTo(s, ben, "/print", url.Values{"printer": {"Virtual-MFC"}, "held": {id}})
	})
	if rec := get(anna, "/print/file/"+rep.ID+"/page/1"); rec.Code != http.StatusOK {
		t.Errorf("ben's attempts changed anna's held file: %d", rec.Code)
	}
	if rec := postTo(s, anna, "/print/file/"+rep.ID+"/drop", nil); rec.Code != http.StatusOK {
		t.Errorf("anna cannot drop her own held file: %d", rec.Code)
	}
}

func TestPreviewPage(t *testing.T) {
	pngData := pngBytes(t)
	jpegData := tinyJPEGBytes()

	t.Run("a PDF page is drawn at 80 dpi", func(t *testing.T) {
		pdf := &fakePDF{pages: 3}
		s, h, _ := heldServer(t, twoJobs(), pdf)
		rep := parseHeldReply(t, postHeldUpload(t, s, h, "Pages.pdf", []byte("%PDF-1.4\npages\n")))
		if rep.Pages != 3 || rep.Format != "application/pdf" {
			t.Fatalf("upload reply = %+v", rep)
		}
		rec := get(h, "/print/file/"+rep.ID+"/page/2")
		if rec.Code != http.StatusOK {
			t.Fatalf("page 2: status %d, body %q", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" && ct != "image/png" {
			t.Errorf("page Content-Type = %q", ct)
		}
		if rec.Header().Get("Cache-Control") != "private, max-age=1800" {
			t.Errorf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("X-Content-Type-Options = %q", rec.Header().Get("X-Content-Type-Options"))
		}
		if rec.Body.Len() == 0 {
			t.Error("page 2 came back empty")
		}
		calls := pdf.drawCalls()
		if len(calls) != 1 || calls[0].page != 2 || calls[0].dpi != 80 {
			t.Errorf("DrawPDF calls = %+v, want page 2 at 80 dpi", calls)
		}
		if rec := get(h, "/print/file/"+rep.ID+"/page/4"); rec.Code != http.StatusNotFound {
			t.Errorf("page past the end: status %d, want 404", rec.Code)
		}
		if rec := get(h, "/print/file/"+rep.ID+"/page/0"); rec.Code != http.StatusNotFound {
			t.Errorf("page 0: status %d, want 404", rec.Code)
		}
	})

	t.Run("a drawn page is served with the content type of its bytes", func(t *testing.T) {
		pdf := &fakePDF{pages: 1, draw: func(context.Context, string, int, int) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(pngData)), nil
		}}
		s, h, _ := heldServer(t, twoJobs(), pdf)
		rep := parseHeldReply(t, postHeldUpload(t, s, h, "Png.pdf", []byte("%PDF-1.4\nx\n")))
		rec := get(h, "/print/file/"+rep.ID+"/page/1")
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" {
			t.Errorf("png page: status %d, Content-Type %q", rec.Code, rec.Header().Get("Content-Type"))
		}
		if !bytes.Equal(rec.Body.Bytes(), pngData) {
			t.Error("the drawn PNG bytes changed")
		}
	})

	t.Run("pictures are page 1 as uploaded", func(t *testing.T) {
		s, h, _ := heldServer(t, twoJobs(), &fakePDF{})
		for _, tc := range []struct {
			name, format, ct string
			data             []byte
		}{
			{"pic.png", "image/png", "image/png", pngData},
			{"pic.jpg", "image/jpeg", "image/jpeg", jpegData},
		} {
			rep := parseHeldReply(t, postHeldUpload(t, s, h, tc.name, tc.data))
			if rep.Pages != 1 || rep.Format != tc.format {
				t.Errorf("%s: reply = %+v", tc.name, rep)
			}
			rec := get(h, "/print/file/"+rep.ID+"/page/1")
			if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != tc.ct {
				t.Errorf("%s: status %d, Content-Type %q", tc.name, rec.Code, rec.Header().Get("Content-Type"))
			}
			if !bytes.Equal(rec.Body.Bytes(), tc.data) {
				t.Errorf("%s: the picture bytes changed", tc.name)
			}
			if rec.Header().Get("Cache-Control") != "private, max-age=1800" {
				t.Errorf("%s: Cache-Control = %q", tc.name, rec.Header().Get("Cache-Control"))
			}
			if rec := get(h, "/print/file/"+rep.ID+"/page/2"); rec.Code != http.StatusNotFound {
				t.Errorf("%s: page 2 status %d, want 404", tc.name, rec.Code)
			}
		}
	})

	t.Run("a text file has one page without a picture", func(t *testing.T) {
		s, h, _ := heldServer(t, twoJobs(), &fakePDF{})
		rep := parseHeldReply(t, postHeldUpload(t, s, h, "notes.txt", []byte("Hello\nWorld\n")))
		if rep.Pages != 1 || rep.Format != "text/plain" {
			t.Fatalf("text reply = %+v", rep)
		}
		rec := get(h, "/print/file/"+rep.ID+"/page/1")
		if rec.Code != http.StatusNotFound {
			t.Errorf("text page: status %d, want 404", rec.Code)
		}
		if strings.HasPrefix(rec.Header().Get("Content-Type"), "image/") {
			t.Errorf("text page has image Content-Type %q", rec.Header().Get("Content-Type"))
		}
	})

	t.Run("pages are drawn one at a time", func(t *testing.T) {
		var mu sync.Mutex
		active, peak := 0, 0
		first := make(chan struct{})
		release := make(chan struct{})
		pdf := &fakePDF{pages: 2, draw: func(_ context.Context, _ string, page, _ int) (io.ReadCloser, error) {
			mu.Lock()
			active++
			if active > peak {
				peak = active
			}
			mu.Unlock()
			if page == 1 {
				close(first)
				<-release
			}
			mu.Lock()
			active--
			mu.Unlock()
			return io.NopCloser(bytes.NewReader(pngData)), nil
		}}
		s, h, _ := heldServer(t, twoJobs(), pdf)
		rep := parseHeldReply(t, postHeldUpload(t, s, h, "Slow.pdf", []byte("%PDF-1.4\nx\n")))
		done1 := make(chan struct{})
		done2 := make(chan struct{})
		go func() { get(h, "/print/file/"+rep.ID+"/page/1"); close(done1) }()
		<-first
		go func() { get(h, "/print/file/"+rep.ID+"/page/2"); close(done2) }()
		select {
		case <-done2:
			t.Fatal("the second page was drawn while the first was still drawing")
		case <-time.After(100 * time.Millisecond):
		}
		close(release)
		<-done1
		<-done2
		mu.Lock()
		defer mu.Unlock()
		if peak != 1 {
			t.Errorf("peak drawings = %d, want 1", peak)
		}
	})
}

func TestNoHelperNoPanel(t *testing.T) {
	t.Run("without pdftoppm", func(t *testing.T) {
		f := twoJobs()
		f.print = func(_, _, _ string, _ cups.JobOptions, doc io.Reader) (int, error) {
			io.Copy(io.Discard, doc)
			return 61, nil
		}
		s, h, _ := heldServer(t, f, helper.Set{})
		body := get(h, "/").Body.String()
		if !strings.Contains(body, `data-preview="false"`) {
			t.Error("the overview does not say in a data attribute that there is no preview")
		}
		if strings.Contains(body, `id="held"`) || strings.Contains(body, "print at once") {
			t.Error("the overview has the preview panel without pdftoppm")
		}
		if !strings.Contains(body, "/static/held.js") {
			t.Error("the overview does not load held.js")
		}
		// Printing a file works as it always did.
		rec := upload(s, h, printFields, "Plain.pdf", strings.NewReader("%PDF-1.4\nx\n"), -1)
		if rec.Code != http.StatusOK || rec.Body.String() != `Sent "Plain.pdf" to Brother as job 61.` {
			t.Errorf("print without pdftoppm: status %d, body %q", rec.Code, rec.Body.String())
		}
	})
	t.Run("with pdftoppm", func(t *testing.T) {
		s, h, _ := heldServer(t, twoJobs(), &fakePDF{})
		body := get(h, "/").Body.String()
		if !strings.Contains(body, `data-preview="true"`) {
			t.Error("the overview does not say in a data attribute that there is a preview")
		}
		for _, want := range []string{`id="held"`, "print at once", "/static/held.js"} {
			if !strings.Contains(body, want) {
				t.Errorf("the overview lacks %q with pdftoppm", want)
			}
		}
		scan := get(s.Handler(), "/scan").Body.String()
		if strings.Contains(scan, "/static/held.js") {
			t.Error("the Scan tab loads held.js")
		}
	})
}

func TestLockedPDF(t *testing.T) {
	pdf := &fakePDF{err: fmt.Errorf("pdfinfo: %w", helper.ErrLocked)}
	s, h, prints := heldServer(t, twoJobs(), pdf)
	rep := parseHeldReply(t, postHeldUpload(t, s, h, "Locked.pdf", []byte("%PDF-1.4\nlocked\n")))
	if rep.Pages != 0 || rep.Format != "application/pdf" || rep.Note != heldLockedNote {
		t.Fatalf("locked reply = %+v", rep)
	}
	if !exists(filepath.Join(prints, rep.ID)) {
		t.Fatal("the locked PDF was not kept")
	}
	if rec := get(h, "/print/file/"+rep.ID+"/page/1"); rec.Code != http.StatusNotFound {
		t.Errorf("page of locked PDF: status %d, want 404", rec.Code)
	}
	rec := postTo(s, h, "/print", url.Values{"printer": {"Virtual-MFC"}, "held": {rep.ID}})
	if rec.Code != http.StatusOK || rec.Body.String() != `Sent "Locked.pdf" to Brother as job 31.` {
		t.Errorf("printing locked PDF: status %d, body %q", rec.Code, rec.Body.String())
	}
	if exists(filepath.Join(prints, rep.ID)) {
		t.Error("the printed locked PDF stayed")
	}

	pdf.setErr(errors.New("Syntax Error: broken xref"))
	rep = parseHeldReply(t, postHeldUpload(t, s, h, "Broken.pdf", []byte("%PDF-1.4\nbroken\n")))
	if rep.Pages != 0 || rep.Note != heldUnreadableNote {
		t.Errorf("broken PDF reply = %+v", rep)
	}
	if rec := postTo(s, h, "/print", url.Values{"printer": {"Virtual-MFC"}, "held": {rep.ID}}); rec.Code != http.StatusOK {
		t.Errorf("printing broken PDF: status %d, body %q", rec.Code, rec.Body.String())
	}
}
