// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// maxWords is how many words of one page go into the text of a PDF.
const maxWords = 20000

// Word is one word of text on a page, in fractions of the page as shown,
// measured from the top-left corner.
type Word struct {
	Text       string
	X, Y, W, H float64
}

// winAnsiHigh maps the characters Windows-1252 places in 0x80 to 0x9F and
// the ligatures Tesseract may give to the bytes of WinAnsi.
var winAnsiHigh = map[rune]byte{
	'\u20AC': 0x80, // euro
	'\u201A': 0x82, // single low quotation mark
	'\u0192': 0x83, // florin
	'\u201E': 0x84, // double low quotation mark
	'\u2026': 0x85, // ellipsis
	'\u2020': 0x86, // dagger
	'\u2021': 0x87, // double dagger
	'\u02C6': 0x88, // circumflex
	'\u2030': 0x89, // per mille
	'\u0160': 0x8A, // S caron
	'\u2039': 0x8B, // single left angle quotation
	'\u0152': 0x8C, // OE
	'\u017D': 0x8E, // Z caron
	'\u2018': 0x91, // left single quotation mark
	'\u2019': 0x92, // right single quotation mark
	'\u201C': 0x93, // left double quotation mark
	'\u201D': 0x94, // right double quotation mark
	'\u2022': 0x95, // bullet
	'\u2013': 0x96, // en dash
	'\u2014': 0x97, // em dash
	'\u02DC': 0x98, // small tilde
	'\u2122': 0x99, // trade mark
	'\u0161': 0x9A, // s caron
	'\u203A': 0x9B, // single right angle quotation
	'\u0153': 0x9C, // oe
	'\u017E': 0x9E, // z caron
	'\u0178': 0x9F, // Y diaeresis
}

// ligatures turns the ligatures Tesseract reads into their letters.
var ligatures = map[rune]string{
	'\uFB00': "ff",
	'\uFB01': "fi",
	'\uFB02': "fl",
	'\uFB03': "ffi",
	'\uFB04': "ffl",
	'\uFB05': "st",
	'\uFB06': "st",
}

// encodeWinAnsi turns text into the bytes of WinAnsi, with ? for a character
// WinAnsi does not have.
func encodeWinAnsi(text string) []byte {
	var out []byte
	for _, r := range text {
		switch {
		case r < 0x20 || r == 0x7F: // no text
		case r < 0x7F:
			out = append(out, byte(r))
		case r >= 0xA0 && r <= 0xFF:
			out = append(out, byte(r))
		case r >= 0x80 && r <= 0x9F:
			out = append(out, '?') // undefined in Windows-1252
		default:
			if b, ok := winAnsiHigh[r]; ok {
				out = append(out, b)
			} else if s, ok := ligatures[r]; ok {
				out = append(out, s...)
			} else {
				out = append(out, '?')
			}
		}
	}
	return out
}

// helveticaWidths are the widths of Helvetica in WinAnsi, in thousandths of
// an em, for bytes 0x20 to 0xFF in order.
var helveticaWidths = [224]uint16{
	278, 278, 355, 556, 556, 889, 667, 191, 333, 333, 389, 584, 278, 333, 278, 278,
	556, 556, 556, 556, 556, 556, 556, 556, 556, 556, 278, 278, 584, 584, 584, 556,
	1015, 667, 667, 722, 722, 667, 611, 778, 722, 278, 500, 667, 556, 833, 722, 778,
	667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611, 278, 278, 278, 469, 556,
	333, 556, 556, 500, 556, 556, 278, 556, 556, 222, 222, 500, 222, 833, 556, 556,
	556, 556, 333, 500, 278, 556, 500, 722, 500, 500, 500, 334, 260, 334, 584, 350,
	556, 350, 222, 556, 333, 1000, 556, 556, 333, 1000, 667, 333, 1000, 350, 611, 350,
	350, 222, 221, 333, 333, 350, 556, 1000, 333, 1000, 500, 333, 944, 350, 500, 667,
	278, 278, 278, 278, 278, 278, 278, 278, 278, 278, 278, 278, 278, 278, 278, 278,
	278, 333, 333, 333, 333, 333, 333, 333, 333, 278, 333, 333, 278, 333, 333, 333,
	278, 333, 556, 556, 556, 556, 260, 556, 333, 737, 370, 556, 584, 333, 737, 333,
	606, 584, 351, 351, 333, 556, 537, 278, 333, 351, 365, 556, 869, 869, 869, 611,
	667, 667, 667, 667, 667, 667, 1000, 722, 667, 667, 667, 667, 278, 278, 278, 278,
	722, 722, 778, 778, 778, 778, 778, 584, 778, 722, 722, 722, 722, 666, 666, 611,
}

