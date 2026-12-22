// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/cups"
)

func (f *fakeCUPS) PPD(_ context.Context, printer string) ([]byte, error) {
	f.mu.Lock()
	hook, ppd, err := f.ppdHook, slices.Clone(f.ppds[printer]), f.ppdErr
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return nil, err
	}
	return ppd, nil
}

// SetPPD takes the PPD as CUPS does: from then on the queue lists the papers
// of the new one.
func (f *fakeCUPS) SetPPD(_ context.Context, printer string, ppd []byte) error {
	f.mu.Lock()
	hook := f.ppdHook
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err := f.act("setppd " + printer); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.setErr != nil {
		return f.setErr
	}
	old := cups.ReadOptions(f.ppds[printer])
	f.ppds[printer] = slices.Clone(ppd)
	f.printers = slices.Clone(f.printers)
	for i := range f.printers {
		if p := &f.printers[i]; p.Name == printer {
			p.MediaSupported = slices.DeleteFunc(slices.Clone(p.MediaSupported), func(m string) bool {
				_, own := old.OwnFor(m)
				return own
			})
			p.MediaSupported = listOwn(p.MediaSupported, ppd)
		}
	}
	return nil
}

// listOwn adds the own sizes of a PPD to the papers of a queue under the
// keywords libcups 2.4 makes for them. The first of a size gets the standard
// name of its dimensions, or custom_ and the dimensions twice. When that is
// taken, the keyword is made from the name in the PPD, with a dash that libcups
// puts behind the x.
func listOwn(media []string, ppd []byte) []string {
	for _, s := range cups.OwnSizes(ppd) {
		dims := fmt.Sprintf("%gx%gmm", s.Width, s.Height)
		word := "custom_" + dims + "_" + dims
		if dims == "110x220mm" {
			word = "iso_dl_110x220mm"
		}
		if slices.Contains(media, word) {
			word = "om_" + strings.Replace(strings.ToLower(cups.OwnKey(s)), "x", "x-", 1) + "_" + dims
		}
		media = append(media, word)
	}
	return media
}

// sizesPPD is a PPD like the one CUPS makes for a driverless printer, with A6
// also borderless.
func sizesPPD() []byte {
	var b strings.Builder
	b.WriteString("*PPD-Adobe: \"4.3\"\n")
	sizes := []struct{ name, dims, area string }{
		{"A6", "297.637795275591 419.527559055118", "8.503937007874 34.015748031496 289.133858267717 385.511811023622"},
		{"A6.Borderless", "297.637795275591 419.527559055118", "0 0 297.637795275591 419.527559055118"},
		{"A4", "595.275590551181 841.889763779528", "8.503937007874 34.015748031496 586.771653543307 807.874015748031"},
	}
	for _, group := range []string{"PageSize", "PageRegion"} {
		fmt.Fprintf(&b, "*OpenUI *%s: PickOne\n*Default%s: A4\n", group, group)
		for _, z := range sizes {
			fmt.Fprintf(&b, "*%s %s: \"<</PageSize[%s]>>setpagedevice\"\n", group, z.name, z.dims)
		}
		fmt.Fprintf(&b, "*CloseUI: *%s\n", group)
	}
	for _, z := range sizes {
		fmt.Fprintf(&b, "*ImageableArea %s: \"%s\"\n", z.name, z.area)
	}
	for _, z := range sizes {
		fmt.Fprintf(&b, "*PaperDimension %s: \"%s\"\n", z.name, z.dims)
	}
	b.WriteString("*HWMargins: \"8.503937007874 34.015748031496 8.503937007874 34.015748031496\"\n" +
		"*ParamCustomPageSize Width: 1 points 252 841.889763779528\n" +
		"*ParamCustomPageSize Height: 2 points 360 3401.574803149606\n")
	return []byte(b.String())
}

