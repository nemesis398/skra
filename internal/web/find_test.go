// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/scan"
)

// findFake stands in for the helper programs and answers Words as the test
// asks. It counts the readings and keeps the picture path of the last one.
type findFake struct {
	mu       sync.Mutex
	words    func(n int, picture string, dpi int) ([]helper.Word, error)
	wcalls   int
	lastPath string
}

func (f *findFake) Codes(context.Context, string) ([]helper.Code, error) { return nil, nil }

func (f *findFake) Upright(context.Context, string) (int, bool, error) { return 0, false, nil }

func (f *findFake) Words(ctx context.Context, picture string, dpi int) ([]helper.Word, error) {
	f.mu.Lock()
	f.wcalls++
	n := f.wcalls
	f.lastPath = picture
	next := f.words
	f.mu.Unlock()
	if next == nil {
		return nil, nil
	}
	return next(n, picture, dpi)
}

func (f *findFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wcalls
}

func (f *findFake) path() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastPath
}

type wantFindBox struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type wantFindMatch struct {
	Kind  string        `json:"kind"`
	Boxes []wantFindBox `json:"boxes"`
}

type wantFindView struct {
	Matches []wantFindMatch `json:"matches"`
}

func decodeFind(t *testing.T, body []byte) wantFindView {
	t.Helper()
	var v wantFindView
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("answer is not JSON: %v: %s", err, body)
	}
	return v
}

// pictureGray is the gray level of a decoded picture at fraction fx, fy.
func pictureGray(img image.Image, fx, fy float64) uint8 {
	b := img.Bounds()
	x := min(b.Dx()-1, max(0, int(fx*float64(b.Dx()))))
	y := min(b.Dy()-1, max(0, int(fy*float64(b.Dy()))))
	r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
	return uint8(((r >> 8) + (g >> 8) + (bl >> 8)) / 3)
}

func closeBox(t *testing.T, what string, got wantFindBox, want wantFindBox) {
	t.Helper()
	const eps = 1e-9
	if math.Abs(got.X-want.X) > eps || math.Abs(got.Y-want.Y) > eps ||
		math.Abs(got.W-want.W) > eps || math.Abs(got.H-want.H) > eps {
		t.Errorf("%s box = %+v, want %+v", what, got, want)
	}
}

