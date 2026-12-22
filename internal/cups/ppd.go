// SPDX-License-Identifier: AGPL-3.0-or-later

package cups

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Choice is one value an option of the queue offers, with the label from the
// PPD.
type Choice struct{ Value, Label string }

// Size is a page size, in millimeters. Name is the label a person sees. For a
// size a person added, a Margin of zero prints to the edge of the sheet
// (borderless); a positive Margin keeps that much white on every side.
type Size struct {
	Name          string
	Width, Height float64
	Margin        float64
}

// QueueOptions are the choices the queue's PPD offers. Trays and Types are the
// InputSlot and MediaType choices, the default first. Borderless are the page
// sizes that print to the edge of the sheet. Own are the sizes a person added,
// in the order of the PPD.
type QueueOptions struct {
	Trays, Types []Choice
	Borderless   []Size
	Own          []Size

	// brought are the sizes the PPD had before, read only when there are own
	// ones: CUPS gives a size of the printer its keyword first.
	brought []Size
}

// BorderlessFor is the name of the borderless page size for a paper by its
// media keyword, or "" when the queue has none. A keyword ends in the size of
// the paper, as in iso_a5_148x210mm, so a size a person added is found like
// one the printer brought.
func (o QueueOptions) BorderlessFor(media string) string {
	w, h, ok := mediaSize(media)
	if !ok {
		return ""
	}
	// The size the same way round comes first: a person can add 99 x 210 and
	// 210 x 99, and the two print differently.
	for _, turned := range []bool{false, true} {
		if turned {
			w, h = h, w
		}
		for _, s := range o.Borderless {
			if s.apart(w, h) <= sizeSlack {
				return s.Name
			}
		}
	}
	return ""
}

// apart is how far a size is from a width and a height, in millimeters.
func (s Size) apart(w, h float64) float64 {
	return max(math.Abs(s.Width-w), math.Abs(s.Height-h))
}

// OwnFor finds the size a person added that CUPS lists under a media keyword.
// CUPS knows nothing of the name the person gave. It names a size by its
// dimensions, custom_99x210mm_99x210mm or iso_dl_110x220mm, and only when that
// keyword is taken, by a size of the printer or an earlier own one, by the name
// in the PPD, where it adds dashes: om_skra-99x-210.borderless_99x210mm.
func (o QueueOptions) OwnFor(media string) (Size, bool) {
	w, h, ok := mediaSize(media)
	if !ok || len(o.Own) == 0 {
		return Size{}, false
	}
	plain := func(name string) string { return strings.ToLower(strings.ReplaceAll(name, "-", "")) }
	_, name, _ := strings.Cut(media[:strings.LastIndexByte(media, '_')], "_")
	if name = plain(name); strings.HasPrefix(name, plain(ownPrefix)) {
		for _, s := range o.Own {
			if plain(OwnKey(s)) == name {
				return s, true
			}
		}
		return Size{}, false
	}
	var found Size
	best := math.Inf(1)
	for _, s := range o.Own {
		if d := s.apart(w, h); d <= sizeSlack && d < best {
			found, best = s, d
		}
	}
	for _, s := range o.brought {
		if s.apart(w, h) <= best {
			return Size{}, false
		}
	}
	return found, !math.IsInf(best, 1)
}

// mediaSize reads the width and height at the end of a media keyword, in
// millimeters.
func mediaSize(media string) (w, h float64, ok bool) {
	dims := media[strings.LastIndexByte(media, '_')+1:]
	unit := 1.0
	switch {
	case strings.HasSuffix(dims, "mm"):
		dims = strings.TrimSuffix(dims, "mm")
	case strings.HasSuffix(dims, "in"):
		dims, unit = strings.TrimSuffix(dims, "in"), 25.4
	default:
		return 0, 0, false
	}
	ws, hs, found := strings.Cut(dims, "x")
	w, err1 := strconv.ParseFloat(ws, 64)
	h, err2 := strconv.ParseFloat(hs, 64)
	if !found || err1 != nil || err2 != nil || !validLength(w) || !validLength(h) {
		return 0, 0, false
	}
	return w * unit, h * unit, true
}

