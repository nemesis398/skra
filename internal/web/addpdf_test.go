// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/escl"
	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/scan"
)

// pdfFake stands in for the Poppler programs the PDF page route draws with.
type pdfFake struct {
	mu        sync.Mutex
	pages     int
	locked    bool
	pagesErr  error
	sizeErr   error
	sizes     func(page int) (float64, float64, error)
	draw      func(ctx context.Context, pdf string, page, dpi int) (io.ReadCloser, error)
	picture   []byte
	calls     []pdfCall
	tempPath  string
	tempMode  os.FileMode
	askedSize []int
}

type pdfCall struct {
	Page, DPI int
}

func (f *pdfFake) Codes(context.Context, string) ([]helper.Code, error)      { return nil, nil }
func (f *pdfFake) Upright(context.Context, string) (int, bool, error)        { return 0, false, nil }
func (f *pdfFake) Words(context.Context, string, int) ([]helper.Word, error) { return nil, nil }

func (f *pdfFake) PDFPages(_ context.Context, pdf string) (int, error) {
	if fi, err := os.Stat(pdf); err == nil {
		f.mu.Lock()
		f.tempPath, f.tempMode = pdf, fi.Mode().Perm()
		f.mu.Unlock()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pagesErr != nil {
		return 0, f.pagesErr
	}
	if f.locked {
		return 0, fmt.Errorf("pdfinfo: %w", helper.ErrLocked)
	}
	return f.pages, nil
}

func (f *pdfFake) PDFPageSize(_ context.Context, _ string, page int) (float64, float64, error) {
	f.mu.Lock()
	f.askedSize = append(f.askedSize, page)
	f.mu.Unlock()
	if f.sizeErr != nil {
		return 0, 0, f.sizeErr
	}
	if f.sizes != nil {
		return f.sizes(page)
	}
	return 612, 792, nil
}

func (f *pdfFake) DrawPDF(ctx context.Context, _ string, page, dpi int) (io.ReadCloser, error) {
	f.mu.Lock()
	f.calls = append(f.calls, pdfCall{Page: page, DPI: dpi})
	draw := f.draw
	pic := f.picture
	f.mu.Unlock()
	if draw != nil {
		return draw(ctx, "", page, dpi)
	}
	return io.NopCloser(bytes.NewReader(pic)), nil
}

func (f *pdfFake) snapshot() (calls []pdfCall, tempPath string, tempMode os.FileMode, asked []int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pdfCall(nil), f.calls...), f.tempPath, f.tempMode, append([]int(nil), f.askedSize...)
}

