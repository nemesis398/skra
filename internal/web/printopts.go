// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nemesis398/skra/internal/cups"
)

// The sentences a refused print option gives the person.
const (
	pagesText           = "Write the pages like 1-3, 5."
	trayText            = "That tray is not one this printer offers."
	typeText            = "That paper type is not one this printer offers."
	borderlessText      = "This printer cannot print borderless on that paper."
	borderlessSidesText = "The printer cannot print borderless on both sides."
	perSheetText        = "Pages per sheet are 1, 2, 4, 6, 9 or 16."
	scalingText         = "Pick fit to page or actual size."
)

// maxPageRange is the upper bound IPP gives a page range that runs to the end
// of the document.
const maxPageRange = 2147483647

// maxPageRanges is the most page ranges a job may name.
const maxPageRanges = 100

// perSheet are the numbers of pages that CUPS puts on one sheet.
var perSheet = []int{1, 2, 4, 6, 9, 16}

// ParseRanges reads a list of pages such as "1-3, 5". Spaces are allowed, "5-"
// means from page 5 to the end, and the result is sorted and free of overlaps,
// as IPP requires. Empty text gives no ranges.
func ParseRanges(text string) ([][2]int, error) {
	bad := errors.New(pagesText)
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	parts := strings.Split(text, ",")
	if len(parts) > maxPageRanges {
		return nil, bad
	}
	ranges := make([][2]int, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, bad
		}
		loText, hiText, dash := strings.Cut(part, "-")
		lo, ok := rangePageNumber(loText)
		if !ok || lo < 1 {
			return nil, bad
		}
		hi := lo
		if dash {
			hiText = strings.TrimSpace(hiText)
			if hiText == "" {
				hi = maxPageRange
			} else if hi, ok = rangePageNumber(hiText); !ok || hi < lo {
				return nil, bad
			}
		}
		ranges = append(ranges, [2]int{lo, hi})
	}
	slices.SortFunc(ranges, func(a, b [2]int) int {
		return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]))
	})
	out := make([][2]int, 0, len(ranges))
	for _, r := range ranges {
		if n := len(out); n > 0 && r[0] <= out[n-1][1] {
			if r[1] > out[n-1][1] {
				out[n-1][1] = r[1]
			}
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// rangePageNumber reads one page bound, from 1 to maxPageRange.
func rangePageNumber(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n > maxPageRange {
		return 0, false
	}
	return int(n), true
}

// printJobOptions reads and checks every print field of a form against the
// queue and its PPD. It gives the job options to send, or the sentence for
// the person when a value is refused.
func printJobOptions(f url.Values, p cups.Printer, qo cups.QueueOptions) (cups.JobOptions, string) {
	var o cups.JobOptions
	if v := f.Get("sides"); v != "" {
		if !optionValue.MatchString(v) {
			return o, "That print option is not valid."
		}
		if len(p.SidesSupported) > 0 && !slices.Contains(p.SidesSupported, v) {
			return o, "Pick a sides option the printer offers."
		}
		o.Sides = v
	}
	if v := f.Get("color"); v != "" {
		if !optionValue.MatchString(v) {
			return o, "That print option is not valid."
		}
		if len(p.ColorSupported) > 0 && !slices.Contains(p.ColorSupported, v) {
			return o, "Pick color or gray."
		}
		o.Color = v
	}
	if v := f.Get("copies"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < minCopies || n > maxCopies {
			return o, copiesText
		}
		o.Copies = n
	}
	if v := f.Get("quality"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || !slices.Contains(p.QualitySupported, n) {
			return o, qualityText
		}
		o.Quality = n
	}
	if v := f.Get("paper"); v != "" {
		if !paperKeyword.MatchString(v) || !slices.Contains(p.MediaSupported, v) {
			return o, paperText
		}
		o.Media = v
	}
	if v := f.Get("tray"); v != "" {
		if !hasChoice(qo.Trays, v) {
			return o, trayText
		}
		o.Tray = v
	}
	if v := f.Get("type"); v != "" {
		if !hasChoice(qo.Types, v) {
			return o, typeText
		}
		o.Type = v
	}
	if v := f.Get("pages"); v != "" {
		ranges, err := ParseRanges(v)
		if err != nil {
			return o, pagesText
		}
		o.Ranges = ranges
	}
	if v := f.Get("per_sheet"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || !slices.Contains(perSheet, n) {
			return o, perSheetText
		}
		if n > 1 {
			o.NumberUp = n
		}
	}
	switch v := f.Get("scaling"); v {
	case "", "fit":
	case "actual":
		o.Scaling = "none"
	default:
		return o, scalingText
	}
	borderless := false
	switch v := f.Get("borderless"); v {
	case "", "false", "no":
	case "true", "yes":
		borderless = true
	default:
		return o, "Pick borderless yes or no."
	}
	if borderless && strings.HasPrefix(o.Sides, "two-sided") {
		return o, borderlessSidesText
	}
	if borderless {
		paper := o.Media
		if paper == "" {
			paper = p.MediaDefault
		}
		size := qo.BorderlessFor(paper)
		if size == "" {
			return o, borderlessText
		}
		o.PageSize = size
	}
	o.Hold, _ = strconv.ParseBool(f.Get("hold"))
	return o, ""
}

// hasChoice reports whether the queue offers a choice with that value.
func hasChoice(cs []cups.Choice, value string) bool {
	return slices.ContainsFunc(cs, func(c cups.Choice) bool { return c.Value == value })
}

// queueOptionsTTL is how long the server keeps a queue's PPD options before
// it asks CUPS again.
const queueOptionsTTL = 10 * time.Minute

// queueOptionsRetry is how long it waits after CUPS did not answer.
const queueOptionsRetry = 15 * time.Second

// queueOptionsWait bounds the read of a PPD during a page load or a print.
// The answer is kept, so only the first request for a queue waits.
const queueOptionsWait = time.Second

// queueOptionsEntry is what CUPS last answered for a queue, and until when it
// is good.
type queueOptionsEntry struct {
	opt   cups.QueueOptions
	until time.Time
}

// queueOptions gives the choices of a queue's PPD, from the cache while it is
// fresh. When CUPS does not answer, the choices are empty and there is no
// error: the page offers only what the queue itself lists.
func (s *Server) queueOptions(ctx context.Context, name string) cups.QueueOptions {
	now := s.now()
	s.optsMu.Lock()
	entry, ok := s.opts[name]
	s.optsMu.Unlock()
	if ok && now.Before(entry.until) {
		return entry.opt
	}
	keep := queueOptionsTTL
	ctx, cancel := context.WithTimeout(ctx, queueOptionsWait)
	defer cancel()
	qo, err := s.deps.CUPS.Options(ctx, name)
	if err != nil {
		keep = queueOptionsRetry
	}
	s.optsMu.Lock()
	s.opts[name] = queueOptionsEntry{opt: qo, until: s.now().Add(keep)}
	s.optsMu.Unlock()
	return qo
}

// invalidateQueueOptions forgets what was read for a queue, so its next use
// asks CUPS again after the queue changed.
func (s *Server) invalidateQueueOptions(name string) {
	s.optsMu.Lock()
	delete(s.opts, name)
	s.optsMu.Unlock()
}
