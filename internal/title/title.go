// SPDX-License-Identifier: AGPL-3.0-or-later

// Package title suggests a file name for a scanned letter from the lines of
// its first page: a date, a sender and a subject when one can be found.
package title

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// maxTitle is the longest suggestion the package returns.
const maxTitle = 100

var (
	reISODate   = regexp.MustCompile(`(?i)\b(\d{4})-(\d{1,2})-(\d{1,2})\b`)
	reDotDate   = regexp.MustCompile(`(?i)\b(\d{1,2})\.\s*(\d{1,2})\.\s*(\d{4})\b`)
	reDEMonth   = regexp.MustCompile(`(?i)\b(\d{1,2})\.?\s*(januar|februar|märz|maerz|april|mai|juni|juli|august|september|oktober|november|dezember|jan\.?|feb\.?|mär\.?|mrz\.?|apr\.?|jun\.?|jul\.?|aug\.?|sept\.?|sep\.?|okt\.?|nov\.?|dez\.?)\s+(\d{4})\b`)
	reENMonth   = regexp.MustCompile(`(?i)\b(january|february|march|april|may|june|july|august|september|october|november|december|jan\.?|feb\.?|mar\.?|apr\.?|jun\.?|jul\.?|aug\.?|sept\.?|sep\.?|oct\.?|nov\.?|dec\.?)\s+(\d{1,2})(?:st|nd|rd|th)?,?\s+(\d{4})\b`)
	reDateLabel = regexp.MustCompile(`(?i)\b(datum|date)\b`)
)

var deMonths = map[string]int{
	"januar": 1, "jan": 1,
	"februar": 2, "feb": 2,
	"märz": 3, "maerz": 3, "mär": 3, "mrz": 3,
	"april": 4, "apr": 4,
	"mai":  5,
	"juni": 6, "jun": 6,
	"juli": 7, "jul": 7,
	"august": 8, "aug": 8,
	"september": 9, "sept": 9, "sep": 9,
	"oktober": 10, "okt": 10,
	"november": 11, "nov": 11,
	"dezember": 12, "dez": 12,
}

var enMonths = map[string]int{
	"january": 1, "jan": 1,
	"february": 2, "feb": 2,
	"march": 3, "mar": 3,
	"april": 4, "apr": 4,
	"may":  5,
	"june": 6, "jun": 6,
	"july": 7, "jul": 7,
	"august": 8, "aug": 8,
	"september": 9, "sept": 9, "sep": 9,
	"october": 10, "oct": 10,
	"november": 11, "nov": 11,
	"december": 12, "dec": 12,
}

// senderMarks are company forms and authority names that mark a line near
// the top of a letter as its sender.
var senderMarks = []string{
	"GmbH", "AG", "KG", "OHG", "GbR", "UG", "e. V.", "e.V.",
	"Inc.", "Inc", "Ltd.", "Ltd", "LLC", "Corp.", "Corp", "Corporation", "PLC",
	"Finanzamt", "Stadt", "Stadtwerke", "Krankenkasse", "Gemeinde", "Landkreis",
	"Amtsgericht", "Jobcenter", "Agentur für Arbeit", "Ministerium", "Polizei",
	"Universität", "Hochschule", "Rathaus", "Stadtverwaltung", "Kreisverwaltung",
	"Bezirksamt", "Sozialamt", "AOK", "DAK", "IKK", "BKK", "Sparkasse",
	"Volksbank", "Berufsgenossenschaft", "Rentenversicherung",
	"Verbraucherzentrale", "Handwerkskammer", "IHK",
}

// subjectKeywords are the words that mark the subject line when a letter has
// no Betreff or Subject label.
var subjectKeywords = []string{
	"Rechnung", "Bescheid", "Vertrag", "Kündigung", "Angebot", "Mahnung",
	"Zahlungserinnerung", "Quittung", "Lieferschein", "Gutschrift", "Bestellung",
	"Invoice", "Bill", "Statement", "Contract", "Notice", "Offer", "Reminder",
	"Receipt", "Order",
}

