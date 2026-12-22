// SPDX-License-Identifier: AGPL-3.0-or-later

package printer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/ipp"
	"github.com/nemesis398/skra/internal/ipp/ipptest"
)

// inkAnswer is what a four-cartridge printer sends.
func inkAnswer() []byte {
	return ipptest.NewWire(0).Group(ipp.GroupPrinter).
		Str(ipp.TagName, "marker-names", "Black", "Cyan", "Magenta", "Yellow").
		Num(ipp.TagInteger, "marker-levels", 68, 48, 6, 12).
		Str(ipp.TagName, "marker-colors", "#000000", "#00FFFF", "#FF00FF", "#FFFF00").
		Str(ipp.TagKeyword, "marker-types", "ink-cartridge", "ink-cartridge", "ink-cartridge", "ink-cartridge").
		Str(ipp.TagKeyword, "printer-state-reasons", "marker-supply-low-report", "media-empty-warning").
		Str(ipp.TagText, "printer-state-message", "Sleeping").Bytes()
}

func ippServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s
}

func answer(b []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/ipp")
		w.Write(b)
	}
}

func TestQueryReadsMarkers(t *testing.T) {
	var got *ipp.Response
	var method, ctype, path string
	s := ippServer(t, func(w http.ResponseWriter, r *http.Request) {
		method, ctype, path = r.Method, r.Header.Get("Content-Type"), r.URL.Path
		body, _ := io.ReadAll(r.Body)
		got, _ = ipp.Decode(body)
		answer(inkAnswer())(w, r)
	})

	live := Query(context.Background(), "ipp://"+s.Listener.Addr().String()+"/ipp/print", nil)

	if !live.Reachable {
		t.Fatal("a printer that answered is not reachable")
	}
	var names, colors []string
	var levels []int
	for _, m := range live.Markers {
		names, colors, levels = append(names, m.Name), append(colors, m.Color), append(levels, m.Level)
	}
	if !slices.Equal(names, []string{"Black", "Cyan", "Magenta", "Yellow"}) ||
		!slices.Equal(colors, []string{"#000000", "#00FFFF", "#FF00FF", "#FFFF00"}) ||
		!slices.Equal(levels, []int{68, 48, 6, 12}) {
		t.Errorf("markers = %+v", live.Markers)
	}
	if live.Markers[0].Type != "ink-cartridge" {
		t.Errorf("type = %q", live.Markers[0].Type)
	}
	if !slices.Equal(live.Reasons, []string{"marker-supply-low-report", "media-empty-warning"}) || live.Message != "Sleeping" {
		t.Errorf("reasons %v, message %q", live.Reasons, live.Message)
	}
	if live.At.IsZero() {
		t.Error("At is not set")
	}

	if method != http.MethodPost || ctype != "application/ipp" || path != "/ipp/print" {
		t.Errorf("sent %s %s to %s", method, ctype, path)
	}
	if got == nil || got.Status != ipp.OpGetPrinterAttributes {
		t.Fatalf("request = %+v, want Get-Printer-Attributes", got)
	}
	op := got.Of(ipp.GroupOperation)[0]
	if op.String("printer-uri") != "ipp://"+s.Listener.Addr().String()+"/ipp/print" {
		t.Errorf("printer-uri = %q", op.String("printer-uri"))
	}
	want := []string{"marker-names", "marker-levels", "marker-colors", "marker-types", "printer-state-reasons", "printer-state-message", "printer-input-tray"}
	if g := op.Strings("requested-attributes"); !slices.Equal(g, want) {
		t.Errorf("requested-attributes = %v, want %v", g, want)
	}
}

