// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"
	"reflect"
	"testing"

	"github.com/nemesis398/skra/internal/scan"
)

// TestSplitRoute splits a page through the route, checks that it is recorded,
// and refuses a moved page, a bad folded flag and a folded sheet without an
// inside page.
func TestSplitRoute(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := rig.session(t, 1)
	p := sess.PageList()[0]
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/split",
		url.Values{"file": {p.File}, "folded": {"false"}})
	if rec.Code != http.StatusOK || rec.Body.String() != "Split page 1." || rec.Header().Get("X-Skra-Class") != "" {
		t.Fatalf("split: status %d, %q, class %q", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"))
	}
	pages := sess.PageList()
	if len(pages) != 2 || pages[0].File != p.File || pages[1].File == p.File {
		t.Fatalf("pages after the split = %+v, want the first kept and a second copy", pages)
	}
	if ev := lastEvent(t, rig.s); ev.Action != "scan.split" || ev.Target != fakeScannerName || !ev.OK {
		t.Errorf("event = %+v, want a good scan.split", ev)
	}

	before := sess.PageList()
	rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/split",
		url.Values{"file": {"999.jpg"}, "folded": {"false"}})
	if rec.Code != http.StatusConflict || rec.Body.String() != scan.ErrMoved.Error() ||
		rec.Header().Get("X-Skra-Class") != "need" {
		t.Errorf("split of a moved page: status %d, %q, class %q; want 409 %q need",
			rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"), scan.ErrMoved.Error())
	}
	if after := sess.PageList(); !reflect.DeepEqual(after, before) {
		t.Errorf("the refused split changed the pages to %+v", after)
	}
	rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/split",
		url.Values{"file": {p.File}, "folded": {"perhaps"}})
	if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Skra-Class") != "bad" {
		t.Errorf("split with a bad folded flag: status %d, class %q; want 400 bad",
			rec.Code, rec.Header().Get("X-Skra-Class"))
	}

	// A folded sheet needs its inside page, named by its file.
	folded := rig.session(t, 2)
	fp := folded.PageList()
	rec = postTo(rig.s, rig.h, "/scan/"+folded.ID+"/page/1/split",
		url.Values{"file": {fp[0].File}, "folded": {"true"}, "inside": {"999.jpg"}})
	if rec.Code != http.StatusConflict || rec.Body.String() != scan.ErrMoved.Error() ||
		rec.Header().Get("X-Skra-Class") != "need" {
		t.Errorf("folded split with a moved inside: status %d, %q, class %q; want 409 %q need",
			rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"), scan.ErrMoved.Error())
	}
	if got := folded.PageList(); len(got) != 2 {
		t.Errorf("the refused folded split left %d pages, want 2", len(got))
	}
	rec = postTo(rig.s, rig.h, "/scan/"+folded.ID+"/page/1/split",
		url.Values{"file": {fp[0].File}, "folded": {"true"}, "inside": {fp[1].File}})
	if rec.Code != http.StatusOK || rec.Body.String() != "Split page 1." {
		t.Fatalf("folded split: status %d, %q", rec.Code, rec.Body.String())
	}
	got := folded.PageList()
	if len(got) != 4 || got[1].File != fp[1].File || got[3].File != fp[0].File {
		t.Errorf("folded pages = %+v, want page 2 the inside file and page 4 the outside file", got)
	}

	// Without an inside page the folded split is refused with its sentence.
	only := rig.session(t, 1)
	op := only.PageList()[0]
	rec = postTo(rig.s, rig.h, "/scan/"+only.ID+"/page/1/split",
		url.Values{"file": {op.File}, "folded": {"true"}})
	const wantRefusal = "A folded sheet needs its inside too. Scan both sides, or split this page alone."
	if rec.Code != http.StatusBadRequest || rec.Body.String() != wantRefusal ||
		rec.Header().Get("X-Skra-Class") != "need" {
		t.Errorf("folded split of the last page: status %d, %q, class %q; want 400 %q need",
			rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"), wantRefusal)
	}
	if len(only.PageList()) != 1 {
		t.Errorf("the refused folded split changed the pages")
	}

	rec = postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/3/split",
		url.Values{"file": {p.File}, "folded": {"false"}})
	if rec.Code != http.StatusNotFound || rec.Header().Get("X-Skra-Class") != "need" {
		t.Errorf("split of page 3: status %d, class %q; want 404 need", rec.Code, rec.Header().Get("X-Skra-Class"))
	}
}