// maxPPD caps what Options reads of a queue's PPD. A real one is a few hundred
// kilobytes, even with every page size a printer knows.
const maxPPD = 4 << 20

// PPD reads the queue's PPD from CUPS. A queue without a PPD gives nil and no
// error. A PPD over 4 MiB is an error.
func (c *Client) PPD(ctx context.Context, printer string) ([]byte, error) {
	resp, err := c.raw(ctx, http.MethodGet, "/printers/"+url.PathEscape(printer)+".ppd", nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrain))
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, httpFailure(resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPPD+1))
	if err != nil {
		return nil, notAnswered(err)
	}
	if len(data) > maxPPD {
		return nil, errors.New("CUPS sent a PPD over 4 MiB; skrá does not read it")
	}
	return data, nil
}

// Options reads the queue's PPD from CUPS and returns the trays, paper types
// and borderless page sizes it offers. A queue without a PPD gives empty
// options and no error. A PPD over 4 MiB is an error. Lines the parser does
// not understand are skipped, so a broken PPD never panics.
func (c *Client) Options(ctx context.Context, printer string) (QueueOptions, error) {
	data, err := c.PPD(ctx, printer)
	if err != nil {
		return QueueOptions{}, err
	}
	return ReadOptions(data), nil
}

// ReadOptions reads the choices from the text of a PPD, as Options does.
func ReadOptions(ppd []byte) QueueOptions {
	out := queueOptionsFromPPD(ppd)
	if out.Own = OwnSizes(ppd); len(out.Own) == 0 {
		out.Own = nil
		return out
	}
	for _, s := range pageSizes(ppd) {
		if !strings.HasPrefix(s.Name, ownPrefix) {
			out.brought = append(out.brought, s)
		}
	}
	return out
}

// sizeSlack is how far a page size may be from the size a media keyword
// names, in millimeters, so rounded values still match.
const sizeSlack = 0.5

// queueOptionsFromPPD reads the options skra shows from the text of a PPD.
func queueOptionsFromPPD(ppd []byte) QueueOptions {
	var (
		out                    QueueOptions
		inDefault, typeDefault string
		seen                   = map[string]bool{}
		dims                   = map[string][2]float64{}
		borderless             []string
		english                = map[string]string{}
	)
	for _, p := range parsePPDLines(ppd) {
		if !p.ok {
			continue
		}
		key, opt, label, value := p.key, p.opt, p.label, p.value
		// The PPD that CUPS makes for a driverless printer has its labels
		// only in lines such as *en_US.InputSlot.
		if lang, plain, ok := strings.Cut(key, "."); ok {
			if lang == "en" || lang == "en_US" {
				english[plain+"\x00"+opt] = label
			}
			continue
		}
		switch key {
		case "InputSlot":
			if k := "InputSlot\x00" + opt; opt != "" && !seen[k] {
				seen[k] = true
				out.Trays = append(out.Trays, Choice{Value: opt, Label: label})
			}
		case "DefaultInputSlot":
			inDefault = optionName(value)
		case "MediaType":
			if k := "MediaType\x00" + opt; opt != "" && !seen[k] {
				seen[k] = true
				out.Types = append(out.Types, Choice{Value: opt, Label: label})
			}
		case "DefaultMediaType":
			typeDefault = optionName(value)
		case "PageSize":
			if k := "PageSize\x00" + opt; isBorderless(opt) && !seen[k] {
				seen[k] = true
				borderless = append(borderless, opt)
			}
		case "PaperDimension":
			if w, h, ok := parseDimension(value); ok && opt != "" {
				dims[opt] = [2]float64{w, h}
			}
		}
	}
	name := func(option string, cs []Choice) {
		for i, c := range cs {
			cs[i].Label = cmp.Or(c.Label, english[option+"\x00"+c.Value], c.Value)
		}
	}
	name("InputSlot", out.Trays)
	name("MediaType", out.Types)
	out.Trays = defaultFirst(out.Trays, inDefault)
	out.Types = defaultFirst(out.Types, typeDefault)
	for _, name := range borderless {
		if d, ok := dims[name]; ok {
			out.Borderless = append(out.Borderless, Size{Name: name, Width: d[0] * 25.4 / 72, Height: d[1] * 25.4 / 72})
		}
	}
	return out
}

