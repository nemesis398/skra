// SPDX-License-Identifier: AGPL-3.0-or-later

package paperless

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// readTimeout bounds every request but the upload, when New makes the
	// HTTP client.
	readTimeout = 10 * time.Second
	accept      = "application/json; version=10"
	// matchAuto is Paperless's matching_algorithm "Auto"; created through
	// the API a correspondent otherwise gets "Any" with nothing to match.
	matchAuto = 6
	maxPages  = 100
	maxAnswer = 8 << 20
)

// errRedirect stops a redirect to another host or scheme.
var errRedirect = errors.New("Paperless redirected to another host")

// Client speaks to one Paperless over https with the token in a file, read
// again for each request. Errors it returns are *Error, except those that
// happened in skrá before anything was sent (the token file, the PDF).
type Client struct {
	base      *url.URL // nil when the configured address is not an https URL
	tokenFile string
	reads     *http.Client
	uploads   *http.Client
}

// Item is a document type or a correspondent.
type Item struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// Upload is what goes with the PDF. A zero id is not sent.
type Upload struct {
	FileName, Title             string
	DocumentType, Correspondent int
}

// New returns a client for the Paperless at baseURL. With hc nil it uses an
// HTTP client of its own with a 10 s timeout for everything but the upload,
// which ends with its context. It follows no redirect to another host.
func New(baseURL, tokenFile string, hc *http.Client) *Client {
	c := &Client{tokenFile: tokenFile}
	if u, err := url.Parse(strings.TrimRight(baseURL, "/")); err == nil && u.Scheme == "https" && u.Host != "" {
		c.base = u
	}
	if hc == nil {
		hc = &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone(), Timeout: readTimeout}
	}
	reads := *hc
	reads.CheckRedirect = c.checkRedirect
	uploads := reads
	uploads.Timeout = 0
	c.reads, c.uploads = &reads, &uploads
	return c
}

func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" || req.URL.Host != c.base.Host {
		return errRedirect
	}
	if len(via) >= 10 {
		return errors.New("Paperless redirected too often")
	}
	return nil
}

// DocumentURL is the page of document id in Paperless's web UI.
func (c *Client) DocumentURL(id int) string {
	if c.base == nil {
		return ""
	}
	return c.base.String() + "/documents/" + strconv.Itoa(id) + "/details"
}

// Account is the user name the token belongs to.
func (c *Client) Account(ctx context.Context) (string, error) {
	var a struct {
		User struct {
			Username string `json:"username"`
		} `json:"user"`
	}
	if err := c.getJSON(ctx, "/api/ui_settings/", nil, &a); err != nil {
		return "", err
	}
	if a.User.Username == "" {
		return "", newError(Unreachable, "", "ui_settings has no user name", "")
	}
	return a.User.Username, nil
}

// DocumentTypes are all document types, sorted by name ignoring case.
func (c *Client) DocumentTypes(ctx context.Context) ([]Item, error) {
	return c.list(ctx, "/api/document_types/")
}

// Correspondents are all correspondents, sorted by name ignoring case.
func (c *Client) Correspondents(ctx context.Context) ([]Item, error) {
	return c.list(ctx, "/api/correspondents/")
}

type page struct {
	Next    *string `json:"next"`
	Results []Item  `json:"results"`
}

func (c *Client) list(ctx context.Context, path string) ([]Item, error) {
	var all []Item
	for n := 1; n <= maxPages; n++ {
		var p page
		if err := c.getJSON(ctx, path, url.Values{"page": {strconv.Itoa(n)}, "page_size": {"100"}}, &p); err != nil {
			return nil, err
		}
		all = append(all, p.Results...)
		if p.Next == nil || *p.Next == "" {
			slices.SortFunc(all, func(a, b Item) int {
				return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ID, b.ID))
			})
			return all, nil
		}
	}
	return nil, newError(Unreachable, "", fmt.Sprintf("%s has more than %d pages", path, maxPages), "")
}