const (
	sizeAdd    = "/printers/Virtual-MFC/sizes/add"
	sizeRemove = "/printers/Virtual-MFC/sizes/remove"
	cardPaper  = "custom_99x210mm_99x210mm"
)

// sizesFake is queuesFake with a PPD for Virtual-MFC, which has no jobs, as a
// job can keep a size from being changed. Hall has no PPD.
func sizesFake(t *testing.T, own ...cups.Size) *fakeCUPS {
	t.Helper()
	f := queuesFake()
	f.active = []cups.Job{{ID: 14, Name: "Elsewhere.pdf", Printer: "Hall", State: 5}}
	ppd := sizesPPD()
	for _, s := range own {
		var err error
		if ppd, err = cups.AddSize(ppd, s); err != nil {
			t.Fatal(err)
		}
	}
	f.ppds = map[string][]byte{"Virtual-MFC": ppd}
	f.printers[1].MediaSupported = append(f.printers[1].MediaSupported, "iso_a6_105x148mm")
	f.printers[1].MediaSupported = listOwn(f.printers[1].MediaSupported, ppd)
	return f
}

func size(name, w, h, borderless string) url.Values {
	return url.Values{"name": {name}, "width": {w}, "height": {h}, "borderless": {borderless}}
}

// own is what the fake's PPD has of a person's sizes now.
func (f *fakeCUPS) own() []cups.Size {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cups.OwnSizes(f.ppds["Virtual-MFC"])
}

// printRowOf is what the print row of the page offers for a queue.
func printRowOf(t *testing.T, h http.Handler, queue string) optPrinter {
	t.Helper()
	_, rest, ok := strings.Cut(get(h, "/").Body.String(), `data-printers="`)
	raw, _, ok2 := strings.Cut(rest, `"`)
	if !ok || !ok2 {
		t.Fatal("the page has no data-printers")
	}
	var all []optPrinter
	if err := json.Unmarshal([]byte(html.UnescapeString(raw)), &all); err != nil {
		t.Fatal(err)
	}
	for _, o := range all {
		if o.Name == queue {
			return o
		}
	}
	t.Fatalf("no queue %s in the print row", queue)
	return optPrinter{}
}

