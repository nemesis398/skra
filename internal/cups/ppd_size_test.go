// SPDX-License-Identifier: AGPL-3.0-or-later

package cups

import (
	"bytes"
	"context"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/nemesis398/skra/internal/ipp"
	"github.com/nemesis398/skra/internal/ipp/ipptest"
)

// driverlessPPD is the shape CUPS gives a driverless queue: one entry per
// group, with the custom page size limits and the printer's own margins.
const driverlessPPD = `*PPD-Adobe: "4.3"
*FormatVersion: "4.3"
*OpenUI *PageSize: PickOne
*OrderDependency: 10 AnySetup *PageSize
*DefaultPageSize: A4
*PageSize A6: "<</PageSize[297.637795275591 419.527559055118]>>setpagedevice"
*PageSize A6.Borderless: "<</PageSize[297.637795275591 419.527559055118]>>setpagedevice"
*CloseUI: *PageSize
*OpenUI *PageRegion: PickOne
*OrderDependency: 10 AnySetup *PageRegion
*DefaultPageRegion: A4
*PageRegion A6: "<</PageSize[297.637795275591 419.527559055118]>>setpagedevice"
*CloseUI: *PageRegion
*DefaultImageableArea: A4
*DefaultPaperDimension: A4
*ImageableArea A6: "8.503937007874 34.015748031496 289.133858267717 385.511811023622"
*PaperDimension A6: "297.637795275591 419.527559055118"
*HWMargins: "8.503937007874 34.015748031496 8.503937007874 34.015748031496"
*ParamCustomPageSize Width: 1 points 252 841.889763779528
*ParamCustomPageSize Height: 2 points 360 3401.574803149606
`

// withoutOwnSize drops the lines of one own size, to show the rest stayed as
// it was.
func withoutOwnSize(ppd []byte, key string) []byte {
	var keep []string
	for _, line := range strings.SplitAfter(string(ppd), "\n") {
		if line == "" {
			continue
		}
		if strings.Contains(line, " "+key+"/") || strings.Contains(line, " "+key+":") {
			continue
		}
		keep = append(keep, line)
	}
	return []byte(strings.Join(keep, ""))
}

func findLine(ppd []byte, want string) bool {
	for _, line := range strings.Split(string(ppd), "\n") {
		if line == want {
			return true
		}
	}
	return false
}

func TestAddSize(t *testing.T) {
	base := []byte(driverlessPPD)
	s := Size{Name: "Bills", Width: 99, Height: 210}
	got, err := AddSize(base, s)
	if err != nil {
		t.Fatal(err)
	}

	// A round trip reads the label and dimensions back.
	own := OwnSizes(got)
	want := []Size{{Name: "Bills", Width: 99, Height: 210}}
	if len(own) != 1 || own[0] != want[0] {
		t.Errorf("OwnSizes = %+v, want %+v", own, want)
	}

	// The entries are written in the PPD form.
	const key = "skra-99x210.Borderless"
	for _, line := range []string{
		`*PageSize ` + key + `: "<</PageSize[280.629921259843 595.275590551181]>>setpagedevice"`,
		`*en_US.PageSize ` + key + `/Bills: ""`,
		`*PageRegion ` + key + `: "<</PageSize[280.629921259843 595.275590551181]>>setpagedevice"`,
		`*ImageableArea ` + key + `: "0 0 280.629921259843 595.275590551181"`,
		`*PaperDimension ` + key + `: "280.629921259843 595.275590551181"`,
	} {
		if !findLine(got, line) {
			t.Errorf("missing line %s", line)
		}
	}

	// Everything else stays byte for byte.
	if rest := withoutOwnSize(got, key); !bytes.Equal(rest, base) {
		t.Errorf("the rest changed:\n%s", rest)
	}

	// Adding the same size again changes nothing.
	twice, err := AddSize(got, s)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(twice, got) {
		t.Error("adding the same size twice changed the PPD")
	}
	if n := len(OwnSizes(twice)); n != 1 {
		t.Errorf("OwnSizes after adding twice has %d sizes, want 1", n)
	}

	// A bordered size with a decimal width keeps a real margin.
	card := Size{Name: "Card", Width: 99.5, Height: 210, Margin: 12}
	got, err = AddSize(base, card)
	if err != nil {
		t.Fatal(err)
	}
	const cardKey = "skra-99.5x210"
	wantCard :=
		`*ImageableArea ` + cardKey + `: "34.015748031496 34.015748031496 248.031496062992 561.259842519685"`
	if !findLine(got, wantCard) {
		t.Errorf("missing line %s", wantCard)
	}
	own = OwnSizes(got)
	if len(own) != 1 || own[0].Name != "Card" || own[0].Width != 99.5 || own[0].Height != 210 ||
		math.Abs(own[0].Margin-12) > 1e-6 {
		t.Errorf("OwnSizes = %+v, want Card 99.5x210 with margin 12", own)
	}

	// A label with a colon and a quote is escaped in the PPD and read back as
	// the person wrote it.
	odd := Size{Name: "Bills: \"A5\"/Größe", Width: 105, Height: 148}
	got, err = AddSize(base, odd)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `<3A>`) || !strings.Contains(string(got), `<22>`) ||
		!strings.Contains(string(got), `<2F>`) || !strings.Contains(string(got), `<C3><B6>`) {
		t.Errorf("the odd label was not escaped:\n%s", got)
	}
	own = OwnSizes(got)
	if len(own) != 1 || own[0].Name != odd.Name {
		t.Errorf("OwnSizes = %+v, want name %q", own, odd.Name)
	}
}

