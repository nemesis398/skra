// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"regexp"
	"strconv"
	"strings"
)

// paperNames are the readable names of the paper keywords people meet most.
var paperNames = map[string]string{
	"iso_a4_210x297mm":   "A4",
	"na_letter_8.5x11in": "Letter",
	"iso_a5_148x210mm":   "A5",
	"na_index-4x6_4x6in": "10 × 15 cm",
	"iso_a6_105x148mm":   "A6",
}

var sidesNames = map[string]string{
	"one-sided":            "1-sided",
	"two-sided-long-edge":  "2-sided, long edge",
	"two-sided-short-edge": "2-sided, short edge",
}

// colorNames turns the IPP word into the one the pages use.
var colorNames = map[string]string{"monochrome": "gray"}

// qualityNames name the IPP print-quality enums, and the words a preset keeps.
var qualityNames = map[string]string{
	"3": "draft", "4": "normal", "5": "high",
	"draft": "draft", "normal": "normal", "high": "high",
}

// words is the readable name of a print option's value, for the print row and
// the Settings tab alike. key is "paper" (a media keyword), "sides",
// "color" or "quality" (an IPP enum or the word a preset keeps). A paper that is
// named by nothing but its size reads as that size. Any other value it has no
// name for, and any other key, comes back as it is.
func words(key, value string) string {
	var table map[string]string
	switch key {
	case "paper":
		table = paperNames
	case "sides":
		table = sidesNames
	case "quality":
		table = qualityNames
	case "color":
		table = colorNames
	}
	if w, ok := table[value]; ok {
		return w
	}
	if key == "paper" {
		return sizeWords(value)
	}
	return value
}

var paperDims = regexp.MustCompile(`^([\d.]+)x([\d.]+)(mm|in)$`)

// sizeWords is the size in words of a paper that CUPS names by its size,
// custom_99x210mm_99x210mm, or by skrá's name for it in the PPD,
// om_skra-99x-210.borderless_99x210mm. Any other keyword comes back as it is.
// The name a person gave such a paper is not in the keyword; printQueueOptions
// knows it from the PPD.
func sizeWords(media string) string {
	_, rest, _ := strings.Cut(media, "_")
	name, dims, _ := strings.Cut(rest, "_")
	d := paperDims.FindStringSubmatch(dims)
	if d == nil || name != dims && !strings.HasPrefix(name, "skra-") {
		return media
	}
	text := d[1] + " × " + d[2] + " " + d[3]
	if strings.HasSuffix(name, ".borderless") {
		text += ", borderless"
	}
	return text
}

// qualityKey is the key of an IPP quality enum in the words of an optPrinter.
func qualityKey(q int) string { return strconv.Itoa(q) }