func TestOwnSizeInThePrintRow(t *testing.T) {
	f := sizesFake(t)
	s, h := actionServer(t, f)
	if o := printRowOf(t, h, "Virtual-MFC"); slices.Contains(o.Media, cardPaper) {
		t.Fatalf("the row has the size before it is added: %v", o.Media)
	}
	// The name is stored with single spaces, and a comma is a decimal point.
	rec := postTo(s, h, sizeAdd, size("  Gift   card ", "99,0", "210", "no"))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Gift card") {
		t.Fatalf("add: %d %q", rec.Code, rec.Body.String())
	}
	if ev := lastEvent(t, s); ev.Action != "printer.addsize" || ev.Target != "Virtual-MFC" || !ev.OK || !strings.Contains(ev.Detail, "Gift card") {
		t.Errorf("event = %+v", ev)
	}
	if own := f.own(); len(own) != 1 || own[0].Name != "Gift card" || own[0].Width != 99 || own[0].Margin < 11.9 {
		t.Fatalf("own sizes = %+v", own)
	}

	// The change is there on the next page, not after the cache is old.
	o := printRowOf(t, h, "Virtual-MFC")
	if !slices.Contains(o.Media, cardPaper) || o.Words[cardPaper] != "Gift card" {
		t.Errorf("row media %v, words %v", o.Media, o.Words)
	}
	if slices.Contains(o.Borderless, cardPaper) {
		t.Error("the size with white edges is offered borderless")
	}
	panel := get(h, "/printers/Virtual-MFC/settings").Body.String()
	for _, want := range []string{`<option value="` + cardPaper + `">Gift card · 99 × 210mm</option>`, `data-size="skra-99x210"`, "own paper sizes", "99 × 210 mm"} {
		if !strings.Contains(panel, want) {
			t.Errorf("panel lacks %s", want)
		}
	}
	if strings.Contains(panel, "custom_min") {
		t.Error("the panel offers the smallest size as a paper")
	}

	// It can be the default paper, and a job can ask for it.
	if rec := postTo(s, h, "/printers/Virtual-MFC/settings", url.Values{"media": {cardPaper}}); rec.Code != 200 {
		t.Errorf("as default paper: %d %q", rec.Code, rec.Body.String())
	}
	var got cups.JobOptions
	f.set(func(f *fakeCUPS) {
		f.print = func(_, _, _ string, o cups.JobOptions, doc io.Reader) (int, error) {
			got = o
			io.Copy(io.Discard, doc)
			return 5, nil
		}
	})
	if rec := printWith(s, h, [2]string{"paper", cardPaper}); rec.Code != 200 || got.Media != cardPaper {
		t.Errorf("print: %d %q, media %q", rec.Code, rec.Body.String(), got.Media)
	}

	// The same size without white edges is a second paper with its own name.
	if rec := postTo(s, h, sizeAdd, size("Photo strip", "99", "210", "yes")); rec.Code != 200 {
		t.Fatalf("borderless twin: %d %q", rec.Code, rec.Body.String())
	}
	o = printRowOf(t, h, "Virtual-MFC")
	const twin = "om_skra-99x-210.borderless_99x210mm"
	if o.Words[cardPaper] != "Gift card" || o.Words[twin] != "Photo strip" {
		t.Errorf("words = %v", o.Words)
	}
	// It prints to the edge anyway, so the row has no switch for it.
	if slices.Contains(o.Borderless, twin) {
		t.Error("the borderless size has a borderless switch")
	}

	if rec := postTo(s, h, sizeRemove, url.Values{"size": {"skra-99x210.Borderless"}}); rec.Code != 200 {
		t.Fatalf("remove: %d %q", rec.Code, rec.Body.String())
	}
	if ev := lastEvent(t, s); ev.Action != "printer.removesize" || !ev.OK || !strings.Contains(ev.Detail, "Photo strip") {
		t.Errorf("event = %+v", ev)
	}
	if o = printRowOf(t, h, "Virtual-MFC"); slices.Contains(o.Media, twin) || !slices.Contains(o.Media, cardPaper) {
		t.Errorf("row media after the remove = %v", o.Media)
	}
}

func TestSizeOutsideTheLimits(t *testing.T) {
	f := sizesFake(t)
	s, h := actionServer(t, f)
	for _, c := range []struct {
		w, h string
		code int
		want string
	}{
		{"88.8", "210", 400, "88.9 to 297 mm wide and 127 to 1200 mm high"},
		{"297.1", "210", 400, "88.9 to 297 mm wide"},
		{"99", "126.9", 400, "127 to 1200 mm high"},
		{"99", "1200.1", 400, "127 to 1200 mm high"},
		{"", "210", 400, "width"},
		{"99", "", 400, "height"},
		{"1e3", "210", 400, "width"},
		{"-99", "210", 400, "width"},
		{"NaN", "210", 400, "width"},
		{"99", "0x7f", 400, "height"},
		{"99", "99999999999999999999", 400, "height"},
	} {
		rec := postTo(s, h, sizeAdd, size("Card", c.w, c.h, "no"))
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s x %s: %d %q", c.w, c.h, rec.Code, rec.Body.String())
		}
	}
	if len(f.did()) != 0 {
		t.Errorf("a refused size reached CUPS: %v", f.did())
	}
	// The limits themselves are allowed.
	for i, c := range [][2]string{{"88.9", "127"}, {"297", "1200"}} {
		if rec := postTo(s, h, sizeAdd, size(fmt.Sprint("Edge ", i), c[0], c[1], "no")); rec.Code != 200 {
			t.Errorf("%v: %d %q", c, rec.Code, rec.Body.String())
		}
	}
}

