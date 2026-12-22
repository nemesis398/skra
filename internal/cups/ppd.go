// SPDX-License-Identifier: AGPL-3.0-or-later

package cups

import (
	"cmp"
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Choice is one value an option of the queue offers, with the label from the
// PPD.
type Choice struct{ Value, Label string }

// Size is a page size of the PPD by its name, in millimeters.
type Size struct {
	Name          string
	Width, Height float64
}

// QueueOptions are the choices the queue's PPD offers. Trays and Types are the
// InputSlot and MediaType choices, the default first. Borderless are the page
// sizes that print to the edge of the sheet.
type QueueOptions struct {
	Trays, Types []Choice
	Borderless   []Size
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
	for _, s := range o.Borderless {
		if math.Abs(min(s.Width, s.Height)-min(w, h)) <= sizeSlack &&
			math.Abs(max(s.Width, s.Height)-max(w, h)) <= sizeSlack {
			return s.Name
		}
	}
	return ""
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

// Options reads the queue's PPD from CUPS and returns the trays, paper types
// and borderless page sizes it offers. A queue without a PPD gives empty
// options and no error. A PPD over 4 MiB is an error. Lines the parser does
// not understand are skipped, so a broken PPD never panics.
func (c *Client) Options(ctx context.Context, printer string) (QueueOptions, error) {
	resp, err := c.raw(ctx, http.MethodGet, "/printers/"+url.PathEscape(printer)+".ppd", nil, "")
	if err != nil {
		return QueueOptions{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrain))
		return QueueOptions{}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return QueueOptions{}, httpFailure(resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPPD+1))
	if err != nil {
		return QueueOptions{}, notAnswered(err)
	}
	if len(data) > maxPPD {
		return QueueOptions{}, errors.New("CUPS sent a PPD over 4 MiB; skrá does not read it")
	}
	return queueOptionsFromPPD(string(data)), nil
}

// sizeSlack is how far a page size may be from the size a media keyword
// names, in millimeters, so rounded values still match.
const sizeSlack = 0.5

// queueOptionsFromPPD reads the options skra shows from the text of a PPD.
func queueOptionsFromPPD(ppd string) QueueOptions {
	var (
		out                    QueueOptions
		inDefault, typeDefault string
		seen                   = map[string]bool{}
		dims                   = map[string][2]float64{}
		borderless             []string
		english                = map[string]string{}
	)
	for _, line := range strings.Split(ppd, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if !strings.HasPrefix(line, "*") || strings.HasPrefix(line, "*%") {
			continue
		}
		key, opt, label, value, ok := parsePPDLine(line[1:])
		if !ok {
			continue
		}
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
			out.Borderless = append(out.Borderless, Size{name, d[0] * 25.4 / 72, d[1] * 25.4 / 72})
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
