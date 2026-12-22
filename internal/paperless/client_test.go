// SPDX-License-Identifier: AGPL-3.0-or-later

package paperless

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/paperless/fakepaperless"
)

// writeToken puts token in a 0600 file and returns its path.
func writeToken(t *testing.T, path, token string) string {
	t.Helper()
	if path == "" {
		path = filepath.Join(t.TempDir(), "token")
	}
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newClient(t *testing.T, f *fakepaperless.Fake) *Client {
	t.Helper()
	return New(f.URL(), writeToken(t, "", f.Token()), f.Client())
}

func newFake(t *testing.T) *fakepaperless.Fake {
	t.Helper()
	f := fakepaperless.New()
	t.Cleanup(f.Close)
	return f
}

var pdf = []byte("%PDF-1.4\n% a page\n%%EOF\n")

func TestListsFollowPagesAndSort(t *testing.T) {
	f := newFake(t)
	zeta, alpha, beta := f.AddDocumentType("zeta"), f.AddDocumentType("Alpha"), f.AddDocumentType("beta")
	kasse, amazon, bank := f.AddCorrespondent("Nordlicht Kasse"), f.AddCorrespondent("amazon"), f.AddCorrespondent("Bank")
	c := newClient(t, f)
	tests := []struct {
		name string
		list func(context.Context) ([]Item, error)
		want []Item
	}{
		{"document types", c.DocumentTypes, []Item{{alpha, "Alpha"}, {beta, "beta"}, {zeta, "zeta"}}},
		{"correspondents", c.Correspondents, []Item{{amazon, "amazon"}, {bank, "Bank"}, {kasse, "Nordlicht Kasse"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.list(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAccount(t *testing.T) {
	f := newFake(t)
	got, err := newClient(t, f).Account(t.Context())
	if err != nil || got != "mboehme" {
		t.Fatalf("Account = %q, %v", got, err)
	}
}

func TestCreateCorrespondentReusesATakenName(t *testing.T) {
	f := newFake(t)
	id := f.AddCorrespondent("Nordlicht Kasse")
	got, err := newClient(t, f).CreateCorrespondent(t.Context(), "  nordlicht kasse ")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != id || got.Name != "Nordlicht Kasse" {
		t.Fatalf("got %+v, want id %d", got, id)
	}
	if n := len(f.Correspondents()); n != 1 {
		t.Fatalf("%d correspondents", n)
	}
}

// TestCreateCorrespondentAfterARace is another tab creating the name between
// skrá's lookup and its create: Paperless answers the unique constraint and
// skrá uses the one that exists.
func TestCreateCorrespondentAfterARace(t *testing.T) {
	var lookups, creates atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			if lookups.Add(1) == 1 {
				io.WriteString(w, `{"count":0,"next":null,"previous":null,"results":[]}`)
				return
			}
			io.WriteString(w, `{"count":1,"next":null,"previous":null,"results":[{"id":41,"name":"Nordlicht Kasse"}]}`)
		case http.MethodPost:
			creates.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":"Object violates owner / name unique constraint"}`)
		}
	}))
	defer srv.Close()
	c := New(srv.URL, writeToken(t, "", "tok"), srv.Client())
	got, err := c.CreateCorrespondent(t.Context(), "nordlicht kasse")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != 41 || creates.Load() != 1 || lookups.Load() != 2 {
		t.Fatalf("got %+v after %d lookups and %d creates", got, lookups.Load(), creates.Load())
	}
}

func TestCreateCorrespondentAsksForAutoMatching(t *testing.T) {
	f := newFake(t)
	got, err := newClient(t, f).CreateCorrespondent(t.Context(), " Stadtwerke ")
	if err != nil {
		t.Fatal(err)
	}
	cs := f.Correspondents()
	if len(cs) != 1 || cs[0].Name != "Stadtwerke" || cs[0].MatchingAlgorithm != 6 || cs[0].ID != got.ID {
		t.Fatalf("got %+v, fake has %+v", got, cs)
	}
}

func TestCreateCorrespondentRefusesAnEmptyName(t *testing.T) {
	f := newFake(t)
	f.AddCorrespondent("Amazon")
	_, err := newClient(t, f).CreateCorrespondent(t.Context(), "   ")
	var pe *Error
	if !errors.As(err, &pe) || pe.Kind != Refused {
		t.Fatalf("err = %v", err)
	}
}

func TestUploadSendsTitleTypeAndCorrespondent(t *testing.T) {
	f := newFake(t)
	dt, co := f.AddDocumentType("Brief"), f.AddCorrespondent("Nordlicht Kasse")
	u := Upload{FileName: "skra-abc-1.pdf", Title: "Beitrag 2027", DocumentType: dt, Correspondent: co}
	task, err := newClient(t, f).Upload(t.Context(), u, bytes.NewReader(pdf), int64(len(pdf)))
	if err != nil {
		t.Fatal(err)
	}
	docs := f.Documents()
	if len(docs) != 1 {
		t.Fatalf("%d documents", len(docs))
	}
	d := docs[0]
	if d.Title != u.Title || d.DocumentType != dt || d.Correspondent != co || d.FileName != u.FileName || d.Size != int64(len(pdf)) || d.Task != task {
		t.Fatalf("document %+v, task %q", d, task)
	}
}

func TestUploadOmitsZeroIDs(t *testing.T) {
	f := newFake(t)
	if _, err := newClient(t, f).Upload(t.Context(), Upload{FileName: "a.pdf", Title: "A"}, bytes.NewReader(pdf), int64(len(pdf))); err != nil {
		t.Fatal(err)
	}
	if d := f.Documents()[0]; d.DocumentType != 0 || d.Correspondent != 0 {
		t.Fatalf("document %+v", d)
	}
}

func TestUploadPDFErrorIsNotSent(t *testing.T) {
	f := newFake(t)
	broken := errors.New("the disk is gone")
	_, err := newClient(t, f).Upload(t.Context(), Upload{FileName: "a.pdf"}, io.MultiReader(bytes.NewReader(pdf), errReader{broken}), int64(len(pdf))+10)
	var pe *Error
	if !errors.Is(err, broken) || errors.As(err, &pe) {
		t.Fatalf("err = %v", err)
	}
	if n := len(f.Documents()); n != 0 {
		t.Fatalf("%d documents", n)
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// pdfOf is a PDF of n pages as skrá writes them, as far as a page count goes.
func pdfOf(n int) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n<< /Type /Pages /Kids [] /Count " + strconv.Itoa(n) + " >>\n")
	for range n {
		b.WriteString("<< /Type /Page /Parent 2 0 R >>\n")
	}
	return b.Bytes()
}

func TestFindByFileName(t *testing.T) {
	f := newFake(t)
	f.FileAfter(300 * time.Millisecond)
	c := newClient(t, f)
	upload := func(name string, body []byte) {
		t.Helper()
		if _, err := c.Upload(t.Context(), Upload{FileName: name, Title: "T"}, bytes.NewReader(body), int64(len(body))); err != nil {
			t.Fatal(err)
		}
	}
	find := func(name string) []Document {
		t.Helper()
		docs, err := c.FindByFileName(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		return docs
	}
	upload("skra-abc-1.pdf", pdf)
	if docs := find("skra-abc-1.pdf"); len(docs) != 0 {
		t.Fatalf("found before filing: %+v", docs)
	}
	time.Sleep(400 * time.Millisecond)
	// A PDF with no page Paperless can count has a page count of null.
	if docs := find("skra-abc-1.pdf"); len(docs) != 1 || docs[0].ID != f.Documents()[0].ID || docs[0].Title != "T" || docs[0].Pages != 0 {
		t.Fatalf("after filing: %+v", docs)
	}
	// The archive serial number comes along, 0 when the document has none.
	if docs := find("skra-abc-1.pdf"); docs[0].ASN != 0 {
		t.Fatalf("a document without a number: %+v", docs)
	}
	f.SetDocumentASN(f.Documents()[0].ID, 123)
	if docs := find("skra-abc-1.pdf"); len(docs) != 1 || docs[0].ASN != 123 {
		t.Fatalf("after setting an ASN: %+v", docs)
	}
	if docs := find("skra-abc-2.pdf"); len(docs) != 0 {
		t.Fatalf("found another name: %+v", docs)
	}

	// A split stack: every part has the name, the lowest id comes first, the
	// case of the name does not matter, and a part not filed yet is missing.
	f.SplitNext(fakepaperless.Part{Pages: 2}, fakepaperless.Part{Pages: 3}, fakepaperless.Part{Pages: 5}, fakepaperless.Part{Pages: 1, Never: true}, fakepaperless.Part{Pages: 4, After: time.Hour})
	upload("skra-abc-2.pdf", pdfOf(10))
	time.Sleep(400 * time.Millisecond)
	docs := find("SKRA-ABC-2.PDF")
	all := f.Documents()
	if len(docs) != 3 || docs[0].ID != all[1].ID || docs[1].ID != all[2].ID || docs[2].ID != all[3].ID ||
		docs[0].Pages != 2 || docs[1].Pages != 3 || docs[2].Pages != 5 {
		t.Fatalf("split stack: %+v of %+v", docs, all)
	}
	// The page count is the PDF's own when the upload is not split.
	upload("skra-abc-3.pdf", pdfOf(7))
	time.Sleep(400 * time.Millisecond)
	if docs := find("skra-abc-3.pdf"); len(docs) != 1 || docs[0].Pages != 7 {
		t.Fatalf("one PDF of 7 pages: %+v", docs)
	}
}

func TestDocumentURL(t *testing.T) {
	c := New("https://paperless.example/", "", nil)
	if got := c.DocumentURL(7); got != "https://paperless.example/documents/7/details" {
		t.Fatalf("got %q", got)
	}
}

// slowPDF gives a first chunk, then blocks until ctx ends.
type slowPDF struct {
	ctx  context.Context
	sent bool
}

func (r *slowPDF) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, pdf), nil
	}
	<-r.ctx.Done()
	return 0, r.ctx.Err()
}

func closedPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return "https://" + addr
}

const badTypeBody = `{"document_type":["Invalid pk \"999999\" - object does not exist."]}`

// kindCase is one way to make a request fail.
type kindCase struct {
	name   string
	setup  func(t *testing.T, f *fakepaperless.Fake) *Client
	call   func(ctx context.Context, c *Client) error
	kind   Kind
	field  string
	detail string
}

func upload(u Upload) func(context.Context, *Client) error {
	return func(ctx context.Context, c *Client) error {
		_, err := c.Upload(ctx, u, bytes.NewReader(pdf), int64(len(pdf)))
		return err
	}
}

func switched(set func(f *fakepaperless.Fake)) func(*testing.T, *fakepaperless.Fake) *Client {
	return func(t *testing.T, f *fakepaperless.Fake) *Client {
		set(f)
		return newClient(t, f)
	}
}

func kindCases(token string) []kindCase {
	methods := []struct {
		name string
		call func(context.Context, *Client) error
	}{
		{"Account", func(ctx context.Context, c *Client) error { _, err := c.Account(ctx); return err }},
		{"DocumentTypes", func(ctx context.Context, c *Client) error { _, err := c.DocumentTypes(ctx); return err }},
		{"Correspondents", func(ctx context.Context, c *Client) error { _, err := c.Correspondents(ctx); return err }},
		{"CreateCorrespondent", func(ctx context.Context, c *Client) error { _, err := c.CreateCorrespondent(ctx, "Neu"); return err }},
		{"Upload", upload(Upload{FileName: "a.pdf"})},
		{"FindByFileName", func(ctx context.Context, c *Client) error { _, err := c.FindByFileName(ctx, "a.pdf"); return err }},
	}
	var cases []kindCase
	for _, m := range methods {
		cases = append(cases, kindCase{name: "refused token on " + m.name, setup: switched((*fakepaperless.Fake).RefuseToken), call: m.call, kind: TokenRefused})
	}
	return append(cases,
		kindCase{name: "closed port", setup: func(t *testing.T, f *fakepaperless.Fake) *Client {
			return New(closedPort(t), writeToken(t, "", f.Token()), f.Client())
		}, call: methods[0].call, kind: Unreachable},
		kindCase{name: "closed port on upload", setup: func(t *testing.T, f *fakepaperless.Fake) *Client {
			return New(closedPort(t), writeToken(t, "", f.Token()), f.Client())
		}, call: upload(Upload{FileName: "a.pdf"}), kind: Unreachable},
		// The fake speaks plain HTTP over an in-memory pipe, so the certificate
		// case needs a real TLS server whose self-signed certificate the
		// client's trust store does not hold. Nothing reaches its handler.
		kindCase{name: "untrusted certificate on upload", setup: func(t *testing.T, f *fakepaperless.Fake) *Client {
			reached := false
			srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
			srv.Config.ErrorLog = log.New(io.Discard, "", 0)
			t.Cleanup(func() {
				srv.Close()
				if reached {
					t.Error("a request passed the certificate check")
				}
			})
			return New(srv.URL, writeToken(t, "", f.Token()), &http.Client{})
		}, call: upload(Upload{FileName: "a.pdf"}), kind: Unreachable},
		kindCase{name: "type that does not exist", setup: switched(func(*fakepaperless.Fake) {}),
			call: upload(Upload{FileName: "a.pdf", DocumentType: 999999}), kind: BadField, field: "document_type", detail: `Invalid pk "999999" - object does not exist.`},
		kindCase{name: "correspondent that does not exist", setup: switched(func(*fakepaperless.Fake) {}),
			call: upload(Upload{FileName: "a.pdf", Correspondent: 999999}), kind: BadField, field: "correspondent", detail: `Invalid pk "999999" - object does not exist.`},
		kindCase{name: "recorded bad id body", setup: switched(func(f *fakepaperless.Fake) { f.Answer400(badTypeBody) }),
			call: upload(Upload{FileName: "a.pdf"}), kind: BadField, field: "document_type"},
		kindCase{name: "bad field naming the token", setup: switched(func(f *fakepaperless.Fake) { f.Answer400(`{"correspondent":["` + token + `"]}`) }),
			call: upload(Upload{FileName: "a.pdf"}), kind: BadField, field: "correspondent"},
		kindCase{name: "another 400", setup: switched(func(f *fakepaperless.Fake) { f.Answer400(`{"document":["File type text/plain not supported"]}`) }),
			call: upload(Upload{FileName: "a.pdf"}), kind: Refused, detail: "File type text/plain not supported"},
		kindCase{name: "a 400 naming the token", setup: switched(func(f *fakepaperless.Fake) { f.Answer400(`{"error":"bad token ` + token + `"}`) }),
			call: upload(Upload{FileName: "a.pdf"}), kind: Refused, detail: "bad token"},
		kindCase{name: "too big", setup: switched((*fakepaperless.Fake).TooBig), call: upload(Upload{FileName: "a.pdf"}), kind: TooBig},
		kindCase{name: "dropped after the body", setup: switched((*fakepaperless.Fake).DropAfterBody), call: upload(Upload{FileName: "a.pdf"}), kind: InDoubt},
		kindCase{name: "deadline mid-body", setup: switched(func(*fakepaperless.Fake) {}), call: func(ctx context.Context, c *Client) error {
			ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
			defer cancel()
			_, err := c.Upload(ctx, Upload{FileName: "a.pdf"}, &slowPDF{ctx: ctx}, int64(len(pdf))+10)
			return err
		}, kind: InDoubt},
	)
}

func TestKinds(t *testing.T) {
	for _, tc := range kindCases("") {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			err := tc.call(t.Context(), tc.setup(t, f))
			var pe *Error
			if !errors.As(err, &pe) {
				t.Fatalf("err = %v, want a *Error", err)
			}
			if pe.Kind != tc.kind || pe.Field != tc.field || !strings.Contains(pe.Detail, tc.detail) {
				t.Fatalf("got %s %q %q, want %s %q containing %q", pe.Kind, pe.Field, pe.Detail, tc.kind, tc.field, tc.detail)
			}
		})
	}
}