func TestSizeNames(t *testing.T) {
	f := sizesFake(t, cups.Size{Name: "Card", Width: 99, Height: 210, Margin: 12})
	s, h := actionServer(t, f)
	for _, c := range []struct {
		form url.Values
		code int
		want string
	}{
		{size("", "120", "200", "no"), 400, "name"},
		{size("   ", "120", "200", "no"), 400, "name"},
		{size(strings.Repeat("a", 41), "120", "200", "no"), 400, "40"},
		{size(strings.Repeat("漢", 30), "120", "200", "no"), 400, "shorter"},
		{size("a\x00b", "120", "200", "no"), 400, "name"},
		{size("abc\u202edef", "120", "200", "no"), 400, "name"},
		{size("\xff\xfe", "120", "200", "no"), 400, "name"},
		{size("card", "120", "200", "no"), 409, "Card"},
		{size("a4", "120", "200", "no"), 409, "A4"},
		{size("Printer's default", "120", "200", "no"), 409, "default"},
		{size("Other", "99", "210", "no"), 409, "Card"},
		{size("Other", "99.3", "209.8", "no"), 409, "Card"},
		{size("Mine", "105", "148", "no"), 409, "A6"},
		{size("Mine", "105", "148", "yes"), 409, "A6"},
		{size("Mine", "120", "200", "maybe"), 400, "borderless"},
	} {
		rec := postTo(s, h, sizeAdd, c.form)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%q: %d %q", c.form, rec.Code, rec.Body.String())
		}
	}
	if len(f.did()) != 0 {
		t.Errorf("a refused size reached CUPS: %v", f.did())
	}
}

func TestSizeWithoutPPD(t *testing.T) {
	f := sizesFake(t)
	f.ppds["Strange"] = []byte("*PPD-Adobe: \"4.3\"\n*PageSize A4: \"x\"\n")
	strange := hall()
	strange.Name, strange.Info = "Strange", "Strange"
	f.printers = append(f.printers, strange)
	s, h := actionServer(t, f)
	for _, q := range []string{"Hall", "Strange"} {
		panel := get(h, "/printers/"+q+"/settings")
		if panel.Code != 200 || strings.Contains(panel.Body.String(), "size-form") || !strings.Contains(panel.Body.String(), "own paper sizes") {
			t.Errorf("%s: the panel has the form or no word on it", q)
		}
		for _, r := range []string{"add", "remove"} {
			form := size("Card", "99", "210", "no")
			form.Set("size", "skra-99x210")
			if rec := postTo(s, h, "/printers/"+q+"/sizes/"+r, form); rec.Code != 409 && rec.Code != 404 {
				t.Errorf("%s %s: %d %q", q, r, rec.Code, rec.Body.String())
			}
		}
	}
	if !strings.Contains(get(h, "/printers/Hall/settings").Body.String(), "no PPD") {
		t.Error("the panel does not say that the queue has no PPD")
	}

	// CUPS not giving the PPD is no reason to lose the other settings.
	f.set(func(f *fakeCUPS) { f.ppdErr = errors.New("CUPS did not answer") })
	panel := get(h, "/printers/Virtual-MFC/settings")
	if body := panel.Body.String(); panel.Code != 200 || !strings.Contains(body, `name="info"`) || strings.Contains(body, "size-form") {
		t.Errorf("panel without an answer: %d", panel.Code)
	}
	if rec := postTo(s, h, sizeAdd, size("Card", "99", "210", "no")); rec.Code != 502 {
		t.Errorf("add without an answer: %d %q", rec.Code, rec.Body.String())
	}
	if ev := lastEvent(t, s); ev.Action != "printer.addsize" || ev.OK {
		t.Errorf("event = %+v", ev)
	}
	if len(f.did()) != 0 {
		t.Errorf("CUPS was changed: %v", f.did())
	}

	f.set(func(f *fakeCUPS) { f.ppdErr, f.setErr = nil, errors.New("CUPS refused the PPD") })
	if rec := postTo(s, h, sizeAdd, size("Card", "99", "210", "no")); rec.Code != 502 || !strings.Contains(rec.Body.String(), "CUPS refused") {
		t.Errorf("a refused write: %d %q", rec.Code, rec.Body.String())
	}
	if ev := lastEvent(t, s); ev.OK {
		t.Errorf("event = %+v", ev)
	}
}