// CreateCorrespondent returns the correspondent named name, trimmed, making
// it with Auto matching when none has that name ignoring case. Paperless's
// own check is case-sensitive, so skrá looks first, and again when another
// page made the same name in between.
func (c *Client) CreateCorrespondent(ctx context.Context, name string) (Item, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Item{}, newError(Refused, "", "the correspondent name is empty", "")
	}
	if it, ok, err := c.findCorrespondent(ctx, name); err != nil || ok {
		return it, err
	}
	body, err := json.Marshal(map[string]any{"name": name, "matching_algorithm": matchAuto})
	if err != nil {
		return Item{}, fmt.Errorf("encode the correspondent: %w", err)
	}
	data, err := c.do(ctx, c.reads, http.MethodPost, "/api/correspondents/", nil, bytes.NewReader(body), "application/json")
	var pe *Error
	if errors.As(err, &pe) && pe.Kind == Refused && strings.Contains(pe.Detail, "unique constraint") {
		if it, ok, ferr := c.findCorrespondent(ctx, name); ferr != nil || ok {
			return it, ferr
		}
	}
	if err != nil {
		return Item{}, err
	}
	var it Item
	if json.Unmarshal(data, &it) != nil || it.ID == 0 {
		return Item{}, newError(InDoubt, "", "the answer to the create has no id", "")
	}
	return it, nil
}

// findCorrespondent looks name up ignoring case, preferring the exact name.
func (c *Client) findCorrespondent(ctx context.Context, name string) (Item, bool, error) {
	var p page
	if err := c.getJSON(ctx, "/api/correspondents/", url.Values{"name__iexact": {name}, "page_size": {"100"}}, &p); err != nil {
		return Item{}, false, err
	}
	var match *Item
	for i, it := range p.Results {
		if it.Name == name {
			return it, true, nil
		}
		if match == nil && strings.EqualFold(it.Name, name) {
			match = &p.Results[i]
		}
	}
	if match == nil {
		return Item{}, false, nil
	}
	return *match, true, nil
}

// Document is a filed document: its id, its title, its pages and its archive
// serial number, which is 0 when it has none.
type Document struct {
	ID    int
	Title string
	Pages int
	ASN   int
}

// filed is a Document from the fields Paperless answers with. A page count or
// serial number it has not set, or one below zero, is 0.
func filed(id int, title string, pages, asn *int) Document {
	doc := Document{ID: id, Title: title}
	if pages != nil {
		doc.Pages = max(0, *pages)
	}
	if asn != nil {
		doc.ASN = max(0, *asn)
	}
	return doc
}

// ByASN is the filed document whose archive serial number is asn.
func (c *Client) ByASN(ctx context.Context, asn int) (Document, bool, error) {
	var p struct {
		Results []struct {
			ID                  int    `json:"id"`
			Title               string `json:"title"`
			PageCount           *int   `json:"page_count"`
			ArchiveSerialNumber *int   `json:"archive_serial_number"`
		} `json:"results"`
	}
	q := url.Values{"archive_serial_number": {strconv.Itoa(asn)}, "fields": {"id,title,page_count,archive_serial_number"}}
	if err := c.getJSON(ctx, "/api/documents/", q, &p); err != nil {
		return Document{}, false, err
	}
	for _, d := range p.Results {
		if d.ArchiveSerialNumber != nil && *d.ArchiveSerialNumber != asn {
			continue
		}
		return filed(d.ID, d.Title, d.PageCount, d.ArchiveSerialNumber), true, nil
	}
	return Document{}, false, nil
}

// HighestASN is the highest archive serial number among Paperless's documents
// from through to, or 0 when none is in that range. Paperless filters the
// list and orders it by the number descending, so the first document holds
// the highest.
func (c *Client) HighestASN(ctx context.Context, from, to int) (int, error) {
	var p struct {
		Results []struct {
			ArchiveSerialNumber *int `json:"archive_serial_number"`
		} `json:"results"`
	}
	q := url.Values{
		"archive_serial_number__gte": {strconv.Itoa(from)},
		"archive_serial_number__lte": {strconv.Itoa(to)},
		"ordering":                   {"-archive_serial_number"},
		"fields":                     {"archive_serial_number"},
		"page_size":                  {"1"},
	}
	if err := c.getJSON(ctx, "/api/documents/", q, &p); err != nil {
		return 0, err
	}
	if len(p.Results) == 0 || p.Results[0].ArchiveSerialNumber == nil {
		return 0, nil
	}
	return max(0, *p.Results[0].ArchiveSerialNumber), nil
}

