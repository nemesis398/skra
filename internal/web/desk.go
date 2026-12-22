// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"sync"

	"github.com/nemesis398/skra/internal/config"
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
// save to, the first being the default.
type DeskDeps struct {
	Scans     *scan.Store
	Presets   string
	Paperless Paperless
	Folders   []config.Folder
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
	s         *Server

	// scanMu guards the last job of each session.
	scanMu   sync.Mutex
	scanJobs map[string]*scanJob

	// plMu guards what the server keeps of Paperless: the lists for the
	// save row, the scans a wait runs for, the last sends it filed and the
	// archive serial numbers looked up once per scan.
	plMu    sync.Mutex
	plLists *paperlessLists
	waiting map[string]bool
	filed   []filedSend
	asn     map[string]map[int]asnLookup
}

func newDesk(s *Server, p Person, dd DeskDeps) *desk {
	return &desk{
		person:    p,
		scans:     dd.Scans,
		presets:   dd.Presets,
		paperless: dd.Paperless,
		folders:   dd.Folders,
		s:         s,
		scanJobs:  map[string]*scanJob{},
		waiting:   map[string]bool{},
		asn:       map[string]map[int]asnLookup{},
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

// deskOf is the desk of p, made when p comes for the first time. The waits that
// an earlier process left on it start with it. The lock is held meanwhile: two
// desks of one person would each keep their own idea of the same scans. A desk
// that cannot be made is an error and is tried again the next time; there is no
// other desk to fall back to. Nobody, a person without a name, gets none made.
func (s *Server) deskOf(p Person) (*desk, error) {
	s.deskMu.Lock()
	defer s.deskMu.Unlock()
	if d := s.desks[p.Name]; d != nil {
		return d, nil
	}
	if s.deps.Desk == nil || p.Name == "" {
		return nil, fmt.Errorf("there is no desk for %q", p.Name)
	}
	dd, err := s.deps.Desk(p)
	if err != nil {
		return nil, err
	}
	d := newDesk(s, p, dd)
	s.desks[p.Name] = d
	s.resumeDesk(d)
	return d, nil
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
		d, err := s.deskOf(p)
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