// parsePPDLine parses a keyword line with the leading "*" already removed. It
// gives the keyword without its translation, the option value and label when
// the line has one, and the value after the colon. The keyword of a localized
// line keeps its language, as in de.PageSize.
func parsePPDLine(s string) (key, opt, label, value string, ok bool) {
	i := strings.IndexByte(s, ':')
	if i < 0 {
		return "", "", "", "", false
	}
	head, tail := s[:i], s[i+1:]
	var tok, rest string
	if end := strings.IndexAny(head, " \t"); end < 0 {
		tok = head
	} else {
		tok, rest = head[:end], strings.TrimSpace(head[end:])
	}
	key, _, _ = strings.Cut(tok, "/")
	if key == "" {
		return "", "", "", "", false
	}
	if rest != "" {
		opt, label, _ = strings.Cut(rest, "/")
		opt, label = strings.TrimSpace(opt), strings.TrimSpace(label)
	}
	return key, opt, label, ppdValue(tail), true
}

// ppdValue reads the value after the colon of a PPD line. A quoted string is
// read up to its closing quote, with the backslash escapes taken off; anything
// after the closing quote is ignored. An unquoted value is taken as it stands.
func ppdValue(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, `"`) {
		return s
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			i++
			switch s[i] {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			default:
				b.WriteByte(s[i])
			}
		case c == '"':
			return b.String()
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// optionName reads an option value as PPD keywords use it: one token, with no
// translation after a slash.
func optionName(s string) string {
	if i := strings.IndexAny(s, "/ \t"); i >= 0 {
		return s[:i]
	}
	return s
}

func isBorderless(name string) bool {
	return len(name) > len(".Borderless") && strings.EqualFold(name[len(name)-len(".Borderless"):], ".Borderless")
}

// defaultFirst moves the choice that matches def to the front, keeping the
// order of the rest. When def is empty or not among the choices, the order
// stays as the PPD gives it.
func defaultFirst(cs []Choice, def string) []Choice {
	i := -1
	for j := range cs {
		if cs[j].Value == def {
			i = j
			break
		}
	}
	if i <= 0 {
		return cs
	}
	out := make([]Choice, 0, len(cs))
	out = append(out, cs[i])
	out = append(out, cs[:i]...)
	out = append(out, cs[i+1:]...)
	return out
}

// parseDimension reads the width and height of a PaperDimension value, which
// are in PostScript points.
func parseDimension(s string) (w, h float64, ok bool) {
	f := strings.Fields(s)
	if len(f) < 2 {
		return 0, 0, false
	}
	w, err1 := strconv.ParseFloat(f[0], 64)
	h, err2 := strconv.ParseFloat(f[1], 64)
	if err1 != nil || err2 != nil || !validLength(w) || !validLength(h) {
		return 0, 0, false
	}
	return w, h, true
}

func validLength(v float64) bool {
	return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
}

// ownPrefix marks page sizes a person added to a queue's PPD. The rest of the
// name is the size in millimeters, with ".Borderless" when the paper has no
// margins.
const ownPrefix = "skra-"

// sizeGroups are the parts of a PPD that a page size stands in, and the limits
// it gives for one.
type sizeGroups struct {
	pageSize, pageRegion, imageable, paperDim ppdGroup
	width, height                             ppdLimit
	marginPt                                  float64
	hasMargin                                 bool
}

// readSizeGroups finds them, or says what the PPD lacks for a size of a
// person's own.
func readSizeGroups(ls []parsedPPDLine) (sizeGroups, error) {
	var g sizeGroups
	var okPS, okPR, okIA, okPD bool
	g.pageSize, okPS = findOpenGroup(ls, "PageSize")
	g.pageRegion, okPR = findOpenGroup(ls, "PageRegion")
	g.imageable, okIA = findFlatGroup(ls, "ImageableArea")
	g.paperDim, okPD = findFlatGroup(ls, "PaperDimension")
	for _, have := range []struct {
		name string
		ok   bool
	}{{"PageSize", okPS}, {"PageRegion", okPR}, {"ImageableArea", okIA}, {"PaperDimension", okPD}} {
		if !have.ok {
			return g, fmt.Errorf("the PPD has no %s group; skrá will not guess", have.name)
		}
	}

	for _, p := range ls {
		if !p.ok {
			continue
		}
		switch p.key {
		case "ParamCustomPageSize":
			mn, mx, ok := parseLimit(p.value)
			if !ok {
				continue
			}
			switch p.opt {
			case "Width":
				g.width = ppdLimit{mn, mx, true}
			case "Height":
				g.height = ppdLimit{mn, mx, true}
			}
		case "HWMargins":
			if pt, ok := parseHWMargins(p.value); ok {
				g.marginPt, g.hasMargin = pt, true
			}
		}
	}
	if !g.width.ok || !g.height.ok {
		return g, errors.New("the PPD gives no ParamCustomPageSize limits for width and height; skrá will not guess")
	}
	return g, nil
}

// Limits is what a PPD allows for a size a person adds, in millimeters. Margin
// is the widest white edge the printer itself needs, or 0.
type Limits struct {
	MinWidth, MaxWidth, MinHeight, MaxHeight, Margin float64
}

// SizeLimits reads what AddSize allows, or gives the reason why the PPD takes
// no size of a person's own.
func SizeLimits(ppd []byte) (Limits, error) {
	g, err := readSizeGroups(parsePPDLines(ppd))
	if err != nil {
		return Limits{}, err
	}
	return Limits{
		MinWidth: ptToMM(g.width.min), MaxWidth: ptToMM(g.width.max),
		MinHeight: ptToMM(g.height.min), MaxHeight: ptToMM(g.height.max),
		Margin: ptToMM(g.marginPt),
	}, nil
}

// pageSizes lists every size of the PPD by its name there, in its order. Of
// the margins only the first is read, so one of 0 means borderless as in
// OwnSizes.
func pageSizes(ppd []byte) []Size {
	var names []string
	dims, margins := map[string][2]float64{}, map[string]float64{}
	for _, p := range parsePPDLines(ppd) {
		if !p.ok || p.opt == "" {
			continue
		}
		switch p.key {
		case "PageSize":
			names = append(names, p.opt)
		case "PaperDimension":
			if w, h, ok := parseDimension(p.value); ok {
				dims[p.opt] = [2]float64{ptToMM(w), ptToMM(h)}
			}
		case "ImageableArea":
			if f := strings.Fields(p.value); len(f) == 4 {
				if v, err := strconv.ParseFloat(f[0], 64); err == nil {
					margins[p.opt] = ptToMM(v)
				}
			}
		}
	}
	var out []Size
	for _, n := range names {
		if d, ok := dims[n]; ok {
			out = append(out, Size{Name: n, Width: d[0], Height: d[1], Margin: margins[n]})
		}
	}
	return out
}

// SameSize finds a paper the PPD has already that is as large as s and has
// white edges when s has them. Sizes within sizeSlack count as the same, since
// a job names its paper by the dimensions alone. The name is the one in the
// PPD, or the one a person gave.
func SameSize(ppd []byte, s Size) (name string, ok bool) {
	for _, have := range pageSizes(ppd) {
		if have.apart(s.Width, s.Height) > sizeSlack || (have.Margin == 0) != (s.Margin == 0) {
			continue
		}
		for _, own := range OwnSizes(ppd) {
			if OwnKey(own) == have.Name && own.Name != "" {
				return own.Name, true
			}
		}
		return have.Name, true
	}
	return "", false
}

// AddSize returns the PPD with one entry for s in PageSize, PageRegion,
// ImageableArea and PaperDimension. Everything else stays as it was. The
// size is refused when it is outside the ParamCustomPageSize limits, when a
// margin is smaller than the printer's own HWMargins, or when the PPD lacks
// one of the four groups or a closing quote. Adding a size that is already there changes nothing.
func AddSize(ppd []byte, s Size) ([]byte, error) {
	if !validLength(s.Width) || !validLength(s.Height) {
		return nil, errors.New("the paper size needs a width and height above zero")
	}
	if math.IsNaN(s.Margin) || math.IsInf(s.Margin, 0) || s.Margin < 0 {
		return nil, errors.New("the margin cannot be below zero")
	}
	if err := checkPPDLabel(s.Name); err != nil {
		return nil, err
	}
	s.Width, s.Height = roundTenth(s.Width), roundTenth(s.Height)

	ls := parsePPDLines(ppd)
	for _, p := range ls {
		if p.open {
			return nil, fmt.Errorf("the PPD has no closing quote for its %s; skrá will not change it", p.key)
		}
	}
	g, err := readSizeGroups(ls)
	if err != nil {
		return nil, err
	}
	pageSize, pageRegion, imageable, paperDim := g.pageSize, g.pageRegion, g.imageable, g.paperDim
	wlim, hlim, ownMarginPt, hasOwnMargin := g.width, g.height, g.marginPt, g.hasMargin

	const ptSlack = 1e-6
	wpt, hpt := mmToPt(s.Width), mmToPt(s.Height)
	if wpt < wlim.min-ptSlack || wpt > wlim.max+ptSlack {
		return nil, fmt.Errorf("the width %.2f mm is outside what the PPD allows (%.2f to %.2f mm)",
			s.Width, ptToMM(wlim.min), ptToMM(wlim.max))
	}
	if hpt < hlim.min-ptSlack || hpt > hlim.max+ptSlack {
		return nil, fmt.Errorf("the height %.2f mm is outside what the PPD allows (%.2f to %.2f mm)",
			s.Height, ptToMM(hlim.min), ptToMM(hlim.max))
	}
	if s.Margin > 0 {
		if ownMM := ptToMM(ownMarginPt); hasOwnMargin && s.Margin+1e-6 < ownMM {
			return nil, fmt.Errorf("the margin %.2f mm is smaller than the printer's own %.2f mm; use 0 for borderless or at least %.2f mm",
				s.Margin, ownMM, ownMM)
		}
		if 2*s.Margin >= s.Width || 2*s.Margin >= s.Height {
			return nil, fmt.Errorf("the margin %.2f mm leaves no room on a %.2f x %.2f mm sheet", s.Margin, s.Width, s.Height)
		}
	}

	key := OwnKey(s)
	have := 0
	for _, entries := range [][]int{pageSize.entries, pageRegion.entries, imageable.entries, paperDim.entries} {
		if hasPPDEntry(ls, entries, key) {
			have++
		}
	}
	if have == 4 {
		return append([]byte(nil), ppd...), nil
	}
	if have > 0 {
		return nil, fmt.Errorf("the PPD has only part of the paper size %s; skrá will not change it", key)
	}

	dims := fmtPt(wpt) + " " + fmtPt(hpt)
	page := fmt.Sprintf(`*PageSize %s: "<</PageSize[%s]>>setpagedevice"`, key, dims)
	region := fmt.Sprintf(`*PageRegion %s: "<</PageSize[%s]>>setpagedevice"`, key, dims)
	var area string
	if s.Margin == 0 {
		area = "0 0 " + fmtPt(wpt) + " " + fmtPt(hpt)
	} else {
		mpt := mmToPt(s.Margin)
		area = fmt.Sprintf("%s %s %s %s", fmtPt(mpt), fmtPt(mpt),
			fmtPt(mmToPt(s.Width-s.Margin)), fmtPt(mmToPt(s.Height-s.Margin)))
	}
	image := fmt.Sprintf(`*ImageableArea %s: "%s"`, key, area)
	paper := fmt.Sprintf(`*PaperDimension %s: "%s"`, key, dims)

	defaultEOL := "\n"
	for _, p := range ls {
		if p.eol != "" {
			defaultEOL = p.eol
			break
		}
	}
	insert := func(before int, text string) ppdEdit {
		if before < len(ls) {
			e := defaultEOL
			if before > 0 && ls[before-1].eol != "" {
				e = ls[before-1].eol
			} else if ls[before].eol != "" {
				e = ls[before].eol
			}
			return ppdEdit{ls[before].start, []byte(text + e)}
		}
		if len(ls) > 0 && ls[len(ls)-1].eol != "" {
			return ppdEdit{len(ppd), []byte(text + ls[len(ls)-1].eol)}
		}
		return ppdEdit{len(ppd), []byte(defaultEOL + text)}
	}
	if s.Name != "" {
		// The label has a line of its own, as in the PPD CUPS makes for a
		// driverless printer: the one behind the name may hold only ASCII.
		page += cmp.Or(ls[pageSize.close].eol, defaultEOL) +
			fmt.Sprintf(`*en_US.PageSize %s/%s: ""`, key, encodePPDLabel(s.Name))
	}
	edits := []ppdEdit{
		insert(pageSize.close, page),
		insert(pageRegion.close, region),
		insert(imageable.entries[len(imageable.entries)-1]+1, image),
		insert(paperDim.entries[len(paperDim.entries)-1]+1, paper),
	}
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].offset < edits[j].offset })
	var b bytes.Buffer
	b.Grow(len(ppd) + 512)
	pos := 0
	for _, e := range edits {
		b.Write(ppd[pos:e.offset])
		b.Write(e.data)
		pos = e.offset
	}
	b.Write(ppd[pos:])
	return b.Bytes(), nil
}

