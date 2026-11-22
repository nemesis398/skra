// SPDX-License-Identifier: AGPL-3.0-or-later

// Package fakepaperless is a Paperless-ngx for tests. It answers the parts of
// the API skrá uses the way Paperless 3.3.4 answered them when probed on
// 2026-11-22: the account in ui_settings, the lists in pages, a case-sensitive
// owner/name check on new correspondents, matching_algorithm 1 when none is
// given, and the 400 for an id that does not exist.
package fakepaperless

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// pageSize is how many objects a list answers per page, small so that tests
// see paging.
const pageSize = 2

// Doc is a document posted to the fake.
type Doc struct {
	ID            int
	Title         string
	DocumentType  int
	Correspondent int
	FileName      string // the upload's file name, Paperless's original_file_name
	Size          int64  // bytes of the file
	Task          string // the task id the upload was answered with
	Filed         bool   // whether a search finds it yet
}

// Correspondent is a correspondent in the fake.
type Correspondent struct {
	ID                int
	Name              string
	MatchingAlgorithm int
}

type object struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type doc struct {
	Doc
	at time.Time
}

// Fake is a Paperless behind an httptest TLS server.
type Fake struct {
	srv *httptest.Server

	mu             sync.Mutex
	token          string
	types          []object
	correspondents []Correspondent
	docs           []doc
	nextID         int
	fileAfter      time.Duration
	neverFile      bool
	refuseToken    bool
	answer400      string
	dropAfterBody  bool
	tooBig         bool
}

// New starts a fake Paperless with a random token, no objects, and documents
// filed as soon as they arrive.
func New() *Fake {
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	f := &Fake{token: hex.EncodeToString(b)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/ui_settings/", f.uiSettings)
	mux.HandleFunc("GET /api/document_types/", f.listTypes)
	mux.HandleFunc("GET /api/correspondents/", f.listCorrespondents)
	mux.HandleFunc("POST /api/correspondents/", f.createCorrespondent)
	mux.HandleFunc("POST /api/documents/post_document/", f.postDocument)
	mux.HandleFunc("GET /api/documents/", f.searchDocuments)
	f.srv = httptest.NewTLSServer(f.auth(mux))
	return f
}

// URL is the fake's https base URL.
func (f *Fake) URL() string { return f.srv.URL }

// Token is the token the fake accepts.
func (f *Fake) Token() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.token
}

// SetToken makes the fake accept token instead, as after a rotation.
func (f *Fake) SetToken(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.token = token
}

// Client is an HTTP client that trusts the fake's certificate.
func (f *Fake) Client() *http.Client { return f.srv.Client() }

// Close stops the fake.
func (f *Fake) Close() { f.srv.Close() }

// Documents are the documents posted so far, filed or not, in order.
func (f *Fake) Documents() []Doc {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Doc, len(f.docs))
	for i, d := range f.docs {
		out[i] = d.Doc
		out[i].Filed = f.filed(d)
	}
	return out
}

// Correspondents are the fake's correspondents in order of creation.
func (f *Fake) Correspondents() []Correspondent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.correspondents)
}

// AddDocumentType adds a document type and returns its id.
func (f *Fake) AddDocumentType(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.types = append(f.types, object{f.nextID, name})
	return f.nextID
}

// AddCorrespondent adds a correspondent as the web UI does (Auto matching)
// and returns its id.
func (f *Fake) AddCorrespondent(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.correspondents = append(f.correspondents, Correspondent{f.nextID, name, 6})
	return f.nextID
}

// FileAfter makes a posted document findable only d after it arrived.
func (f *Fake) FileAfter(d time.Duration) { f.set(func() { f.fileAfter = d }) }

// NeverFile makes posted documents never findable.
func (f *Fake) NeverFile() { f.set(func() { f.neverFile = true }) }

// RefuseToken answers every request with 401.
func (f *Fake) RefuseToken() { f.set(func() { f.refuseToken = true }) }