func TestTokenNeverInErrors(t *testing.T) {
	seen := map[Kind]bool{}
	// The fake's token is random per fake; each case names its own.
	for i := range kindCases("") {
		f := newFake(t)
		tc := kindCases(f.Token())[i]
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call(t.Context(), tc.setup(t, f))
			var pe *Error
			if !errors.As(err, &pe) {
				t.Fatalf("err = %v, want a *Error", err)
			}
			seen[pe.Kind] = true
			for _, s := range []string{err.Error(), fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err), fmt.Sprintf("%#v", *pe)} {
				if strings.Contains(s, f.Token()) {
					t.Fatalf("the token is in %q", s)
				}
			}
		})
	}
	for _, k := range []Kind{Unreachable, TokenRefused, Refused, TooBig, BadField, InDoubt} {
		if !seen[k] {
			t.Errorf("no case gave %s", k)
		}
	}
}

func TestRedirectToAnotherHostIsRefused(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"user":{"username":"mboehme"},"count":0,"next":null,"results":[]}`)
	}))
	defer target.Close()
	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.RequestURI(), http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	c := New(redirector.URL, writeToken(t, "", "tok"), redirector.Client())
	tests := []struct {
		name string
		call func() error
	}{
		{"Account", func() error { _, err := c.Account(t.Context()); return err }},
		{"CreateCorrespondent", func() error { _, err := c.CreateCorrespondent(t.Context(), "Neu"); return err }},
		{"Upload", func() error {
			_, err := c.Upload(t.Context(), Upload{FileName: "a.pdf"}, bytes.NewReader(pdf), int64(len(pdf)))
			return err
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			var pe *Error
			if !errors.As(err, &pe) || pe.Kind != Refused {
				t.Fatalf("err = %v, want Refused", err)
			}
			if n := hits.Load(); n != 0 {
				t.Fatalf("the other host got %d requests", n)
			}
		})
	}
}

func TestTokenIsReadPerRequest(t *testing.T) {
	f := newFake(t)
	path := writeToken(t, "", f.Token())
	c := New(f.URL(), path, f.Client())
	if _, err := c.Account(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.SetToken("rotated-token")
	var pe *Error
	if _, err := c.Account(t.Context()); !errors.As(err, &pe) || pe.Kind != TokenRefused {
		t.Fatalf("old token: err = %v", err)
	}
	writeToken(t, path, "rotated-token")
	if _, err := c.Account(t.Context()); err != nil {
		t.Fatalf("new token: %v", err)
	}
}

// zeros is n bytes of zeros without a buffer behind them.
type zeros struct{ n int64 }

func (z *zeros) Read(p []byte) (int, error) {
	if z.n <= 0 {
		return 0, io.EOF
	}
	k := min(int64(len(p)), z.n)
	clear(p[:k])
	z.n -= k
	return int(k), nil
}

func TestUploadStreams(t *testing.T) {
	const size = 50 << 20
	f := newFake(t)
	c := newClient(t, f)
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	start := ms.HeapAlloc
	var peak atomic.Uint64
	done := make(chan struct{})
	go func() {
		var ms runtime.MemStats
		for {
			select {
			case <-done:
				return
			case <-time.After(5 * time.Millisecond):
			}
			runtime.ReadMemStats(&ms)
			if ms.HeapAlloc > peak.Load() {
				peak.Store(ms.HeapAlloc)
			}
		}
	}()
	_, err := c.Upload(t.Context(), Upload{FileName: "big.pdf"}, &zeros{n: size}, size)
	close(done)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Documents()[0].Size; got != size {
		t.Fatalf("the fake got %d bytes", got)
	}
	if grew := int64(peak.Load()) - int64(start); grew > 20<<20 {
		t.Fatalf("the heap grew by %d MB", grew>>20)
	}
}

// TestEveryMethodSendsTheVersion pins Accept: the fake answers 406 without
// version 10, as Paperless does.
func TestEveryMethodSendsTheVersion(t *testing.T) {
	tests := []struct {
		name string
		call func(context.Context, *Client) error
	}{
		{"Account", func(ctx context.Context, c *Client) error { _, err := c.Account(ctx); return err }},
		{"DocumentTypes", func(ctx context.Context, c *Client) error { _, err := c.DocumentTypes(ctx); return err }},
		{"Correspondents", func(ctx context.Context, c *Client) error { _, err := c.Correspondents(ctx); return err }},
		{"CreateCorrespondent", func(ctx context.Context, c *Client) error { _, err := c.CreateCorrespondent(ctx, "Neu"); return err }},
		{"Upload", upload(Upload{FileName: "a.pdf", Title: "A"})},
		{"FindByFileName", func(ctx context.Context, c *Client) error { _, err := c.FindByFileName(ctx, "a.pdf"); return err }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(t.Context(), newClient(t, newFake(t))); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOver128CharactersIsRefusedWithTheReason(t *testing.T) {
	long := strings.Repeat("x", 129)
	tests := []struct {
		name   string
		call   func(context.Context, *Client) error
		detail string
	}{
		{"correspondent name", func(ctx context.Context, c *Client) error { _, err := c.CreateCorrespondent(ctx, long); return err },
			"name: Ensure this field has no more than 128 characters."},
		{"title", upload(Upload{FileName: "a.pdf", Title: long}), "title: Ensure this field has no more than 128 characters."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call(t.Context(), newClient(t, newFake(t)))
			var pe *Error
			if !errors.As(err, &pe) || pe.Kind != Refused || pe.Detail != tc.detail {
				t.Fatalf("err = %#v, want Refused %q", err, tc.detail)
			}
		})
	}
}

func TestBodySizeIsSentWhenKnown(t *testing.T) {
	type seen struct {
		length   int64
		encoding []string
	}
	got := make(chan seen, 1)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet:
			io.WriteString(w, `{"count":0,"next":null,"previous":null,"results":[]}`)
		case r.URL.Path == "/api/correspondents/":
			got <- seen{r.ContentLength, r.TransferEncoding}
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"id":5,"name":"Neu"}`)
		default:
			got <- seen{r.ContentLength, r.TransferEncoding}
			io.WriteString(w, `"task"`)
		}
	}))
	defer srv.Close()
	c := New(srv.URL, writeToken(t, "", "tok"), srv.Client())
	tests := []struct {
		name    string
		call    func(context.Context, *Client) error
		chunked bool
	}{
		{"create correspondent", func(ctx context.Context, c *Client) error { _, err := c.CreateCorrespondent(ctx, "Neu"); return err }, false},
		{"upload", upload(Upload{FileName: "a.pdf"}), false}, // Paperless reads a chunked upload as an empty form
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			s := <-got
			if chunked := s.length < 0 && slices.Contains(s.encoding, "chunked"); chunked != tc.chunked {
				t.Fatalf("Content-Length %d, Transfer-Encoding %v; want chunked %v", s.length, s.encoding, tc.chunked)
			}
			if !tc.chunked && s.length <= 0 {
				t.Fatalf("Content-Length %d", s.length)
			}
		})
	}
}

