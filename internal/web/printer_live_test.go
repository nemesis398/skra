// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/config"
	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/ipp"
	"github.com/nemesis398/skra/internal/ipp/ipptest"
	"github.com/nemesis398/skra/internal/printer"
)

// fakeQuery stands in for printer.Query: a test sets the answer per device URI.
type fakeQuery struct {
	mu      sync.Mutex
	answers map[string]printer.Live
	asked   []string
	delay   time.Duration
}

func (q *fakeQuery) query(ctx context.Context, uri string) printer.Live {
	time.Sleep(q.delay)
	q.mu.Lock()
	defer q.mu.Unlock()
	q.asked = append(q.asked, uri)
	return q.answers[uri]
}

func (q *fakeQuery) set(uri string, l printer.Live) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.answers == nil {
		q.answers = map[string]printer.Live{}
	}
	q.answers[uri] = l
}

func (q *fakeQuery) askedURIs() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]string(nil), q.asked...)
}

func liveServer(f *fakeCUPS, q *fakeQuery) *Server {
	return New(config.Config{Listen: "127.0.0.1:7631", User: "mika"}, Deps{CUPS: f, Query: q.query}, NewToken())
}

// pageWithLive asks the printers once, as the hub's live loop does, then renders.
func pageWithLive(t *testing.T, s *Server) string {
	t.Helper()
	s.poll(context.Background(), true) // learn the queues
	s.livePoll(context.Background())
	rec := get(s.Handler(), "/")
	if rec.Code != 200 {
		t.Fatalf("GET /: status %d", rec.Code)
	}
	return rec.Body.String()
}

func liveInks() []cups.Marker {
	return []cups.Marker{{Name: "Foo toner", Level: 91, Low: -1}, {Name: "Bar drum", Level: 33, Low: -1}}
}

