// SPDX-License-Identifier: AGPL-3.0-or-later

// Package fakepaperless is a Paperless-ngx for tests. It answers the parts of
// the API skrá uses the way Paperless 3.3.4 answered them when probed on
// 2026-11-22: the account in ui_settings, the lists in pages, a case-sensitive
// owner/name check on new correspondents, matching_algorithm 1 when none is
// given, the 400 for an id that does not exist or a title or name over 128
// characters, and the 406 for an Accept header without version 10.
//
// The fake serves over in-memory connections, not TCP, so it and a client
// using Client can run inside a testing/synctest bubble, where filing follows
// the bubble's clock. Its URL is https, but the connection under it is plain
// HTTP over a net.Pipe: TLS on an unbuffered pipe deadlocks when both ends
// send close_notify at once.
package fakepaperless

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// pageSize is how many objects a list answers per page, small so that
	// tests see paging.
	pageSize = 2
	// address is where the fake seems to listen. Client reaches it in
	// memory; any other client finds nothing there.
	address = "127.0.0.1:1"
	// maxChars is Paperless's limit on a title and a name.
	maxChars = 128
)

// tooLong is Paperless's answer to a field over maxChars, as JSON.
func tooLong(field string) string {
	return fmt.Sprintf(`{"%s":["Ensure this field has no more than %d characters."]}`, field, maxChars)
}

// Doc is a document posted to the fake. A split upload makes several, each
// with the upload's file name and title.
type Doc struct {
	ID            int
	Title         string
	DocumentType  int
	Correspondent int
	FileName      string // the upload's file name, Paperless's original_file_name
	Size          int64  // bytes of the file
	Pages         int    // the pages of the PDF, or of the part of a split upload; 0 is answered as null
	ASN           int    // archive serial number; 0 is answered as null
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
	at    time.Time
	now   bool          // FileNow filed it
	after time.Duration // how much later than FileAfter it is filed
	lost  bool          // it is never filed, as a part that failed in Paperless
}

// Part is one document of a split upload.
type Part struct {
	Pages int           // how many pages Paperless counts in it
	After time.Duration // filed this much later than FileAfter
	Never bool          // never filed, until FileNow
}

// Fake is a Paperless behind an httptest server on an in-memory listener.
type Fake struct {
	srv    *httptest.Server
	ln     *pipeListener
	client *http.Client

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
	split          []Part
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
	f.srv = httptest.NewUnstartedServer(f.version(f.auth(mux)))
	_ = f.srv.Listener.Close()
	f.ln = newPipeListener()
	f.srv.Listener = f.ln
	f.srv.Start()
	var dialer tls.Dialer
	f.client = &http.Client{Transport: &http.Transport{
		// The transport takes a conn that is not a *tls.Conn as it is.
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == address {
				return f.ln.dial(ctx)
			}
			return dialer.DialContext(ctx, network, addr)
		},
	}}
	return f
}

// URL is the fake's https base URL, https://127.0.0.1:1. Only Client reaches
// it; any other client finds nothing listening there.
func (f *Fake) URL() string { return "https://" + address }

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

// Client is an HTTP client that reaches URL in memory. Other https addresses
// it dials over the network with TLS.
func (f *Fake) Client() *http.Client { return f.client }

// Close stops the fake and drops Client's idle connections.
func (f *Fake) Close() {
	f.client.CloseIdleConnections()
	f.srv.Close()
}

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

// AddDocument adds a filed document with title and archive serial number
// and returns its id.
func (f *Fake) AddDocument(title string, asn int) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.docs = append(f.docs, doc{Doc: Doc{ID: f.nextID, Title: title, Pages: 1, ASN: asn}, now: true})
	return f.nextID
}

// SetDocumentASN gives document id the archive serial number asn.
func (f *Fake) SetDocumentASN(id, asn int) {
	f.set(func() {
		for i := range f.docs {
			if f.docs[i].ID == id {
				f.docs[i].ASN = asn
			}
		}
	})
}