// Suggest builds a title from the lines of the first page, top to bottom,
// as Tesseract reads them. It holds a date, a sender and a subject, each only
// when found, joined by single spaces. The result has at most 100 characters
// and never holds a control character, a slash or a line break.
func Suggest(lines []string, now time.Time) string {
	var parts []string
	if d, ok := pickDate(lines, now); ok {
		parts = append(parts, d.Format("2006-01-02"))
	}
	if sender := findSender(lines); sender != "" {
		parts = append(parts, sender)
	}
	if subject := findSubject(lines); subject != "" {
		parts = append(parts, subject)
	}
	return clip(strings.Join(parts, " "), maxTitle)
}

// Clean prepares a title that came from elsewhere, such as a model's answer:
// line breaks and runs of white space become single spaces, slashes and
// control characters go, stray signs go from the ends, and it is cut to 100
// characters on one line.
func Clean(s string) string {
	return clip(clean(s), maxTitle)
}

// dateHit is one valid date on a line and where it starts in that line.
type dateHit struct {
	line    int
	pos     int
	date    time.Time
	labeled bool
}

// pickDate chooses the letter's date: one after Datum or Date, else the first
// on the page, as a letter may name an older one above its own ("Ihr Schreiben
// vom ..."). A date of birth or a due date is never taken.
func pickDate(lines []string, now time.Time) (time.Time, bool) {
	var hits []dateHit
	labeledNext := map[int]bool{}
	for i, line := range lines {
		_, labelEnd, hasLabel := findDateLabel(line)
		lineHasLabelDate := false
		for _, h := range datesInLine(line, now) {
			h.line = i
			if hasLabel && h.pos >= labelEnd {
				h.labeled = true
				lineHasLabelDate = true
			}
			hits = append(hits, h)
		}
		if hasLabel && !lineHasLabelDate {
			for j := i + 1; j < len(lines); j++ {
				if collapse(lines[j]) != "" {
					labeledNext[j] = true
					break
				}
			}
		}
	}
	for i := range hits {
		if labeledNext[hits[i].line] {
			hits[i].labeled = true
		}
	}
	for _, h := range hits {
		if h.labeled {
			return h.date, true
		}
	}
	if len(hits) > 0 {
		return hits[0].date, true
	}
	return time.Time{}, false
}

// datesInLine returns the valid dates of one line in the order they appear.
func datesInLine(line string, now time.Time) []dateHit {
	var hits []dateHit
	add := func(pos int, y, m, d int) {
		if excludedDate(line, pos) {
			return
		}
		t, ok := validDate(y, m, d, now)
		if !ok {
			return
		}
		hits = append(hits, dateHit{pos: pos, date: t})
	}
	for _, m := range reISODate.FindAllStringSubmatchIndex(line, -1) {
		y, _ := strconv.Atoi(line[m[2]:m[3]])
		mo, _ := strconv.Atoi(line[m[4]:m[5]])
		d, _ := strconv.Atoi(line[m[6]:m[7]])
		add(m[0], y, mo, d)
	}
	for _, m := range reDotDate.FindAllStringSubmatchIndex(line, -1) {
		d, _ := strconv.Atoi(line[m[2]:m[3]])
		mo, _ := strconv.Atoi(line[m[4]:m[5]])
		y, _ := strconv.Atoi(line[m[6]:m[7]])
		add(m[0], y, mo, d)
	}
	for _, m := range reDEMonth.FindAllStringSubmatchIndex(line, -1) {
		d, _ := strconv.Atoi(line[m[2]:m[3]])
		month := strings.TrimSuffix(strings.ToLower(line[m[4]:m[5]]), ".")
		y, _ := strconv.Atoi(line[m[6]:m[7]])
		add(m[0], y, deMonths[month], d)
	}
	for _, m := range reENMonth.FindAllStringSubmatchIndex(line, -1) {
		month := strings.TrimSuffix(strings.ToLower(line[m[2]:m[3]]), ".")
		d, _ := strconv.Atoi(line[m[4]:m[5]])
		y, _ := strconv.Atoi(line[m[6]:m[7]])
		add(m[0], y, enMonths[month], d)
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].pos < hits[j].pos })
	return hits
}