// pdfUpload posts a multipart upload to /scan/pdf, with the session field
// first unless sessionFirst is false. A nil file sends no file part.
func pdfUpload(t *testing.T, s *Server, h http.Handler, fields [][2]string, filename string, file io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, kv := range fields {
		if err := mw.WriteField(kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	if file != nil {
		part, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(part, file); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/scan/pdf", &buf)
	req.Host = "127.0.0.1:7631"
	req.ContentLength = int64(buf.Len())
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Skra-Token", s.token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func pdfBytes(pages int) []byte {
	return []byte("%PDF-1.4\n%" + strings.Repeat("x", 64) + "\n")
}

func TestAddPDF(t *testing.T) {
	rig := newScanRig(t, 2, nil)
	fake := &pdfFake{pages: 3, picture: tinyJPEG(t)}
	rig.s.deps.Helpers = fake
	sess := rig.session(t, 2)
	rec := pdfUpload(t, rig.s, rig.h, [][2]string{{"session", sess.ID}}, "Krankenkasse.pdf", bytes.NewReader(pdfBytes(3)))
	if rec.Code != http.StatusAccepted || strings.TrimSpace(rec.Body.String()) != sess.ID {
		t.Fatalf("POST /scan/pdf: status %d, body %q", rec.Code, rec.Body.String())
	}
	if msg, _ := rig.waitDone(t, sess.ID); msg != "3 pages added." {
		t.Errorf("the job ended with %q, want 3 pages added.", msg)
	}
	pages := sess.PageList()
	if len(pages) != 5 {
		t.Fatalf("the scan holds %d pages, want 5", len(pages))
	}
	for i := 0; i < 2; i++ {
		if pages[i].DPI != 100 {
			t.Errorf("scanned page %d DPI = %d, want 100", i+1, pages[i].DPI)
		}
	}
	for i := 2; i < 5; i++ {
		if pages[i].DPI != 300 || pages[i].Width != 21 || pages[i].Height != 30 {
			t.Errorf("PDF page %d is %+v, want 300 dpi at 21x30", i+1, pages[i])
		}
	}
	calls, tempPath, tempMode, asked := fake.snapshot()
	if len(calls) != 3 || len(asked) != 3 {
		t.Fatalf("drew %d pages and asked %d sizes, want 3 each", len(calls), len(asked))
	}
	for i, c := range calls {
		if c.Page != i+1 || c.DPI != 300 || asked[i] != i+1 {
			t.Errorf("call %d = %+v, size page %d; want page %d at 300 dpi", i, c, asked[i], i+1)
		}
	}
	if sess.Scanner.URL != rig.url || sess.Scanner.Name != fakeScannerName {
		t.Errorf("scanner changed to %+v", sess.Scanner)
	}
	if tempMode != 0o600 {
		t.Errorf("the upload had mode %o, want 600", tempMode)
	}
	first, err := sess.PagePath(1)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(tempPath) != filepath.Dir(first) {
		t.Errorf("the upload lay in %s, want the session directory %s", filepath.Dir(tempPath), filepath.Dir(first))
	}
	if _, err := os.Stat(tempPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the upload is still there: %v", err)
	}
	ev := lastEvent(t, rig.s)
	if ev.Action != "scan.pdf" || !ev.OK || ev.Target != fakeScannerName || !strings.Contains(ev.Detail, "3 pages") || strings.Contains(ev.Detail, "Krankenkasse") {
		t.Errorf("event = %+v", ev)
	}
}

func TestAddPDFAlone(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	fake := &pdfFake{pages: 3, picture: tinyJPEG(t)}
	rig.s.deps.Helpers = fake
	rec := pdfUpload(t, rig.s, rig.h, [][2]string{{"session", ""}}, "Krankenkasse.pdf", bytes.NewReader(pdfBytes(3)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /scan/pdf: status %d, body %q", rec.Code, rec.Body.String())
	}
	id := strings.TrimSpace(rec.Body.String())
	if len(id) != 32 {
		t.Fatalf("answer %q, want a session ID", id)
	}
	if msg, _ := rig.waitDone(t, id); msg != "3 pages added." {
		t.Errorf("the job ended with %q, want 3 pages added.", msg)
	}
	sess, err := rig.s.deps.Scans.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	pages := sess.PageList()
	if len(pages) != 3 {
		t.Fatalf("the scan holds %d pages, want 3", len(pages))
	}
	for i, p := range pages {
		if p.DPI != 300 {
			t.Errorf("page %d DPI = %d, want 300", i+1, p.DPI)
		}
	}
	if sess.Scanner != (escl.Scanner{Name: "a PDF file"}) || sess.Settings.Resolution != 300 {
		t.Errorf("scanner = %+v, settings = %+v; want a PDF file at 300 dpi", sess.Scanner, sess.Settings)
	}
	ev := lastEvent(t, rig.s)
	if ev.Action != "scan.pdf" || !ev.OK || ev.Target != "a PDF file" || !strings.Contains(ev.Detail, "3 pages") || strings.Contains(ev.Detail, "Krankenkasse") {
		t.Errorf("event = %+v", ev)
	}
	body := get(rig.h, "/scan").Body.String()
	for _, want := range []string{`data-scan="pdf"`, `>add a PDF<`, `/static/addpdf.js`} {
		if !strings.Contains(body, want) {
			t.Errorf("the Scan page lacks %q", want)
		}
	}
	frag, err := rig.s.scanFragment(own(rig.s))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(frag, `data-scan="more"`) {
		t.Errorf("a scan begun by a PDF offers scan more:\n%s", frag)
	}
	if !strings.Contains(frag, "This scan began with a PDF file, so a scanner cannot add to it. Add another PDF.") {
		t.Errorf("the strip does not say a scanner cannot add to it:\n%s", frag)
	}
	form := rig.feeder(id)
	if rec := postTo(rig.s, rig.h, "/scan/start", form); rec.Code != http.StatusBadRequest || rec.Body.String() != "This scan began with a PDF file, so a scanner cannot add to it. Add another PDF." {
		t.Errorf("scan more on a PDF scan: status %d, body %q", rec.Code, rec.Body.String())
	}
}

func TestAddPDFRefusesOthers(t *testing.T) {
	t.Run("not a PDF", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		rig.s.deps.Helpers = &pdfFake{pages: 1, picture: tinyJPEG(t)}
		before, _ := rig.s.deps.Scans.List()
		rec := pdfUpload(t, rig.s, rig.h, [][2]string{{"session", ""}}, "a.pdf", strings.NewReader("MZ\x90\x00 not a pdf"))
		if rec.Code != http.StatusUnsupportedMediaType || rec.Body.String() != "Only a PDF can be added here." {
			t.Errorf("status %d, body %q", rec.Code, rec.Body.String())
		}
		if after, _ := rig.s.deps.Scans.List(); len(after) != len(before) {
			t.Errorf("a refused upload left a scan: %d before, %d after", len(before), len(after))
		}
	})
	t.Run("too large", func(t *testing.T) {
		old := maxPDFUpload
		maxPDFUpload = 100
		defer func() { maxPDFUpload = old }()
		rig := newScanRig(t, 1, nil)
		rig.s.deps.Helpers = &pdfFake{pages: 1, picture: tinyJPEG(t)}
		rec := pdfUpload(t, rig.s, rig.h, [][2]string{{"session", ""}}, "big.pdf", bytes.NewReader(append([]byte("%PDF-1.4\n"), bytes.Repeat([]byte("x"), 200)...)))
		if rec.Code != http.StatusRequestEntityTooLarge || rec.Body.String() != "PDF files up to 100 MB can be added." {
			t.Errorf("status %d, body %q", rec.Code, rec.Body.String())
		}
	})
	t.Run("locked", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		rig.s.deps.Helpers = &pdfFake{pages: 2, locked: true, picture: tinyJPEG(t)}
		before, _ := rig.s.deps.Scans.List()
		rec := pdfUpload(t, rig.s, rig.h, [][2]string{{"session", ""}}, "locked.pdf", bytes.NewReader(pdfBytes(2)))
		want := "This PDF is locked with a password. Remove it first, then add the file again."
		if rec.Code != http.StatusBadRequest || rec.Body.String() != want {
			t.Errorf("status %d, body %q, want %q", rec.Code, rec.Body.String(), want)
		}
		if after, _ := rig.s.deps.Scans.List(); len(after) != len(before) {
			t.Errorf("a locked PDF left a scan: %d before, %d after", len(before), len(after))
		}
	})
	t.Run("too many pages", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		rig.s.deps.Helpers = &pdfFake{pages: 201, picture: tinyJPEG(t)}
		rec := pdfUpload(t, rig.s, rig.h, [][2]string{{"session", ""}}, "long.pdf", bytes.NewReader(pdfBytes(201)))
		if rec.Code != http.StatusBadRequest || rec.Body.String() != "A PDF of up to 200 pages can be added." {
			t.Errorf("status %d, body %q", rec.Code, rec.Body.String())
		}
	})
	t.Run("no pages", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		rig.s.deps.Helpers = &pdfFake{pages: 0, picture: tinyJPEG(t)}
		rec := pdfUpload(t, rig.s, rig.h, [][2]string{{"session", ""}}, "empty.pdf", bytes.NewReader(pdfBytes(0)))
		if rec.Code != http.StatusBadRequest || rec.Body.String() != "This PDF has no pages." {
			t.Errorf("status %d, body %q", rec.Code, rec.Body.String())
		}
	})
	t.Run("page too large leaves those before", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		fake := &pdfFake{pages: 2, picture: tinyJPEG(t)}
		fake.sizes = func(page int) (float64, float64, error) {
			if page == 2 {
				return 100000, 100000, nil
			}
			return 612, 792, nil
		}
		rig.s.deps.Helpers = fake
		sess := rig.session(t, 1)
		rec := pdfUpload(t, rig.s, rig.h, [][2]string{{"session", sess.ID}}, "huge.pdf", bytes.NewReader(pdfBytes(2)))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("status %d, body %q", rec.Code, rec.Body.String())
		}
		msg, _ := rig.waitDone(t, sess.ID)
		if msg != "Page 2 of the PDF is too large to add." {
			t.Errorf("the job ended with %q", msg)
		}
		if n := len(sess.PageList()); n != 2 {
			t.Errorf("the scan holds %d pages, want the one before and the one added", n)
		}
	})
	t.Run("page size is not positive", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		fake := &pdfFake{pages: 1, picture: tinyJPEG(t)}
		fake.sizes = func(page int) (float64, float64, error) { return 0, 100, nil }
		rig.s.deps.Helpers = fake
		rec := pdfUpload(t, rig.s, rig.h, [][2]string{{"session", ""}}, "odd.pdf", bytes.NewReader(pdfBytes(1)))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("status %d, body %q", rec.Code, rec.Body.String())
		}
		id := strings.TrimSpace(rec.Body.String())
		if msg, _ := rig.waitDone(t, id); msg != "Page 1 of the PDF is too large to add." {
			t.Errorf("the job ended with %q", msg)
		}
		if _, err := rig.s.deps.Scans.Get(id); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a failed first PDF scan is still there: %v", err)
		}
	})
	t.Run("missing programs", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		rig.s.deps.Helpers = helper.Set{}
		rec := pdfUpload(t, rig.s, rig.h, [][2]string{{"session", ""}}, "a.pdf", bytes.NewReader(pdfBytes(1)))
		want := (&helper.Missing{Program: "pdftoppm"}).Error()
		if rec.Code != http.StatusConflict || rec.Body.String() != want {
			t.Errorf("status %d, body %q, want 409 %q", rec.Code, rec.Body.String(), want)
		}
		body := get(rig.h, "/scan").Body.String()
		if strings.Contains(body, `data-scan="pdf"`) || strings.Contains(body, "add a PDF") {
			t.Errorf("the Scan page offers a PDF without the programs:\n%s", body)
		}
	})
	t.Run("file before session", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		rig.s.deps.Helpers = &pdfFake{pages: 1, picture: tinyJPEG(t)}
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		part, err := mw.CreateFormFile("file", "a.pdf")
		if err != nil {
			t.Fatal(err)
		}
		part.Write(pdfBytes(1))
		mw.WriteField("session", "")
		mw.Close()
		req := httptest.NewRequest("POST", "/scan/pdf", &buf)
		req.Host = "127.0.0.1:7631"
		req.ContentLength = int64(buf.Len())
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("X-Skra-Token", rig.s.token)
		rec := httptest.NewRecorder()
		rig.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("file before session: status %d, body %q", rec.Code, rec.Body.String())
		}
		if after, _ := rig.s.deps.Scans.List(); len(after) != 0 {
			t.Errorf("the wrong order left a scan: %d", len(after))
		}
	})
}

