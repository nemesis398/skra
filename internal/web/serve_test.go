// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

type served struct {
	addr string
	done chan error
	ln   net.Listener
}

func startServe(t *testing.T, idle time.Duration) *served {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := serverFor(&fakeCUPS{}) // its config says 7631; the guard takes the listener's port
	sv := &served{addr: ln.Addr().String(), done: make(chan error, 1), ln: ln}
	go func() { sv.done <- s.Serve(ln, idle) }()
	t.Cleanup(func() { ln.Close() })
	return sv
}

func (sv *served) exited(within time.Duration) (bool, error) {
	select {
	case err := <-sv.done:
		return true, err
	case <-time.After(within):
		return false, nil
	}
}

func TestIdleExitWithoutRequests(t *testing.T) {
	sv := startServe(t, 100*time.Millisecond)
	start := time.Now()
	ok, err := sv.exited(2 * time.Second)
	if !ok || err != nil {
		t.Fatalf("Serve did not return nil after the idle time (returned %t, err %v)", ok, err)
	}
	if d := time.Since(start); d < 90*time.Millisecond {
		t.Errorf("returned after %v, before the idle time", d)
	}
}

// The gaps between the requests are well under the idle time, so a slow
// round trip under -race does not let the timer run out between two.
func TestIdleExitWaitsForTheLastRequest(t *testing.T) {
	sv := startServe(t, 500*time.Millisecond)
	for range 4 { // each request moves the end of activity
		time.Sleep(150 * time.Millisecond)
		req, _ := http.NewRequest("GET", "http://"+sv.addr+"/static/skra.css", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if ok, _ := sv.exited(50 * time.Millisecond); ok {
		t.Fatal("Serve returned while requests were still coming")
	}
	if ok, err := sv.exited(2 * time.Second); !ok || err != nil {
		t.Fatalf("Serve did not return nil afterwards (returned %t, err %v)", ok, err)
	}
}

func TestIdleExitNotWhileAnEventStreamIsOpen(t *testing.T) {
	sv := startServe(t, 100*time.Millisecond)
	req, _ := http.NewRequest("GET", "http://"+sv.addr+"/events", nil)
	ctx := t.Context()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if ct := resp.Header.Get("Content-Type"); resp.StatusCode != 200 || !strings.HasPrefix(ct, "text/event-stream") {
		resp.Body.Close()
		t.Fatalf("GET /events: status %d, content type %q; want 200 and text/event-stream", resp.StatusCode, ct)
	}
	if ok, _ := sv.exited(500 * time.Millisecond); ok {
		t.Fatal("Serve returned with an event stream open")
	}
	resp.Body.Close()
	if ok, err := sv.exited(3 * time.Second); !ok || err != nil {
		t.Fatalf("Serve did not return nil after the stream closed (returned %t, err %v)", ok, err)
	}
}

func TestServeWithoutIdleTimeNeverExits(t *testing.T) {
	sv := startServe(t, 0)
	if ok, _ := sv.exited(300 * time.Millisecond); ok {
		t.Fatal("Serve returned with idle 0")
	}
	sv.ln.Close()
	if ok, err := sv.exited(2 * time.Second); !ok || err == nil {
		t.Errorf("closing the listener gave (returned %t, err %v), want an error", ok, err)
	}
}

// The page loads the scripts in the order they depend on each other: core
// first, then the tabs, then the statements that run at load.
func TestPageLoadsItsScripts(t *testing.T) {
	h := newTestServer().Handler()
	rec := get(h, "/")
	if rec.Code != 200 {
		t.Fatalf("GET /: status %d", rec.Code)
	}
	body := rec.Body.String()
	want := []string{
		"/static/core.js",
		"/static/printers.js",
		"/static/print.js",
		"/static/held.js",
		"/static/cards.js",
		"/static/scan.js",
		"/static/viewer.js",
		"/static/edit.js",
		"/static/pages.js",
		"/static/presets.js",
		"/static/settings.js",
		"/static/start.js",
	}
	srcs := regexp.MustCompile(`<script\b[^>]*\bsrc="([^"]+)"`).FindAllStringSubmatch(body, -1)
	if len(srcs) != len(want) {
		var got []string
		for _, m := range srcs {
			got = append(got, m[1])
		}
		t.Fatalf("the page names scripts %v, want %v", got, want)
	}
	node, nodeErr := exec.LookPath("node")
	dir := t.TempDir()
	for i, m := range srcs {
		src := m[1]
		if src != want[i] {
			t.Errorf("script %d is %q, want %q", i+1, src, want[i])
		}
		if n := strings.Count(body, src); n != 1 {
			t.Errorf("the page names %s %d times, want once", src, n)
		}
		res := get(h, src)
		if res.Code != 200 {
			t.Errorf("GET %s: status %d, want 200", src, res.Code)
			continue
		}
		if ct := res.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
			t.Errorf("GET %s: Content-Type %q, want a script", src, ct)
		}
		if nodeErr != nil {
			continue
		}
		path := filepath.Join(dir, filepath.Base(src))
		if err := os.WriteFile(path, res.Body.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(node, "--check", path).CombinedOutput(); err != nil {
			t.Errorf("node --check %s: %v\n%s", src, err, out)
		}
	}
}

// The guard takes its port from the socket it serves, not from listen in the
// config: a socket unit on another port works, and the configured port is
// refused there.
func TestServeGuardsTheListenersPort(t *testing.T) {
	sv := startServe(t, 0)
	_, port, _ := net.SplitHostPort(sv.addr)
	for _, tc := range []struct {
		host string
		want int
	}{
		{"127.0.0.1:" + port, 200},
		{"localhost:" + port, 200},
		{"127.0.0.1:7631", 403},
	} {
		req, _ := http.NewRequest("GET", "http://"+sv.addr+"/static/skra.css", nil)
		req.Host = tc.host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("Host %s: status %d, want %d", tc.host, resp.StatusCode, tc.want)
		}
	}
}

// The timer decides under the clock's lock whether to end the server, and
// closes expired under it too, so a request that starts as it fires either
// counts first and keeps the server up, or comes after the decision.
func TestIdleClockFireKeepsARequestInFlight(t *testing.T) {
	c := newIdleClock(time.Hour)
	defer c.timer.Stop()
	c.start()
	c.fire() // the timer fired just as the request began
	select {
	case <-c.expired:
		t.Fatal("expired with a request in flight")
	default:
	}
	c.end() // the last request ends and starts the timer over
	if !c.timer.Stop() {
		t.Error("the timer was not armed again after the last request")
	}
	c.fire()
	select {
	case <-c.expired:
	default:
		t.Fatal("not expired with nothing in flight")
	}
	c.fire() // a second firing does not close twice
}

// A connection that sends no headers, or keeps alive with no request, is
// closed in the end, also in a server started by hand that never exits.
func TestServeBoundsTheWaitForHeaders(t *testing.T) {
	srv := serverFor(&fakeCUPS{}).httpServer("7631")
	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, want 10s", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout != 2*time.Minute {
		t.Errorf("IdleTimeout = %v, want 2m", srv.IdleTimeout)
	}
}