// RemoveSize returns the PPD without the entries of s. A size that is the
// queue's default cannot be removed.
func RemoveSize(ppd []byte, s Size) ([]byte, error) {
	key := OwnKey(s)
	ls := parsePPDLines(ppd)
	for _, p := range ls {
		if p.ok && p.key == "DefaultPageSize" && optionName(p.value) == key {
			return nil, errors.New("the paper size is the default of the queue; choose another default first")
		}
	}
	remove := make([]bool, len(ls))
	for i, p := range ls {
		if !p.ok {
			continue
		}
		switch p.key {
		case "PageSize", "en_US.PageSize", "PageRegion", "ImageableArea", "PaperDimension":
			if p.opt == key {
				remove[i] = true
			}
		}
	}
	last := len(ls) - 1
	dropPrevEOL := last > 0 && remove[last] && ls[last].eol == "" && ls[last-1].eol != "" && !remove[last-1]
	var b bytes.Buffer
	b.Grow(len(ppd))
	for i, p := range ls {
		if remove[i] {
			continue
		}
		if i == last-1 && dropPrevEOL {
			b.Write(ppd[p.start : p.end-len(p.eol)])
			continue
		}
		b.Write(ppd[p.start:p.end])
	}
	return b.Bytes(), nil
}

// OwnSizes returns the page sizes a person added to the PPD, in the order the
// PPD lists them. The name is the label as the person wrote it.
func OwnSizes(ppd []byte) []Size {
	type own struct {
		name       string
		w, h       float64
		borderless bool
	}
	var (
		order   []string
		info    = map[string]own{}
		labels  = map[string]string{}
		margins = map[string]float64{}
	)
	for _, p := range parsePPDLines(ppd) {
		if !p.ok {
			continue
		}
		switch p.key {
		case "PageSize":
			if _, seen := info[p.opt]; seen {
				continue
			}
			w, h, borderless, ok := parseOwnKey(p.opt)
			if !ok {
				continue
			}
			order = append(order, p.opt)
			info[p.opt] = own{decodePPDLabel(p.label), w, h, borderless}
		case "en_US.PageSize":
			labels[p.opt] = decodePPDLabel(p.label)
		case "ImageableArea":
			if _, _, _, ok := parseOwnKey(p.opt); !ok {
				continue
			}
			f := strings.Fields(p.value)
			if len(f) < 4 {
				continue
			}
			llx, err := strconv.ParseFloat(f[0], 64)
			if err != nil || math.IsNaN(llx) || math.IsInf(llx, 0) || llx < 0 {
				continue
			}
			margins[p.opt] = roundMM(ptToMM(llx))
		}
	}
	out := make([]Size, 0, len(order))
	for _, key := range order {
		o := info[key]
		margin := 0.0
		if !o.borderless {
			margin = margins[key]
		}
		out = append(out, Size{Name: cmp.Or(labels[key], o.name), Width: o.w, Height: o.h, Margin: margin})
	}
	return out
}