func TestTraysFromTheirText(t *testing.T) {
	sample := "type=sheetFeedAutoRemovableTray;mediafeed=29700;mediaxfeed=21000;maxcapacity=250;level=-2;status=0;name=TRAY1;"
	values := []string{
		sample,
		"type=sheetFeedAutoRemovableTray;level=0;status=0;name=MP TRAY;",
		`type=sheetFeedAutoRemovableTray;level=50;status=16;name=Paper\;Tray;`,
		"type=sheetFeedAutoRemovableTray;level=nan;status=0;name=TRAY2;",
		"type=sheetFeedAutoRemovableTray;level=10;status=0;name=AUTO;",
		"type=sheetFeedAutoRemovableTray;level=10;status=0;",
		"type=sheetFeedAutoRemovableTray;level=5;status=32;name=TRAY2;",
	}
	want := []Tray{
		{Name: "TRAY1", Status: 0, Level: -2},
		{Name: "MP TRAY", Status: 0, Level: 0},
		{Name: "Paper;Tray", Status: 16, Level: 50},
		{Name: "TRAY2", Status: 32, Level: 5},
	}
	if got := traysFromText(values); !slices.Equal(got, want) {
		t.Errorf("trays = %+v, want %+v", got, want)
	}
}

// The printer sends printer-input-tray as an octetString, while this one sends
// it as text; both decode to a string and reach Live.Trays.
func TestQueryReadsTrays(t *testing.T) {
	w := ipptest.NewWire(0).Group(ipp.GroupPrinter).
		Attr(ipp.TagOctetString, "printer-input-tray", []byte("type=sheetFeedAutoRemovableTray;level=0;status=0;name=TRAY1;")).
		Attr(ipp.TagText, "", []byte("type=sheetFeedAutoRemovableTray;level=50;status=16;name=MP TRAY;"))
	s := ippServer(t, answer(w.Bytes()))
	live := Query(context.Background(), "ipp://"+s.Listener.Addr().String()+"/", nil)
	want := []Tray{
		{Name: "TRAY1", Status: 0, Level: 0},
		{Name: "MP TRAY", Status: 16, Level: 50},
	}
	if !slices.Equal(live.Trays, want) {
		t.Errorf("trays = %+v, want %+v", live.Trays, want)
	}
}

func TestQueryUnevenMarkerLists(t *testing.T) {
	// A Brother MFC sends levels and types but no names.
	b := ipptest.NewWire(0).Group(ipp.GroupPrinter).
		Num(ipp.TagInteger, "marker-levels", 50, 40).
		Str(ipp.TagKeyword, "marker-types", "toner", "toner", "opc").Bytes()
	s := ippServer(t, answer(b))
	live := Query(context.Background(), "ipp://"+s.Listener.Addr().String()+"/", nil)
	if !live.Reachable || len(live.Markers) != 3 || live.Markers[2].Level != -1 || live.Markers[0].Name != "" {
		t.Errorf("live = %+v", live)
	}
}