// Under socket activation the unit decides the socket. Serve refuses one that
// is not TCP on 127.0.0.1, which another host could reach or which has no
// port for the Host check, and names the socket and the fix.
func TestServeRefusesASocketOffLoopback(t *testing.T) {
	sockets := map[string]func() (net.Listener, error){
		"another loopback address": func() (net.Listener, error) { return net.Listen("tcp", "127.0.0.2:0") },
		"a unix socket":            func() (net.Listener, error) { return net.Listen("unix", filepath.Join(t.TempDir(), "s")) },
	}
	if ln, err := net.Listen("tcp6", "[::1]:0"); err == nil {
		ln.Close()
		sockets["IPv6 loopback"] = func() (net.Listener, error) { return net.Listen("tcp6", "[::1]:0") }
	}
	for name, listen := range sockets {
		t.Run(name, func(t *testing.T) {
			ln, err := listen()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ln.Close() })
			done := make(chan error, 1)
			go func() { done <- serverFor(&fakeCUPS{}).Serve(ln, 0) }()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("Serve returned nil")
				}
				msg := err.Error()
				if !strings.Contains(msg, ln.Addr().String()) || !strings.Contains(msg, "127.0.0.1:7631") {
					t.Errorf("error %q does not name the socket %s and the fix", msg, ln.Addr())
				}
			case <-time.After(time.Second):
				t.Fatalf("Serve served on %s %s", ln.Addr().Network(), ln.Addr())
			}
		})
	}
}