// OwnKey is the name in the PPD of a size a person added.
func OwnKey(s Size) string {
	suffix := ""
	if s.Margin == 0 {
		suffix = ".Borderless"
	}
	return ownPrefix + formatMM(roundTenth(s.Width)) + "x" + formatMM(roundTenth(s.Height)) + suffix
}

func parseOwnKey(name string) (w, h float64, borderless, ok bool) {
	if !strings.HasPrefix(name, ownPrefix) {
		return 0, 0, false, false
	}
	rest := strings.TrimPrefix(name, ownPrefix)
	if strings.HasSuffix(rest, ".Borderless") {
		borderless = true
		rest = strings.TrimSuffix(rest, ".Borderless")
	}
	ws, hs, found := strings.Cut(rest, "x")
	if !found {
		return 0, 0, false, false
	}
	w, err1 := strconv.ParseFloat(ws, 64)
	h, err2 := strconv.ParseFloat(hs, 64)
	if err1 != nil || err2 != nil || !validLength(w) || !validLength(h) {
		return 0, 0, false, false
	}
	return w, h, borderless, true
}

func formatMM(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func mmToPt(v float64) float64 { return v * 72 / 25.4 }

func ptToMM(v float64) float64 { return v * 25.4 / 72 }

func fmtPt(v float64) string {
	if v == 0 {
		return "0"
	}
	return strconv.FormatFloat(v, 'f', 12, 64)
}

// roundTenth rounds to a tenth of a millimeter, which is finer than any feed
// and keeps the name of a size short, as CUPS cuts it after 40 characters.
func roundTenth(v float64) float64 { return math.Round(v*10) / 10 }

func roundMM(v float64) float64 { return math.Round(v*1e9) / 1e9 }

// maxPPDLabel is what CUPS keeps of a label, in bytes.
const maxPPDLabel = 80

// checkPPDLabel refuses control characters, which no PPD line can carry, and
// a label that CUPS would cut. One outside ASCII is encoded, not refused.
func checkPPDLabel(s string) error {
	if !utf8.ValidString(s) {
		return errors.New("the paper size name is not valid text")
	}
	if len(s) > maxPPDLabel {
		return errors.New("the paper size name is too long")
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return errors.New("the paper size name contains a control character")
		}
	}
	return nil
}

