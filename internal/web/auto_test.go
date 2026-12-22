// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"math"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nemesis398/skra/internal/escl/fakescanner"
	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/scan"
)

const edgeUnsure = "skrá could not find the edge of the sheet and left the page as it was. A dark sheet behind it helps."

// newSheetRig is a scan rig whose fake scanner draws the given sheet.
func newSheetRig(t *testing.T, sheet *fakescanner.Sheet, pages int) *scanRig {
	t.Helper()
	return newScanRigWith(t, fakescanner.Options{AdfPages: pages, Sheet: sheet}, nil)
}

// autoForm is feeder from rig with the automatic size.
func autoForm(rig *scanRig, session string) url.Values {
	f := rig.feeder(session)
	f.Set("size", "Auto")
	return f
}

// waitSheetDone waits until every page of sess has left want.
func waitSheetDone(t *testing.T, sess *scan.Session) {
	t.Helper()
	waitLook(t, func() bool {
		for _, p := range sess.PageList() {
			if p.Sheet == "want" {
				return false
			}
		}
		return true
	}, "the automatic edges found")
}

// TestAutoSizeInFormAndPresets checks that automatic is the first size shown,
// not the default, asks the scanner for the largest area of its source, and
// can be kept in a preset.
func TestAutoSizeInFormAndPresets(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	body := get(rig.h, "/scan/form?scanner="+url.QueryEscape(rig.url)).Body.String()
	autoAt := strings.Index(body, `data-pick="Auto"`)
	a4At := strings.Index(body, `data-pick="A4"`)
	if autoAt < 0 || !strings.Contains(body, `data-pick="Auto" aria-pressed="false">automatic<`) {
		t.Errorf("the form lacks automatic as a size:\n%s", body)
	}
	if !strings.Contains(body, `class="on" data-pick="A4" aria-pressed="true">A4<`) {
		t.Errorf("A4 is not still the default size:\n%s", body)
	}
	if a4At < 0 || autoAt > a4At {
		t.Errorf("automatic is not before A4 in the size row:\n%s", body)
	}

	id := rig.start(t, autoForm(rig, ""))
	rig.waitDone(t, id)
	set := rig.fake.LastSettings()
	if set.Width != 3507 || set.Height != 5100 {
		t.Errorf("automatic asked for %dx%d, want the largest area 3507x5100", set.Width, set.Height)
	}
	sess, err := rig.s.deps.Scans.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	waitSheetDone(t, sess)

	prig, path := presetRig(t, presetTree)
	withPaperless(prig)
	form := saveRow(prig, path, url.Values{"stamp": {fileStamp(t, path)}, "name": {"AutoSize"}, "size": {"Auto"}})
	if rec := postTo(prig.s, prig.h, "/presets/scan/save", form); rec.Code != 200 {
		t.Fatalf("save preset with Auto: %d: %s", rec.Code, rec.Body.String())
	}
	if got := ownValues(t, path, "Versicherungen", "AutoSize"); string(got["size"]) != `"Auto"` {
		t.Errorf("saved size = %s, want \"Auto\"", got["size"])
	}
	a := pickPreset(t, prig, url.Values{"p": {"Versicherungen", "AutoSize"}, "scanner": {prig.url}})
	if got := a.value("size"); got != "Auto" {
		t.Errorf("picked size = %q, want Auto", got)
	}
}

// TestAutoScanCrops: an automatic scan of a sheet on a dark lid finds the
// sheet and stores the crop and angle without any helper program, and the
// strip says the size was automatic.
func TestAutoScanCrops(t *testing.T) {
	const angle = -3.0
	rig := newSheetRig(t, &fakescanner.Sheet{Width: 80, Height: 200, Angle: angle, Lid: 60}, 1)
	id := rig.start(t, autoForm(rig, ""))
	rig.waitDone(t, id)
	sess, err := rig.s.deps.Scans.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	waitSheetDone(t, sess)
	p := sess.PageList()[0]
	if p.Sheet != "found" {
		t.Fatalf("page Sheet = %q, want found: %+v", p.Sheet, p)
	}
	if p.Crop == nil || p.Straighten == 0 {
		t.Fatalf("page has no automatic crop: %+v", p)
	}
	if math.Abs(p.Straighten-(-angle)) > 0.5 {
		t.Errorf("straighten = %.2f, want about %.2f", p.Straighten, -angle)
	}
	if p.Crop.W >= 0.99 || p.Crop.H >= 0.99 {
		t.Errorf("crop = %+v, want a smaller area than the glass", p.Crop)
	}
	frag, err := rig.s.scanFragment(own(rig.s))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(frag, "automatic size") {
		t.Errorf("the strip does not say automatic size:\n%s", frag)
	}
	if strings.Contains(frag, "could not find the edge") {
		t.Errorf("a found page shows the not sure line:\n%s", frag)
	}
}