func TestLivePreferredOverCUPS(t *testing.T) {
	p := brother()
	q := &fakeQuery{}
	q.set(p.DeviceURI, printer.Live{Reachable: true, Markers: liveInks(), At: time.Now()})
	body := pageWithLive(t, liveServer(&fakeCUPS{printers: []cups.Printer{p}}, q))

	for _, want := range []string{`<span class="k">Fo</span>`, `<span class="k">Ba</span>`, "91 %", "33 %", "ready"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, unwanted := range []string{"ink as of", "68 %", "no ink levels", `class="st away"`, `<span class="k">C</span>`} {
		if strings.Contains(body, unwanted) {
			t.Errorf("page has %q although the printer answered", unwanted)
		}
	}
}

func TestLiveUnreachableIsAwayNotRed(t *testing.T) {
	p := brother()
	q := &fakeQuery{}
	q.set(p.DeviceURI, printer.Live{Reachable: false, At: time.Now()})
	body := pageWithLive(t, liveServer(&fakeCUPS{printers: []cups.Printer{p}}, q))

	for _, want := range []string{`class="panel pr away"`, `class="st away"`, "away", "ink as of", "the last time CUPS spoke to it"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// Not a bare "bad": the page token is random hex and can spell it.
	if strings.Contains(body, "st bad") || strings.Contains(body, "pr bad") || strings.Contains(body, " ready") {
		t.Error("an unreachable printer must be away, never bad or ready")
	}
}

func TestLiveUnreachableBeatsWhateverCUPSThinks(t *testing.T) {
	p := brother()
	p.State, p.Reasons = 5, []string{"media-jam-error"}
	q := &fakeQuery{}
	q.set(p.DeviceURI, printer.Live{Reachable: false, At: time.Now()})
	body := pageWithLive(t, liveServer(&fakeCUPS{printers: []cups.Printer{p}}, q))
	if !strings.Contains(body, `class="st away"`) || strings.Contains(body, "paper jam") || strings.Contains(body, "needs you") {
		t.Errorf("an unreachable printer shows its stale CUPS state:\n%s", body)
	}
}

// A live answer is fresher than CUPS's offline-report, which CUPS clears only
// when it next probes the printer.
func TestLiveReachableBeatsCUPSOffline(t *testing.T) {
	p := brother()
	p.Reasons = []string{"offline-report"}
	q := &fakeQuery{}
	q.set(p.DeviceURI, printer.Live{Reachable: true, Markers: liveInks(), At: time.Now()})
	body := pageWithLive(t, liveServer(&fakeCUPS{printers: []cups.Printer{p}}, q))
	if strings.Contains(body, `class="st away"`) || strings.Contains(body, `class="panel pr away"`) {
		t.Error("a printer that answered is not away because CUPS still says offline")
	}
	if !strings.Contains(body, "ready") || !strings.Contains(body, "91 %") || strings.Contains(body, "ink as of") {
		t.Error("the cell should read ready with the live inks")
	}
}

func TestLiveReachableKeepsCUPSsOtherReasons(t *testing.T) {
	p := brother()
	p.Reasons = []string{"offline-report", "media-empty-error"}
	q := &fakeQuery{}
	q.set(p.DeviceURI, printer.Live{Reachable: true, Markers: liveInks(), At: time.Now()})
	body := pageWithLive(t, liveServer(&fakeCUPS{printers: []cups.Printer{p}}, q))
	if !strings.Contains(body, "out of paper") || strings.Contains(body, `class="st away"`) {
		t.Errorf("only offline is stale; the paper reason must stay:\n%s", body)
	}
}

func TestLiveOfflineWithoutALiveEntryStaysAway(t *testing.T) {
	p := brother() // ipp://, so it is asked, but the live loop has not answered yet
	p.Reasons = []string{"offline-report"}
	body := get(liveServer(&fakeCUPS{printers: []cups.Printer{p}}, &fakeQuery{}).Handler(), "/").Body.String()
	if !strings.Contains(body, `class="st away"`) {
		t.Error("CUPS offline-report with no live entry should read away")
	}
}

// An away printer's ink is CUPS's last word, drawn grey, so it carries no low
// mark: the low color never showed on it anyway. Away by CUPS's offline
// report and away by a live round that got no answer are the same.
func TestAwayInkIsNeverLow(t *testing.T) {
	cupsOffline := brother() // Magenta at 6 % is below its low mark of 10
	cupsOffline.Reasons = []string{"offline-report"}
	noAnswer := map[string]printer.Live{"Virtual-MFC": {Reachable: false}}
	for name, pv := range map[string]printerView{
		"CUPS offline": printerCell(cupsOffline, "", time.Now(), nil),
		"no answer":    printerCell(brother(), "", time.Now(), noAnswer),
	} {
		if !pv.Away || len(pv.Inks) != 4 {
			t.Fatalf("%s: away %t with %d inks, want away with 4", name, pv.Away, len(pv.Inks))
		}
		for _, ink := range pv.Inks {
			if ink.Low {
				t.Errorf("%s: ink %s is marked low on an away printer", name, ink.Label)
			}
		}
	}
	// A printer that is not away still marks its low ink.
	if pv := printerCell(brother(), "", time.Now(), nil); !pv.Inks[2].Low {
		t.Error("a ready printer's Magenta at 6 % lost its low mark")
	}
}

func TestLiveBeforeTheFirstAnswerShowsCUPS(t *testing.T) {
	// No live loop has run: the page falls back to CUPS's levels and says so.
	f := &fakeCUPS{printers: []cups.Printer{brother()}}
	body := get(liveServer(f, &fakeQuery{}).Handler(), "/").Body.String()
	for _, want := range []string{"ink as of", "the last time CUPS spoke to it", "68 %", `<span class="k">C</span>`, "ready"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, `class="st away"`) {
		t.Error("a printer nobody asked yet is not away")
	}
}

func TestLiveReachableWithoutMarkersKeepsCUPSLevels(t *testing.T) {
	p := brother()
	q := &fakeQuery{}
	q.set(p.DeviceURI, printer.Live{Reachable: true, At: time.Now()})
	body := pageWithLive(t, liveServer(&fakeCUPS{printers: []cups.Printer{p}}, q))
	if !strings.Contains(body, "68 %") || !strings.Contains(body, "ink as of") {
		t.Error("a printer that sends no markers should keep CUPS's levels with their age")
	}
	if strings.Contains(body, `class="st away"`) {
		t.Error("a printer that answered is not away")
	}
}

func TestLiveAsOfLineNeedsATime(t *testing.T) {
	p := brother()
	p.MarkersAt = time.Time{}
	body := pageWithLive(t, liveServer(&fakeCUPS{printers: []cups.Printer{p}}, &fakeQuery{}))
	if strings.Contains(body, "ink as of") || strings.Contains(body, "no ink levels") {
		t.Error("levels without marker-change-time get no age line")
	}
	if !strings.Contains(body, "68 %") {
		t.Error("the levels are missing")
	}
}

func TestLiveOnlyAsksPrintersItCanReach(t *testing.T) {
	mk := func(name, uri string) cups.Printer {
		p := brother()
		p.Name, p.Info, p.DeviceURI = name, name, uri
		return p
	}
	queried := map[string]string{
		"Ipp": "ipp://printer.local/ipp/print", "Ipps": "ipps://printer.local/ipp/print",
		"Dnssd": "dnssd://Brother%20X._ipp._tcp.local/", "Usbbridge": "ipp://localhost:60000/ipp/print",
	}
	skipped := map[string]string{
		"Usb": "usb://Brother/MFC", "Sock": "socket://10.0.0.5:9100", "Lpd": "lpd://10.0.0.5/q",
		"Cls": "implicitclass://Foo/", "File": "file:///dev/null", "Http": "http://10.0.0.5:631/ipp", "None": "",
	}
	var ps []cups.Printer
	q := &fakeQuery{}
	for n, u := range queried {
		ps = append(ps, mk(n, u))
		q.set(u, printer.Live{Reachable: false, At: time.Now()})
	}
	for n, u := range skipped {
		ps = append(ps, mk(n, u))
		q.set(u, printer.Live{Reachable: false, At: time.Now()}) // would read away if asked
	}
	s := liveServer(&fakeCUPS{printers: ps}, q)
	body := pageWithLive(t, s)

	asked := strings.Join(q.askedURIs(), " ")
	for n, u := range skipped {
		if u != "" && strings.Contains(asked, u) {
			t.Errorf("%s (%s) was queried", n, u)
		}
	}
	if len(q.askedURIs()) != len(queried) {
		t.Errorf("asked %d printers, want %d: %v", len(q.askedURIs()), len(queried), q.askedURIs())
	}
	snap := s.poll(context.Background(), false)
	for n := range skipped {
		if _, ok := snap.Live[n]; ok {
			t.Errorf("%s has a live entry", n)
		}
	}
	for n := range queried {
		if _, ok := snap.Live[n]; !ok {
			t.Errorf("%s has no live entry", n)
		}
	}
	if got := strings.Count(body, `class="panel pr away"`); got != len(queried) {
		t.Errorf("%d cells are away, want %d: only the queried printers can be away without CUPS saying so", got, len(queried))
	}
	if got := strings.Count(body, "ink as of"); got != len(queried)+len(skipped) {
		t.Errorf("%d cells show CUPS's levels, want %d", got, len(queried)+len(skipped))
	}
}

func TestLiveOwnServiceIsNotAwayAndNotAsked(t *testing.T) {
	p := brother()
	p.DeviceURI = "dnssd://Shared%20Queue._ipp._tcp.local/"
	q := &fakeQuery{}
	q.set(p.DeviceURI, printer.Live{Own: true, At: time.Now()}) // refused: it resolved to this machine's CUPS
	s := liveServer(&fakeCUPS{printers: []cups.Printer{p}}, q)
	body := pageWithLive(t, s)
	if _, ok := s.poll(context.Background(), false).Live[p.Name]; ok {
		t.Error("a refused queue has a live entry")
	}
	for _, want := range []string{"ready", "ink as of", "68 %"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, `class="st away"`) {
		t.Error("a queue that resolves to this machine's CUPS is not away")
	}
}

func TestLiveQueriesInParallel(t *testing.T) {
	var ps []cups.Printer
	q := &fakeQuery{delay: 200 * time.Millisecond}
	for _, n := range []string{"A", "B", "C", "D"} {
		p := brother()
		p.Name, p.Info, p.DeviceURI = n, n, "ipp://"+n+".local/ipp/print"
		ps = append(ps, p)
	}
	s := liveServer(&fakeCUPS{printers: ps}, q)
	s.poll(context.Background(), true)
	start := time.Now()
	s.livePoll(context.Background())
	if d := time.Since(start); d > 450*time.Millisecond {
		t.Errorf("four printers took %v, want about 200 ms", d)
	}
	if n := len(q.askedURIs()); n != 4 {
		t.Errorf("asked %d, want 4", n)
	}
}

func TestLiveKeepsTheLastAnswerAcrossPolls(t *testing.T) {
	p := brother()
	q := &fakeQuery{}
	q.set(p.DeviceURI, printer.Live{Reachable: false, At: time.Now()})
	s := liveServer(&fakeCUPS{printers: []cups.Printer{p}}, q)
	s.poll(context.Background(), true)
	s.livePoll(context.Background())
	for range 3 { // the 2 s CUPS ticks
		snap := s.poll(context.Background(), false)
		if l, ok := snap.Live[p.Name]; !ok || l.Reachable {
			t.Fatalf("poll lost the live answer: %+v", snap.Live)
		}
	}
	if n := len(q.askedURIs()); n != 1 {
		t.Errorf("a CUPS poll asked the printer: %d queries", n)
	}
}

func TestLiveAnswerGoesStale(t *testing.T) {
	p := brother()
	q := &fakeQuery{}
	q.set(p.DeviceURI, printer.Live{Reachable: true, Markers: liveInks(), At: time.Now().Add(-time.Hour)})
	s := liveServer(&fakeCUPS{printers: []cups.Printer{p}}, q)
	s.poll(context.Background(), true)
	s.livePoll(context.Background()) // the fake answers with an hour-old time
	snap := s.poll(context.Background(), false)
	if _, ok := snap.Live[p.Name]; ok {
		t.Error("an answer an hour old still counts")
	}
}

func TestLivePollReportsChanges(t *testing.T) {
	p := brother()
	q := &fakeQuery{}
	q.set(p.DeviceURI, printer.Live{Reachable: true, Markers: liveInks()})
	s := liveServer(&fakeCUPS{printers: []cups.Printer{p}}, q)
	s.poll(context.Background(), true)
	if !s.livePoll(context.Background()) {
		t.Error("first answer is a change")
	}
	if s.livePoll(context.Background()) {
		t.Error("the same answer again is no change")
	}
	q.set(p.DeviceURI, printer.Live{Reachable: false})
	if !s.livePoll(context.Background()) {
		t.Error("going away is a change")
	}
}

func TestLivePollWithoutQueryAsksNobody(t *testing.T) {
	s := serverFor(&fakeCUPS{printers: []cups.Printer{brother()}})
	if s.hub.live != nil {
		t.Error("a server without Query runs a live loop")
	}
	if s.livePoll(context.Background()) {
		t.Error("changed without a Query")
	}
}

func TestLivePollFindsTheQueuesItselfOnTheFirstRound(t *testing.T) {
	// A bare /events client subscribes before any CUPS poll has finished.
	p := brother()
	q := &fakeQuery{}
	q.set(p.DeviceURI, printer.Live{Reachable: true, Markers: liveInks()})
	s := liveServer(&fakeCUPS{printers: []cups.Printer{p}}, q)
	if !s.livePoll(context.Background()) {
		t.Error("no answer although CUPS knows a queue")
	}
}

func TestLiveEventsPushAwayAndBack(t *testing.T) {
	p := brother()
	q := &fakeQuery{}
	q.set(p.DeviceURI, printer.Live{Reachable: true, Markers: liveInks(), At: time.Now()})
	s := liveServer(&fakeCUPS{printers: []cups.Printer{p}}, q)
	s.liveEvery = 30 * time.Millisecond
	withPollEvery(s, 20*time.Millisecond)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	c := openEvents(t, ts)

	waitFor := func(what, want string, absent bool) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			name, data := c.event(t)
			if name == "printers" && strings.Contains(data, want) != absent {
				return
			}
		}
		t.Fatalf("no printers fragment %s", what)
	}
	waitFor("with the live inks", "91 %", false)
	q.set(p.DeviceURI, printer.Live{Reachable: false, At: time.Now()})
	waitFor("away", `class="st away"`, false)
	q.set(p.DeviceURI, printer.Live{Reachable: true, Markers: liveInks(), At: time.Now()})
	waitFor("back", `class="st away"`, true)
}