func TestQueryUnreachableIsAway(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close() // nothing listens here now

	start := time.Now()
	live := Query(context.Background(), "ipp://"+addr+"/ipp/print", nil)
	if live.Reachable {
		t.Error("a closed port is reachable")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestQueryGivesUpOnAPrinterThatNeverAnswers(t *testing.T) {
	old := timeout
	timeout = 100 * time.Millisecond
	defer func() { timeout = old }()
	release := make(chan struct{})
	s := ippServer(t, func(http.ResponseWriter, *http.Request) { <-release })
	defer close(release)

	start := time.Now()
	live := Query(context.Background(), "ipp://"+s.Listener.Addr().String()+"/", nil)
	if live.Reachable {
		t.Error("a hung printer is reachable")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %v, want about the timeout", d)
	}
}

func TestQueryTimeoutIsTwoSeconds(t *testing.T) {
	if timeout != 2*time.Second {
		t.Errorf("timeout = %v, want 2 s", timeout)
	}
}

func TestQueryFailuresAreAway(t *testing.T) {
	refused := ipptest.NewWire(0x0406).Bytes() // client-error-not-found
	for name, h := range map[string]http.HandlerFunc{
		"ipp error":   answer(refused),
		"html":        answer([]byte("<html>nope</html>")),
		"truncated":   answer(inkAnswer()[:12]),
		"empty":       answer(nil),
		"http error":  func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", 500) },
		"http 404":    http.NotFound,
		"no response": func(w http.ResponseWriter, _ *http.Request) { panic(http.ErrAbortHandler) },
	} {
		t.Run(name, func(t *testing.T) {
			s := ippServer(t, h)
			live := Query(context.Background(), "ipp://"+s.Listener.Addr().String()+"/", nil)
			if live.Reachable {
				t.Errorf("reachable: %+v", live)
			}
		})
	}
}

func TestQueryBadURIsAreAway(t *testing.T) {
	for _, uri := range []string{"", "ipp://", "://x", "usb://Brother/MFC", "ipp://host:notaport/", "dnssd://x"} {
		if Query(context.Background(), uri, nil).Reachable {
			t.Errorf("%q reachable", uri)
		}
	}
}

func TestQueryIPPSTrustsASelfSignedCertificate(t *testing.T) {
	s := httptest.NewTLSServer(answer(inkAnswer()))
	defer s.Close()
	live := Query(context.Background(), "ipps://"+s.Listener.Addr().String()+"/ipp/print", nil)
	if !live.Reachable || len(live.Markers) != 4 {
		t.Errorf("live = %+v", live)
	}
}

func TestQueryDoesNotFollowRedirects(t *testing.T) {
	var hits atomic.Int32
	target := ippServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		answer(inkAnswer())(w, r)
	})
	for _, code := range []int{301, 302, 307, 308} {
		bounce := ippServer(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/ipp/print", code)
		})
		live := Query(context.Background(), "ipp://"+bounce.Listener.Addr().String()+"/ipp/print", nil)
		if live.Reachable {
			t.Errorf("redirect %d counted as an answer", code)
		}
	}
	tbounce := httptest.NewTLSServer(http.RedirectHandler(target.URL, 307))
	defer tbounce.Close()
	if Query(context.Background(), "ipps://"+tbounce.Listener.Addr().String()+"/", nil).Reachable {
		t.Error("an ipps redirect counted as an answer")
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the redirect target was reached %d times", n)
	}
}

func TestQueryIPPDoesNotSpeakTLS(t *testing.T) {
	s := ippServer(t, answer(inkAnswer()))
	if Query(context.Background(), "ipps://"+s.Listener.Addr().String()+"/", nil).Reachable {
		t.Error("ipps against a plain server answered")
	}
}

func TestClientsIgnoreTheProxyEnvironment(t *testing.T) {
	for name, c := range map[string]*http.Client{"plain": plainClient, "tls": tlsClient} {
		tr, ok := c.Transport.(*http.Transport)
		if !ok || tr.Proxy != nil || c == http.DefaultClient {
			t.Errorf("%s client: want a dedicated transport without a proxy", name)
		}
	}
	for name, c := range map[string]*http.Client{"plain": plainClient, "tls": tlsClient} {
		if c.CheckRedirect == nil {
			t.Errorf("%s client follows redirects", name)
		}
	}
	if tr := tlsClient.Transport.(*http.Transport); !tr.TLSClientConfig.InsecureSkipVerify {
		t.Error("the tls client verifies certificates; printers carry self-signed ones")
	}
	if tr := plainClient.Transport.(*http.Transport); tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
		t.Error("the plain client skips verification")
	}
}

var uniques atomic.Int32

// unique makes a dnssd URI no other test (or run of the same test, under
// -count) has used, because the resolution cache is shared by the package.
func unique(format string) string {
	return strings.Replace(format, "%s", strconv.Itoa(int(uniques.Add(1)))+"-"+strconv.FormatInt(time.Now().UnixNano(), 36), 1)
}

type fakeResolver struct {
	uri   string
	err   error
	calls atomic.Int32
}

func (f *fakeResolver) Resolve(context.Context, string) (string, error) {
	f.calls.Add(1)
	return f.uri, f.err
}

