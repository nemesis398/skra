// SPDX-License-Identifier: AGPL-3.0-or-later

// Package scan keeps a half-done scan on disk. A session is a directory under
// the state directory holding the pages scanned so far, as JPEG files, and a
// manifest that says which pages are in it, in what order and how far each is
// turned. Nothing waits in memory, so a session survives the service
// exiting when it is idle, and a person can come back to it later.
//
// Everything here is private to the owner: directories are 0700 and files are
// 0600. Nothing is written outside the scans directory.
package scan

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nemesis398/skra/internal/escl"
)

const (
	// maxPages is how many pages one session may hold.
	maxPages = 200
	// maxPageNumber is the highest page file number, as pages are named with
	// three digits. A dropped page's number is never used again, so this also
	// bounds how many pages one session can ever take.
	maxPageNumber = 999

	manifestName = "session.json"
	dirMode      = 0o700
	fileMode     = 0o600
)

// maxPageBytes caps one page, so a scanner that never stops cannot fill the
// disk. It is a variable only so a test can lower it.
var maxPageBytes int64 = 256 << 20

var (
	// ErrTooManyPages is the refusal of a page past the cap.
	ErrTooManyPages = fmt.Errorf("A scan holds at most %d pages. Save this one and start another.", maxPages)
	// ErrNotJPEG is the refusal of a page that is not a JPEG picture.
	ErrNotJPEG = errors.New("The scanner sent a page that is not a JPEG picture.")
	// ErrPageTooBig is the refusal of a page past the size cap.
	ErrPageTooBig = errors.New("The scanner sent a page that is too large to keep.")
	// ErrSending is the refusal of a change to a scan that is on its way
	// to Paperless, as the pages of it must not change under it.
	ErrSending = errors.New("This scan is already on its way to Paperless.")
	// ErrMoved is the refusal of a change that names a page that is no
	// longer the one it named.
	ErrMoved = errors.New("The pages have moved since. Look at them again.")

	errBadPage = errors.New("scan: there is no such page")
	errBadTurn = errors.New("scan: a page turns by 90 or -90 degrees")
	// ErrGone is the refusal of a change to a session that was discarded,
	// as a save discards it.
	ErrGone = errors.New("scan: this scan has been discarded")
)

var (
	idPattern   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	pagePattern = regexp.MustCompile(`^[0-9]{3}\.jpg$`)
)

// validID reports whether id has the shape of a session ID: 16 bytes in
// lower-case hex. Nothing else is ever joined onto a path.
func validID(id string) bool { return idPattern.MatchString(id) }

// Page is one scanned page.
type Page struct {
	File          string // name inside the session directory, such as 001.jpg
	Rotate        int    // clockwise turn to apply: 0, 90, 180 or 270
	Width, Height int    // pixels, as the JPEG stores them
	DPI           int    // from the settings the scan was asked for

	MirrorX, MirrorY bool    `json:",omitempty"` // mirror left to right, top to bottom
	Straighten       float64 `json:",omitempty"` // degrees clockwise, -15 to 15
	Crop             *Rect   `json:",omitempty"` // what is kept of the straightened picture
	Boxes            []Quad  `json:",omitempty"` // black areas, in fractions of the picture as scanned
	Skip             bool    `json:",omitempty"` // left out of what is saved, sent or copied
	Blank            bool    `json:",omitempty"` // looked at and found blank, which may have left it out
	BlankLook        bool    `json:",omitempty"` // still to be looked at for being blank

	ASN        int  `json:",omitempty"` // archive serial number of a code on the page
	CodeBroken bool `json:",omitempty"` // a code was seen but could not be read
	Separator  bool `json:",omitempty"` // the page is a separator sheet
	CodesRead  bool `json:",omitempty"` // the codes have been read

	// Sheet is the state of finding the edge of an automatic-size scan:
	// "" nothing to do, "want" to look, "found" cropped, "unsure" left whole.
	Sheet string `json:",omitempty"`
}

// SendState says how far a send to Paperless has come.
type SendState string

