// SPDX-License-Identifier: AGPL-3.0-or-later

package fakepaperless

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nemesis398/skra/internal/paperless"
)

// call sends one request to f with its token unless auth says otherwise and
// returns the status and the body.
func call(t *testing.T, f *Fake, method, path, auth, ctype string, body io.Reader) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, f.URL()+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	req.Header.Set("Accept", "application/json; version=10")
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := f.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(data)
}

func token(f *Fake) string { return "Token " + f.Token() }

// document builds a post_document body with the given fields and a small file.
func document(t *testing.T, name string, fields map[string]string) (string, io.Reader) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	part, err := mw.CreateFormFile("document", name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte("%PDF-1.4 fake")); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return mw.FormDataContentType(), &buf
}

func TestTokenIsRequired(t *testing.T) {
	f := New()
	defer f.Close()
	tests := []struct {
		name string
		auth string
		want int
	}{
		{"no header", "", http.StatusUnauthorized},
		{"wrong token", "Token nope", http.StatusUnauthorized},
		{"its token", token(f), http.StatusOK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, body := call(t, f, http.MethodGet, "/api/ui_settings/", tc.auth, "", nil)
			if got != tc.want {
				t.Fatalf("status %d, want %d (%s)", got, tc.want, body)
			}
		})
	}
}

func TestRefuseToken(t *testing.T) {
	f := New()
	defer f.Close()
	f.RefuseToken()
	if got, _ := call(t, f, http.MethodGet, "/api/ui_settings/", token(f), "", nil); got != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", got)
	}
}