// FindByFileName is every filed document whose original file name is name,
// ignoring case, lowest id first. Paperless gives each part of a split stack
// the upload's file name, so a send of one file can be several documents. A
// document whose page count Paperless has not set has 0 pages.
func (c *Client) FindByFileName(ctx context.Context, name string) ([]Document, error) {
	var p struct {
		Results []struct {
			ID                  int    `json:"id"`
			Title               string `json:"title"`
			OriginalName        string `json:"original_file_name"`
			PageCount           *int   `json:"page_count"`
			ArchiveSerialNumber *int   `json:"archive_serial_number"`
		} `json:"results"`
	}
	q := url.Values{"original_filename__iexact": {name}, "fields": {"id,title,original_file_name,page_count,archive_serial_number"}, "page_size": {"1000"}}
	if err := c.getJSON(ctx, "/api/documents/", q, &p); err != nil {
		return nil, err
	}
	var docs []Document
	for _, d := range p.Results {
		if !strings.EqualFold(d.OriginalName, name) {
			continue
		}
		docs = append(docs, filed(d.ID, d.Title, d.PageCount, d.ArchiveSerialNumber))
	}
	slices.SortFunc(docs, func(a, b Document) int { return cmp.Compare(a.ID, b.ID) })
	return docs, nil
}

// Upload posts pdf, which holds size bytes, to post_document and returns
// Paperless's task id. Paperless reads a body of unknown length as an empty
// form, so the request carries its length: the head and the tail of the
// multipart body are built up front and the PDF goes between them from pdf,
// never all in memory. A pdf that does not hold size bytes is an error. Once
// a byte of the body went out, a failure without an answer is InDoubt.
func (c *Client) Upload(ctx context.Context, u Upload, pdf io.Reader, size int64) (string, error) {
	head, tail, ctype, err := multipartFrame(u)
	if err != nil {
		return "", fmt.Errorf("build the Paperless request: %w", err)
	}
	src := &source{r: pdf, want: size}
	body := io.MultiReader(bytes.NewReader(head), src, bytes.NewReader(tail))
	length := int64(len(head)) + size + int64(len(tail))
	data, err := c.do(ctx, c.uploads, http.MethodPost, "/api/documents/post_document/", nil, body, ctype, length)
	if err != nil {
		if serr := src.failure(); serr != nil && ctx.Err() == nil {
			return "", fmt.Errorf("read the PDF for Paperless: %w", serr)
		}
		return "", err
	}
	var task string
	if json.Unmarshal(data, &task) != nil || task == "" {
		return "", newError(InDoubt, "", "Paperless took the file but named no task", "")
	}
	return task, nil
}

// multipartFrame is the multipart body of u without the PDF: head ends where
// the PDF starts and tail starts where it ends.
func multipartFrame(u Upload) (head, tail []byte, ctype string, err error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fields := map[string]string{}
	if u.Title != "" {
		fields["title"] = u.Title
	}
	if u.DocumentType != 0 {
		fields["document_type"] = strconv.Itoa(u.DocumentType)
	}
	if u.Correspondent != 0 {
		fields["correspondent"] = strconv.Itoa(u.Correspondent)
	}
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		if err := mw.WriteField(k, fields[k]); err != nil {
			return nil, nil, "", err
		}
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", multipart.FileContentDisposition("document", u.FileName))
	h.Set("Content-Type", "application/pdf")
	if _, err := mw.CreatePart(h); err != nil {
		return nil, nil, "", err
	}
	n := buf.Len()
	if err := mw.Close(); err != nil {
		return nil, nil, "", err
	}
	all := buf.Bytes()
	return all[:n:n], all[n:], mw.FormDataContentType(), nil
}

// source records the first error reading the PDF, to tell it from a
// network failure.
type source struct {
	r    io.Reader
	want int64 // the bytes r must give: no fewer, no more
	got  int64
	mu   sync.Mutex
	err  error
}

func (s *source) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	s.got += int64(n)
	if s.got > s.want {
		n -= int(s.got - s.want)
		s.got = s.want
		err = errors.New("the PDF is longer than its size")
	} else if err == io.EOF && s.got < s.want {
		err = io.ErrUnexpectedEOF
	}
	if err != nil && err != io.EOF {
		s.mu.Lock()
		if s.err == nil {
			s.err = err
		}
		s.mu.Unlock()
	}
	return n, err
}

func (s *source) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// counter counts the body bytes the transport took, over every copy of the
// body GetBody made.
type counter struct{ n atomic.Int64 }

// counted is a request body whose reads add to a counter.
type counted struct {
	io.ReadCloser
	c *counter
}

func (b counted) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.c.n.Add(int64(n))
	return n, err
}

