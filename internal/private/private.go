// SPDX-License-Identifier: AGPL-3.0-or-later

// Package private finds numbers on a page that a person may want to black out
// before saving or sending it: an IBAN, a German tax ID or a health insurance
// number. Only numbers whose check digits match are offered.
package private

import "unicode"

// Match is a number found in a list of words. Kind is "IBAN", "tax ID" or
// "health insurance number". Words holds the indexes into the list, in order,
// of the words the number touches.
type Match struct {
	Kind  string
	Words []int
}

// Find looks through the words for an IBAN, a German tax ID and a health
// insurance number whose check digits match. A number may be spread over
// several words and hold spaces. An empty word or a newline ends a line, and
// a number never crosses one. The result is in page order, and the text of a
// number is not part of it.
func Find(words []string) []Match {
	var matches []Match
	for _, line := range lines(words) {
		matches = append(matches, findLine(line)...)
	}
	return matches
}

// cell is one character of a line and the word it came from, -1 for a space
// between words.
type cell struct {
	r    rune
	word int
}

// lines joins the words into the lines they lie on. Spaces separate the words
// and stay out of a match; a newline or an empty word starts a new line.
func lines(words []string) [][]cell {
	var all [][]cell
	var cur []cell
	flush := func() {
		if len(cur) > 0 {
			all = append(all, cur)
			cur = nil
		}
	}
	addSpace := func() {
		if len(cur) > 0 && cur[len(cur)-1].r != ' ' {
			cur = append(cur, cell{' ', -1})
		}
	}
	for i, w := range words {
		if w == "" {
			flush()
			continue
		}
		started := false
		for _, r := range w {
			switch {
			case r == '\n' || r == '\r':
				flush()
				started = false
			case unicode.IsSpace(r):
				addSpace()
			default:
				if !started {
					addSpace()
					started = true
				}
				cur = append(cur, cell{r, i})
			}
		}
	}
	flush()
	return all
}

// findLine scans one line from left to right and returns the matches in order.
func findLine(line []cell) []Match {
	var out []Match
	for i := 0; i < len(line); {
		r := line[i].r
		if r == ' ' || (i > 0 && isAlnum(line[i-1].r)) {
			i++
			continue
		}
		var (
			m   Match
			end int
			ok  bool
		)
		switch {
		case isLetter(r):
			if m, end, ok = matchIBAN(line, i); !ok {
				m, end, ok = matchHealth(line, i)
			}
		case isDigit(r):
			m, end, ok = matchTaxID(line, i)
		}
		if !ok {
			i++
			continue
		}
		out = append(out, m)
		i = end
	}
	return out
}

// take reads one character of a number, skipping a space before it. Numbers
// printed in groups may have a space between any two of their characters.
func take(line []cell, pos int, ok func(rune) bool) (int, bool) {
	for pos < len(line) && line[pos].r == ' ' {
		pos++
	}
	if pos >= len(line) || !ok(line[pos].r) {
		return 0, false
	}
	return pos + 1, true
}

// endsToken says that a number ending at pos is not part of a longer word or
// number.
func endsToken(line []cell, pos int) bool {
	return pos >= len(line) || !isAlnum(line[pos].r)
}

// wordsIn lists the words that hold the characters from start to end.
func wordsIn(line []cell, start, end int) []int {
	var ws []int
	for i := start; i < end; i++ {
		w := line[i].word
		if w < 0 || (len(ws) > 0 && ws[len(ws)-1] == w) {
			continue
		}
		ws = append(ws, w)
	}
	return ws
}

func matchIBAN(line []cell, start int) (Match, int, bool) {
	pos := start
	chars := make([]rune, 0, 34)
	for range 2 {
		next, ok := take(line, pos, isLetter)
		if !ok {
			return Match{}, 0, false
		}
		chars = append(chars, unicode.ToUpper(line[next-1].r))
		pos = next
	}
	for range 2 {
		next, ok := take(line, pos, isDigit)
		if !ok {
			return Match{}, 0, false
		}
		chars = append(chars, line[next-1].r)
		pos = next
	}
	country := string(chars[:2])
	n, ok := ibanLength[country]
	if !ok {
		return Match{}, 0, false
	}
	for len(chars) < n {
		next, ok := take(line, pos, isAlnum)
		if !ok {
			return Match{}, 0, false
		}
		r := line[next-1].r
		if isLetter(r) {
			r = unicode.ToUpper(r)
		}
		chars = append(chars, r)
		pos = next
	}
	if !endsToken(line, pos) || !validIBAN(string(chars)) {
		return Match{}, 0, false
	}
	return Match{Kind: "IBAN", Words: wordsIn(line, start, pos)}, pos, true
}

func matchTaxID(line []cell, start int) (Match, int, bool) {
	pos := start
	digits := make([]byte, 0, 11)
	for range 11 {
		next, ok := take(line, pos, isDigit)
		if !ok {
			return Match{}, 0, false
		}
		digits = append(digits, byte(line[next-1].r))
		pos = next
	}
	if !endsToken(line, pos) || !validTaxID(string(digits)) {
		return Match{}, 0, false
	}
	return Match{Kind: "tax ID", Words: wordsIn(line, start, pos)}, pos, true
}