func TestAccountName(t *testing.T) {
	f := New()
	defer f.Close()
	_, body := call(t, f, http.MethodGet, "/api/ui_settings/", token(f), "", nil)
	var got struct {
		User struct {
			Username string `json:"username"`
		} `json:"user"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got.User.Username != "mboehme" {
		t.Fatalf("username %q", got.User.Username)
	}
}

func TestListsPageInTwos(t *testing.T) {
	tests := []struct {
		name string
		path string
		add  func(f *Fake, name string) int
	}{
		{"document types", "/api/document_types/", (*Fake).AddDocumentType},
		{"correspondents", "/api/correspondents/", (*Fake).AddCorrespondent},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := New()
			defer f.Close()
			for _, n := range []string{"a", "b", "c"} {
				tc.add(f, n)
			}
			type page struct {
				Count   int     `json:"count"`
				Next    *string `json:"next"`
				Results []struct {
					ID   int    `json:"id"`
					Name string `json:"name"`
				} `json:"results"`
			}
			var p1, p2 page
			_, body := call(t, f, http.MethodGet, tc.path, token(f), "", nil)
			if err := json.Unmarshal([]byte(body), &p1); err != nil {
				t.Fatal(err)
			}
			if p1.Count != 3 || len(p1.Results) != 2 || p1.Next == nil || !strings.HasSuffix(*p1.Next, "page=2") {
				t.Fatalf("page 1: %s", body)
			}
			_, body = call(t, f, http.MethodGet, tc.path+"?page=2", token(f), "", nil)
			if err := json.Unmarshal([]byte(body), &p2); err != nil {
				t.Fatal(err)
			}
			if len(p2.Results) != 1 || p2.Next != nil || p2.Results[0].Name != "c" {
				t.Fatalf("page 2: %s", body)
			}
		})
	}
}

func TestPostDocumentFilesAfter(t *testing.T) {
	f := New()
	defer f.Close()
	f.FileAfter(300 * time.Millisecond)
	dt := f.AddDocumentType("Brief")
	ctype, body := document(t, "skra-x-1.pdf", map[string]string{"title": "Brief", "document_type": "1"})
	status, answer := call(t, f, http.MethodPost, "/api/documents/post_document/", token(f), ctype, body)
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, answer)
	}
	var task string
	if err := json.Unmarshal([]byte(answer), &task); err != nil || task == "" {
		t.Fatalf("task %q: %v", answer, err)
	}
	search := "/api/documents/?original_filename__iexact=SKRA-X-1.pdf"
	count := func() int {
		_, body := call(t, f, http.MethodGet, search, token(f), "", nil)
		var p struct {
			Count int `json:"count"`
		}
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			t.Fatal(err)
		}
		return p.Count
	}
	if n := count(); n != 0 {
		t.Fatalf("found %d before filing", n)
	}
	docs := f.Documents()
	if len(docs) != 1 || docs[0].Filed || docs[0].Title != "Brief" || docs[0].DocumentType != dt || docs[0].FileName != "skra-x-1.pdf" || docs[0].Task != task {
		t.Fatalf("documents before filing: %+v", docs)
	}
	time.Sleep(400 * time.Millisecond)
	if n := count(); n != 1 {
		t.Fatalf("found %d after filing", n)
	}
	if !f.Documents()[0].Filed {
		t.Fatal("not filed")
	}
}

func TestNeverFile(t *testing.T) {
	f := New()
	defer f.Close()
	f.NeverFile()
	ctype, body := document(t, "a.pdf", nil)
	if status, _ := call(t, f, http.MethodPost, "/api/documents/post_document/", token(f), ctype, body); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	if _, body := call(t, f, http.MethodGet, "/api/documents/?original_filename__iexact=a.pdf", token(f), "", nil); !strings.Contains(body, `"count":0`) {
		t.Fatalf("search: %s", body)
	}
}

func TestPostDocumentRefusesUnknownIDs(t *testing.T) {
	tests := []struct {
		field string
		want  string
	}{
		{"document_type", `{"document_type":["Invalid pk \"999999\" - object does not exist."]}`},
		{"correspondent", `{"correspondent":["Invalid pk \"999999\" - object does not exist."]}`},
	}
	for _, tc := range tests {
		t.Run(tc.field, func(t *testing.T) {
			f := New()
			defer f.Close()
			ctype, body := document(t, "a.pdf", map[string]string{tc.field: "999999"})
			status, answer := call(t, f, http.MethodPost, "/api/documents/post_document/", token(f), ctype, body)
			if status != http.StatusBadRequest || answer != tc.want {
				t.Fatalf("got %d %s", status, answer)
			}
			if n := len(f.Documents()); n != 0 {
				t.Fatalf("%d documents", n)
			}
		})
	}
}

func TestSwitchesOnPostDocument(t *testing.T) {
	tests := []struct {
		name   string
		set    func(f *Fake)
		status int
		body   string
		docs   int
	}{
		{"answer 400", func(f *Fake) { f.Answer400(`{"error":"no"}`) }, http.StatusBadRequest, `{"error":"no"}`, 0},
		{"too big", (*Fake).TooBig, http.StatusRequestEntityTooLarge, "", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := New()
			defer f.Close()
			tc.set(f)
			ctype, body := document(t, "a.pdf", nil)
			status, answer := call(t, f, http.MethodPost, "/api/documents/post_document/", token(f), ctype, body)
			if status != tc.status || answer != tc.body {
				t.Fatalf("got %d %q", status, answer)
			}
			if n := len(f.Documents()); n != tc.docs {
				t.Fatalf("%d documents", n)
			}
		})
	}
}

func TestDropAfterBodyKeepsTheDocument(t *testing.T) {
	f := New()
	defer f.Close()
	f.DropAfterBody()
	ctype, body := document(t, "a.pdf", nil)
	req, err := http.NewRequest(http.MethodPost, f.URL()+"/api/documents/post_document/", body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", token(f))
	req.Header.Set("Accept", "application/json; version=10")
	req.Header.Set("Content-Type", ctype)
	resp, err := f.Client().Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatalf("got an answer %d", resp.StatusCode)
	}
	if n := len(f.Documents()); n != 1 {
		t.Fatalf("%d documents", n)
	}
}

func TestTakenCorrespondentName(t *testing.T) {
	f := New()
	defer f.Close()
	taken := `{"error":"Object violates owner / name unique constraint"}`
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"Amazon", http.StatusCreated, ""},
		{"Amazon", http.StatusBadRequest, taken},
		{" Amazon ", http.StatusBadRequest, taken},
		{"amazon", http.StatusCreated, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{"name": tc.name, "matching_algorithm": 6})
			status, answer := call(t, f, http.MethodPost, "/api/correspondents/", token(f), "application/json", bytes.NewReader(body))
			if status != tc.status || (tc.body != "" && answer != tc.body) {
				t.Fatalf("got %d %s", status, answer)
			}
		})
	}
	if n := len(f.Correspondents()); n != 2 {
		t.Fatalf("%d correspondents, want Amazon and amazon", n)
	}
	_, answer := call(t, f, http.MethodGet, "/api/correspondents/?name__iexact=AMAZON", token(f), "", nil)
	if !strings.Contains(answer, `"count":2`) {
		t.Fatalf("name__iexact: %s", answer)
	}
}

func TestCorrespondentMatchingAlgorithm(t *testing.T) {
	tests := []struct {
		name string
		body string
		want int
	}{
		{"not given is Any", `{"name":"Amazon"}`, 1},
		{"auto", `{"name":"Amazon","matching_algorithm":6}`, 6},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := New()
			defer f.Close()
			status, answer := call(t, f, http.MethodPost, "/api/correspondents/", token(f), "application/json", strings.NewReader(tc.body))
			if status != http.StatusCreated {
				t.Fatalf("got %d %s", status, answer)
			}
			cs := f.Correspondents()
			if len(cs) != 1 || cs[0].MatchingAlgorithm != tc.want || cs[0].Name != "Amazon" {
				t.Fatalf("correspondents %+v", cs)
			}
		})
	}
}

func TestAcceptMustNameVersion10(t *testing.T) {
	tests := []struct {
		name   string
		accept string
		want   int
	}{
		{"missing", "", http.StatusNotAcceptable},
		{"another version", "application/json; version=9", http.StatusNotAcceptable},
		{"no version", "application/json", http.StatusNotAcceptable},
		{"version 10", "application/json; version=10", http.StatusOK},
		{"version 10 among others", "text/html, application/json; version=10", http.StatusOK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := New()
			defer f.Close()
			req, err := http.NewRequest(http.MethodGet, f.URL()+"/api/ui_settings/", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", token(f))
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}
			resp, err := f.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("status %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}

func TestLongTitleAndNameAreRefused(t *testing.T) {
	long, most := strings.Repeat("ä", 129), strings.Repeat("ä", 128)
	post := func(t *testing.T, f *Fake, title string) (int, string) {
		ctype, body := document(t, "a.pdf", map[string]string{"title": title})
		return call(t, f, http.MethodPost, "/api/documents/post_document/", token(f), ctype, body)
	}
	create := func(t *testing.T, f *Fake, name string) (int, string) {
		body, _ := json.Marshal(map[string]any{"name": name})
		return call(t, f, http.MethodPost, "/api/correspondents/", token(f), "application/json", bytes.NewReader(body))
	}
	tests := []struct {
		name   string
		send   func(*testing.T, *Fake, string) (int, string)
		value  string
		status int
		body   string
	}{
		{"title over 128", post, long, http.StatusBadRequest, `{"title":["Ensure this field has no more than 128 characters."]}`},
		{"title of 128", post, most, http.StatusOK, ""},
		{"name over 128", create, long, http.StatusBadRequest, `{"name":["Ensure this field has no more than 128 characters."]}`},
		{"name of 128", create, most, http.StatusCreated, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := New()
			defer f.Close()
			status, answer := tc.send(t, f, tc.value)
			if status != tc.status || (tc.body != "" && strings.TrimSpace(answer) != tc.body) {
				t.Fatalf("got %d %s", status, answer)
			}
			if tc.status != http.StatusBadRequest {
				return
			}
			if n := len(f.Documents()) + len(f.Correspondents()); n != 0 {
				t.Fatalf("%d objects kept", n)
			}
		})
	}
}

func TestFilingSwitches(t *testing.T) {
	none := func(*Fake) {}
	tests := []struct {
		name          string
		before, after func(f *Fake)
		filed         bool
	}{
		{"never", (*Fake).NeverFile, none, false},
		{"never, then resumed", func(f *Fake) { f.NeverFile(); f.ResumeFiling() }, none, true},
		{"never, resumed after the post", (*Fake).NeverFile, (*Fake).ResumeFiling, true},
		{"after an hour", func(f *Fake) { f.FileAfter(time.Hour) }, none, false},
		{"after an hour, then now", func(f *Fake) { f.FileAfter(time.Hour) }, (*Fake).FileNow, true},
		{"never, then now", (*Fake).NeverFile, (*Fake).FileNow, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := New()
			defer f.Close()
			tc.before(f)
			ctype, body := document(t, "a.pdf", nil)
			if status, answer := call(t, f, http.MethodPost, "/api/documents/post_document/", token(f), ctype, body); status != http.StatusOK {
				t.Fatalf("status %d: %s", status, answer)
			}
			tc.after(f)
			_, answer := call(t, f, http.MethodGet, "/api/documents/?original_filename__iexact=a.pdf", token(f), "", nil)
			if got := strings.Contains(answer, `"count":1`); got != tc.filed {
				t.Fatalf("found = %v, want %v: %s", got, tc.filed, answer)
			}
			if got := f.Documents()[0].Filed; got != tc.filed {
				t.Fatalf("Filed = %v, want %v", got, tc.filed)
			}
		})
	}
}

// TestFakeRunsInsideSynctest drives the fake and the real client in one
// bubble, so filing follows the bubble's clock.
func TestFakeRunsInsideSynctest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	synctest.Test(t, func(t *testing.T) {
		f := New()
		defer f.Close()
		f.FileAfter(time.Hour)
		if err := os.WriteFile(path, []byte(f.Token()), 0o600); err != nil {
			t.Fatal(err)
		}
		c := paperless.New(f.URL(), path, f.Client())
		if _, err := c.Upload(t.Context(), paperless.Upload{FileName: "skra-a-1.pdf"}, strings.NewReader("%PDF-1.4"), 8); err != nil {
			t.Fatal(err)
		}
		if docs, err := c.FindByFileName(t.Context(), "skra-a-1.pdf"); err != nil || len(docs) > 0 {
			t.Fatalf("before an hour: found %+v, %v", docs, err)
		}
		time.Sleep(time.Hour)
		docs, err := c.FindByFileName(t.Context(), "skra-a-1.pdf")
		if err != nil || len(docs) != 1 || docs[0].ID != f.Documents()[0].ID {
			t.Fatalf("after an hour: %+v, %v", docs, err)
		}
	})
}

// TestPostDocumentWithoutLengthIsRefused: Paperless reads a body of unknown
// length as an empty form, so the fake answers 400 and files nothing.
func TestPostDocumentWithoutLengthIsRefused(t *testing.T) {
	f := New()
	defer f.Close()
	ctype, body := document(t, "a.pdf", nil)
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		body io.Reader
	}{
		{"multi reader", io.MultiReader(bytes.NewReader(data))},
		{"pipe", func() io.Reader {
			pr, pw := io.Pipe()
			go func() { pw.Write(data); pw.Close() }()
			return pr
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, f.URL()+"/api/documents/post_document/", tc.body)
			if err != nil {
				t.Fatal(err)
			}
			// NewRequest leaves ContentLength 0 for these readers: the
			// transport sends them chunked.
			req.Header.Set("Authorization", token(f))
			req.Header.Set("Accept", "application/json; version=10")
			req.Header.Set("Content-Type", ctype)
			resp, err := f.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			answer, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(answer), "No file was submitted.") {
				t.Fatalf("status %d: %s", resp.StatusCode, answer)
			}
			if n := len(f.Documents()); n != 0 {
				t.Fatalf("%d documents", n)
			}
		})
	}
}

// TestPageCounterCountsAcrossWrites: the pages of a PDF are counted however
// the bytes come, and the page tree is not a page.
func TestPageCounterCountsAcrossWrites(t *testing.T) {
	pdf := "%PDF-1.4\n<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>\n<< /Type /Page /Parent 2 0 R >>\n<< /Type /Page /Parent 2 0 R >>\n"
	for _, chunk := range []int{1, 5, 13, len(pdf)} {
		var c pageCounter
		for i := 0; i < len(pdf); i += chunk {
			if _, err := c.Write([]byte(pdf[i:min(i+chunk, len(pdf))])); err != nil {
				t.Fatal(err)
			}
		}
		if c.n != 2 {
			t.Errorf("chunks of %d: %d pages, want 2", chunk, c.n)
		}
	}
}

// A search answers only the fields it names, and the newest document first,
// as Paperless does by default.
func TestSearchAnswersTheNamedFieldsNewestFirst(t *testing.T) {
	f := New()
	defer f.Close()
	f.SplitNext(Part{Pages: 2}, Part{Pages: 3})
	ctype, body := document(t, "a.pdf", map[string]string{"title": "T"})
	if status, _ := call(t, f, http.MethodPost, "/api/documents/post_document/", token(f), ctype, body); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	var p struct {
		Results []map[string]any `json:"results"`
	}
	search := func(q string) {
		t.Helper()
		_, body := call(t, f, http.MethodGet, "/api/documents/?original_filename__iexact=a.pdf&page_size=10"+q, token(f), "", nil)
		p.Results = nil
		if err := json.Unmarshal([]byte(body), &p); err != nil || len(p.Results) != 2 {
			t.Fatalf("search %q: %v, %s", q, err, body)
		}
	}
	search("&fields=id,page_count")
	if len(p.Results[0]) != 2 || p.Results[0]["page_count"] == nil || p.Results[0]["title"] != nil {
		t.Errorf("answer to fields=id,page_count: %v", p.Results[0])
	}
	if first, second := p.Results[0]["id"].(float64), p.Results[1]["id"].(float64); first < second {
		t.Errorf("ids %v then %v, want the newest first", first, second)
	}
	search("&fields=id")
	if len(p.Results[0]) != 1 {
		t.Errorf("answer to fields=id: %v", p.Results[0])
	}
	search("")
	if len(p.Results[0]) < 4 {
		t.Errorf("answer without fields: %v", p.Results[0])
	}
}