// Answer400 answers post_document with 400 and body.
func (f *Fake) Answer400(body string) { f.set(func() { f.answer400 = body }) }

// DropAfterBody keeps a posted document, then closes the connection without
// an answer.
func (f *Fake) DropAfterBody() { f.set(func() { f.dropAfterBody = true }) }

// TooBig answers post_document with 413, as Caddy does above its limit.
func (f *Fake) TooBig() { f.set(func() { f.tooBig = true }) }

func (f *Fake) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// filed reports whether d is findable; f.mu is held.
func (f *Fake) filed(d doc) bool {
	return !f.neverFile && time.Since(d.at) >= f.fileAfter
}

func (f *Fake) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		ok := !f.refuseToken && r.Header.Get("Authorization") == "Token "+f.token
		f.mu.Unlock()
		if !ok {
			answer(w, http.StatusUnauthorized, map[string]string{"detail": "Invalid token."})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// answerRaw writes body exactly, as Paperless's recorded answers.
func answerRaw(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (f *Fake) uiSettings(w http.ResponseWriter, r *http.Request) {
	answer(w, http.StatusOK, map[string]any{
		"user":     map[string]any{"id": 3, "username": "mboehme", "is_staff": false, "is_superuser": false},
		"settings": map[string]any{},
	})
}

func (f *Fake) listTypes(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	all := slices.Clone(f.types)
	f.mu.Unlock()
	page(w, r, filterName(r, all, func(o object) string { return o.Name }))
}

func (f *Fake) listCorrespondents(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	all := make([]map[string]any, 0, len(f.correspondents))
	for _, c := range f.correspondents {
		all = append(all, map[string]any{"id": c.ID, "name": c.Name, "match": "", "matching_algorithm": c.MatchingAlgorithm})
	}
	f.mu.Unlock()
	page(w, r, filterName(r, all, func(o map[string]any) string { return o["name"].(string) }))
}

// filterName applies name__iexact when it is given.
func filterName[T any](r *http.Request, all []T, name func(T) string) []T {
	want := r.URL.Query().Get("name__iexact")
	if want == "" {
		return all
	}
	var out []T
	for _, o := range all {
		if strings.EqualFold(name(o), want) {
			out = append(out, o)
		}
	}
	return out
}

// page answers one page of all as Django REST framework does.
func page[T any](w http.ResponseWriter, r *http.Request, all []T) {
	n := 1
	if p := r.URL.Query().Get("page"); p != "" {
		var err error
		if n, err = strconv.Atoi(p); err != nil || n < 1 {
			answer(w, http.StatusNotFound, map[string]string{"detail": "Invalid page."})
			return
		}
	}
	start := (n - 1) * pageSize
	if start > len(all) || (start == len(all) && n > 1) {
		answer(w, http.StatusNotFound, map[string]string{"detail": "Invalid page."})
		return
	}
	end := min(start+pageSize, len(all))
	var next any
	if end < len(all) {
		q := r.URL.Query()
		q.Set("page", strconv.Itoa(n+1))
		next = "https://" + r.Host + r.URL.Path + "?" + q.Encode()
	}
	results := all[start:end]
	if results == nil {
		results = []T{}
	}
	answer(w, http.StatusOK, map[string]any{"count": len(all), "next": next, "previous": nil, "results": results})
}

func (f *Fake) createCorrespondent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name              string `json:"name"`
		MatchingAlgorithm *int   `json:"matching_algorithm"`
	}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
			answer(w, http.StatusBadRequest, map[string]string{"detail": "JSON parse error"})
			return
		}
	} else {
		in.Name = r.FormValue("name")
		if v := r.FormValue("matching_algorithm"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				answer(w, http.StatusBadRequest, map[string][]string{"matching_algorithm": {"A valid integer is required."}})
				return
			}
			in.MatchingAlgorithm = &n
		}
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		answer(w, http.StatusBadRequest, map[string][]string{"name": {"This field may not be blank."}})
		return
	}
	algorithm := 1
	if in.MatchingAlgorithm != nil {
		algorithm = *in.MatchingAlgorithm
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.correspondents {
		if c.Name == name {
			answerRaw(w, http.StatusBadRequest, `{"error":"Object violates owner / name unique constraint"}`)
			return
		}
	}
	f.nextID++
	c := Correspondent{f.nextID, name, algorithm}
	f.correspondents = append(f.correspondents, c)
	answer(w, http.StatusCreated, map[string]any{"id": c.ID, "name": c.Name, "match": "", "matching_algorithm": c.MatchingAlgorithm})
}

