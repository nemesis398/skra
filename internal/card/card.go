// SPDX-License-Identifier: AGPL-3.0-or-later

// Package card prints cut cards in DIN long without a border on a printer that
// has no such size. The card runs through twice for each side, once from either
// end, on a borderless size that the printer does have. This package makes the
// two pictures of a side, so that nobody sees where they meet.
package card

import (
	"math"
	"strings"

	"github.com/nemesis398/skra/internal/ipp"
)

// The size of a cut card in mm, a little shorter than DIN long.
const (
	Length, Width = 208.5, 99.0
)

const (
	// DPI is the resolution of all pictures here, and what a page has to be
	// drawn at.
	DPI = 600
	dpi = DPI
	// bleed is how far the picture goes on beyond the card on every side, in mm.
	bleed = 2.0
)

// Profile is what was measured of a printer. The paper it is told is one of its
// own borderless sizes, close to the width of the card.
type Profile struct {
	model string // part of the name of the model
	// PageWidth and PageLength are the paper that the printer is told, in mm,
	// and PageName is its name.
	PageWidth, PageLength float64
	PageName              string
	// Tray and Type are where the card lies and the paper the printer is told.
	// Plain paper slips by up to 5 mm; photo paper is fed exactly.
	Tray, Type string
	// A borderless print comes out larger, by these factors across the feed and
	// along it. The first lead mm of it miss the card, and it sits left mm to
	// the left.
	across, along, lead, left float64
}

var profiles = []Profile{{
	model:     "MFC-J6975DW",
	PageWidth: 101.6, PageLength: 152.4, PageName: "na_index-4x6_4x6in",
	Tray: "by-pass-tray", Type: "photographic-glossy",
	across: 1.0488, along: 1.0508, lead: 3.35, left: 0.22,
}}

// For returns the measurements of a printer by the name of its model. ok is
// false for a printer that nobody has measured.
func For(makeModel string) (p Profile, ok bool) {
	for _, p := range profiles {
		if strings.Contains(strings.ToUpper(makeModel), p.model) {
			return p, true
		}
	}
	return Profile{}, false
}

// Attrs is how the printer has to be told to print a pass.
func (p Profile) Attrs() []ipp.Attr {
	hundredths := func(mm float64) int { return int(math.Round(mm * 100)) }
	return []ipp.Attr{
		ipp.Enum("print-quality", 5), // high
		ipp.Collection("media-col",
			ipp.Collection("media-size",
				ipp.Int("x-dimension", hundredths(p.PageWidth)), ipp.Int("y-dimension", hundredths(p.PageLength))),
			ipp.Int("media-top-margin", 0), ipp.Int("media-bottom-margin", 0),
			ipp.Int("media-left-margin", 0), ipp.Int("media-right-margin", 0),
			ipp.Keyword("media-source", p.Tray), ipp.Keyword("media-type", p.Type)),
	}
}

// Fits reports whether a page of a PDF, in points, is a card in DIN long lying
// on its side.
func Fits(wPt, hPt float64) bool {
	const mm = 25.4 / 72
	return math.Abs(wPt*mm-210) <= 2 && math.Abs(hPt*mm-99) <= 1.5
}

func px(mm float64) int { return int(math.Round(mm * dpi / 25.4)) }

// The canvas is a side of the card with its bleed, lying on its side, and x of it
// counts from the left edge of the bleed.
var (
	canvasW, canvasH = px(Length + 2*bleed), px(Width + 2*bleed)
	// Both passes reach the part between sharedFrom and sharedTo.
	sharedFrom, sharedTo = px(54 + bleed), px(152 + bleed)
)