// validDate reports whether a date is real, not after today and not more
// than 30 years before today.
func validDate(y, m, d int, now time.Time) (time.Time, bool) {
	if y < 1 || m < 1 || m > 12 || d < 1 || d > 31 {
		return time.Time{}, false
	}
	loc := now.Location()
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, loc)
	if t.Year() != y || int(t.Month()) != m || t.Day() != d {
		return time.Time{}, false
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	if t.After(today) || t.Before(today.AddDate(-30, 0, 0)) {
		return time.Time{}, false
	}
	return t, true
}

// excludedDate reports whether the text before a date marks it as a birth
// date or a due date instead of the date of the letter.
func excludedDate(line string, pos int) bool {
	prefix := strings.ToLower(line[:pos])
	for _, tok := range []string{
		"geburtsdatum", "geburts", "geboren", "geb.", "date of birth",
		"birth date", "birthday",
	} {
		if strings.Contains(prefix, tok) {
			return true
		}
	}
	for _, tok := range []string{
		"fällig", "faellig", "zahlbar bis", "zahlung bis", "gültig bis",
		"gueltig bis", "bis ", "due ", "due:", "due date", "payable",
		"payment due", "expires", "expiry",
	} {
		if strings.Contains(prefix, tok) {
			return true
		}
	}
	return false
}

// findDateLabel finds Datum or Date as a word on a line and returns its byte
// range. A phrase such as "Date of birth" is not a date label.
func findDateLabel(line string) (int, int, bool) {
	l := strings.ToLower(line)
	for _, loc := range reDateLabel.FindAllStringIndex(l, -1) {
		rest := strings.TrimLeft(l[loc[1]:], " \t:.-")
		if strings.HasPrefix(rest, "of birth") || strings.HasPrefix(rest, "de naissance") ||
			strings.HasPrefix(rest, "birth") {
			continue
		}
		return loc[0], loc[1], true
	}
	return 0, 0, false
}

// findSender picks the first sender line near the top of the page and cuts
// off the address after it.
func findSender(lines []string) string {
	top := len(lines) / 3
	if top < 5 {
		top = 5
	}
	if top > len(lines) {
		top = len(lines)
	}
	for i := 0; i < top; i++ {
		raw := collapse(lines[i])
		if raw == "" || !isSenderLine(raw) {
			continue
		}
		if name := clean(cutSender(raw)); name != "" {
			return name
		}
	}
	return ""
}

// isSenderLine reports whether a line holds a company form or an authority
// name as a word.
func isSenderLine(s string) bool {
	for _, mark := range senderMarks {
		// A short form counts only in its own case, as "2 kg" on a receipt is
		// no company.
		if len(mark) <= 3 && !strings.Contains(s, mark) {
			continue
		}
		if wordIndex(s, mark) >= 0 {
			return true
		}
	}
	return false
}

// cutSender cuts a sender line before its address, at the first separator.
func cutSender(s string) string {
	cut := -1
	for _, sep := range []string{" · ", " | ", ",", " - ", " / "} {
		if i := strings.Index(s, sep); i >= 0 && (cut < 0 || i < cut) {
			cut = i
		}
	}
	if cut >= 0 {
		return s[:cut]
	}
	return s
}

// findSubject returns the line after Betreff or Subject, or else the most
// prominent line with a subject word.
func findSubject(lines []string) string {
	for i, line := range lines {
		rest, ok := subjectLabel(line)
		if !ok {
			continue
		}
		if rest != "" {
			return rest
		}
		for j := i + 1; j < len(lines); j++ {
			if next := clean(lines[j]); next != "" {
				return next
			}
		}
		return ""
	}
	bestRank := 4
	best := ""
	for _, line := range lines {
		c := clean(line)
		if c == "" {
			continue
		}
		for _, kw := range subjectKeywords {
			if rank, ok := keywordRank(c, kw); ok && rank < bestRank {
				bestRank = rank
				best = c
			}
		}
	}
	return best
}