func matchHealth(line []cell, start int) (Match, int, bool) {
	pos := start
	next, ok := take(line, pos, isLetter)
	if !ok {
		return Match{}, 0, false
	}
	number := make([]byte, 0, 10)
	number = append(number, byte(unicode.ToUpper(line[next-1].r)))
	pos = next
	for range 9 {
		next, ok := take(line, pos, isDigit)
		if !ok {
			return Match{}, 0, false
		}
		number = append(number, byte(line[next-1].r))
		pos = next
	}
	if !endsToken(line, pos) || !validHealth(string(number)) {
		return Match{}, 0, false
	}
	return Match{Kind: "health insurance number", Words: wordsIn(line, start, pos)}, pos, true
}

// validIBAN checks the country length and the mod 97 check of an IBAN.
func validIBAN(s string) bool {
	if len(s) < 15 || len(s) > 34 {
		return false
	}
	n, ok := ibanLength[s[:2]]
	if !ok || len(s) != n {
		return false
	}
	for i, r := range s {
		if i < 4 && i >= 2 && !isDigit(r) {
			return false
		}
		if !isAlnum(r) {
			return false
		}
	}
	rem := 0
	for _, r := range s[4:] + s[:4] {
		v := r - '0'
		if r >= 'A' {
			v = r - 'A' + 10
		}
		if v >= 10 {
			rem = (rem*100 + int(v)) % 97
		} else {
			rem = (rem*10 + int(v)) % 97
		}
	}
	return rem == 1
}

// validTaxID checks a German tax ID with ISO 7064 mod 11,10. Its first digit
// is not zero, and among the first ten exactly one digit appears more than
// once: twice or, since 2016, three times, but not three times in a row.
func validTaxID(s string) bool {
	if len(s) != 11 || s[0] == '0' {
		return false
	}
	var count [10]int
	for i := range 11 {
		if !isDigit(rune(s[i])) {
			return false
		}
		if i < 10 {
			count[s[i]-'0']++
		}
		if i >= 2 && i < 10 && s[i] == s[i-1] && s[i] == s[i-2] {
			return false
		}
	}
	repeated := 0
	for _, n := range count {
		if n > 3 {
			return false
		}
		if n > 1 {
			repeated++
		}
	}
	if repeated != 1 {
		return false
	}
	product := 10
	for i := range 10 {
		product = (product + int(s[i]-'0')) % 10
		if product == 0 {
			product = 10
		}
		product = (product * 2) % 11
	}
	check := (11 - product) % 10
	return int(s[10]-'0') == check
}

// validHealth checks a health insurance number: one letter and nine digits,
// the last digit being the check digit of § 290 SGB V. The letter counts as
// two digits, 01 for A to 26 for Z. These ten digits take the weights 1 and 2
// in turn, and the check digit is the last digit of the sum of the digits of
// all products.
func validHealth(s string) bool {
	if len(s) != 10 || s[0] < 'A' || s[0] > 'Z' {
		return false
	}
	for i := 1; i < 10; i++ {
		if !isDigit(rune(s[i])) {
			return false
		}
	}
	letter := int(s[0]-'A') + 1
	digits := []int{letter / 10, letter % 10}
	for i := 1; i < 9; i++ {
		digits = append(digits, int(s[i]-'0'))
	}
	sum := 0
	for i, d := range digits {
		p := d * (1 + i%2)
		sum += p/10 + p%10
	}
	return int(s[9]-'0') == sum%10
}

func isLetter(r rune) bool {
	return (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z')
}

func isDigit(r rune) bool {
	return r >= '0' && r <= '9'
}

func isAlnum(r rune) bool {
	return isLetter(r) || isDigit(r)
}

// ibanLength holds the lengths of the countries in the IBAN registry.
var ibanLength = map[string]int{
	"AD": 24, "AE": 23, "AL": 28, "AO": 25, "AT": 20, "AZ": 28,
	"BA": 20, "BE": 16, "BF": 28, "BG": 22, "BH": 22, "BI": 27, "BJ": 28,
	"BR": 29, "BY": 28,
	"CF": 27, "CG": 27, "CH": 21, "CI": 28, "CM": 27, "CR": 22, "CV": 25,
	"CY": 28, "CZ": 24,
	"DE": 22, "DJ": 27, "DK": 18, "DO": 28, "DZ": 26,
	"EE": 20, "EG": 29, "ES": 24,
	"FI": 18, "FK": 18, "FO": 18, "FR": 27,
	"GA": 27, "GB": 22, "GE": 22, "GI": 23, "GL": 18, "GQ": 27, "GR": 27,
	"GT": 28, "GW": 25,
	"HN": 28, "HR": 21, "HU": 28,
	"IE": 22, "IL": 23, "IQ": 23, "IR": 26, "IS": 26, "IT": 27,
	"JO": 30,
	"KM": 27, "KW": 30, "KZ": 20,
	"LA": 20, "LB": 28, "LC": 32, "LI": 21, "LT": 20, "LU": 20, "LV": 21,
	"LY": 25,
	"MA": 28, "MC": 27, "MD": 24, "ME": 22, "MG": 27, "MK": 19, "ML": 28,
	"MN": 20, "MR": 27, "MT": 31, "MU": 30, "MZ": 25,
	"NE": 28, "NI": 28, "NL": 18, "NO": 15,
	"OM": 23,
	"PK": 24, "PL": 28, "PS": 29, "PT": 25,
	"QA": 29,
	"RO": 24, "RS": 22, "RU": 33,
	"SA": 24, "SC": 31, "SD": 18, "SE": 24, "SI": 19, "SK": 24, "SM": 27,
	"SN": 28, "SO": 23, "ST": 25, "SV": 28,
	"TD": 27, "TG": 28, "TL": 23, "TN": 24, "TR": 26,
	"UA": 29,
	"VA": 22, "VG": 24,
	"XK": 20,
	"YE": 30,
}