func TestQueryResolvesDNSSD(t *testing.T) {
	s := ippServer(t, answer(inkAnswer()))
	r := &fakeResolver{uri: "ipp://" + s.Listener.Addr().String() + "/ipp/print"}
	live := Query(context.Background(), unique("dnssd://Resolves%20Once-%s._ipp._tcp.local/?uuid=1"), r)
	if !live.Reachable || len(live.Markers) != 4 {
		t.Errorf("live = %+v", live)
	}
}

func TestQueryDNSSDWithoutAResolverOrWhenItFailsIsAway(t *testing.T) {
	if Query(context.Background(), "dnssd://No%20Resolver._ipp._tcp.local/", nil).Reachable {
		t.Error("reachable without a resolver")
	}
	r := &fakeResolver{err: errors.New("no such service")}
	if Query(context.Background(), "dnssd://Gone._ipp._tcp.local/", r).Reachable {
		t.Error("reachable although resolving failed")
	}
	if Query(context.Background(), "dnssd://not-a-service/", Avahi{}).Reachable {
		t.Error("reachable from an unparseable dnssd URI")
	}
}

func TestQueryCachesTheResolutionUntilTheQueryFails(t *testing.T) {
	var down atomic.Bool
	s := ippServer(t, func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			http.Error(w, "away", 503)
			return
		}
		answer(inkAnswer())(w, r)
	})
	r := &fakeResolver{uri: "ipp://" + s.Listener.Addr().String() + "/"}
	uri := unique("dnssd://Cache%20Test-%s._ipp._tcp.local/")
	ctx := context.Background()

	for range 3 {
		if !Query(ctx, uri, r).Reachable {
			t.Fatal("not reachable")
		}
	}
	if n := r.calls.Load(); n != 1 {
		t.Errorf("resolved %d times for three queries, want 1", n)
	}

	down.Store(true)
	if Query(ctx, uri, r).Reachable {
		t.Fatal("reachable while down")
	}
	down.Store(false)
	if !Query(ctx, uri, r).Reachable {
		t.Fatal("not back")
	}
	if n := r.calls.Load(); n != 2 {
		t.Errorf("resolved %d times, want 2: a failed query drops the cache", n)
	}
}

func TestQueryDoesNotCacheAFailedResolution(t *testing.T) {
	r := &fakeResolver{err: errors.New("timeout")}
	uri := unique("dnssd://Never%20Cached-%s._ipp._tcp.local/")
	Query(context.Background(), uri, r)
	Query(context.Background(), uri, r)
	if n := r.calls.Load(); n != 2 {
		t.Errorf("resolved %d times, want 2", n)
	}
}

func TestQueryHonorsTheCallersContext(t *testing.T) {
	release := make(chan struct{})
	s := ippServer(t, func(http.ResponseWriter, *http.Request) { <-release })
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	Query(ctx, "ipp://"+s.Listener.Addr().String()+"/", nil)
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %v after the context ended", d)
	}
}