// FileAfter makes a posted document findable only d after it arrived.
func (f *Fake) FileAfter(d time.Duration) { f.set(func() { f.fileAfter = d }) }

// NeverFile makes posted documents never findable, until ResumeFiling or
// FileNow.
func (f *Fake) NeverFile() { f.set(func() { f.neverFile = true }) }

// ResumeFiling undoes NeverFile: documents are findable FileAfter after they
// arrived, those posted in between too.
func (f *Fake) ResumeFiling() { f.set(func() { f.neverFile = false }) }

// FileNow makes every document posted so far findable at once.
func (f *Fake) FileNow() {
	f.set(func() {
		for i := range f.docs {
			f.docs[i].now = true
		}
	})
}

// SplitNext makes the next upload several documents, as Paperless does at a
// separator sheet or an ASN sticker: one for each part, in order, all with the
// upload's file name and title. The parts need not add up to the pages of the
// upload, as the separator sheets are dropped.
func (f *Fake) SplitNext(parts ...Part) { f.set(func() { f.split = slices.Clone(parts) }) }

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
	return d.now || !f.neverFile && !d.lost && time.Since(d.at) >= f.fileAfter+d.after
}

// version answers 406 unless Accept names application/json version 10, as
// Paperless's versioned API does.
func (f *Fake) version(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, v := range strings.Split(r.Header.Get("Accept"), ",") {
			if t, params, err := mime.ParseMediaType(v); err == nil && t == "application/json" && params["version"] == "10" {
				next.ServeHTTP(w, r)
				return
			}
		}
		answer(w, http.StatusNotAcceptable, map[string]string{"detail": `Invalid version in "Accept" header.`})
	})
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
	page(w, r, filterName(r, all, func(o object) string { return o.Name }), pageSize)
}