func TestRemoveSize(t *testing.T) {
	base := []byte(driverlessPPD)
	s := Size{Name: "Bills", Width: 99, Height: 210}
	added, err := AddSize(base, s)
	if err != nil {
		t.Fatal(err)
	}
	removed, err := RemoveSize(added, s)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(removed, base) {
		t.Errorf("remove did not restore the PPD:\n%s", removed)
	}
	if own := OwnSizes(removed); len(own) != 0 {
		t.Errorf("OwnSizes after remove = %+v, want none", own)
	}

	// Removing one of two sizes keeps the other.
	card := Size{Name: "Card", Width: 99.5, Height: 210, Margin: 12}
	both, err := AddSize(added, card)
	if err != nil {
		t.Fatal(err)
	}
	one, err := RemoveSize(both, s)
	if err != nil {
		t.Fatal(err)
	}
	if own := OwnSizes(one); len(own) != 1 || own[0].Name != "Card" {
		t.Errorf("OwnSizes = %+v, want Card only", own)
	}
	if rest := withoutOwnSize(one, "skra-99.5x210"); !bytes.Equal(rest, base) {
		t.Errorf("the rest changed:\n%s", rest)
	}

	// The default of the queue cannot be removed, and the error says why.
	def := bytes.Replace(base, []byte("*DefaultPageSize: A4"), []byte("*DefaultPageSize: skra-99x210.Borderless"), 1)
	def, err = AddSize(def, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveSize(def, s); err == nil || !strings.Contains(strings.ToLower(err.Error()), "default") {
		t.Errorf("remove of the default: err = %v, want a word about the default", err)
	}
	// A default that is a bordered size is refused too.
	defCard := bytes.Replace(base, []byte("*DefaultPageSize: A4"), []byte("*DefaultPageSize: skra-99.5x210"), 1)
	defCard, err = AddSize(defCard, card)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveSize(defCard, card); err == nil || !strings.Contains(strings.ToLower(err.Error()), "default") {
		t.Errorf("remove of the default card: err = %v, want a word about the default", err)
	}
}

func TestSetPPDRequest(t *testing.T) {
	var gotPath string
	var gotBody []byte
	sock := fake(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		gotBody, _ = io.ReadAll(r.Body)
		reply(w, ipptest.NewWire(0))
	})
	ppd := []byte(driverlessPPD)
	if err := New(sock, "mika").SetPPD(context.Background(), "Virtual MFC", ppd); err != nil {
		t.Fatal(err)
	}
	dec, err := ipp.Decode(gotBody)
	if err != nil {
		t.Fatal(err)
	}
	if dec.Status != ipp.OpCUPSAddModifyPrinter || gotPath != "/admin/" {
		t.Errorf("op %#x on %q, want CUPS-Add-Modify-Printer on /admin/", dec.Status, gotPath)
	}
	op := dec.Of(ipp.GroupOperation)[0]
	if u := op.String("printer-uri"); u != "ipp://localhost/printers/Virtual%20MFC" {
		t.Errorf("printer-uri = %q", u)
	}
	if u := op.String("requesting-user-name"); u != "mika" {
		t.Errorf("requesting-user-name = %q", u)
	}
	if f := op.String("document-format"); f != "application/vnd.cups-ppd" {
		t.Errorf("document-format = %q, want application/vnd.cups-ppd", f)
	}
	if len(dec.Of(ipp.GroupPrinter)) != 0 {
		t.Errorf("SetPPD sent printer attributes: %+v", dec.Of(ipp.GroupPrinter))
	}
	// The document follows the end-of-attributes tag, which is the last 0x03
	// in this ASCII PPD request.
	i := bytes.LastIndexByte(gotBody, byte(ipp.GroupEnd))
	if i < 0 || string(gotBody[i+1:]) != string(ppd) {
		t.Errorf("document = %q, want the PPD", gotBody[i+1:])
	}
}