// TestFindRoute reads a turned and cropped page with a fake helper and checks
// the boxes come back in the fractions of the page as shown, 0.5 mm wider on
// each side. It also checks a changed page, a missing Tesseract and that one
// reading runs at a time for a person.
func TestFindRoute(t *testing.T) {
	t.Run("turned and cropped", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		sess := lookSession(t, rig, 0, 300)
		// A dark mark near source pixel (200, 700) shows which way the picture
		// was turned for Tesseract.
		p := addImagePage(t, sess, 800, 1000, func(x, y int) uint8 {
			if x >= 180 && x < 220 && y >= 680 && y < 720 {
				return 30
			}
			return 230
		})
		file := p.File
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/rotate",
			url.Values{"file": {file}, "by": {"90"}})
		if rec.Code != http.StatusOK {
			t.Fatalf("rotate: %d %s", rec.Code, rec.Body.String())
		}
		rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/crop",
			url.Values{"file": {file}, "view": {viewOf(sess, 1)}, "x": {"0.1"}, "y": {"0.1"}, "w": {"0.5"}, "h": {"0.5"}})
		if rec.Code != http.StatusOK {
			t.Fatalf("crop: %d %s", rec.Code, rec.Body.String())
		}
		view := viewOf(sess, 1)
		var bounds image.Rectangle
		var dark, light uint8
		var seenDPI int
		fake := &findFake{words: func(_ int, picture string, dpi int) ([]helper.Word, error) {
			seenDPI = dpi
			f, err := os.Open(picture)
			if err != nil {
				return nil, err
			}
			img, err := jpeg.Decode(f)
			f.Close()
			if err != nil {
				return nil, err
			}
			bounds = img.Bounds()
			dark = pictureGray(img, 0.4, 0.3)
			light = pictureGray(img, 0.6, 0.7)
			return []helper.Word{
				{Text: "IBAN", Box: image.Rect(40, 30, 140, 50), Line: 1},
				{Text: "DE89", Box: image.Rect(150, 30, 230, 50), Line: 1},
				{Text: "370400440532013000", Box: image.Rect(240, 30, 420, 50), Line: 1},
				{Text: "86095742719", Box: image.Rect(50, 100, 250, 120), Line: 2},
				{Text: "A123456780", Box: image.Rect(50, 150, 250, 170), Line: 3},
				{Text: "202600123456", Box: image.Rect(50, 200, 250, 220), Line: 4},
				{Text: "DE89", Box: image.Rect(50, 250, 130, 270), Line: 5},
				{Text: "370400440532013000", Box: image.Rect(50, 290, 250, 310), Line: 6},
			}, nil
		}}
		rig.s.deps.Helpers = fake
		rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/find",
			url.Values{"file": {file}, "view": {view}})
		if rec.Code != http.StatusOK {
			t.Fatalf("find: status %d: %s", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("find Content-Type = %q, want JSON", ct)
		}
		if bounds.Dx() != 500 || bounds.Dy() != 400 {
			t.Errorf("helper picture is %v, want 500x400 as the shown cropped page", bounds)
		}
		if dark > 80 || light < 150 {
			t.Errorf("helper picture marks are %d and %d, want the page turned clockwise", dark, light)
		}
		if seenDPI != 300 {
			t.Errorf("Words dpi = %d, want 300", seenDPI)
		}
		got := decodeFind(t, rec.Body.Bytes())
		if len(got.Matches) != 3 {
			t.Fatalf("matches = %+v, want IBAN, tax ID and health insurance number", got.Matches)
		}
		kinds := []string{"IBAN", "tax ID", "health insurance number"}
		for i, kind := range kinds {
			if got.Matches[i].Kind != kind {
				t.Errorf("match %d kind = %q, want %q", i, got.Matches[i].Kind, kind)
			}
			if len(got.Matches[i].Boxes) != 1 {
				t.Errorf("match %d has %d boxes, want one per line", i, len(got.Matches[i].Boxes))
			}
		}
		dx := 0.5 * 300 / (500 * 25.4)
		dy := 0.5 * 300 / (400 * 25.4)
		closeBox(t, "IBAN", got.Matches[0].Boxes[0], wantFindBox{
			X: 150.0/500 - dx, Y: 30.0/400 - dy,
			W: 270.0/500 + 2*dx, H: 20.0/400 + 2*dy,
		})
		closeBox(t, "tax ID", got.Matches[1].Boxes[0], wantFindBox{
			X: 50.0/500 - dx, Y: 100.0/400 - dy,
			W: 200.0/500 + 2*dx, H: 20.0/400 + 2*dy,
		})
		closeBox(t, "health insurance number", got.Matches[2].Boxes[0], wantFindBox{
			X: 50.0/500 - dx, Y: 150.0/400 - dy,
			W: 200.0/500 + 2*dx, H: 20.0/400 + 2*dy,
		})
		// A box of the answer goes into the black out route as it is.
		b := got.Matches[0].Boxes[0]
		rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/black",
			url.Values{"file": {file}, "view": {view},
				"x": {strconv.FormatFloat(b.X, 'f', -1, 64)},
				"y": {strconv.FormatFloat(b.Y, 'f', -1, 64)},
				"w": {strconv.FormatFloat(b.W, 'f', -1, 64)},
				"h": {strconv.FormatFloat(b.H, 'f', -1, 64)}})
		if rec.Code != http.StatusOK {
			t.Errorf("black with a found box: %d %s", rec.Code, rec.Body.String())
		}
		if !own(rig.s).waitLook(t.Context(), sess) {
			t.Fatal("the code look after the black box did not end")
		}
		if path := fake.path(); path == "" {
			t.Error("Words saw no picture")
		} else if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the temporary picture %s was not removed: %v", path, err)
		}
		// Another page or another view is refused with the changed page text.
		calls := fake.count()
		for name, form := range map[string]url.Values{
			"other file": {"file": {"999.jpg"}, "view": {view}},
			"old view":   {"file": {file}, "view": {viewOf(sess, 1) + "x"}},
		} {
			rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/find", form)
			if rec.Code != http.StatusConflict || rec.Body.String() != changedPageText {
				t.Errorf("%s: %d %q, want 409 %q", name, rec.Code, rec.Body.String(), changedPageText)
			}
		}
		if fake.count() != calls {
			t.Errorf("a refused request read the page: %d readings, want %d", fake.count(), calls)
		}
	})

	t.Run("changed while read", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		sess := lookSession(t, rig, 0, 300)
		p := addImagePage(t, sess, 400, 500, func(int, int) uint8 { return 230 })
		file := p.File
		view := viewOf(sess, 1)
		fake := &findFake{words: func(int, string, int) ([]helper.Word, error) {
			if err := sess.Update(1, file, func(q *scan.Page) error {
				q.Straighten = 1
				return nil
			}); err != nil {
				t.Error(err)
			}
			return []helper.Word{{Text: "86095742719", Box: image.Rect(10, 10, 100, 30), Line: 1}}, nil
		}}
		rig.s.deps.Helpers = fake
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/find",
			url.Values{"file": {file}, "view": {view}})
		if rec.Code != http.StatusConflict || rec.Body.String() != changedPageText {
			t.Errorf("changed page: %d %q, want 409 %q", rec.Code, rec.Body.String(), changedPageText)
		}
	})

	t.Run("covered while read", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		sess := lookSession(t, rig, 0, 300)
		p := addImagePage(t, sess, 400, 500, func(int, int) uint8 { return 230 })
		view := viewOf(sess, 1)
		rig.s.deps.Helpers = &findFake{words: func(int, string, int) ([]helper.Word, error) {
			rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/black", url.Values{
				"file": {p.File}, "view": {view}, "x": {"0"}, "y": {"0"}, "w": {"0.5"}, "h": {"0.1"}})
			if rec.Code != http.StatusOK {
				t.Errorf("black: %d %s", rec.Code, rec.Body.String())
			}
			return []helper.Word{{Text: "86095742719", Box: image.Rect(10, 10, 100, 30), Line: 1}}, nil
		}}
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/find",
			url.Values{"file": {p.File}, "view": {view}})
		if rec.Code != http.StatusConflict || rec.Body.String() != changedPageText {
			t.Errorf("covered page: %d %q, want 409 %q", rec.Code, rec.Body.String(), changedPageText)
		}
	})

	t.Run("without tesseract", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		sess := lookSession(t, rig, 0, 300)
		p := addImagePage(t, sess, 400, 500, func(int, int) uint8 { return 230 })
		rig.s.waits.Wait() // the page reader asks for the helpers too
		rig.s.deps.Helpers = helper.Set{}
		rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/find",
			url.Values{"file": {p.File}, "view": {viewOf(sess, 1)}})
		want := (&helper.Missing{Program: "tesseract"}).Error()
		if rec.Code != http.StatusConflict || rec.Body.String() != want || rec.Header().Get("X-Skra-Class") != "need" {
			t.Errorf("without tesseract: %d %q class %q, want 409 %q need",
				rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"), want)
		}
		if body := get(rig.h, "/scan").Body.String(); strings.Contains(body, `data-edit="find"`) {
			t.Error("the scan page offers find numbers without Tesseract")
		}
		rig.s.waits.Wait()
		rig.s.deps.Helpers = &findFake{}
		if body := get(rig.h, "/scan").Body.String(); !strings.Contains(body, `data-edit="find"`) {
			t.Error("the scan page lacks the find numbers button with Tesseract")
		}
	})

	t.Run("one reading at a time", func(t *testing.T) {
		rig := newScanRig(t, 1, nil)
		sess := lookSession(t, rig, 0, 300)
		p := addImagePage(t, sess, 400, 500, func(int, int) uint8 { return 230 })
		entered := make(chan int, 2)
		release := make(chan struct{})
		fake := &findFake{words: func(n int, _ string, _ int) ([]helper.Word, error) {
			entered <- n
			<-release
			return nil, nil
		}}
		rig.s.deps.Helpers = fake
		form := url.Values{"file": {p.File}, "view": {viewOf(sess, 1)}}
		path := "/scan/" + sess.ID + "/page/1/find"
		first := make(chan *httptest.ResponseRecorder, 1)
		second := make(chan *httptest.ResponseRecorder, 1)
		go func() { first <- postTo(rig.s, rig.h, path, form) }()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("the first reading did not start")
		}
		go func() { second <- postTo(rig.s, rig.h, path, form) }()
		select {
		case <-entered:
			t.Error("a second reading started while the first ran")
		case <-time.After(100 * time.Millisecond):
		}
		close(release)
		for i, ch := range []chan *httptest.ResponseRecorder{first, second} {
			select {
			case rec := <-ch:
				if rec.Code != http.StatusOK {
					t.Errorf("request %d: %d %s", i+1, rec.Code, rec.Body.String())
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("request %d did not end", i+1)
			}
		}
	})
}