func TestRemoveSizeInUse(t *testing.T) {
	cardSize := cups.Size{Name: "Card", Width: 99, Height: 210, Margin: 12}
	strip := cups.Size{Name: "Strip", Width: 99, Height: 210}
	const twin = "om_skra-99x-210.borderless_99x210mm"
	key := url.Values{"size": {"skra-99x210"}}

	t.Run("default paper", func(t *testing.T) {
		f := sizesFake(t, cardSize)
		f.printers[1].MediaDefault = cardPaper
		s, h := actionServer(t, f)
		rec := postTo(s, h, sizeRemove, key)
		if rec.Code != 409 || !strings.Contains(rec.Body.String(), "default paper") || len(f.did()) != 0 {
			t.Errorf("%d %q, did %v", rec.Code, rec.Body.String(), f.did())
		}
	})

	// With the plain size gone CUPS gives its keyword to the borderless one,
	// and the default that named that one by the old keyword names nothing.
	t.Run("default paper loses its keyword", func(t *testing.T) {
		f := sizesFake(t, cardSize, strip)
		f.printers[1].MediaDefault = twin
		s, h := actionServer(t, f)
		rec := postTo(s, h, sizeRemove, key)
		if rec.Code != 409 || !strings.Contains(rec.Body.String(), "default paper") {
			t.Errorf("%d %q", rec.Code, rec.Body.String())
		}
		if own := f.own(); len(own) != 2 {
			t.Errorf("own sizes = %+v, want both back", own)
		}
		if o := printRowOf(t, h, "Virtual-MFC"); o.MediaDefault != twin {
			t.Errorf("default paper = %q", o.MediaDefault)
		}
		if ev := lastEvent(t, s); ev.OK {
			t.Errorf("event = %+v", ev)
		}
	})

	t.Run("preset", func(t *testing.T) {
		f := sizesFake(t, cardSize, strip)
		s, h := actionServer(t, f)
		path := filepath.Join(t.TempDir(), "presets.json")
		tree := `{"version":1,"print":{"presets":{` +
			`"Cards":{"printer":"Virtual-MFC","paper":"` + cardPaper + `"},` +
			`"Strips":{"paper":"` + twin + `"},` +
			`"Elsewhere":{"printer":"Hall","paper":"` + cardPaper + `"},` +
			`"Letters":{"printer":"Virtual-MFC","paper":"iso_a5_148x210mm"}}}}`
		if err := os.WriteFile(path, []byte(tree), 0o600); err != nil {
			t.Fatal(err)
		}
		own(s).presets = path
		rec := postTo(s, h, sizeRemove, key)
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, `"Cards"`) || !strings.Contains(body, `"Strips"`) {
			t.Errorf("%d %q", rec.Code, body)
		}
		if strings.Contains(body, "Elsewhere") || strings.Contains(body, "Letters") {
			t.Errorf("names a preset that has nothing to do with it: %q", body)
		}
		if now, err := os.ReadFile(path); err != nil || string(now) != tree {
			t.Errorf("the presets file changed: %s, %v", now, err)
		}
	})

	t.Run("not there", func(t *testing.T) {
		f := sizesFake(t)
		s, h := actionServer(t, f)
		for _, k := range []string{"skra-99x210", "A4", "A6.Borderless", ""} {
			if rec := postTo(s, h, sizeRemove, url.Values{"size": {k}}); rec.Code != 404 {
				t.Errorf("%q: %d %q", k, rec.Code, rec.Body.String())
			}
		}
		if len(f.did()) != 0 {
			t.Errorf("did %v", f.did())
		}
	})
}

