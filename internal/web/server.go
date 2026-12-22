// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/nemesis398/skra/internal/config"
	"github.com/nemesis398/skra/internal/escl"
	"github.com/nemesis398/skra/internal/printer"
	webassets "github.com/nemesis398/skra/web"
)

// Server holds the page templates and the token that every write must carry.
type Server struct {
	cfg    config.Config
	deps   Deps
	token  string
	tpl    *template.Template
	static http.Handler
	hub    *Hub
	// pollEvery and liveEvery are the hub's two intervals, the CUPS poll and
	// the printers' own answers. They live here, not in package variables,
	// so a test that lowers them for its server races no other test.
	pollEvery, liveEvery time.Duration
	// cardEvery is how often a printer is asked about a card it prints, and
	// cardWait how long it may wait for the card.
	cardEvery, cardWait time.Duration

	// cardMu guards cardTrays, the bypass trays that cards went to, by the
	// model of the printer.
	cardMu    sync.Mutex
	cardTrays map[string]*cardTray

	// pollLock guards the poll state: the tick count and the last good data.
	// It is a channel with one slot, not a mutex, so a page load can stop
	// waiting for it when its request ends. good is only written with goodMu
	// held too, so an action can read the names in it without waiting for a
	// poll that is under way.
	pollLock chan struct{}
	ticks    int
	haveDone bool
	good     Snapshot
	goodMu   sync.RWMutex

	// live is the last answer of each queried printer, by queue name. The
	// hub's live loop writes it and every CUPS poll reads it.
	liveMu sync.Mutex
	live   map[string]printer.Live

	// optsMu guards opts, the PPD choices last read for each queue. They are
	// asked again after a while, or at once when the queue changes.
	optsMu sync.Mutex
	opts   map[string]*queueOptionsEntry

	// turnsMu guards turns, which holds one place for each queue that was
	// changed: a change of its settings or its PPD waits for the one before
	// (resolveLocked).
	turnsMu sync.Mutex
	turns   map[string]chan struct{}

	// who says who a request comes from: always the configured user, as there
	// is no sign-in.
	who func(*http.Request) Person

	// deskMu guards desks, the desks made so far by the name of their person,
	// and making, those on their way. Every request takes it, so it is never
	// held over the disk or the network.
	deskMu sync.Mutex
	desks  map[string]*desk
	making map[string]*deskMaking

	// scannersMu guards what all desks share of the scanners: the ones last
	// listed and what each of them said it can do, by eSCL root.
	scannersMu sync.Mutex
	scanners   []escl.Scanner
	scanCaps   map[string]escl.Caps

	// now is the clock that dates a saved scan, and born when the server
	// was made: a scan from before then was left by an earlier process.
	now  func() time.Time
	born time.Time

	// idle is Serve's idle clock, nil when the server does not exit when
	// idle. A scan job holds it while it runs.
	idleMu sync.Mutex
	idle   *idleClock

	// waitCtx ends the waits for Paperless of every desk when waitStop is
	// called; waits counts them.
	waitCtx  context.Context
	waitStop context.CancelFunc
	waits    sync.WaitGroup
}

// New builds a Server that wants token on every write; LoadToken reads it
// from the state directory, so it outlives the process. The templates are
// embedded, so a parse error is a bug in the binary and panics at start.
func New(cfg config.Config, deps Deps, token string) *Server {
	static, err := fs.Sub(webassets.Assets, "static")
	if err != nil {
		panic(err)
	}
	s := &Server{
		cfg:    cfg,
		deps:   deps,
		token:  token,
		tpl:    template.Must(template.ParseFS(webassets.Assets, "templates/*.html")),
		static: http.StripPrefix("/static/", http.FileServer(http.FS(static))),

		pollLock:  make(chan struct{}, 1),
		pollEvery: pollEvery,
		liveEvery: liveEvery,
		cardEvery: 2 * time.Second,
		cardWait:  cardTimeout,
		cardTrays: map[string]*cardTray{},
		desks:     map[string]*desk{},
		making:    map[string]*deskMaking{},
		scanCaps:  map[string]escl.Caps{},
		opts:      map[string]*queueOptionsEntry{},
		turns:     map[string]chan struct{}{},
		now:       time.Now,
		born:      time.Now(),
	}
	s.waitCtx, s.waitStop = context.WithCancel(context.Background())
	s.cleanupHeldOnStart()
	s.hub = s.newHub()
	self := Person{Name: cfg.User, Admin: true}
	s.who = func(*http.Request) Person { return self }
	if deps.Desk == nil {
		s.desks[self.Name] = newDesk(s, self, DeskDeps{Scans: deps.Scans, Presets: deps.Presets,
			Paperless: deps.Paperless, Folders: configFolders(cfg), Roots: configRoots(cfg)})
	}
	return s
}

// newHub builds the hub for the server's intervals. Its live loop runs only
// when the server can ask printers itself.
func (s *Server) newHub() *Hub {
	h := NewHub(s.tickPoll, s.pollEvery)
	if s.deps.Query != nil {
		h.WithLive(s.livePoll, s.liveEvery)
	}
	return h
}

// Handler returns the routes behind the request guard, for the port of
// listen in the config. Serve guards the port of its listener instead. A
// listen without a port gives the guard an empty one, and it refuses every
// request.
func (s *Server) Handler() http.Handler {
	_, port, _ := net.SplitHostPort(s.cfg.Listen)
	return s.handlerOn(port)
}

// handlerOn returns the routes behind the request guard for port.
func (s *Server) handlerOn(port string) http.Handler {
	mux := http.NewServeMux()
	for path, which := range pages {
		pattern := "GET " + path
		if path == "/" {
			pattern = "GET /{$}" // the overview, not every path
		}
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { s.render(w, r, which) })
	}
	mux.HandleFunc("GET /events", s.events)
	s.actionRoutes(mux)
	s.heldRoutes(mux)
	s.cardRoutes(mux)
	s.printerRoutes(mux)
	s.scanRoutes(mux)
	s.presetRoutes(mux)
	s.settingsRoutes(mux)
	// The static files are the same for all, so they need no person.
	outer := http.NewServeMux()
	outer.Handle("GET /static/{file}", s.static) // one file, never the directory listing
	outer.Handle("/", s.withPerson(mux))
	return Guard(outer, port, s.token)
}