func TestAnswerThatIsNotJSONGivesTheStatus(t *testing.T) {
	tests := []struct {
		name   string
		status int
		ctype  string
		body   string
		detail string
	}{
		{"html 404", http.StatusNotFound, "text/html", "<html><body><h1>Not Found</h1></body></html>", "Paperless answered 404 Not Found"},
		{"html 400", http.StatusBadRequest, "text/html", "<html><title>Bad Request</title></html>", "Paperless answered 400 Bad Request"},
		{"json 404", http.StatusNotFound, "application/json", `{"detail":"Not found."}`, "answer 404: Not found."},
		{"json 400", http.StatusBadRequest, "application/json", `{"error":"no"}`, "no"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.ctype)
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			_, err := New(srv.URL, writeToken(t, "", "tok"), srv.Client()).Account(t.Context())
			var pe *Error
			if !errors.As(err, &pe) || pe.Kind != Refused || pe.Detail != tc.detail {
				t.Fatalf("err = %#v, want Refused %q", err, tc.detail)
			}
			if strings.Contains(err.Error(), "<") {
				t.Fatalf("HTML in %q", err.Error())
			}
		})
	}
}

// TestUploadSendsItsLength: the request carries a Content-Length that is
// the number of body bytes, and the document part holds the PDF as given.
func TestUploadSendsItsLength(t *testing.T) {
	var (
		declared, read int64 = -2, -2
		got            []byte
		name, title    string
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		declared = r.ContentLength
		body, err := io.ReadAll(r.Body)
		read = int64(len(body))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			data, _ := io.ReadAll(part)
			switch part.FormName() {
			case "document":
				got, name = data, part.FileName()
			case "title":
				title = string(data)
			}
		}
		io.WriteString(w, `"task-1"`)
	}))
	defer srv.Close()
	c := New(srv.URL, writeToken(t, "", "tok"), srv.Client())
	task, err := c.Upload(t.Context(), Upload{FileName: "a.pdf", Title: "A"}, bytes.NewReader(pdf), int64(len(pdf)))
	if err != nil {
		t.Fatal(err)
	}
	if task != "task-1" {
		t.Errorf("task = %q", task)
	}
	if declared < 0 || declared != read {
		t.Errorf("Content-Length %d, the server read %d bytes", declared, read)
	}
	if !bytes.Equal(got, pdf) || name != "a.pdf" || title != "A" {
		t.Errorf("document %q %q (%q), title %q", got, name, pdf, title)
	}
}