// count makes req's body and the bodies GetBody returns count into a new
// counter, keeping the ContentLength NewRequest found. It returns nil for a
// request without a body.
func count(req *http.Request) *counter {
	if req.Body == nil || req.Body == http.NoBody {
		return nil
	}
	sent := &counter{}
	req.Body = counted{req.Body, sent}
	if get := req.GetBody; get != nil {
		req.GetBody = func() (io.ReadCloser, error) {
			b, err := get()
			if err != nil || b == http.NoBody {
				return b, err
			}
			return counted{b, sent}, nil
		}
	}
	return sent
}

func (c *Client) getJSON(ctx context.Context, path string, q url.Values, v any) error {
	data, err := c.do(ctx, c.reads, http.MethodGet, path, q, nil, "")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return newError(Unreachable, "", "the answer at "+path+" is not Paperless's JSON", "")
	}
	return nil
}

// do sends one request and returns the body of a 2xx answer.
func (c *Client) do(ctx context.Context, hc *http.Client, method, path string, q url.Values, body io.Reader, ctype string, length ...int64) ([]byte, error) {
	if c.base == nil {
		return nil, newError(Unreachable, "", "the Paperless address is not an https URL", "")
	}
	token, err := ReadToken(c.tokenFile)
	if err != nil {
		return nil, err
	}
	u := *c.base
	u.Path += path
	u.RawQuery = q.Encode()
	// NewRequest sets ContentLength and GetBody for a bytes.Reader only; any
	// other body goes chunked unless the caller gives its length.
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, fmt.Errorf("build the Paperless request: %w", err)
	}
	if len(length) > 0 {
		req.ContentLength = length[0]
	}
	sent := count(req)
	req.Header.Set("Authorization", "Token "+token)
	req.Header.Set("Accept", accept)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, transportError(err, sent, token)
	}
	defer resp.Body.Close()
	data, rerr := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if resp.StatusCode/100 == 2 {
		if rerr != nil {
			return nil, transportError(rerr, sent, token)
		}
		return data, nil
	}
	return nil, statusError(resp.StatusCode, data, sent, token)
}

// wrote reports whether a byte of the body went to the transport.
func wrote(sent *counter) bool { return sent != nil && sent.n.Load() > 0 }

func transportError(err error, sent *counter, token string) error {
	if errors.Is(err, errRedirect) {
		return newError(Refused, "", errRedirect.Error(), token)
	}
	inner := err
	var ue *url.Error
	if errors.As(err, &ue) {
		inner = ue.Err
	}
	kind := Unreachable
	if wrote(sent) {
		kind = InDoubt
	}
	return newError(kind, "", inner.Error(), token)
}

func statusError(status int, data []byte, sent *counter, token string) error {
	fields, text, isJSON := messages(data)
	withStatus := fmt.Sprintf("answer %d: %s", status, text)
	if !isJSON {
		text = statusDetail(status)
		withStatus = text
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return newError(TokenRefused, "", text, token)
	case status == http.StatusRequestEntityTooLarge:
		return newError(TooBig, "", text, token)
	case status == http.StatusBadRequest:
		for _, f := range []string{"document_type", "correspondent"} {
			if m, ok := fields[f]; ok {
				return newError(BadField, f, m, token)
			}
		}
		return newError(Refused, "", text, token)
	case status/100 == 4 || status/100 == 3:
		return newError(Refused, "", withStatus, token)
	case wrote(sent):
		return newError(InDoubt, "", withStatus, token)
	default:
		return newError(Unreachable, "", withStatus, token)
	}
}

// messages reads a Django REST framework error body: each field's messages,
// and all of them as one text, fields in name order. It reports false when
// the body is neither a JSON object nor a JSON string, as a proxy's HTML page.
func messages(data []byte) (map[string]string, string, bool) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(data, &obj) != nil {
		var s string
		if json.Unmarshal(data, &s) == nil {
			return nil, s, true
		}
		return nil, "", false
	}
	fields := map[string]string{}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(obj)) {
		var list []string
		var one string
		switch {
		case json.Unmarshal(obj[k], &list) == nil:
			one = strings.Join(list, " ")
		case json.Unmarshal(obj[k], &one) == nil:
		default:
			one = string(obj[k])
		}
		fields[k] = one
		switch k {
		case "error", "detail", "non_field_errors":
			parts = append(parts, one)
		default:
			parts = append(parts, k+": "+one)
		}
	}
	return fields, strings.Join(parts, "; "), true
}