// TestAutoScanLeavesAnUnsurePageWhole: a sheet that fills the glass has no
// edge to find, so the page stays whole and the strip says so in need, but
// the send asks nothing about it.
func TestAutoScanLeavesAnUnsurePageWhole(t *testing.T) {
	rig := newSheetRig(t, &fakescanner.Sheet{Width: 297, Height: 432, Angle: 0, Lid: 60}, 1)
	id := rig.start(t, autoForm(rig, ""))
	rig.waitDone(t, id)
	sess, err := rig.s.deps.Scans.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	waitSheetDone(t, sess)
	p := sess.PageList()[0]
	if p.Sheet != "unsure" {
		t.Fatalf("page Sheet = %q, want unsure: %+v", p.Sheet, p)
	}
	if p.Crop != nil || p.Straighten != 0 {
		t.Errorf("an unsure page was changed: crop %+v, straighten %v", p.Crop, p.Straighten)
	}
	frag, err := rig.s.scanFragment(own(rig.s))
	if err != nil {
		t.Fatal(err)
	}
	want := `<div class="scanmsg need">Page 1: ` + edgeUnsure + `</div>`
	if !strings.Contains(frag, want) {
		t.Errorf("the strip lacks %q:\n%s", want, frag)
	}
	if needs := own(rig.s).codeNeeds(sess); len(needs) != 0 {
		t.Errorf("the not sure line became a send question: %+v", needs)
	}
}

// TestAutoScanCropsWithoutReader: a missing ZXingReader does not keep later
// pages from being cropped.
func TestAutoScanCropsWithoutReader(t *testing.T) {
	rig := newSheetRig(t, &fakescanner.Sheet{Width: 80, Height: 200, Angle: 5, Lid: 60}, 2)
	rig.s.deps.Helpers = helper.Set{}
	id := rig.start(t, autoForm(rig, ""))
	rig.waitDone(t, id)
	sess, err := rig.s.deps.Scans.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	waitSheetDone(t, sess)
	pages := sess.PageList()
	if len(pages) != 2 {
		t.Fatalf("pages = %d, want 2", len(pages))
	}
	for i, p := range pages {
		if p.Sheet != "found" || p.Crop == nil {
			t.Errorf("page %d = %+v, want a crop found without the reader", i+1, p)
		}
		if p.CodesRead || p.ASN != 0 {
			t.Errorf("page %d was read for codes without a reader: %+v", i+1, p)
		}
	}
}