// TestUploadSizeMustMatch: a size other than the length of the reader is an
// error and files nothing.
func TestUploadSizeMustMatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int64
	}{
		{"size too small", int64(len(pdf)) - 3},
		{"size too large", int64(len(pdf)) + 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			_, err := newClient(t, f).Upload(t.Context(), Upload{FileName: "a.pdf"}, bytes.NewReader(pdf), tc.size)
			if err == nil {
				t.Fatal("no error")
			}
			// A PDF of the wrong size is skrá's own fault, found before the
			// body ended: a clean refusal, never in doubt.
			var pe *Error
			if errors.As(err, &pe) {
				t.Errorf("err = %v (%v), want a PDF read error", err, pe.Kind)
			}
			if tc.size > int64(len(pdf)) && !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf("err = %v, want io.ErrUnexpectedEOF for a PDF shorter than its size", err)
			}
			if n := len(f.Documents()); n != 0 {
				t.Fatalf("%d documents", n)
			}
		})
	}
}

func TestByASN(t *testing.T) {
	f := newFake(t)
	id := f.AddDocument("Beitrag", 123)
	f.AddDocument("Andere", 456)
	c := newClient(t, f)
	doc, ok, err := c.ByASN(t.Context(), 123)
	if err != nil || !ok || doc.ID != id || doc.Title != "Beitrag" || doc.Pages != 1 || doc.ASN != 123 {
		t.Fatalf("ByASN(123) = %+v, %v, %v; want id %d", doc, ok, err, id)
	}
	if doc, ok, err := c.ByASN(t.Context(), 999); err != nil || ok || doc != (Document{}) {
		t.Fatalf("ByASN(999) = %+v, %v, %v; want none", doc, ok, err)
	}
}

func TestHighestASN(t *testing.T) {
	f := newFake(t)
	for _, asn := range []int{0, 100, 150, 200, 500} {
		f.AddDocument("Doc", asn)
	}
	c := newClient(t, f)
	for _, tc := range []struct {
		from, to, want int
	}{
		{1, 999, 500},
		{100, 200, 200},
		{151, 199, 0},
		{1, 99, 0},
		{201, 499, 0},
	} {
		got, err := c.HighestASN(t.Context(), tc.from, tc.to)
		if err != nil || got != tc.want {
			t.Errorf("HighestASN(%d, %d) = %d, %v; want %d", tc.from, tc.to, got, err, tc.want)
		}
	}
	f.RefuseToken()
	if _, err := c.HighestASN(t.Context(), 1, 999); err == nil {
		t.Error("HighestASN with a refused token gave no error")
	}
}