// textWidth is the width in points at size of b, which encodeWinAnsi made.
func textWidth(b []byte, size float64) float64 {
	n := 0
	for _, c := range b {
		n += int(helveticaWidths[c-0x20])
	}
	return float64(n) * size / 1000
}

// pdfString writes b, which encodeWinAnsi made, as the inside of a PDF string.
func pdfString(b []byte) string {
	return strings.NewReplacer(`\`, `\\`, "(", `\(`, ")", `\)`).Replace(string(b))
}

// pdfNum writes v with at most two decimals and never in exponent form.
func pdfNum(v float64) string {
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}

// onPage cuts the box of w to the page. It says false when nothing is left.
func (w Word) onPage() (Word, bool) {
	x0, y0 := max(0, w.X), max(0, w.Y)
	x1, y1 := min(1, w.X+w.W), min(1, w.Y+w.H)
	if !(x1 > x0 && y1 > y0) { // also when one of them is no number
		return Word{}, false
	}
	return Word{Text: w.Text, X: x0, Y: y0, W: x1 - x0, H: y1 - y0}, true
}

// sameLine reports whether a and b lie on one line of the page.
func sameLine(a, b Word) bool {
	overlap := min(a.Y+a.H, b.Y+b.H) - max(a.Y, b.Y)
	return overlap >= 0.5*min(a.H, b.H)
}

// textMatrix turns the coordinates of the page as it is shown into those of a
// content stream of wPt by hPt points, which the viewer turns by rotate.
func textMatrix(rotate int, wPt, hPt float64) string {
	switch rotate {
	case 90:
		return fmt.Sprintf("0 1 -1 0 %s 0", pdfNum(wPt))
	case 180:
		return fmt.Sprintf("-1 0 0 -1 %s %s", pdfNum(wPt), pdfNum(hPt))
	case 270:
		return fmt.Sprintf("0 -1 1 0 0 %s", pdfNum(hPt))
	}
	return "1 0 0 1 0 0"
}

// hiddenText returns the operators that write words as invisible text over a
// page of wPt by hPt points before its quarter turn, or "" when none is left.
// Each word is scaled to its box, so a mark in a viewer lies on the picture of
// the word. A space follows each word of a line, so that a search over two
// words finds them.
func hiddenText(words []Word, rotate int, wPt, hPt float64) string {
	shownW, shownH := wPt, hPt
	if rotate == 90 || rotate == 270 {
		shownW, shownH = hPt, wPt
	}
	var b strings.Builder
	written := 0
	for i, w := range words {
		w, ok := w.onPage()
		text := encodeWinAnsi(w.Text)
		size := w.H * shownH
		width := textWidth(text, size)
		if !ok || width <= 0 {
			continue
		}
		if written++; written > maxWords {
			break
		}
		space := ""
		if i+1 < len(words) && sameLine(words[i], words[i+1]) {
			space = " "
		}
		fmt.Fprintf(&b, "\nBT 3 Tr /F1 %s Tf %s Tz %s %s Td (%s%s) Tj ET",
			pdfNum(size), pdfNum(100*w.W*shownW/width), pdfNum(w.X*shownW), pdfNum((1-w.Y-w.H)*shownH), pdfString(text), space)
	}
	if b.Len() == 0 {
		return ""
	}
	return "\nq " + textMatrix(rotate, wPt, hPt) + " cm" + b.String() + "\nQ"
}