// encodePPDLabel writes a label in the PPD form. Quotes, colons, slashes,
// backslashes, angle brackets and bytes outside ASCII become <hh>, as the PPD
// specification allows.
func encodePPDLabel(s string) string {
	const special = `":/\<>`
	var b strings.Builder
	for _, r := range s {
		if r >= 0x20 && r <= 0x7e && !strings.ContainsRune(special, r) {
			b.WriteRune(r)
			continue
		}
		for _, c := range []byte(string(r)) {
			fmt.Fprintf(&b, "<%02X>", c)
		}
	}
	return b.String()
}

// decodePPDLabel reads the <hh> escapes of a PPD label back.
func decodePPDLabel(s string) string {
	if !strings.ContainsRune(s, '<') {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '<' && i+3 < len(s) && s[i+3] == '>' {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 4
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// parsedPPDLine is one entry of a PPD, from start to end with its line end. It
// is one line, or several when a quoted value runs on: then it reaches to the
// line with the closing quote, and an *End behind that belongs to it.
type parsedPPDLine struct {
	start, end             int
	eol                    string
	key, opt, label, value string
	ok                     bool
	open                   bool // the value has no closing quote in the whole PPD
}

// ppdLineEnd is where the line that begins at start ends, and its line end.
func ppdLineEnd(ppd []byte, start int) (end int, eol string) {
	i := bytes.IndexByte(ppd[start:], '\n')
	if i < 0 {
		return len(ppd), ""
	}
	end = start + i + 1
	if end-2 >= start && ppd[end-2] == '\r' {
		return end, "\r\n"
	}
	return end, "\n"
}

// parsePPDLines reads the entries of a PPD. As in CUPS every quote behind the
// first colon opens or closes a value, with no escape, and a line end inside a
// value does not end the entry. A quote that nothing closes is taken as ending
// with its line, so that a broken PPD still shows what can be read of it.
func parsePPDLines(ppd []byte) []parsedPPDLine {
	quote := []byte{'"'}
	var out []parsedPPDLine
	for start := 0; start < len(ppd); {
		p := parsedPPDLine{start: start}
		p.end, p.eol = ppdLineEnd(ppd, start)
		line := bytes.TrimSpace(ppd[start:p.end])
		if bytes.HasPrefix(line, []byte("*")) && !bytes.HasPrefix(line, []byte("*%")) {
			_, tail, _ := bytes.Cut(line, []byte(":"))
			quotes := bytes.Count(tail, quote)
			p.open = quotes%2 != 0
			for next := p.end; p.open && next < len(ppd); {
				end, eol := ppdLineEnd(ppd, next)
				if bytes.Count(ppd[next:end], quote)%2 != 0 {
					p.end, p.eol, p.open = end, eol, false
				}
				next = end
			}
			entry := strings.TrimSpace(string(ppd[start:p.end]))
			p.key, p.opt, p.label, p.value, p.ok = parsePPDLine(entry[1:])
			if quotes > 0 && !p.open && p.end < len(ppd) {
				if end, eol := ppdLineEnd(ppd, p.end); string(bytes.TrimSpace(ppd[p.end:end])) == "*End" {
					p.end, p.eol = end, eol
				}
			}
		}
		out = append(out, p)
		start = p.end
	}
	return out
}

type ppdGroup struct {
	close   int
	entries []int
}

func findOpenGroup(ls []parsedPPDLine, name string) (ppdGroup, bool) {
	open, close := -1, -1
	for i, p := range ls {
		if !p.ok {
			continue
		}
		if open < 0 {
			if p.key == "OpenUI" && p.opt == "*"+name {
				open = i
			}
			continue
		}
		if p.key == "CloseUI" && optionName(p.value) == "*"+name {
			close = i
			break
		}
	}
	if open < 0 || close < 0 {
		return ppdGroup{}, false
	}
	g := ppdGroup{close: close}
	for i := open + 1; i < close; i++ {
		if ls[i].ok && ls[i].key == name && ls[i].opt != "" {
			g.entries = append(g.entries, i)
		}
	}
	return g, true
}

func findFlatGroup(ls []parsedPPDLine, name string) (ppdGroup, bool) {
	var g ppdGroup
	for i, p := range ls {
		if p.ok && p.key == name && p.opt != "" {
			g.entries = append(g.entries, i)
		}
	}
	if len(g.entries) == 0 {
		return ppdGroup{}, false
	}
	return g, true
}

func hasPPDEntry(ls []parsedPPDLine, entries []int, key string) bool {
	for _, i := range entries {
		if ls[i].opt == key {
			return true
		}
	}
	return false
}

type ppdLimit struct {
	min, max float64
	ok       bool
}

func parseLimit(value string) (min, max float64, ok bool) {
	f := strings.Fields(value)
	if len(f) < 4 || f[1] != "points" {
		return 0, 0, false
	}
	mn, err1 := strconv.ParseFloat(f[2], 64)
	mx, err2 := strconv.ParseFloat(f[3], 64)
	if err1 != nil || err2 != nil || mn <= 0 || mx < mn || math.IsNaN(mn) || math.IsNaN(mx) ||
		math.IsInf(mn, 0) || math.IsInf(mx, 0) {
		return 0, 0, false
	}
	return mn, mx, true
}

func parseHWMargins(value string) (float64, bool) {
	f := strings.Fields(value)
	if len(f) != 4 {
		return 0, false
	}
	max := 0.0
	for _, s := range f {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		if v > max {
			max = v
		}
	}
	return max, true
}

type ppdEdit struct {
	offset int
	data   []byte
}