func TestConnectionLabel(t *testing.T) {
	for uri, want := range map[string]string{
		"usb://Brother/MFC-L2710DW?serial=1":             "USB",
		"ipp://localhost:60000/ipp/print":                "USB through ipp-usb",
		"ipp://127.0.0.1:60001/ipp/print":                "USB through ipp-usb",
		"ipp://localhost:65535/ipp/print":                "USB through ipp-usb",
		"ipp://localhost:8631/ipp/print":                 "network",
		"ipp://localhost:59999/ipp/print":                "network",
		"ipp://localhost/ipp/print":                      "network",
		"ipp://localhost:631/printers/x":                 "network",
		"ipps://127.0.0.1:8631/ipp/print":                "network",
		"dnssd://Brother%20MFC._ipp._tcp.local/":         "network",
		"dnssd://Brother%20MFC%20(USB)._ipp._tcp.local/": "USB through ipp-usb",
		"ipp://printer.local/ipp/print":                  "network",
		"socket://10.0.0.5:9100":                         "network",
		"implicitclass://Foo/":                           "implicitclass",
		"":                                               "",
		"ipp://localhost:notaport/":                      "network",
		"ipp://localhost.example.com:60000/ipp/print":    "network",
	} {
		if got := connection(uri); got != want {
			t.Errorf("connection(%q) = %q, want %q", uri, got, want)
		}
	}
}