const (
	// Sending is a send that is on its way: the file is written and
	// handed over, but Paperless has not taken it yet.
	Sending SendState = "sending"
	// Accepted is a send that Paperless has taken and given a task.
	Accepted SendState = "accepted"
	// Overdue is a send that Paperless has not filed in time. The pages
	// are free again, as the document was not made.
	Overdue SendState = "overdue"
	// Partial is a send that Paperless split into documents of fewer pages
	// than were sent, or of which it filed only some. The pages are free
	// again, but the scan must not be sent again, as the documents that
	// came are in Paperless already.
	Partial SendState = "partial"
)

// Send is one send of a scan to Paperless: the file that goes there, what it
// holds and how far it has come.
type Send struct {
	N             int       // the number of the send; the first is 1
	FileName      string    // the name of the file, such as skra-<id>-1.pdf
	Title         string    // the title of the document in Paperless
	DocumentType  int       // the type of the document in Paperless
	Correspondent int       // the correspondent of the document in Paperless
	State         SendState // how far the send has come
	Task          string    // the task Paperless gave the document
	At            time.Time // when the send began
	Docs          int       `json:",omitempty"` // a partial send: the documents that arrived
	Filed         int       `json:",omitempty"` // a partial send: the pages of those documents
	Sent          int       `json:",omitempty"` // a partial send: the pages that were sent
	Changed       bool      `json:",omitempty"` // a partial send: a page was added or dropped since
}

// manifest is what session.json holds.
type manifest struct {
	ID       string
	Scanner  escl.Scanner
	Settings escl.Settings
	Pages    []Page
	Created  time.Time
	Next     int   // the number the next page file gets
	Send     *Send `json:",omitempty"` // the send to Paperless, if there is one
}

// Store is the scans directory. It is safe for concurrent use.
type Store struct {
	root string

	mu       sync.Mutex
	sessions map[string]*Session
}

// Open returns the store in stateDir/scans, creating the directory with mode
// 0700 if it is missing and tightening it if it exists with a wider mode.
func Open(stateDir string) (*Store, error) {
	root := filepath.Join(stateDir, "scans")
	if err := os.MkdirAll(root, dirMode); err != nil {
		return nil, fmt.Errorf("scan: %w", err)
	}
	fi, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("scan: %w", err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("scan: %s is not a directory", root)
	}
	if fi.Mode().Perm() != dirMode {
		if err := os.Chmod(root, dirMode); err != nil {
			return nil, fmt.Errorf("scan: %w", err)
		}
	}
	return &Store{root: root, sessions: map[string]*Session{}}, nil
}

// New starts an empty session for a scan on scanner with settings s.
func (st *Store) New(scanner escl.Scanner, s escl.Settings) (*Session, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, fmt.Errorf("scan: %w", err)
	}
	id := hex.EncodeToString(raw[:])
	dir := filepath.Join(st.root, id)
	if err := os.Mkdir(dir, dirMode); err != nil {
		return nil, fmt.Errorf("scan: %w", err)
	}
	sess := &Session{
		ID:       id,
		Scanner:  scanner,
		Settings: s,
		Created:  time.Now().UTC().Truncate(time.Millisecond),
		dir:      dir,
		next:     1,
	}
	if err := sess.save(); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	st.mu.Lock()
	st.sessions[id] = sess
	st.mu.Unlock()
	return sess, nil
}