func (f *Fake) postDocument(w http.ResponseWriter, r *http.Request) {
	d, given, err := readDocument(r)
	if err != nil {
		answer(w, http.StatusBadRequest, map[string][]string{"document": {err.Error()}})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tooBig {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	if f.answer400 != "" {
		answerRaw(w, http.StatusBadRequest, f.answer400)
		return
	}
	if d.FileName == "" {
		answer(w, http.StatusBadRequest, map[string][]string{"document": {"No file was submitted."}})
		return
	}
	if given["document_type"] && !slices.ContainsFunc(f.types, func(o object) bool { return o.ID == d.DocumentType }) {
		answerRaw(w, http.StatusBadRequest, fmt.Sprintf(`{"document_type":["Invalid pk \"%d\" - object does not exist."]}`, d.DocumentType))
		return
	}
	if given["correspondent"] && !slices.ContainsFunc(f.correspondents, func(c Correspondent) bool { return c.ID == d.Correspondent }) {
		answerRaw(w, http.StatusBadRequest, fmt.Sprintf(`{"correspondent":["Invalid pk \"%d\" - object does not exist."]}`, d.Correspondent))
		return
	}
	f.nextID++
	d.ID = f.nextID
	d.Task = fmt.Sprintf("%08x-0000-4000-8000-%012x", d.ID, d.ID)
	f.docs = append(f.docs, doc{d, time.Now()})
	if f.dropAfterBody {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	answer(w, http.StatusOK, d.Task)
}

// readDocument reads a post_document body part by part, the file without
// holding it in memory, and says which fields were given.
func readDocument(r *http.Request) (Doc, map[string]bool, error) {
	var d Doc
	given := map[string]bool{}
	mr, err := r.MultipartReader()
	if err != nil {
		return d, given, err
	}
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			return d, given, nil
		}
		if err != nil {
			return d, given, err
		}
		given[part.FormName()] = true
		if part.FormName() == "document" {
			d.FileName = part.FileName()
			if d.Size, err = io.Copy(io.Discard, part); err != nil {
				return d, given, err
			}
			continue
		}
		v, err := value(part)
		if err != nil {
			return d, given, err
		}
		switch part.FormName() {
		case "title":
			d.Title = v
		case "document_type":
			if d.DocumentType, err = strconv.Atoi(v); err != nil {
				return d, given, err
			}
		case "correspondent":
			if d.Correspondent, err = strconv.Atoi(v); err != nil {
				return d, given, err
			}
		}
	}
}

func value(part *multipart.Part) (string, error) {
	b, err := io.ReadAll(io.LimitReader(part, 1<<12))
	return string(b), err
}

func (f *Fake) searchDocuments(w http.ResponseWriter, r *http.Request) {
	want := r.URL.Query().Get("original_filename__iexact")
	f.mu.Lock()
	var found []map[string]any
	for _, d := range f.docs {
		if f.filed(d) && (want == "" || strings.EqualFold(d.FileName, want)) {
			found = append(found, map[string]any{"id": d.ID, "title": d.Title, "original_file_name": d.FileName})
		}
	}
	f.mu.Unlock()
	page(w, r, found)
}