func TestQueryable(t *testing.T) {
	for uri, want := range map[string]bool{
		"ipp://a/b": true, "ipps://a/b": true, "ipp://localhost:8631/ipp/print": true, "ipp://localhost:60000/ipp/print": true,
		"ipp://localhost:631/printers/x": false, "ipp://localhost/printers/x": false, "ipps://localhost:631/": false,
		"ipp://127.0.0.1:631/printers/x": false, "ipp://127.0.0.1/": false, "ipp://[::1]:631/printers/x": false,
		"ipp://[::1]/": false, "ipp://127.1.2.3:631/": false, "ipp://a:631/b": true, "dnssd://x._ipp._tcp.local/": true,
		"usb://a": false, "socket://a:9100": false, "lpd://a/q": false, "implicitclass://a": false,
		"file:///x": false, "http://a/": false, "": false, "ipp": false,
	} {
		if got := queryable(uri); got != want {
			t.Errorf("queryable(%q) = %v, want %v", uri, got, want)
		}
	}
}

// countingResolver hands out one address and counts how often it was asked.
type countingResolver struct {
	uri   string
	calls atomic.Int32
}

func (r *countingResolver) Resolve(context.Context, string) (string, error) {
	r.calls.Add(1)
	return r.uri, nil
}

// The live loop forgets the address of a dnssd queue that is gone, so a queue
// added again later under the same name is resolved afresh. The real
// printer.Query runs, against a printer on a random port of 127.0.0.1.
func TestLivePollForgetsTheAddressOfARemovedQueue(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/ipp")
		w.Write(ipptest.NewWire(0).Group(ipp.GroupPrinter).Bytes())
	}))
	defer srv.Close()
	r := &countingResolver{uri: "ipp://" + srv.Listener.Addr().String() + "/ipp/print"}
	p := brother()
	p.DeviceURI = "dnssd://Forget%20Me-" + strconv.FormatInt(time.Now().UnixNano(), 36) + "._ipp._tcp.local/"
	f := &fakeCUPS{printers: []cups.Printer{p}}
	s := New(config.Config{Listen: "127.0.0.1:7631", User: "mika"}, Deps{CUPS: f, Query: func(ctx context.Context, uri string) printer.Live {
		return printer.Query(ctx, uri, r)
	}}, NewToken())
	ctx := context.Background()
	round := func() {
		s.poll(ctx, true)
		s.livePoll(ctx)
	}

	round()
	round()
	if n := r.calls.Load(); n != 1 {
		t.Fatalf("resolved %d times in two rounds, want 1: the address is cached", n)
	}
	f.set(func(f *fakeCUPS) { f.printers = nil })
	round()
	f.set(func(f *fakeCUPS) { f.printers = []cups.Printer{p} })
	round()
	if n := r.calls.Load(); n != 2 {
		t.Errorf("resolved %d times, want 2: the removed queue's address was kept", n)
	}
}