func TestSizeOutsideTheLimits(t *testing.T) {
	base := []byte(driverlessPPD)
	for _, tc := range []struct {
		name string
		s    Size
	}{
		{"width too small", Size{Name: "Too small", Width: 50, Height: 210}},
		{"width too large", Size{Name: "Too wide", Width: 298, Height: 210}},
		{"height too small", Size{Name: "Too short", Width: 99, Height: 120}},
		{"height too large", Size{Name: "Too tall", Width: 99, Height: 1300}},
		{"zero width", Size{Name: "No width", Width: 0, Height: 210}},
		{"negative height", Size{Name: "Below zero", Width: 99, Height: -210}},
		{"margin below the printer's own", Size{Name: "Thin margin", Width: 99, Height: 210, Margin: 3}},
		{"margin below the tall edge", Size{Name: "Low margin", Width: 99, Height: 210, Margin: 11.9}},
		{"negative margin", Size{Name: "Backwards", Width: 99, Height: 210, Margin: -1}},
		{"margin leaves no paper", Size{Name: "Swallowed", Width: 99, Height: 210, Margin: 50}},
		{"control character in name", Size{Name: "Bills\nA5", Width: 99, Height: 210}},
		{"name too long", Size{Name: strings.Repeat("ü", 41), Width: 99, Height: 210}},
		{"tab in name", Size{Name: "Bills\tA5", Width: 99, Height: 210}},
	} {
		if _, err := AddSize(base, tc.s); err == nil {
			t.Errorf("%s: AddSize accepted %+v", tc.name, tc.s)
		}
	}

	// Exactly on the custom limits, and a margin equal to the printer's own,
	// are accepted.
	for _, s := range []Size{
		{Name: "Largest", Width: 297, Height: 1200},
		{Name: "Printer margin", Width: 99, Height: 210, Margin: 12},
	} {
		if _, err := AddSize(base, s); err != nil {
			t.Errorf("AddSize(%+v): %v", s, err)
		}
	}

	// A PPD that lacks one of the four groups is refused, not guessed at.
	lines := strings.Split(driverlessPPD, "\n")
	for _, group := range []string{"PageSize", "PageRegion", "ImageableArea", "PaperDimension"} {
		var kept []string
		for _, line := range lines {
			if strings.HasPrefix(line, "*"+group+" ") || strings.HasPrefix(line, "*OpenUI *"+group) ||
				strings.HasPrefix(line, "*CloseUI: *"+group) {
				continue
			}
			kept = append(kept, line)
		}
		if _, err := AddSize([]byte(strings.Join(kept, "\n")), Size{Name: "Bills", Width: 99, Height: 210}); err == nil {
			t.Errorf("AddSize accepted a PPD without the %s group", group)
		}
	}
}