// Two changes at the same time read the same PPD, and the one that writes last
// would drop the other's size.
func TestSizesAtTheSameTime(t *testing.T) {
	f := sizesFake(t)
	f.ppdHook = func() { time.Sleep(5 * time.Millisecond) }
	s, h := actionServer(t, f)
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			path := sizeAdd
			if i%2 == 1 {
				path = strings.Replace(path, "Virtual-MFC", "virtual-mfc", 1) // the same queue to CUPS
			}
			if rec := postTo(s, h, path, size(fmt.Sprint("Card ", i), fmt.Sprint(100+5*i), "200", "no")); rec.Code != 200 {
				t.Errorf("%d: %d %q", i, rec.Code, rec.Body.String())
			}
		})
	}
	wg.Wait()
	if own := f.own(); len(own) != 6 {
		t.Errorf("%d sizes are left of 6: %+v", len(own), own)
	}
}

func TestHostileSizeName(t *testing.T) {
	const evil = `"><img src=x onerror=alert(1)>'*%&`
	f := sizesFake(t)
	s, h := actionServer(t, f)
	if rec := postTo(s, h, sizeAdd, size(evil, "99", "210", "no")); rec.Code != 200 {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
	for _, path := range []string{"/", "/printers/Virtual-MFC/settings"} {
		if body := get(h, path).Body.String(); strings.Contains(body, "<img src=x") || !strings.Contains(body, "onerror") {
			t.Errorf("%s holds the name as markup, or not at all", path)
		}
	}
	if o := printRowOf(t, h, "Virtual-MFC"); o.Words[cardPaper] != evil {
		t.Errorf("the row calls it %q", o.Words[cardPaper])
	}
}

func TestOwnPaperWords(t *testing.T) {
	for in, want := range map[string]string{
		cardPaper:                             "99 × 210 mm",
		"om_skra-99x-210.borderless_99x210mm": "99 × 210 mm, borderless",
		"oe_skra-101.-6x-152.4_4x6in":         "4 × 6 in",
		"custom_photo-card_54x86mm":           "custom_photo-card_54x86mm",
		"om_small-photo_100x150mm":            "om_small-photo_100x150mm",
	} {
		if got := words("paper", in); got != want {
			t.Errorf("words(%q) = %q, want %q", in, got, want)
		}
	}
}

// CUPS starts the job that is printing again when its queue gets a new PPD.
func TestSizesWhilePrinting(t *testing.T) {
	cardSize := cups.Size{Name: "Card", Width: 99, Height: 210, Margin: 12}
	job := func(state int) cups.Job {
		return cups.Job{ID: 12, Name: "Secret.pdf", User: "astrid", Printer: "Virtual-MFC", State: state}
	}
	forms := map[string]url.Values{
		sizeAdd:    size("Other", "120", "200", "no"),
		sizeRemove: {"size": {"skra-99x210"}},
	}
	for _, c := range []struct {
		name string
		set  func(*fakeCUPS)
		code int
		want string
	}{
		{"a job is printing", func(f *fakeCUPS) { f.active = append(f.active, job(5)) }, 409, "Wait until"},
		// The check comes after the PPD is read, right before it is written.
		{"a job begins meanwhile", func(f *fakeCUPS) {
			f.ppdHook = func() { f.set(func(f *fakeCUPS) { f.active = []cups.Job{job(5)} }) }
		}, 409, "Wait until"},
		// CUPS lists a job for a class under the class, not under the queue
		// that prints it.
		{"a job of a class is printing", func(f *fakeCUPS) { f.printers[1].State = 4 }, 409, "Wait until"},
		{"the jobs cannot be read", func(f *fakeCUPS) { f.jobsErr = errors.New("CUPS did not answer") }, 502, "CUPS did not answer"},
	} {
		for path, form := range forms {
			f := sizesFake(t, cardSize)
			c.set(f)
			before := string(f.ppds["Virtual-MFC"])
			s, h := actionServer(t, f)
			rec := postTo(s, h, path, form)
			body := rec.Body.String()
			if rec.Code != c.code || (path == sizeAdd || c.code == 502) && !strings.Contains(body, c.want) {
				t.Errorf("%s, %s: %d %q", c.name, path, rec.Code, body)
			}
			if strings.Contains(body, "Secret") || strings.Contains(body, "astrid") {
				t.Errorf("%s, %s: tells of the job: %q", c.name, path, body)
			}
			if len(f.did()) != 0 || string(f.ppds["Virtual-MFC"]) != before {
				t.Errorf("%s, %s: the queue was changed: %v", c.name, path, f.did())
			}
			if c.code == 502 {
				if ev := lastEvent(t, s); ev.OK || ev.Target != "Virtual-MFC" {
					t.Errorf("%s, %s: event = %+v", c.name, path, ev)
				}
			}
		}
	}

	// A job that waits takes no harm from one more size.
	f := sizesFake(t)
	f.active = append(f.active, job(3), job(4))
	s, h := actionServer(t, f)
	if rec := postTo(s, h, sizeAdd, forms[sizeAdd]); rec.Code != 200 {
		t.Errorf("beside waiting jobs: %d %q", rec.Code, rec.Body.String())
	}
}

// A job that is not done may ask for the size that goes.
func TestRemoveSizeWithJobs(t *testing.T) {
	jobs := []cups.Job{
		{ID: 12, Name: "Secret.pdf", User: "astrid", Printer: "Virtual-MFC", State: 3},
		{ID: 13, Name: "Hidden.pdf", User: "bjorn", Printer: "Virtual-MFC", State: 4},
		{ID: 15, Name: "Stuck.pdf", User: "bjorn", Printer: "Virtual-MFC", State: 6},
	}
	for n, want := range map[int]string{1: "1 job ", 3: "3 jobs "} {
		f := sizesFake(t, cups.Size{Name: "Card", Width: 99, Height: 210, Margin: 12})
		f.active = append(f.active, jobs[:n]...)
		s, h := actionServer(t, f)
		rec := postTo(s, h, sizeRemove, url.Values{"size": {"skra-99x210"}})
		body := rec.Body.String()
		if rec.Code != 409 || !strings.Contains(body, want) || len(f.did()) != 0 {
			t.Errorf("%d: %d %q, did %v", n, rec.Code, body, f.did())
		}
		for _, private := range []string{"Secret", "Hidden", "Stuck", "astrid", "bjorn"} {
			if strings.Contains(body, private) {
				t.Errorf("%d: the answer has %s: %q", n, private, body)
			}
		}
	}
}

// Putting a size back is a new PPD too, so it does not happen over a job that
// began after the size was removed.
func TestSizeNotPutBackWhilePrinting(t *testing.T) {
	f := sizesFake(t, cups.Size{Name: "Card", Width: 99, Height: 210, Margin: 12}, cups.Size{Name: "Strip", Width: 99, Height: 210})
	f.printers[1].MediaDefault = "om_skra-99x-210.borderless_99x210mm"
	reads := 0
	f.ppdHook = func() {
		if reads++; reads == 2 { // the write that removes the size
			f.set(func(f *fakeCUPS) {
				f.active = []cups.Job{{ID: 12, Printer: "Virtual-MFC", State: 5}}
			})
		}
	}
	s, h := actionServer(t, f)
	rec := postTo(s, h, sizeRemove, url.Values{"size": {"skra-99x210"}})
	if rec.Code != 502 || !strings.Contains(rec.Body.String(), "Choose a default paper") {
		t.Errorf("%d %q", rec.Code, rec.Body.String())
	}
	if did := f.did(); len(did) != 1 {
		t.Errorf("did %v, want only the removal", did)
	}
	if ev := lastEvent(t, s); ev.OK {
		t.Errorf("event = %+v", ev)
	}
}
