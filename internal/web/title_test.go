// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"encoding/json"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/nemesis398/skra/internal/config"
	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/scan"
)

// titleWords makes the words Tesseract would give for lines, each on its own
// line.
func titleWords(lines ...string) []helper.Word {
	var out []helper.Word
	for i, line := range lines {
		for _, f := range strings.Fields(line) {
			out = append(out, helper.Word{Text: f, Line: i + 1})
		}
	}
	return out
}

type titleAnswer struct {
	Suggest string `json:"suggest"`
	Note    string `json:"note"`
}

func decodeTitleAnswer(t *testing.T, rec *httptest.ResponseRecorder) titleAnswer {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("title: status %d, %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("title: content type %q, want JSON", ct)
	}
	var a titleAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		t.Fatalf("title answer %q: %v", rec.Body.String(), err)
	}
	return a
}

func TestSuggestRoute(t *testing.T) {
	rig, _ := newSaveRig(t, nil)
	sess := rig.session(t, 2)
	// Without Tesseract the button is not there and the route says which
	// program is missing.
	if body := get(rig.h, "/scan").Body.String(); strings.Contains(body, `data-scan="suggest"`) {
		t.Errorf("without Tesseract the scan page offers suggest:\n%s", body)
	}
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/title", url.Values{})
	if want := (&helper.Missing{Program: "tesseract"}).Error(); rec.Code != http.StatusConflict ||
		rec.Body.String() != want || rec.Header().Get("X-Skra-Class") != "need" {
		t.Fatalf("without Tesseract: status %d, %q, class %q; want 409 %q need",
			rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"), want)
	}

	// Skip the first page and turn the second one: the route reads the first
	// page that goes out, as it is shown, so with its quarter turn.
	pages := sess.PageList()
	if err := sess.Update(1, pages[0].File, func(p *scan.Page) error {
		p.Skip = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := sess.Rotate(2, 90); err != nil {
		t.Fatal(err)
	}
	fake := &fakeCodes{words: func(_ int, picture string, _ int) ([]helper.Word, error) {
		f, err := os.Open(picture)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		img, err := jpeg.Decode(f)
		if err != nil {
			return nil, err
		}
		if b := img.Bounds(); b.Dx() != 30 || b.Dy() != 21 {
			t.Errorf("the picture read is %dx%d, want the rotated 30x21", b.Dx(), b.Dy())
		}
		return titleWords("Muster GmbH", "Datum: 14.11.2026", "Betreff: Rechnung"), nil
	}}
	rig.s.deps.Helpers = fake
	own(rig.s).adopt(sess)

	body := get(rig.h, "/scan").Body.String()
	for _, want := range []string{`data-scan="suggest"`, `>suggest<`} {
		if !strings.Contains(body, want) {
			t.Errorf("with Tesseract the scan page lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "suggest with") {
		t.Errorf("without a title model the page names one:\n%s", body)
	}
	rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/title", url.Values{})
	ans := decodeTitleAnswer(t, rec)
	if ans.Suggest != "2026-11-14 Muster GmbH Rechnung" {
		t.Errorf("suggestion = %q, want the rules' title", ans.Suggest)
	}
	if ans.Note != "" {
		t.Errorf("note = %q, want none", ans.Note)
	}
	if n := fake.wordsCount(); n != 1 {
		t.Errorf("Words called %d times, want once", n)
	}
	if ev := lastEvent(t, rig.s); ev.Action != "scan.title" || ev.Detail != "rules" || !ev.OK ||
		strings.Contains(ev.Detail, "Muster") || strings.Contains(ev.Detail, "2026-11-14") {
		t.Errorf("event = %+v, want scan.title with rules and no title", ev)
	}
	if len(sess.PageList()) != 2 || len(sess.OutPages()) != 1 {
		t.Errorf("the title route changed the scan: %+v", sess.PageList())
	}
}

func TestAIOffByDefault(t *testing.T) {
	cfg, err := config.Load("/nonexistent")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TitleAI != nil {
		t.Fatalf("TitleAI = %+v by default, want nil", cfg.TitleAI)
	}
	rig, _ := newSaveRig(t, nil)
	sess := rig.session(t, 1)
	rig.s.deps.Helpers = &fakeCodes{words: func(int, string, int) ([]helper.Word, error) {
		return titleWords("Muster GmbH", "Datum: 14.11.2026", "Betreff: Rechnung"), nil
	}}
	own(rig.s).adopt(sess)
	body := get(rig.h, "/scan").Body.String()
	if !strings.Contains(body, `data-scan="suggest"`) || strings.Contains(body, "suggest with") {
		t.Errorf("the scan page does not offer plain suggest:\n%s", body)
	}
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/title", url.Values{})
	ans := decodeTitleAnswer(t, rec)
	if ans.Suggest != "2026-11-14 Muster GmbH Rechnung" || ans.Note != "" {
		t.Errorf("answer = %+v, want the rules' title and no note", ans)
	}
	if ev := lastEvent(t, rig.s); ev.Action != "scan.title" || ev.Detail != "rules" {
		t.Errorf("event = %+v, want rules", ev)
	}
}

type aiSeen struct {
	path, auth string
	body       []byte
}

type fakeAI struct {
	mu      sync.Mutex
	content string
	status  int
	seen    []aiSeen
	asked   func() // runs before the answer
}

func (f *fakeAI) handler(w http.ResponseWriter, r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.seen = append(f.seen, aiSeen{path: r.URL.Path, auth: r.Header.Get("Authorization"), body: data})
	content, status := f.content, f.status
	f.mu.Unlock()
	if f.asked != nil {
		f.asked()
	}
	if status != 0 {
		http.Error(w, "no", status)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"content": content}}},
	})
}

func (f *fakeAI) requests() []aiSeen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]aiSeen(nil), f.seen...)
}

