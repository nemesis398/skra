// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/nemesis398/skra/internal/config"
	"github.com/nemesis398/skra/internal/folders"
	"github.com/nemesis398/skra/internal/scan"
)

// deskFailedText answers a request whose person's desk could not be made.
const deskFailedText = "skrá could not open your scans and presets. Try again, and look in its log if this stays."

// Person is who a request comes from. The zero Person is nobody: it has no
// name and no rights.
type Person struct {
	Name  string
	Admin bool
}

// DeskDeps is what Deps.Desk gives for one person. Scans, Presets and
// Paperless may be missing, as in Deps; Folders are the folders the person may
// save to, the first being the default, and Roots are the folders the picker
// may list below.
type DeskDeps struct {
	Scans     *scan.Store
	Presets   string
	Paperless Paperless
	Folders   []config.Folder
	Roots     []folders.Root
}

// desk is what belongs to one person: the scans, the presets and the Paperless
// account, with the state the server keeps of them. A handler takes it from its
// request with Server.desk and from nowhere else, so nothing of one person can
// be reached through the request of another.
type desk struct {
	// person is who the desk was made for. What a request may do is asked of
	// Server.person, as the rights of a person can change while the desk stays.
	person    Person
	scans     *scan.Store
	presets   string // path of presets.json
	paperless Paperless
	folders   []config.Folder
	roots     []folders.Root
	s         *Server

	// scanMu guards the last job of each session.
	scanMu   sync.Mutex
	scanJobs map[string]*scanJob

	// findLock holds the one search for numbers a person may run at a time.
	findLock chan struct{}

	// codesOff is set once a helper program is missing, so code work does
	// not hold up the finding of the edges of later pages.
	codesOff atomic.Bool

	// plMu guards what the server keeps of Paperless: the lists for the
	// save row, the scans a wait runs for, the last sends it filed and the
	// archive serial numbers looked up once per scan.
	plMu    sync.Mutex
	plLists *paperlessLists
	waiting map[string]bool
	filed   []filedSend
	asn     map[string]map[int]asnLookup

	// unresumed is set when the scans could not be listed as the server
	// started. keptScans resumes their sends once it can list them.
	unresumed atomic.Bool

	// newsMu guards news, a channel for each open event stream that draws
	// the scans of this desk.
	newsMu sync.Mutex
	news   map[chan struct{}]struct{}

	// heldMu guards the files this person dropped for the preview panel.
	heldMu  sync.Mutex
	held    map[string]*heldFile
	heldSeq uint64
}

func newDesk(s *Server, p Person, dd DeskDeps) *desk {
	return &desk{
		person:    p,
		scans:     dd.Scans,
		presets:   dd.Presets,
		paperless: dd.Paperless,
		folders:   dd.Folders,
		roots:     dd.Roots,
		s:         s,
		scanJobs:  map[string]*scanJob{},
		findLock:  make(chan struct{}, 1),
		waiting:   map[string]bool{},
		asn:       map[string]map[int]asnLookup{},
		news:      map[chan struct{}]struct{}{},
		held:      map[string]*heldFile{},
	}
}

// configFolders are the scan folders from the config, the first being the
// default. A Config built without Load may hold only ScanFolder, which is then
// the one folder.
func configFolders(cfg config.Config) []config.Folder {
	if len(cfg.ScanFolders) > 0 {
		return cfg.ScanFolders
	}
	if f, ok := cfg.Folder(""); ok {
		return []config.Folder{f}
	}
	return nil
}

// configRoots are the folder roots from the config, the folders the picker
// lists below.
func configRoots(cfg config.Config) []folders.Root {
	if len(cfg.FolderRoots) == 0 {
		return nil
	}
	roots := make([]folders.Root, len(cfg.FolderRoots))
	for i, f := range cfg.FolderRoots {
		roots[i] = folders.Root{Name: f.Name, Path: f.Path}
	}
	return roots
}

// tree is the folder tree of this desk's roots.
func (d *desk) tree() folders.Tree { return folders.Tree{Roots: d.roots} }

// deskMaking is a desk on its way: done closes when it is there, or when err
// says why it is not.
type deskMaking struct {
	done chan struct{}
	desk *desk
	err  error
}