func (f *Fake) listCorrespondents(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	all := make([]map[string]any, 0, len(f.correspondents))
	for _, c := range f.correspondents {
		all = append(all, map[string]any{"id": c.ID, "name": c.Name, "match": "", "matching_algorithm": c.MatchingAlgorithm})
	}
	f.mu.Unlock()
	page(w, r, filterName(r, all, func(o map[string]any) string { return o["name"].(string) }), pageSize)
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

// page answers one page of all, size objects long, as Django REST framework
// does.
func page[T any](w http.ResponseWriter, r *http.Request, all []T, size int) {
	n := 1
	if p := r.URL.Query().Get("page"); p != "" {
		var err error
		if n, err = strconv.Atoi(p); err != nil || n < 1 {
			answer(w, http.StatusNotFound, map[string]string{"detail": "Invalid page."})
			return
		}
	}
	start := (n - 1) * size
	if start > len(all) || (start == len(all) && n > 1) {
		answer(w, http.StatusNotFound, map[string]string{"detail": "Invalid page."})
		return
	}
	end := min(start+size, len(all))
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
	if utf8.RuneCountInString(name) > maxChars {
		answerRaw(w, http.StatusBadRequest, tooLong("name"))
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
	// Paperless's Django reads a body of unknown length (chunked, or HTTP/2
	// without content-length) as an empty form.
	if r.ContentLength < 0 {
		answer(w, http.StatusBadRequest, map[string][]string{"document": {"No file was submitted."}})
		return
	}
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
	if utf8.RuneCountInString(d.Title) > maxChars {
		answerRaw(w, http.StatusBadRequest, tooLong("title"))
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
	f.docs = append(f.docs, doc{Doc: d, at: time.Now()})
	if parts := f.split; len(parts) > 0 {
		f.split = nil
		f.docs = f.docs[:len(f.docs)-1]
		for i, p := range parts {
			part := d
			if i > 0 {
				f.nextID++
				part.ID = f.nextID
			}
			part.Pages = p.Pages
			f.docs = append(f.docs, doc{Doc: part, at: time.Now(), after: p.After, lost: p.Never})
		}
	}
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
			var pages pageCounter
			if d.Size, err = io.Copy(&pages, part); err != nil {
				return d, given, err
			}
			d.Pages = pages.n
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

// pageMark starts the object of a page in a PDF, as skrá writes it; the object
// of the page tree has an s after Page.
var pageMark = []byte("/Type /Page ")

// pageCounter counts the pages of a PDF written to it, without holding it.
type pageCounter struct {
	n    int
	tail []byte
}

func (c *pageCounter) Write(p []byte) (int, error) {
	data := append(c.tail, p...)
	c.n += bytes.Count(data, pageMark)
	// What is kept cannot hold a whole mark, so none is counted twice.
	c.tail = slices.Clone(data[max(0, len(data)-len(pageMark)+1):])
	return len(p), nil
}

func value(part *multipart.Part) (string, error) {
	b, err := io.ReadAll(io.LimitReader(part, 1<<12))
	return string(b), err
}

func (f *Fake) searchDocuments(w http.ResponseWriter, r *http.Request) {
	want := r.URL.Query().Get("original_filename__iexact")
	size := pageSize
	if n, err := strconv.Atoi(r.URL.Query().Get("page_size")); err == nil && n > 0 {
		size = n
	}
	// Like Paperless, the answer holds only the fields the query names.
	var only []string
	if fields := r.URL.Query().Get("fields"); fields != "" {
		only = strings.Split(fields, ",")
	}
	wantASN := r.URL.Query().Get("archive_serial_number")
	asn := 0
	if wantASN != "" {
		var err error
		if asn, err = strconv.Atoi(wantASN); err != nil {
			asn = -1
		}
	}
	var gte, lte *int
	if v := r.URL.Query().Get("archive_serial_number__gte"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			n = -1
		}
		gte = &n
	}
	if v := r.URL.Query().Get("archive_serial_number__lte"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			n = -1
		}
		lte = &n
	}
	f.mu.Lock()
	type foundDoc struct {
		doc doc
		row map[string]any
	}
	var found []foundDoc
	for _, d := range f.docs {
		if wantASN != "" && d.ASN != asn {
			continue
		}
		if gte != nil && d.ASN < *gte {
			continue
		}
		if lte != nil && (d.ASN <= 0 || d.ASN > *lte) {
			continue
		}
		if f.filed(d) && (want == "" || strings.EqualFold(d.FileName, want)) {
			var count, serial any // a document whose pages are not counted has null
			if d.Pages > 0 {
				count = d.Pages
			}
			if d.ASN > 0 {
				serial = d.ASN
			}
			all := map[string]any{"id": d.ID, "title": d.Title, "original_file_name": d.FileName, "page_count": count, "archive_serial_number": serial}
			if only != nil {
				for k := range all {
					if !slices.Contains(only, k) {
						delete(all, k)
					}
				}
			}
			found = append(found, foundDoc{d, all})
		}
	}
	f.mu.Unlock()
	switch r.URL.Query().Get("ordering") {
	case "-archive_serial_number":
		slices.SortStableFunc(found, func(a, b foundDoc) int {
			return cmp.Compare(b.doc.ASN, a.doc.ASN)
		})
	case "archive_serial_number":
		slices.SortStableFunc(found, func(a, b foundDoc) int {
			return cmp.Compare(a.doc.ASN, b.doc.ASN)
		})
	default:
		slices.Reverse(found) // the documents are kept oldest first, newest first as Paperless answers
	}
	rows := make([]map[string]any, len(found))
	for i, fd := range found {
		rows[i] = fd.row
	}
	page(w, r, rows, size)
}

// pipeListener is a net.Listener whose connections are net.Pipe pairs, so
// that a goroutine waiting on one is durably blocked in a synctest bubble.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

// dial hands the server end of a new pipe to Accept and returns the client
// end.
func (l *pipeListener) dial(ctx context.Context) (net.Conn, error) {
	server, client := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.done:
	case <-ctx.Done():
	}
	_ = server.Close()
	_ = client.Close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, &net.OpError{Op: "dial", Net: "tcp", Addr: pipeAddr{}, Err: net.ErrClosed}
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "tcp" }
func (pipeAddr) String() string  { return address }