// Get returns the session with the given ID. Within one Store the same ID
// always gives the same *Session, so a handler and a scan job share its lock.
// A missing session gives an error that satisfies errors.Is(err,
// os.ErrNotExist).
func (st *Store) Get(id string) (*Session, error) {
	if !validID(id) {
		return nil, fmt.Errorf("scan: %q is not a scan ID", id)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if sess, ok := st.sessions[id]; ok {
		return sess, nil
	}
	sess, err := load(filepath.Join(st.root, id), id)
	if err != nil {
		return nil, err
	}
	st.sessions[id] = sess
	return sess, nil
}

// List returns every session, oldest first. A directory that holds no sound
// session is left out, so one broken scan does not hide the others.
func (st *Store) List() ([]*Session, error) {
	ents, err := os.ReadDir(st.root)
	if err != nil {
		return nil, fmt.Errorf("scan: %w", err)
	}
	var out []*Session
	for _, e := range ents {
		if !e.IsDir() || !validID(e.Name()) {
			continue
		}
		if sess, err := st.Get(e.Name()); err == nil {
			out = append(out, sess)
		}
	}
	slices.SortStableFunc(out, func(a, b *Session) int {
		if c := a.Created.Compare(b.Created); c != 0 {
			return c
		}
		return cmpString(a.ID, b.ID)
	})
	return out, nil
}

func cmpString(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Discard deletes a session and everything in it.
func (st *Store) Discard(id string) error {
	sess, err := st.Get(id)
	if err != nil {
		return err
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.gone {
		return fmt.Errorf("scan: %w", os.ErrNotExist)
	}
	if err := os.RemoveAll(sess.dir); err != nil {
		return fmt.Errorf("scan: %w", err)
	}
	sess.gone = true
	st.mu.Lock()
	delete(st.sessions, id)
	st.mu.Unlock()
	return nil
}

// Session is one scan in progress or waiting to be saved. The exported fields
// are fixed once the session exists, except Pages, which only the methods may
// touch; read it through PageList. All methods may be called from several
// goroutines.
type Session struct {
	ID       string
	Scanner  escl.Scanner
	Settings escl.Settings
	Pages    []Page
	Created  time.Time

	dir string

	mu      sync.Mutex
	next    int   // the number the next page file gets
	pending int   // pages being streamed in, which count against the cap
	gone    bool  // the session was discarded
	send    *Send // the send to Paperless, if there is one
}

// load reads the session in dir and checks it. It also removes what a crash
// leaves behind: a page file the manifest does not list and a temp manifest.
func load(dir, id string) (*Session, error) {
	data, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		return nil, fmt.Errorf("scan: %w", err)
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("scan: %s: %w", id, err)
	}
	if m.ID != id {
		return nil, fmt.Errorf("scan: %s names another scan", id)
	}
	listed := map[string]bool{}
	next := max(m.Next, 1)
	for _, p := range m.Pages {
		if !pagePattern.MatchString(p.File) || listed[p.File] {
			return nil, fmt.Errorf("scan: %s: %q is not a page file", id, p.File)
		}
		if p.Rotate < 0 || p.Rotate >= 360 || p.Rotate%90 != 0 {
			return nil, fmt.Errorf("scan: %s: a page is turned by %d", id, p.Rotate)
		}
		if err := checkPage(p); err != nil {
			return nil, fmt.Errorf("scan: %s: %v", id, err)
		}
		listed[p.File] = true
		n, _ := strconv.Atoi(p.File[:3])
		next = max(next, n+1)
	}
	if m.Send != nil {
		if err := checkSend(id, m.Send); err != nil {
			return nil, err
		}
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("scan: %w", err)
	}
	for _, e := range ents {
		if name := e.Name(); name != manifestName && !listed[name] && (pagePattern.MatchString(name) || isTemp(name)) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
	return &Session{
		ID:       m.ID,
		Scanner:  m.Scanner,
		Settings: m.Settings,
		Pages:    m.Pages,
		Created:  m.Created,
		dir:      dir,
		next:     next,
		send:     m.Send,
	}, nil
}

func isTemp(name string) bool {
	return strings.HasPrefix(name, manifestName+".") && strings.HasSuffix(name, ".tmp")
}

// checkSend checks that the send of a session is sound, as a later task looks
// the document up in Paperless by the name of the file. The number of the send
// counts from 1, the file is named after the scan and the number, and the state
// is one the code knows.
func checkSend(id string, send *Send) error {
	if send.N < 1 {
		return fmt.Errorf("scan: %s: the send has the number %d, want 1 or more", id, send.N)
	}
	if want := fmt.Sprintf("skra-%s-%d.pdf", id, send.N); send.FileName != want {
		return fmt.Errorf("scan: %s: the send names the file %q, want %q", id, send.FileName, want)
	}
	switch send.State {
	case "", Sending, Accepted, Overdue:
	case Partial:
		if send.Docs < 1 || send.Filed < 0 || send.Sent < 1 {
			return fmt.Errorf("scan: %s: the partial send has %d documents with %d of %d pages", id, send.Docs, send.Filed, send.Sent)
		}
	default:
		return fmt.Errorf("scan: %s: the send is in the state %q", id, send.State)
	}
	return nil
}

// save writes the manifest to a temp file in the session directory and
// renames it over session.json, so a crash never leaves half a manifest. The
// caller holds s.mu, or owns s alone.
func (s *Session) save() error {
	data, err := json.MarshalIndent(manifest{
		ID:       s.ID,
		Scanner:  s.Scanner,
		Settings: s.Settings,
		Pages:    s.Pages,
		Created:  s.Created,
		Next:     s.next,
		Send:     s.send,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("scan: %w", err)
	}
	// CreateTemp makes the file 0600 and never reuses a name.
	f, err := os.CreateTemp(s.dir, manifestName+".*.tmp")
	if err != nil {
		return fmt.Errorf("scan: %w", err)
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, filepath.Join(s.dir, manifestName))
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("scan: %w", werr)
	}
	return nil
}

// PageList returns a copy of the pages, in order.
func (s *Session) PageList() []Page {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.Pages)
}

// OutPages returns a copy of the pages that are not skipped, in order.
func (s *Session) OutPages() []Page {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Page, 0, len(s.Pages))
	for _, p := range s.Pages {
		if !p.Skip {
			out = append(out, p)
		}
	}
	return out
}

// clonePage copies a page and its edits, so a failed change can be rolled
// back whole.
func clonePage(p Page) Page {
	if p.Crop != nil {
		c := *p.Crop
		p.Crop = &c
	}
	p.Boxes = slices.Clone(p.Boxes)
	return p
}

// Update changes page n, counted from 1, with fn. A non-empty file must name
// the page as it still is, or Update refuses with ErrMoved. The values fn
// leaves are checked, and the manifest is saved; on any error the page is as
// it was. A change of the picture forgets what its codes said, as the code may
// now be cut off or black.
func (s *Session) Update(n int, file string, fn func(*Page) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locked() {
		return ErrSending
	}
	i, err := s.page(n)
	if err != nil {
		return err
	}
	if file != "" && s.Pages[i].File != file {
		return ErrMoved
	}
	old := clonePage(s.Pages[i])
	p := clonePage(old)
	if err := fn(&p); err != nil {
		return err
	}
	if err := checkPage(p); err != nil {
		return err
	}
	if p.EditKey() != old.EditKey() {
		p.ASN, p.CodeBroken, p.Separator, p.CodesRead = 0, false, false, false
	}
	undo := func() {}
	if p.Skip != old.Skip {
		undo = s.changing()
	}
	s.Pages[i] = p
	if err := s.save(); err != nil {
		s.Pages[i] = old
		undo()
		return err
	}
	return nil
}

// renderMu lets one page be rendered at a time in the whole process, as a
// page at 600 dpi takes a lot of memory.
var renderMu sync.Mutex

// OpenPage returns the JPEG of p and the page it is. An unedited page is
// opened as the scanner sent it. An edited page is rendered into a JPEG of
// quality jpegQuality and returned with its new size and no edits; the
// picture is kept beside the page as session.json.render-<file>-<EditKey>.tmp
// and older pictures of the page are removed.
func (s *Session) OpenPage(p Page) (io.ReadCloser, Page, error) {
	if !pagePattern.MatchString(p.File) {
		return nil, Page{}, fmt.Errorf("scan: %q is not a page file", p.File)
	}
	if !p.Edited() {
		f, err := os.Open(filepath.Join(s.dir, p.File))
		if err != nil {
			return nil, Page{}, fmt.Errorf("scan: %w", err)
		}
		return f, p, nil
	}
	renderMu.Lock()
	defer renderMu.Unlock()

	key := p.EditKey()
	target := filepath.Join(s.dir, fmt.Sprintf("%s.render-%s-%s.tmp", manifestName, p.File, key))
	w, h := p.Size()
	np := p.withoutEdits(w, h)
	if f, err := os.Open(target); err == nil {
		s.removeOlderRenders(p.File, filepath.Base(target))
		return f, np, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, Page{}, fmt.Errorf("scan: %w", err)
	}

	f, err := os.Open(filepath.Join(s.dir, p.File))
	if err != nil {
		return nil, Page{}, fmt.Errorf("scan: %w", err)
	}
	img, err := jpeg.Decode(bufio.NewReader(f))
	f.Close()
	if err != nil {
		return nil, Page{}, fmt.Errorf("scan: %s: %w", p.File, err)
	}
	out := Render(img, p)

	tmp, err := os.CreateTemp(s.dir, manifestName+".render-*.tmp")
	if err != nil {
		return nil, Page{}, fmt.Errorf("scan: %w", err)
	}
	tmpName := tmp.Name()
	bw := bufio.NewWriterSize(tmp, 256<<10)
	werr := jpeg.Encode(bw, out, &jpeg.Options{Quality: jpegQuality})
	if werr == nil {
		werr = bw.Flush()
	}
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmpName, target)
	}
	if werr != nil {
		_ = os.Remove(tmpName)
		return nil, Page{}, fmt.Errorf("scan: %w", werr)
	}

	s.removeOlderRenders(p.File, filepath.Base(target))
	rf, err := os.Open(target)
	if err != nil {
		return nil, Page{}, fmt.Errorf("scan: %w", err)
	}
	return rf, np, nil
}