// TestFoundTextIsNowhere checks that the text of a found number reaches no
// answer, no log line and no record, neither when the reading works nor when
// it fails.
func TestFoundTextIsNowhere(t *testing.T) {
	const number = "DE89370400440532013000"
	secrets := []string{number, "DE89", "3704", "0044", "0532", "0130"}
	rig := newScanRig(t, 1, nil)
	sess := lookSession(t, rig, 0, 300)
	p := addImagePage(t, sess, 400, 500, func(int, int) uint8 { return 230 })
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/rotate",
		url.Values{"file": {p.File}, "by": {"90"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("rotate: %d %s", rec.Code, rec.Body.String())
	}
	form := url.Values{"file": {p.File}, "view": {viewOf(sess, 1)}}
	path := "/scan/" + sess.ID + "/page/1/find"

	var logBuf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(old)

	checkNowhere := func(t *testing.T, answer []byte) {
		t.Helper()
		for _, secret := range secrets {
			if bytes.Contains(answer, []byte(secret)) {
				t.Errorf("the answer holds %q: %s", secret, answer)
			}
		}
		for _, secret := range []string{number, "DE89"} {
			if strings.Contains(logBuf.String(), secret) {
				t.Errorf("the log holds %q: %s", secret, logBuf.String())
			}
		}
		events, err := rig.s.deps.Store.Recent(context.Background(), 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 0 {
			t.Errorf("find recorded %d events: %+v", len(events), events)
		}
	}

	t.Run("found", func(t *testing.T) {
		fake := &findFake{words: func(int, string, int) ([]helper.Word, error) {
			return []helper.Word{{Text: number, Box: image.Rect(20, 20, 300, 50), Line: 1}}, nil
		}}
		rig.s.deps.Helpers = fake
		rec := postTo(rig.s, rig.h, path, form)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"kind":"IBAN"`) {
			t.Fatalf("find: %d %s", rec.Code, rec.Body.String())
		}
		checkNowhere(t, rec.Body.Bytes())
		if p := fake.path(); p == "" {
			t.Error("Words saw no picture")
		} else if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the temporary picture %s was not removed", p)
		}
	})

	t.Run("failed", func(t *testing.T) {
		logBuf.Reset()
		rig.s.deps.Helpers = &findFake{words: func(int, string, int) ([]helper.Word, error) {
			return nil, errors.New("tesseract failed on " + number)
		}}
		rec := postTo(rig.s, rig.h, path, form)
		if rec.Code == http.StatusOK {
			t.Fatalf("a failed reading answered 200: %s", rec.Body.String())
		}
		checkNowhere(t, rec.Body.Bytes())
	})
}
