// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/scan"
)

// TestMirrorRoute: the mirror route flips the page along the axis named, as
// the page is shown, and refuses another file, another axis and a scan that
// runs.
func TestMirrorRoute(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := rig.session(t, 2)
	id := sess.ID
	files := sess.PageList()
	post := func(n, axis, file string) *httptest.ResponseRecorder {
		return postTo(rig.s, rig.h, "/scan/"+id+"/page/"+n+"/mirror",
			url.Values{"axis": {axis}, "file": {file}})
	}
	if rec := post("1", "x", files[0].File); rec.Code != http.StatusOK ||
		rec.Body.String() != "Mirrored page 1." || rec.Header().Get("X-Skra-Class") != "" {
		t.Fatalf("mirror x: status %d, %q, class %q", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"))
	}
	if p := sess.PageList()[0]; !p.MirrorX || p.MirrorY {
		t.Errorf("page 1 after mirror x = MirrorX %t MirrorY %t, want MirrorX only", p.MirrorX, p.MirrorY)
	}
	if rec := post("1", "x", files[0].File); rec.Code != http.StatusOK {
		t.Fatalf("second mirror x: status %d", rec.Code)
	}
	if p := sess.PageList()[0]; p.MirrorX || p.MirrorY {
		t.Errorf("page 1 after two mirror x = MirrorX %t MirrorY %t, want none", p.MirrorX, p.MirrorY)
	}
	if rec := postTo(rig.s, rig.h, "/scan/"+id+"/page/1/rotate",
		url.Values{"by": {"90"}, "file": {files[0].File}}); rec.Code != http.StatusOK {
		t.Fatalf("rotate: status %d, %q", rec.Code, rec.Body.String())
	}
	if rec := post("1", "x", files[0].File); rec.Code != http.StatusOK {
		t.Fatalf("mirror x on a turned page: status %d", rec.Code)
	}
	if p := sess.PageList()[0]; !p.MirrorY || p.MirrorX {
		t.Errorf("page 1 after mirror x at 90 degrees = MirrorX %t MirrorY %t, want MirrorY only", p.MirrorX, p.MirrorY)
	}
	if rec := post("1", "y", files[0].File); rec.Code != http.StatusOK {
		t.Fatalf("mirror y on a turned page: status %d", rec.Code)
	}
	if p := sess.PageList()[0]; !p.MirrorX || !p.MirrorY {
		t.Errorf("page 1 after mirror y = MirrorX %t MirrorY %t, want both", p.MirrorX, p.MirrorY)
	}
	if rec := post("1", "z", files[0].File); rec.Code != http.StatusBadRequest ||
		rec.Header().Get("X-Skra-Class") != "bad" {
		t.Errorf("mirror z: status %d, class %q, want 400 bad", rec.Code, rec.Header().Get("X-Skra-Class"))
	}
	if rec := post("1", "x", "999.jpg"); rec.Code != http.StatusConflict ||
		rec.Body.String() != scan.ErrMoved.Error() || rec.Header().Get("X-Skra-Class") != "need" {
		t.Errorf("mirror of a moved page: status %d, %q, class %q; want 409 %q need",
			rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"), scan.ErrMoved.Error())
	}
	if rec := post("3", "x", files[1].File); rec.Code != http.StatusNotFound {
		t.Errorf("mirror of page 3: status %d, want 404", rec.Code)
	}
}

// TestMirrorRouteWaitsForTheScan: a mirror of a page of a running scan is
// refused with the scan's own sentence.
func TestMirrorRouteWaitsForTheScan(t *testing.T) {
	rig := newScanRig(t, 1, slowPages(time.Minute))
	sess := rig.session(t, 1)
	file := sess.PageList()[0].File
	rig.start(t, rig.feeder(sess.ID))
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/mirror", url.Values{"axis": {"x"}, "file": {file}})
	if rec.Code != http.StatusConflict || rec.Body.String() != scanRunningText || rec.Header().Get("X-Skra-Class") != "need" {
		t.Errorf("mirror while scanning: status %d, %q, class %q", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"))
	}
}

// TestOrderRoute: the order route moves the pages into the order of files,
// says which page moved where, and refuses a list of another set with 409.
func TestOrderRoute(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := rig.session(t, 5)
	id := sess.ID
	post := func(files string) *httptest.ResponseRecorder {
		return postTo(rig.s, rig.h, "/scan/"+id+"/order", url.Values{"files": {files}})
	}
	files := "001.jpg,003.jpg,004.jpg,005.jpg,002.jpg"
	rec := post(files)
	if rec.Code != http.StatusOK || rec.Body.String() != "Moved page 2 to 5." || rec.Header().Get("X-Skra-Class") != "" {
		t.Fatalf("order: status %d, %q, class %q", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"))
	}
	got := sess.PageList()
	want := strings.Split(files, ",")
	for i := range want {
		if got[i].File != want[i] {
			t.Errorf("page %d is %s, want %s", i+1, got[i].File, want[i])
		}
	}
	rec = post("001.jpg,005.jpg,003.jpg,004.jpg,002.jpg")
	if rec.Code != http.StatusOK || rec.Body.String() != "Moved page 4 to 2." {
		t.Errorf("backward order: status %d, %q", rec.Code, rec.Body.String())
	}
	rec = post("001.jpg,002.jpg,003.jpg")
	if rec.Code != http.StatusConflict || rec.Body.String() != scan.ErrMoved.Error() ||
		rec.Header().Get("X-Skra-Class") != "need" {
		t.Errorf("another set: status %d, %q, class %q; want 409 %q need",
			rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"), scan.ErrMoved.Error())
	}
}

// TestOrderRouteWaitsForTheScan: an order of a running scan is refused.
func TestOrderRouteWaitsForTheScan(t *testing.T) {
	rig := newScanRig(t, 1, slowPages(time.Minute))
	sess := rig.session(t, 2)
	rig.start(t, rig.feeder(sess.ID))
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/order", url.Values{"files": {"002.jpg,001.jpg"}})
	if rec.Code != http.StatusConflict || rec.Body.String() != scanRunningText || rec.Header().Get("X-Skra-Class") != "need" {
		t.Errorf("order while scanning: status %d, %q, class %q", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"))
	}
}