// removeOlderRenders removes the rendered pictures of a page other than the
// one named keep. The caller holds renderMu.
func (s *Session) removeOlderRenders(file, keep string) {
	prefix := manifestName + ".render-" + file + "-"
	if ents, err := os.ReadDir(s.dir); err == nil {
		for _, e := range ents {
			name := e.Name()
			if name != keep && strings.HasPrefix(name, prefix) && strings.HasSuffix(name, ".tmp") {
				_ = os.Remove(filepath.Join(s.dir, name))
			}
		}
	}
}

// locked reports whether the pages of the session are on their way to
// Paperless, as they must not change under a send. The caller holds s.mu.
func (s *Session) locked() bool {
	return s.send != nil && (s.send.State == Sending || s.send.State == Accepted)
}

// Send returns the send of the session and whether there is one. A send of any
// state is returned, also one that was cancelled or that ran out of time, as
// the number of the sends goes on.
func (s *Session) Send() (Send, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.send == nil {
		return Send{}, false
	}
	return *s.send, true
}

// BeginSend records that the scan is on its way to Paperless and locks the
// pages, so nothing changes them under the send. It refuses with ErrSending
// while a send is on its way or has been accepted.
//
// The send gets the next number, which goes on after a cancelled or overdue
// send, so every file of a session has its own name. The file name is
// skra-<id>-<n>.pdf.
func (s *Session) BeginSend(title string, docType, corr int, at time.Time) (Send, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone {
		return Send{}, ErrGone
	}
	if s.locked() {
		return Send{}, ErrSending
	}
	n := 1
	if s.send != nil {
		n = s.send.N + 1
	}
	send := &Send{
		N:             n,
		FileName:      fmt.Sprintf("skra-%s-%d.pdf", s.ID, n),
		Title:         title,
		DocumentType:  docType,
		Correspondent: corr,
		State:         Sending,
		At:            at,
	}
	old := s.send
	s.send = send
	if err := s.save(); err != nil {
		s.send = old
		return Send{}, err
	}
	return *send, nil
}