func TestAddPDFStops(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	started := make(chan int, 4)
	canceled := make(chan bool, 1)
	picture := tinyJPEG(t)
	fake := &pdfFake{pages: 3, picture: picture}
	fake.draw = func(ctx context.Context, _ string, page, dpi int) (io.ReadCloser, error) {
		started <- page
		if page == 2 {
			<-ctx.Done()
			canceled <- errors.Is(ctx.Err(), context.Canceled)
			return nil, ctx.Err()
		}
		return io.NopCloser(bytes.NewReader(picture)), nil
	}
	rig.s.deps.Helpers = fake
	rec := pdfUpload(t, rig.s, rig.h, [][2]string{{"session", ""}}, "long.pdf", bytes.NewReader(pdfBytes(3)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d, body %q", rec.Code, rec.Body.String())
	}
	id := strings.TrimSpace(rec.Body.String())
	timeout := time.After(3 * time.Second)
	for page := 1; page <= 2; page++ {
		select {
		case got := <-started:
			if got != page {
				t.Fatalf("draw started page %d, want %d", got, page)
			}
		case <-timeout:
			t.Fatalf("page %d was not drawn within 3 s", page)
		}
	}
	stop := postTo(rig.s, rig.h, "/scan/"+id+"/stop", url.Values{})
	if stop.Code != http.StatusOK {
		t.Fatalf("stop: status %d, body %q", stop.Code, stop.Body.String())
	}
	select {
	case ok := <-canceled:
		if !ok {
			t.Error("the running draw was not canceled")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the running draw did not end within 3 s")
	}
	if msg, _, running, _ := own(rig.s).scanState(id); running || msg != "Stopped after 1 page." {
		t.Errorf("after stop: %q, running %t", msg, running)
	}
	if n := rig.pages(t, id); n != 1 {
		t.Errorf("the scan holds %d pages, want the one added before the stop", n)
	}
	_, tempPath, _, _ := fake.snapshot()
	if _, err := os.Stat(tempPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the upload is still there after a stop: %v", err)
	}
}

func TestAddPDFLeavesNothing(t *testing.T) {
	t.Run("after a good upload", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		fake := &pdfFake{pages: 2, picture: tinyJPEG(t)}
		rig.s.deps.Helpers = fake
		rec := pdfUpload(t, rig.s, rig.h, [][2]string{{"session", ""}}, "a.pdf", bytes.NewReader(pdfBytes(2)))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("status %d, body %q", rec.Code, rec.Body.String())
		}
		id := strings.TrimSpace(rec.Body.String())
		rig.waitDone(t, id)
		_, tempPath, _, _ := fake.snapshot()
		sess, err := rig.s.deps.Scans.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		p, err := sess.PagePath(1)
		if err != nil {
			t.Fatal(err)
		}
		// The scan is done a moment before its last write is.
		left := func() (names []string) {
			if _, err := os.Stat(tempPath); !errors.Is(err, os.ErrNotExist) {
				names = append(names, "the upload")
			}
			ents, err := os.ReadDir(filepath.Dir(p))
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range ents {
				if strings.HasSuffix(e.Name(), ".tmp") {
					names = append(names, e.Name())
				}
			}
			return names
		}
		for end := time.Now().Add(3 * time.Second); len(left()) > 0 && time.Now().Before(end); {
			time.Sleep(5 * time.Millisecond)
		}
		if names := left(); len(names) > 0 {
			t.Errorf("still in the session: %v", names)
		}
	})
	t.Run("after a refused upload", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		fake := &pdfFake{pages: 501, picture: tinyJPEG(t)}
		rig.s.deps.Helpers = fake
		before, _ := rig.s.deps.Scans.List()
		rec := pdfUpload(t, rig.s, rig.h, [][2]string{{"session", ""}}, "long.pdf", bytes.NewReader(pdfBytes(501)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status %d, body %q", rec.Code, rec.Body.String())
		}
		after, _ := rig.s.deps.Scans.List()
		if len(after) != len(before) {
			t.Errorf("a refused upload left a scan: %d before, %d after", len(before), len(after))
		}
		_, tempPath, _, _ := fake.snapshot()
		if tempPath == "" {
			t.Fatal("the fake never saw the upload")
		}
		if _, err := os.Stat(tempPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the upload is still there: %v", err)
		}
		if _, err := os.Stat(filepath.Dir(tempPath)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the scan directory made for the upload is still there: %v", err)
		}
	})
	t.Run("after a crash", func(t *testing.T) {
		dir := t.TempDir()
		st, err := scan.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		sess, err := st.New(escl.Scanner{Name: "Office"}, escl.Settings{Resolution: 100})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sess.AddPage(bytes.NewReader(tinyJPEG(t))); err != nil {
			t.Fatal(err)
		}
		f, err := sess.TempFile()
		if err != nil {
			t.Fatal(err)
		}
		name := f.Name()
		if _, err := f.Write(pdfBytes(1)); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("TempFile mode = %o, want 600", fi.Mode().Perm())
		}
		p, err := sess.PagePath(1)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Dir(name) != filepath.Dir(p) {
			t.Errorf("TempFile made %s, want it in the session directory %s", name, filepath.Dir(p))
		}
		st2, err := scan.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st2.Get(sess.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the upload left by a crash is still there: %v", err)
		}
	})
}