func TestPrinterURLs(t *testing.T) {
	for in, want := range map[string]string{
		"ipp://printer.local/ipp/print":        "http://printer.local:631/ipp/print",
		"ipps://printer.local/ipp/print":       "https://printer.local:631/ipp/print",
		"ipp://127.0.0.1:8631/ipp/print":       "http://127.0.0.1:8631/ipp/print",
		"ipp://[fe80::1%25eth0]:631/ipp/print": "http://[fe80::1%25eth0]:631/ipp/print",
		"ipp://[2001:db8::5]/ipp/print":        "http://[2001:db8::5]:631/ipp/print",
		"ipp://host/ipp/print?a=b":             "http://host:631/ipp/print?a=b",
		"ipp://host":                           "http://host:631/",
	} {
		got, _, err := httpURL(in)
		if err != nil || got != want {
			t.Errorf("httpURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	// The printer-uri names the printer to itself. An interface name means
	// nothing to the printer, so a link-local address goes without its zone;
	// the connection keeps it.
	for in, want := range map[string]string{
		"ipp://printer.local/ipp/print":            "ipp://printer.local:631/ipp/print",
		"ipps://[2001:db8::5]:443/ipp/print":       "ipps://[2001:db8::5]:443/ipp/print",
		"ipp://[fe80::1%25eth0]:631/ipp/print":     "ipp://[fe80::1]:631/ipp/print",
		"ipps://[fe80::1%25wlp3s0]/ipp/print?a=b":  "ipps://[fe80::1]:631/ipp/print?a=b",
		"ipp://[fe80::1%25wlp3s0]:60000/ipp/print": "ipp://[fe80::1]:60000/ipp/print",
		"ipp://[FE80::1%25eth0]/x":                 "ipp://[FE80::1]:631/x", // written as it came
		"ipp://a%25b/x":                            "ipp://a%25b:631/x",     // a % in a name is no zone
	} {
		_, got, err := httpURL(in)
		if err != nil || got != want {
			t.Errorf("httpURL(%q) printer-uri = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"usb://x/y", "socket://host:9100", "http://host/", "", "ipp:///x"} {
		if _, _, err := httpURL(in); err == nil {
			t.Errorf("httpURL(%q) accepted", in)
		}
	}
}

func TestIsLocalCUPS(t *testing.T) {
	for uri, want := range map[string]bool{
		"ipp://localhost:631/printers/x": true, "ipp://localhost/printers/x": true, "ipps://localhost:631/": true,
		"ipp://127.0.0.1:631/printers/x": true, "ipp://127.0.0.1/": true, "ipp://127.1.2.3:631/": true,
		"ipp://[::1]:631/printers/x": true, "ipp://[::1]/": true,
		"ipp://localhost:8631/ipp/print": false, "ipp://localhost:60000/ipp/print": false,
		"ipp://127.0.0.1:8631/": false, "ipp://printer.local:631/ipp/print": false, "ipp://192.168.1.5/": false,
		"ipp://[2001:db8::5]:631/": false, "": false,

		// http and https reach the same CUPS; the port is a number, and empty is 631.
		"http://localhost:631/printers/x": true, "https://localhost:631/": true, "http://127.0.0.1/": true,
		"http://localhost:8631/": false, "http://printer.local:631/": false,
		"ipp://localhost:0631/": true, "ipp://localhost:00631/": true, "ipp://localhost:631": true,
		"ipps://localhost:443/": false, "https://localhost:443/": false, "ipp://localhost:0/": false,
		// the unspecified addresses connect to this machine
		"ipp://0.0.0.0/": true, "ipp://0.0.0.0:631/": true, "ipp://[::]:631/": true, "ipp://[::]/": true,
		// names for this machine
		"ipp://localhost./": true, "ipp://LOCALHOST:631/": true, "ipp://foo.localhost/": true, "ipp://a.b.localhost:631/": true,
		"ipp://foo.localhost.:631/": true, "ipp://notlocalhost/": false, "ipp://localhost.example.com/": false,
		// scheme and host in other spellings, userinfo, IPv6 forms
		"IPP://localhost": true, "ipp://user:pw@localhost/": true, "ipp://a@b@localhost/": true,
		"ipp://[::ffff:127.0.0.1]/": true, "ipp://[::1%25lo]/": true, "ipp://[::1%25lo]:631/": true,
		"ipp://[fe80::1%25eth0]:631/": false,
		// what does not parse is not claimed (the caller refuses it); other schemes are not CUPS
		"ipp://local%68ost/": false, "file:///etc/passwd": false, "socket://localhost:631": false, "dnssd://localhost._ipp._tcp.local./": false,
	} {
		if got := IsLocalCUPS(uri); got != want {
			t.Errorf("IsLocalCUPS(%q) = %v, want %v", uri, got, want)
		}
	}
}

// countingTransport records every request instead of sending it.
type countingTransport struct{ n atomic.Int32 }

func (c *countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	c.n.Add(1)
	return nil, errors.New("must not be sent")
}

func TestQueryNeverSpeaksToThisMachinesCUPS(t *testing.T) {
	ct := &countingTransport{}
	oldP, oldT := plainClient.Transport, tlsClient.Transport
	plainClient.Transport, tlsClient.Transport = ct, ct
	defer func() { plainClient.Transport, tlsClient.Transport = oldP, oldT }()

	// Directly, and through a resolver that hands out the local CUPS.
	for _, uri := range []string{"ipp://127.0.0.1:631/printers/x", "ipps://localhost/printers/x", "ipp://[::1]:631/",
		"ipp://localhost:0631/", "ipp://0.0.0.0/", "ipp://foo.localhost/x", "http://localhost:631/x", "ipp://[::ffff:127.0.0.1]/", "ipp://localhost./"} {
		live := Query(context.Background(), uri, nil)
		if live.Reachable || !live.Own {
			t.Errorf("%s: %+v, want Own and not reachable", uri, live)
		}
	}
	for _, resolved := range []string{"ipp://127.0.0.1:631/printers/x", "ipp://[::ffff:127.0.0.1]:631/printers/x", "ipp://0.0.0.0/x", "ipp://localhost:0631/x"} {
		r := &fakeResolver{uri: resolved}
		uri := unique("dnssd://Own%20CUPS-%s._ipp._tcp.local/")
		for range 2 {
			live := Query(context.Background(), uri, r)
			if live.Reachable || !live.Own {
				t.Errorf("resolved %s: %+v, want Own and not reachable", resolved, live)
			}
		}
		if n := r.calls.Load(); n != 2 {
			t.Errorf("resolved %d times, want 2: a refused address is never cached", n)
		}
	}
	if n := ct.n.Load(); n != 0 {
		t.Errorf("%d requests went out to this machine's CUPS", n)
	}
}

func TestQueryOwnServiceFromTheResolverIsNotCachedOrAway(t *testing.T) {
	r := &fakeResolver{err: fmt.Errorf("avahi: %w", ErrOwnHost)}
	uri := unique("dnssd://Shared%20Queue-%s._ipp._tcp.local/")
	for range 2 {
		live := Query(context.Background(), uri, r)
		if live.Reachable || !live.Own {
			t.Errorf("live = %+v, want Own and not reachable", live)
		}
	}
	if n := r.calls.Load(); n != 2 {
		t.Errorf("resolved %d times, want 2", n)
	}
	// A plain failure is away, not own.
	if live := Query(context.Background(), unique("dnssd://Gone-%s._ipp._tcp.local/"), &fakeResolver{err: errors.New("timeout")}); live.Own {
		t.Error("a timeout is not this machine's own service")
	}
}

// A queue that was removed leaves no resolution behind: Forget drops every
// cached address whose dnssd URI keep does not want, and only those.
func TestForgetDropsTheResolutionsNotKept(t *testing.T) {
	s := ippServer(t, answer(inkAnswer()))
	r := &fakeResolver{uri: "ipp://" + s.Listener.Addr().String() + "/"}
	kept, gone := unique("dnssd://Kept-%s._ipp._tcp.local/"), unique("dnssd://Removed-%s._ipp._tcp.local/")
	ctx := context.Background()
	for _, uri := range []string{kept, gone} {
		if !Query(ctx, uri, r).Reachable {
			t.Fatalf("%s: not reachable", uri)
		}
	}
	if n := r.calls.Load(); n != 2 {
		t.Fatalf("resolved %d times, want 2", n)
	}
	Forget(func(uri string) bool { return uri == kept })
	if _, ok := resolved.Load(gone); ok {
		t.Error("the removed queue's address is still cached")
	}
	if _, ok := resolved.Load(kept); !ok {
		t.Error("the kept queue's address was dropped")
	}
	Query(ctx, kept, r)
	if n := r.calls.Load(); n != 2 {
		t.Errorf("resolved %d times, want 2: the kept address was asked again", n)
	}
}