// Accept records that Paperless has taken the document and given it a task.
// It refuses when there is no send on its way.
func (s *Session) Accept(task string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.send == nil || s.send.State != Sending {
		return errors.New("scan: there is no send on its way")
	}
	old := *s.send
	s.send.State = Accepted
	s.send.Task = task
	if err := s.save(); err != nil {
		*s.send = old
		return err
	}
	return nil
}

// Overdue records that Paperless has not filed the document in time. The
// pages are free again, as no document was made of them.
func (s *Session) Overdue() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.locked() {
		return errors.New("scan: there is no send on its way")
	}
	old := s.send.State
	s.send.State = Overdue
	if err := s.save(); err != nil {
		s.send.State = old
		return err
	}
	return nil
}

// Partial records that Paperless made docs documents with pages pages of the
// pages that were sent, fewer than all of them, or filed only some of the
// documents. The pages are free again, as for an overdue send, and the number
// of the pages sent is kept for the text. It refuses with the same checks as
// Overdue, and with a count that cannot be.
func (s *Session) Partial(docs, pages int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.locked() {
		return errors.New("scan: there is no send on its way")
	}
	if docs < 1 || pages < 0 {
		return fmt.Errorf("scan: a partial send of %d documents with %d pages", docs, pages)
	}
	old := *s.send
	sent := 0
	for _, p := range s.Pages {
		if !p.Skip {
			sent++
		}
	}
	s.send.State = Partial
	s.send.Docs, s.send.Filed, s.send.Sent = docs, pages, sent
	if err := s.save(); err != nil {
		*s.send = old
		return err
	}
	return nil
}