// TestAddPDFRoom: a PDF that cannot fit into the scan is refused before any
// page of it is looked at, and one that just fits is taken.
func TestAddPDFRoom(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	fake := &pdfFake{pages: 199, picture: tinyJPEG(t), sizeErr: errors.New("no drawing in this test")}
	rig.s.deps.Helpers = fake
	sess := rig.session(t, 2)
	rec := pdfUpload(t, rig.s, rig.h, [][2]string{{"session", sess.ID}}, "long.pdf", bytes.NewReader(pdfBytes(199)))
	want := "This PDF has 199 pages and this scan has 2 pages. A scan holds at most 200. Save this scan first, then add the file again."
	if rec.Code != http.StatusBadRequest || rec.Body.String() != want {
		t.Errorf("status %d, body %q, want 400 %q", rec.Code, rec.Body.String(), want)
	}
	if calls, _, _, asked := fake.snapshot(); len(calls) != 0 || len(asked) != 0 {
		t.Errorf("a refused PDF was drawn: %d drawings, %d sizes", len(calls), len(asked))
	}
	if n := len(sess.PageList()); n != 2 {
		t.Errorf("the scan holds %d pages, want the 2 it had", n)
	}

	fake.mu.Lock()
	fake.pages = 198
	fake.mu.Unlock()
	rec = pdfUpload(t, rig.s, rig.h, [][2]string{{"session", sess.ID}}, "fits.pdf", bytes.NewReader(pdfBytes(198)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("a PDF that fills the scan: status %d, body %q", rec.Code, rec.Body.String())
	}
	rig.waitDone(t, sess.ID)
}

// TestPDFPageCapIsTheScans: the most pages a PDF may hold is what a scan
// holds, which the scan package keeps to itself.
func TestPDFPageCapIsTheScans(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := rig.session(t, 0)
	picture := tinyJPEG(t)
	var err error
	n := 0
	for n <= pdfMaxPages {
		if _, err = sess.AddPage(bytes.NewReader(picture)); err != nil {
			break
		}
		n++
	}
	if n != pdfMaxPages || !errors.Is(err, scan.ErrTooManyPages) {
		t.Errorf("a scan took %d pages and then said %v, pdfMaxPages is %d", n, err, pdfMaxPages)
	}
}

func TestAddPDFKeepsKnownReasons(t *testing.T) {
	for _, known := range []error{scan.ErrTooManyPages, scan.ErrPageTooBig, scan.ErrNotJPEG} {
		msg, class := addPDFOutcome(context.Background(), fmt.Errorf("adding: %w", known), 3)
		if msg != known.Error() || class != "bad" {
			t.Errorf("%v: the job would end with %q (%q)", known, msg, class)
		}
	}
}