// TestFindEdgeRoute: find the edge works on any page, answers with the crop
// or the not sure sentence in need, and leaving a page whole raises no send
// question.
func TestFindEdgeRoute(t *testing.T) {
	rig := newSheetRig(t, &fakescanner.Sheet{Width: 100, Height: 150, Angle: 12, Lid: 35}, 1)
	id := rig.start(t, rig.feeder(""))
	rig.waitDone(t, id)
	sess, err := rig.s.deps.Scans.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	file := sess.PageList()[0].File
	rec := postTo(rig.s, rig.h, "/scan/"+id+"/page/1/edge", url.Values{"file": {file}})
	if rec.Code != http.StatusOK || rec.Body.String() != "Cropped page 1 to its edge." || rec.Header().Get("X-Skra-Class") != "" {
		t.Fatalf("edge: %d %q class %q", rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"))
	}
	p := sess.PageList()[0]
	if p.Crop == nil || math.Abs(p.Straighten-(-12)) > 0.5 {
		t.Errorf("edge page = %+v, want a crop straightened about 12 degrees", p)
	}
	if ev := lastEvent(t, rig.s); ev.Action != "scan.edge" || !ev.OK {
		t.Errorf("event = %+v, want a good scan.edge", ev)
	}

	// A blank page has no edge to find.
	rig2 := newScanRig(t, 1, nil)
	sess2 := rig2.session(t, 0)
	blank := addImagePage(t, sess2, 60, 80, func(int, int) uint8 { return 220 })
	own(rig2.s).adopt(sess2)
	rec = postTo(rig2.s, rig2.h, "/scan/"+sess2.ID+"/page/1/edge", url.Values{"file": {blank.File}})
	want := "Page 1: " + edgeUnsure
	if rec.Code != http.StatusOK || rec.Body.String() != want || rec.Header().Get("X-Skra-Class") != "need" {
		t.Errorf("edge of a blank page: %d %q class %q, want %q need",
			rec.Code, rec.Body.String(), rec.Header().Get("X-Skra-Class"), want)
	}
	got := sess2.PageList()[0]
	if got.Crop != nil || got.Straighten != 0 {
		t.Errorf("a blank page was cropped: %+v", got)
	}
	frag, err := rig2.s.scanFragment(own(rig2.s))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(frag, `<div class="scanmsg need">`+want+`</div>`) {
		t.Errorf("the strip lacks the not sure line:\n%s", frag)
	}
	if needs := own(rig2.s).codeNeeds(sess2); len(needs) != 0 {
		t.Errorf("the not sure line became a send question: %+v", needs)
	}
}

// TestEdgeLookKeepsWhatAPersonChose: an angle or a crop made by hand while the
// edge is looked for stays. A mirror or a black box says nothing about the edge,
// so the page is cropped all the same.
func TestEdgeLookKeepsWhatAPersonChose(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*scan.Page)
		found  bool
	}{
		"mirror": {func(p *scan.Page) { p.MirrorX = true }, true},
		"box": {func(p *scan.Page) {
			p.Boxes = []scan.Quad{{{X: 0.4, Y: 0.4}, {X: 0.5, Y: 0.4}, {X: 0.5, Y: 0.5}, {X: 0.4, Y: 0.5}}}
		}, true},
		"straighten": {func(p *scan.Page) { p.Straighten = 2 }, false},
		"crop":       {func(p *scan.Page) { p.Crop = &scan.Rect{X: 0.1, Y: 0.1, W: 0.5, H: 0.5} }, false},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newScanRig(t, 1, nil)
			sess := rig.session(t, 0)
			added := addImagePage(t, sess, 420, 594, func(x, y int) uint8 {
				if x >= 100 && x < 300 && y >= 100 && y < 400 {
					return 250
				}
				return 60
			})
			set := func(fn func(*scan.Page)) {
				t.Helper()
				if err := sess.Update(1, added.File, func(p *scan.Page) error { fn(p); return nil }); err != nil {
					t.Fatal(err)
				}
			}
			set(func(p *scan.Page) { p.Sheet = sheetWant })
			seen := sess.PageList()[0]
			set(c.change)
			changed := sess.PageList()[0]
			if err := lookEdge(t.Context(), own(rig.s), sess, seen); err != nil {
				t.Fatal(err)
			}
			got := sess.PageList()[0]
			if got.Sheet == sheetWant {
				t.Error("the page still waits for its edge")
			}
			if c.found && (got.Crop == nil || math.Abs(got.Crop.X-100.0/420) > 0.02) {
				t.Errorf("crop = %+v, want the sheet", got.Crop)
			}
			if !c.found && (got.Straighten != changed.Straighten || !sameRect(got.Crop, changed.Crop)) {
				t.Errorf("the look changed %+v to %+v", changed, got)
			}
			if got.MirrorX != changed.MirrorX || len(got.Boxes) != len(changed.Boxes) {
				t.Errorf("the look took the other edits away: %+v", got)
			}
		})
	}
}

func sameRect(a, b *scan.Rect) bool { return a == b || a != nil && b != nil && *a == *b }

// TestStraightenEndsTheWaitForTheEdge: an angle set by hand, even the one the
// page has, is not overwritten by a look for the edge that is still to come.
func TestStraightenEndsTheWaitForTheEdge(t *testing.T) {
	rig := newScanRig(t, 1, nil)
	sess := rig.session(t, 1)
	file := sess.PageList()[0].File
	if err := sess.Update(1, file, func(p *scan.Page) error { p.Sheet = sheetWant; return nil }); err != nil {
		t.Fatal(err)
	}
	rec := postTo(rig.s, rig.h, "/scan/"+sess.ID+"/page/1/straighten", url.Values{"file": {file}, "by": {"0"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("straighten: %d %s", rec.Code, rec.Body.String())
	}
	if got := sess.PageList()[0].Sheet; got != "" {
		t.Errorf("sheet = %q after an angle set by hand, want none", got)
	}
}