// changing marks a partial send as changed, for a page that is added, dropped
// or left out or taken back, and returns what takes the mark back. A turn does
// not change it, and neither does a page of a scan whose send is in another
// state. The caller holds s.mu.
func (s *Session) changing() (undo func()) {
	if s.send == nil || s.send.State != Partial || s.send.Changed {
		return func() {}
	}
	s.send.Changed = true
	return func() { s.send.Changed = false }
}

// CancelSend records that the send was refused before it began, so no
// document can exist of it. The pages are free again, but the number of the
// send stays, so the next file of the session has another name.
//
// Only a send that is on its way can be called off. Once Paperless has taken
// the document, or the send has run out of time, the send is what it is.
func (s *Session) CancelSend() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.send == nil || s.send.State != Sending {
		return errors.New("scan: there is no send to cancel")
	}
	old := s.send.State
	s.send.State = ""
	if err := s.save(); err != nil {
		s.send.State = old
		return err
	}
	return nil
}

// AddPage streams r into the next page file and reads the JPEG header for the
// size. A reader that is not a JPEG, that fails, or that runs past the size
// cap leaves no file behind. The session is not locked while r is read, so a
// slow scanner does not hold up Rotate or Drop.
func (s *Session) AddPage(r io.Reader) (Page, error) {
	return s.AddPageFor(r, Wants{})
}

// Wants says what a page still waits for once it has arrived, as its scan
// asked: Edge to be cropped to the edge of its sheet, Blank to be left out
// when it is blank.
type Wants struct{ Edge, Blank bool }

// AddPageFor is AddPage for a page that still waits for what want names.
func (s *Session) AddPageFor(r io.Reader, want Wants) (Page, error) {
	s.mu.Lock()
	if s.gone {
		s.mu.Unlock()
		return Page{}, ErrGone
	}
	if s.locked() {
		s.mu.Unlock()
		return Page{}, ErrSending
	}
	if len(s.Pages)+s.pending >= maxPages {
		s.mu.Unlock()
		return Page{}, ErrTooManyPages
	}
	if s.next > maxPageNumber {
		s.mu.Unlock()
		return Page{}, ErrTooManyPages
	}
	num := s.next
	s.next++
	s.pending++
	s.mu.Unlock()

	name := fmt.Sprintf("%03d.jpg", num)
	path := filepath.Join(s.dir, name)
	page, err := s.writePage(r, path, name)
	page.BlankLook = want.Blank
	if want.Edge {
		page.Sheet = "want"
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending--
	if err == nil && s.gone {
		err = ErrGone
	}
	// A send may have begun while the page was read in, and the pages must
	// not change under it.
	if err == nil && s.locked() {
		err = ErrSending
	}
	if err == nil {
		s.Pages = append(s.Pages, page)
		undo := s.changing()
		if err = s.save(); err != nil {
			s.Pages = s.Pages[:len(s.Pages)-1]
			undo()
		}
	}
	if err != nil {
		_ = os.Remove(path)
		// Give the number back unless a later page already took one, so
		// a scanner that sends junk does not use up the numbers.
		if s.next == num+1 {
			s.next = num
		}
		return Page{}, err
	}
	return page, nil
}

// writePage copies r to path and reads the picture size from the result. On an
// error the caller removes the file.
func (s *Session) writePage(r io.Reader, path, name string) (Page, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return Page{}, fmt.Errorf("scan: %w", err)
	}
	defer f.Close()
	n, err := io.Copy(f, io.LimitReader(r, maxPageBytes+1))
	if err != nil {
		return Page{}, fmt.Errorf("scan: %w", err)
	}
	if n > maxPageBytes {
		return Page{}, ErrPageTooBig
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return Page{}, fmt.Errorf("scan: %w", err)
	}
	cfg, err := jpeg.DecodeConfig(f)
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return Page{}, ErrNotJPEG
	}
	if err := f.Sync(); err != nil {
		return Page{}, fmt.Errorf("scan: %w", err)
	}
	return Page{File: name, Width: cfg.Width, Height: cfg.Height, DPI: s.Settings.Resolution}, nil
}