// subjectLabel reports whether a line starts with Betreff or Subject and
// returns the cleaned text after the label.
func subjectLabel(line string) (string, bool) {
	c := clean(line)
	if c == "" {
		return "", false
	}
	l := strings.ToLower(c)
	for _, lab := range []string{"betreff", "subject"} {
		if !strings.HasPrefix(l, lab) {
			continue
		}
		after := c[len(lab):]
		if after == "" {
			return "", true
		}
		r, _ := utf8.DecodeRuneInString(after)
		if isWordRune(r) {
			continue
		}
		rest := strings.TrimLeftFunc(after, func(r rune) bool {
			return unicode.IsSpace(r) || strings.ContainsRune(":;-–—.", r)
		})
		return clean(rest), true
	}
	return "", false
}

// keywordRank scores how prominent a subject word is in a line: an exact
// line is best, a line starting with the word next, a line with it later
// last.
func keywordRank(line, kw string) (int, bool) {
	idx := wordIndex(line, kw)
	if idx < 0 {
		return compoundRank(line, kw)
	}
	if idx == 0 {
		trimmed := strings.TrimRight(strings.ToLower(line), ".!?")
		if trimmed == strings.ToLower(kw) {
			return 0, true
		}
		return 1, true
	}
	return 2, true
}

// compoundRank scores a line for a German compound that ends in kw, such as
// Stromrechnung or Steuerbescheid. It ranks as kw itself would in its place.
func compoundRank(line, kw string) (int, bool) {
	if unicode.IsUpper(rune(kw[0])) && len(kw) < 7 {
		return 0, false // too short to tell a compound from another word
	}
	for i, word := range strings.FieldsFunc(line, func(r rune) bool { return !isWordRune(r) }) {
		if strings.HasSuffix(strings.ToLower(word), strings.ToLower(kw)) {
			if i == 0 {
				return 1, true
			}
			return 2, true
		}
	}
	return 0, false
}

// wordIndex finds a word in s with a non-word rune on both sides and returns
// its byte offset, or -1.
func wordIndex(s, word string) int {
	ls := strings.ToLower(s)
	lw := strings.ToLower(word)
	if lw == "" {
		return -1
	}
	for off := 0; off <= len(ls)-len(lw); {
		i := strings.Index(ls[off:], lw)
		if i < 0 {
			return -1
		}
		i += off
		end := i + len(lw)
		beforeOK := i == 0
		if !beforeOK {
			r, _ := utf8.DecodeLastRuneInString(ls[:i])
			beforeOK = !isWordRune(r)
		}
		afterOK := end == len(ls)
		if !afterOK {
			r, _ := utf8.DecodeRuneInString(ls[end:])
			afterOK = !isWordRune(r)
		}
		if beforeOK && afterOK {
			return i
		}
		off = i + 1
	}
	return -1
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// collapse turns control characters, format characters and runs of white
// space into single spaces and trims the ends. A slash stays so a sender
// separator can still be found before clean removes it.
func collapse(s string) string {
	var b strings.Builder
	pending := false
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) ||
			r == '\u2028' || r == '\u2029' {
			if b.Len() > 0 {
				pending = true
			}
			continue
		}
		if pending {
			b.WriteRune(' ')
			pending = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

// clean prepares a piece of a title: it replaces control characters, line
// breaks and slashes with spaces, collapses white space and trims stray
// signs from the ends.
func clean(s string) string {
	var b strings.Builder
	pending := false
	for _, r := range s {
		if r == '/' || r == '\\' || unicode.IsControl(r) || unicode.IsSpace(r) ||
			unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			if b.Len() > 0 {
				pending = true
			}
			continue
		}
		if pending {
			b.WriteRune(' ')
			pending = false
		}
		b.WriteRune(r)
	}
	return strings.TrimFunc(b.String(), isStrayEdge)
}

func isStrayEdge(r rune) bool {
	switch r {
	case ' ', ',', ';', ':', '|', '~', '*', '_', '=', '+', '<', '>',
		'•', '·', '^', '`', '-', '–', '—', '"':
		return true
	}
	return false
}

// clip cuts a title to at most n characters without splitting a character.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n]))
}
