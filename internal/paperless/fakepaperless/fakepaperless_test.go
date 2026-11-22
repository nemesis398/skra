// SPDX-License-Identifier: AGPL-3.0-or-later

package fakepaperless

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"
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