// page returns the index of page n, counted from 1. The caller holds s.mu.
func (s *Session) page(n int) (int, error) {
	if s.gone {
		return 0, ErrGone
	}
	if n < 1 || n > len(s.Pages) {
		return 0, errBadPage
	}
	return n - 1, nil
}

// Rotate turns page n, counted from 1, by 90 or -90 degrees. The turn wraps
// around, so four turns of 90 are none.
func (s *Session) Rotate(n, by int) error {
	if by != 90 && by != -90 {
		return errBadTurn
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locked() {
		return ErrSending
	}
	i, err := s.page(n)
	if err != nil {
		return err
	}
	old := s.Pages[i].Rotate
	s.Pages[i].Rotate = ((old+by)%360 + 360) % 360
	if err := s.save(); err != nil {
		s.Pages[i].Rotate = old
		return err
	}
	return nil
}

// Mirror flips page n, counted from 1, as the page is shown: sideways flips
// it left to right, otherwise top to bottom. A quarter turn swaps the axis the
// page stores, so the flip stays the one the person saw. A non-empty file must
// name the page as it still is, or Mirror refuses with ErrMoved.
func (s *Session) Mirror(n int, file string, sideways bool) error {
	return s.Update(n, file, func(p *Page) error {
		flipX := sideways != (p.Rotate == 90 || p.Rotate == 270)
		if flipX {
			p.MirrorX = !p.MirrorX
		} else {
			p.MirrorY = !p.MirrorY
		}
		return nil
	})
}

// Reorder puts the pages in the order of files, which must name every page
// file once. Anything else is ErrMoved, and a send on its way refuses the
// change with ErrSending. No page is added or dropped, so a partial send is
// not marked changed.
func (s *Session) Reorder(files []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locked() {
		return ErrSending
	}
	if s.gone {
		return ErrGone
	}
	if len(files) != len(s.Pages) {
		return ErrMoved
	}
	byFile := make(map[string]Page, len(s.Pages))
	for _, p := range s.Pages {
		byFile[p.File] = p
	}
	next := make([]Page, 0, len(files))
	seen := make(map[string]bool, len(files))
	for _, file := range files {
		p, ok := byFile[file]
		if !ok || seen[file] {
			return ErrMoved
		}
		seen[file] = true
		next = append(next, p)
	}
	old := s.Pages
	s.Pages = next
	if err := s.save(); err != nil {
		s.Pages = old
		return err
	}
	return nil
}

// Drop removes page n, counted from 1, and deletes its file. The other pages
// keep their files and names. A dropped page's number is not used again.
func (s *Session) Drop(n int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locked() {
		return ErrSending
	}
	i, err := s.page(n)
	if err != nil {
		return err
	}
	dropped := s.Pages[i]
	s.Pages = slices.Delete(slices.Clone(s.Pages), i, i+1)
	undo := s.changing()
	if err := s.save(); err != nil {
		s.Pages = slices.Insert(slices.Clone(s.Pages), i, dropped)
		undo()
		return err
	}
	// The manifest no longer lists the file, so a failure here leaves only
	// an orphan, which the next load removes.
	if err := os.Remove(filepath.Join(s.dir, dropped.File)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("scan: %w", err)
	}
	return nil
}

// PagePath returns the path of the JPEG file of page n, counted from 1.
func (s *Session) PagePath(n int) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, err := s.page(n)
	if err != nil {
		return "", err
	}
	return filepath.Join(s.dir, s.Pages[i].File), nil
}