// deskOf is the desk of p, made when p comes for the first time. The request
// that comes first makes it, and the others of p wait for that one, as two
// desks of one person would each keep their own idea of the same scans; one
// that waits stops when ctx ends. deskMu is held only to look, so a slow disk
// holds the requests of p and of nobody else. A desk that cannot be made is an
// error for all who waited and is tried again the next time; there is no other
// desk to fall back to. Nobody, a person without a name, gets none made.
func (s *Server) deskOf(ctx context.Context, p Person) (*desk, error) {
	s.deskMu.Lock()
	if d := s.desks[p.Name]; d != nil {
		s.deskMu.Unlock()
		return d, nil
	}
	if s.deps.Desk == nil || p.Name == "" {
		s.deskMu.Unlock()
		return nil, fmt.Errorf("there is no desk for %q", p.Name)
	}
	if m := s.making[p.Name]; m != nil {
		s.deskMu.Unlock()
		select {
		case <-m.done:
			return m.desk, m.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	// The error stands until makeDesk returns, so a panic in it, which ends
	// only its own request, leaves the others an answer.
	m := &deskMaking{done: make(chan struct{}), err: errors.New("making it did not end")}
	s.making[p.Name] = m
	s.deskMu.Unlock()
	defer func() {
		s.deskMu.Lock()
		delete(s.making, p.Name)
		if m.err == nil {
			s.desks[p.Name] = m.desk
		}
		s.deskMu.Unlock()
		close(m.done)
	}()
	m.desk, m.err = s.makeDesk(p)
	return m.desk, m.err
}

// makeDesk makes the desk of p and starts the waits that an earlier process
// left on it. When its scans cannot be listed there is no desk, as nothing
// would start those waits later.
func (s *Server) makeDesk(p Person) (*desk, error) {
	dd, err := s.deps.Desk(p)
	if err != nil {
		return nil, err
	}
	d := newDesk(s, p, dd)
	if err := s.resumeDesk(d); err != nil {
		return nil, err
	}
	return d, nil
}

// refresh draws the scans again in the open event streams of this desk. Call
// it after every change of a scan. Hub.Refresh is for the printers and the
// jobs, which all share: it polls CUPS and sends every stream a new footer, so
// others could count and time what happens on this desk.
func (d *desk) refresh() {
	d.newsMu.Lock()
	defer d.newsMu.Unlock()
	for ch := range d.news {
		poke(ch)
	}
}

// watch returns a channel that gets a value after each refresh, until stop is
// called. Several refreshes nobody has read yet are one.
func (d *desk) watch() (news <-chan struct{}, stop func()) {
	ch := make(chan struct{}, 1)
	d.newsMu.Lock()
	d.news[ch] = struct{}{}
	d.newsMu.Unlock()
	return ch, func() {
		d.newsMu.Lock()
		delete(d.news, ch)
		d.newsMu.Unlock()
	}
}

// visitor is what withPerson puts into the context of a request.
type visitor struct {
	person Person
	desk   *desk
}

type visitorKey struct{}

// withPerson puts the person behind each request, and their desk, into its
// context. It sits behind the Guard, so a refused request makes no desk. When
// the desk cannot be made it answers 500 and next never runs.
func (s *Server) withPerson(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := s.who(r)
		d, err := s.deskOf(r.Context(), p)
		if err != nil && errors.Is(err, r.Context().Err()) {
			return // the request ended while it waited: nobody reads the answer
		}
		if err != nil {
			log.Printf("skra: making the desk of %q: %v", p.Name, err)
			scanReply(w, http.StatusInternalServerError, deskFailedText, "bad")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), visitorKey{}, visitor{p, d})))
	})
}

// person is who the request comes from, or nobody for a request that did not
// pass withPerson.
func (s *Server) person(r *http.Request) Person {
	v, _ := r.Context().Value(visitorKey{}).(visitor)
	return v.person
}

// desk is the desk of the person the request comes from. A request that did not
// pass withPerson has none, and that is a bug in the routes: it panics rather
// than answer from the desk of somebody.
func (s *Server) desk(r *http.Request) *desk {
	return r.Context().Value(visitorKey{}).(visitor).desk
}