func TestAIGetsNoNumbers(t *testing.T) {
	ai := &fakeAI{content: "2026-11-14 Muster GmbH Rechnung"}
	srv := httptest.NewServer(http.HandlerFunc(ai.handler))
	t.Cleanup(srv.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("token-one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rig, _ := newSaveRig(t, nil)
	sess := rig.session(t, 1)
	rig.s.cfg.TitleAI = &config.TitleAI{URL: srv.URL + "/v1", Model: "model-x", TokenFile: tokenFile}
	rig.s.deps.Helpers = &fakeCodes{words: func(int, string, int) ([]helper.Word, error) {
		return titleWords(
			"Muster GmbH",
			"Datum: 14.11.2026",
			"IBAN DE89 3704 0044 0532 0130 00",
			"Steuer-ID 86095742719",
			"Rechnung",
		), nil
	}}
	own(rig.s).adopt(sess)
	host := strings.TrimPrefix(srv.URL, "http://")
	if body := get(rig.h, "/scan").Body.String(); !strings.Contains(body, ">suggest with "+host+"<") {
		t.Errorf("the scan page does not name the model's host:\n%s", body)
	}

	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/title", url.Values{})
	ans := decodeTitleAnswer(t, rec)
	if ans.Suggest != "2026-11-14 Muster GmbH Rechnung" || ans.Note != "" {
		t.Errorf("answer = %+v", ans)
	}
	seen := ai.requests()
	if len(seen) != 1 {
		t.Fatalf("the model got %d requests, want one", len(seen))
	}
	got := seen[0]
	if got.path != "/v1/chat/completions" {
		t.Errorf("path = %q, want /v1/chat/completions", got.path)
	}
	if got.auth != "Bearer token-one" {
		t.Errorf("authorization = %q, want the token file's value", got.auth)
	}
	var req struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(got.body, &req); err != nil {
		t.Fatalf("request %q: %v", got.body, err)
	}
	if req.Model != "model-x" || len(req.Messages) < 2 {
		t.Fatalf("request = %+v, want model-x and two messages", req)
	}
	system, user := req.Messages[0], req.Messages[1]
	if system.Role != "system" || !strings.Contains(system.Content, "YYYY-MM-DD Sender Subject") {
		t.Errorf("system message = %+v, want the title instruction", system)
	}
	if user.Role != "user" {
		t.Errorf("the page text is in a %q message, want user", user.Role)
	}
	for _, want := range []string{"Muster GmbH", "14.11.2026", "[number]"} {
		if !strings.Contains(user.Content, want) {
			t.Errorf("the page text lacks %q: %q", want, user.Content)
		}
	}
	for _, secret := range []string{"DE89", "3704", "0044", "0532", "0130", "86095742719"} {
		if strings.Contains(string(got.body), secret) {
			t.Errorf("the model got the number %q: %s", secret, got.body)
		}
	}
	if ev := lastEvent(t, rig.s); ev.Action != "scan.title" || ev.Detail != host || !ev.OK {
		t.Errorf("event = %+v, want scan.title with the host", ev)
	}

	// The token is read again for each request.
	if err := os.WriteFile(tokenFile, []byte("token-two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ai.mu.Lock()
	ai.content = "  2026-11-14   Muster/GmbH\nRechnung " + strings.Repeat("x", 150)
	ai.mu.Unlock()
	rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/title", url.Values{})
	ans = decodeTitleAnswer(t, rec)
	if seen := ai.requests(); len(seen) != 2 || seen[1].auth != "Bearer token-two" {
		t.Errorf("second request = %+v, want the new token", seen)
	}
	if n := utf8.RuneCountInString(ans.Suggest); n != 100 || strings.ContainsAny(ans.Suggest, "/\n") ||
		!strings.HasPrefix(ans.Suggest, "2026-11-14 Muster GmbH Rechnung ") {
		t.Errorf("cleaned answer = %q (%d runes), want one line of 100 characters", ans.Suggest, n)
	}
}

func TestAIFailureFallsBack(t *testing.T) {
	rules := "2026-11-14 Muster GmbH Rechnung"
	setup := func(t *testing.T, aiURL, tokenFile string) (*scanRig, *scan.Session) {
		t.Helper()
		rig, _ := newSaveRig(t, nil)
		sess := rig.session(t, 1)
		rig.s.cfg.TitleAI = &config.TitleAI{URL: aiURL, Model: "model-x", TokenFile: tokenFile}
		rig.s.deps.Helpers = &fakeCodes{words: func(int, string, int) ([]helper.Word, error) {
			return titleWords("Muster GmbH", "Datum: 14.11.2026", "Betreff: Rechnung"), nil
		}}
		own(rig.s).adopt(sess)
		return rig, sess
	}
	ask := func(t *testing.T, rig *scanRig, sess *scan.Session, host string) {
		t.Helper()
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/title", url.Values{})
		ans := decodeTitleAnswer(t, rec)
		if ans.Suggest != rules {
			t.Errorf("suggestion = %q, want the rules' %q", ans.Suggest, rules)
		}
		want := host + " did not answer, so this is skrá's own suggestion."
		if ans.Note != want {
			t.Errorf("note = %q, want %q", ans.Note, want)
		}
		if ev := lastEvent(t, rig.s); ev.Action != "scan.title" || ev.Detail != "rules" || !ev.OK {
			t.Errorf("event = %+v, want scan.title with rules", ev)
		}
	}

	t.Run("server answers 500", func(t *testing.T) {
		ai := &fakeAI{status: http.StatusInternalServerError}
		srv := httptest.NewServer(http.HandlerFunc(ai.handler))
		t.Cleanup(srv.Close)
		rig, sess := setup(t, srv.URL+"/v1", "")
		ask(t, rig, sess, strings.TrimPrefix(srv.URL, "http://"))
		if n := len(ai.requests()); n != 1 {
			t.Errorf("the model got %d requests, want one", n)
		}
	})

	t.Run("redirect is not followed", func(t *testing.T) {
		var mu sync.Mutex
		hits := 0
		target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			mu.Lock()
			hits++
			mu.Unlock()
		}))
		t.Cleanup(target.Close)
		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/v1/chat/completions", http.StatusTemporaryRedirect)
		}))
		t.Cleanup(first.Close)
		rig, sess := setup(t, first.URL+"/v1", "")
		ask(t, rig, sess, strings.TrimPrefix(first.URL, "http://"))
		mu.Lock()
		got := hits
		mu.Unlock()
		if got != 0 {
			t.Errorf("the redirect target got %d requests, want none", got)
		}
	})

	t.Run("token file with a line break", func(t *testing.T) {
		ai := &fakeAI{content: "unused"}
		srv := httptest.NewServer(http.HandlerFunc(ai.handler))
		t.Cleanup(srv.Close)
		token := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(token, []byte("bad\ntoken\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		rig, sess := setup(t, srv.URL+"/v1", token)
		ask(t, rig, sess, strings.TrimPrefix(srv.URL, "http://"))
		if n := len(ai.requests()); n != 0 {
			t.Errorf("the model got %d requests despite the bad token, want none", n)
		}
	})
}

// TestTitleForgetsAChangedPage: a black box drawn while the page is read, or
// while the model is asked, covers text the title would still be made of. The
// answer then holds none of it, and a model not yet asked is not asked.
func TestTitleForgetsAChangedPage(t *testing.T) {
	setup := func(t *testing.T, ai func(*scanRig, *scan.Session) *fakeAI, during func(*testing.T, *scanRig, *scan.Session)) (*httptest.ResponseRecorder, *fakeAI, *scanRig) {
		t.Helper()
		rig, _ := newSaveRig(t, nil)
		sess := rig.session(t, 2)
		var model *fakeAI
		if ai != nil {
			model = ai(rig, sess)
			srv := httptest.NewServer(http.HandlerFunc(model.handler))
			t.Cleanup(srv.Close)
			rig.s.cfg.TitleAI = &config.TitleAI{URL: srv.URL + "/v1", Model: "model-x"}
		}
		rig.s.deps.Helpers = &fakeCodes{words: func(int, string, int) ([]helper.Word, error) {
			if during != nil {
				during(t, rig, sess)
			}
			return titleWords("Muster GmbH", "Datum: 14.11.2026", "Betreff: Rechnung"), nil
		}}
		own(rig.s).adopt(sess)
		if !own(rig.s).waitLook(t.Context(), sess) {
			t.Fatal("looking did not end")
		}
		return postTo(rig.s, rig.h, "/scan/"+sess.ID+"/title", url.Values{}), model, rig
	}
	refused := func(t *testing.T, rec *httptest.ResponseRecorder, rig *scanRig) {
		t.Helper()
		if rec.Code != http.StatusConflict || rec.Body.String() != titleChangedText || rec.Header().Get("X-Skra-Class") != "need" {
			t.Errorf("title: %d %q class %q, want 409 %q need", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"), titleChangedText)
		}
		if ev := lastEvent(t, rig.s); ev.Action != "scan.title" || ev.OK {
			t.Errorf("event = %+v, want a failed scan.title", ev)
		}
	}
	black := func(t *testing.T, rig *scanRig, sess *scan.Session) {
		t.Helper()
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/black", url.Values{
			"file": {sess.PageList()[0].File}, "view": {viewOf(sess, 1)},
			"x": {"0.1"}, "y": {"0.1"}, "w": {"0.5"}, "h": {"0.2"}})
		if rec.Code != http.StatusOK {
			t.Errorf("black: %d %s", rec.Code, rec.Body.String())
		}
	}
	quiet := func(*scanRig, *scan.Session) *fakeAI { return &fakeAI{content: "2026-11-14 Muster GmbH Rechnung"} }

	for name, change := range map[string]func(*testing.T, *scanRig, *scan.Session){
		"a black box": black,
		"dropped": func(t *testing.T, rig *scanRig, sess *scan.Session) {
			if err := sess.Drop(1); err != nil {
				t.Error(err)
			}
		},
		"left out": func(t *testing.T, rig *scanRig, sess *scan.Session) { skipPages(t, sess, 1) },
	} {
		t.Run(name+" while the page is read", func(t *testing.T) {
			rec, _, rig := setup(t, nil, change)
			refused(t, rec, rig)
		})
		t.Run(name+" before the model is asked", func(t *testing.T) {
			rec, model, rig := setup(t, quiet, change)
			refused(t, rec, rig)
			if n := len(model.requests()); n != 0 {
				t.Errorf("the model got %d requests with the covered text, want none", n)
			}
		})
	}
	t.Run("a black box while the model is asked", func(t *testing.T) {
		rec, model, rig := setup(t, func(rig *scanRig, sess *scan.Session) *fakeAI {
			return &fakeAI{content: "2026-11-14 Muster GmbH Rechnung", asked: func() { black(t, rig, sess) }}
		}, nil)
		refused(t, rec, rig)
		if n := len(model.requests()); n != 1 {
			t.Errorf("the model got %d requests, want one", n)
		}
	})
	t.Run("a change of another page", func(t *testing.T) {
		rec, _, _ := setup(t, nil, func(t *testing.T, _ *scanRig, sess *scan.Session) { skipPages(t, sess, 2) })
		if ans := decodeTitleAnswer(t, rec); ans.Suggest != "2026-11-14 Muster GmbH Rechnung" {
			t.Errorf("suggestion = %q, want the rules' title", ans.Suggest)
		}
	})
}