// The wildcard sockets a unit gets from ListenStream=7631 or 0.0.0.0:7631 are
// refused too; they are checked by address, so no test listens on them.
func TestLoopbackPort(t *testing.T) {
	for _, tc := range []struct {
		addr net.Addr
		want string // the port, or "" for a refusal
	}{
		{&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 7631}, "7631"},
		{&net.TCPAddr{IP: net.IPv4zero, Port: 7631}, ""},
		{&net.TCPAddr{IP: net.IPv6unspecified, Port: 7631}, ""},
		{&net.TCPAddr{IP: net.IPv4(192, 168, 1, 20), Port: 7631}, ""},
		{&net.TCPAddr{IP: net.IPv6loopback, Port: 7631}, ""},
		{&net.UnixAddr{Name: "/run/user/1000/skra.sock", Net: "unix"}, ""},
	} {
		port, err := loopbackPort(tc.addr)
		if port != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("loopbackPort(%s %s) = %q, %v; want %q", tc.addr.Network(), tc.addr, port, err, tc.want)
		}
		if err != nil && (!strings.Contains(err.Error(), tc.addr.String()) || !strings.Contains(err.Error(), "ListenStream=127.0.0.1:7631")) {
			t.Errorf("error %q does not name %s and the fix", err, tc.addr)
		}
	}
}

// TestScriptsCallWhatExists looks for a call of a function that no script
// defines. Such a call stops the page only when it is reached, and no other
// test runs the scripts.
func TestScriptsCallWhatExists(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "web", "static", "*.js"))
	if err != nil || len(files) == 0 {
		t.Fatal("no scripts found", err)
	}
	known := map[string]bool{}
	for _, name := range strings.Fields(`if for while switch catch return function
		AbortController Boolean Date Event EventSource FormData Map MutationObserver Number Option Promise Set String URL URLSearchParams
		addEventListener clearInterval clearTimeout decodeURIComponent encodeURIComponent fetch getComputedStyle parseFloat
		setInterval setTimeout resolve`) {
		known[name] = true
	}
	comment := regexp.MustCompile(`(?ms)/\*.*?\*/|(?:^|\s)//[^\n]*$`)
	declared := regexp.MustCompile(`\b(?:function|const|let|class)\s+([A-Za-z_$][\w$]*)`)
	call := regexp.MustCompile(`[A-Za-z_$][\w$]*\s*\(`)
	src := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src[f] = comment.ReplaceAllString(string(b), "")
		for _, m := range declared.FindAllStringSubmatch(src[f], -1) {
			known[m[1]] = true
		}
	}
	for f, text := range src {
		for _, at := range call.FindAllStringIndex(text, -1) {
			if at[0] > 0 && text[at[0]-1] == '.' {
				continue // a method
			}
			if name := strings.TrimSpace(strings.TrimSuffix(text[at[0]:at[1]], "(")); !known[name] {
				t.Errorf("%s calls %s, which no script defines", filepath.Base(f), name)
			}
		}
	}
}
