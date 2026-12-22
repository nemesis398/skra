// SPDX-License-Identifier: AGPL-3.0-or-later

package cups

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nemesis398/skra/internal/ipp"
)

// JobOptions are the print options skra offers. A zero field is not sent, so
// the queue's own default applies. Tray, Type and PageSize are PPD option
// values sent under the option keywords CUPS reads as lp -o does; PageSize
// replaces Media, so no media keyword is sent with it. Ranges are inclusive
// page ranges, NumberUp is the pages per sheet, and Scaling is the IPP
// print-scaling keyword. Hold asks CUPS to keep the job held until somebody
// releases it.
type JobOptions struct {
	Sides, Color, Media  string
	Tray, Type, PageSize string
	Ranges               [][2]int
	Copies, Quality      int
	NumberUp             int
	Scaling              string
	Hold                 bool
}

// testPageFormat and testPageBanner are CUPS's own test page: a banner file
// that the filters fill in with the printer's details.
const (
	testPageFormat = "application/vnd.cups-pdf-banner"
	testPageBanner = "#PDF-BANNER\nTemplate default-testpage.pdf\nShow printer-name printer-info printer-location " +
		"printer-make-and-model printer-driver-name printer-driver-version paper-size imageable-area job-id options " +
		"time-at-creation time-at-processing\n\n"
)

// maxJobName is the longest IPP name value CUPS accepts, in bytes.
const maxJobName = 255

func jobURI(id int) string { return "ipp://localhost/jobs/" + strconv.Itoa(id) }

// Hold keeps a waiting job from printing until it is released.
func (c *Client) Hold(ctx context.Context, id int) error {
	return c.jobOp(ctx, ipp.OpHoldJob, id, ipp.Keyword("job-hold-until", "indefinite"))
}

// Release lets a held job print.
func (c *Client) Release(ctx context.Context, id int) error {
	return c.jobOp(ctx, ipp.OpReleaseJob, id)
}

// Cancel cancels a job. CUPS keeps it in its history as canceled.
func (c *Client) Cancel(ctx context.Context, id int) error {
	return c.jobOp(ctx, ipp.OpCancelJob, id)
}

// Restart prints a finished job again from the files CUPS kept.
func (c *Client) Restart(ctx context.Context, id int) error {
	return c.jobOp(ctx, ipp.OpRestartJob, id)
}

// jobOp sends a job operation whose target is the job alone; extra goes into
// the operation group.
func (c *Client) jobOp(ctx context.Context, op uint16, id int, extra ...ipp.Attr) error {
	_, err := c.Do(ctx, "/jobs/", ipp.NewRequest(op).Op(ipp.URI("job-uri", jobURI(id))).Op(extra...), nil)
	return err
}

// Move sends a job to another queue.
func (c *Client) Move(ctx context.Context, id int, to string) error {
	if to == "" {
		return errors.New("no queue to move the job to")
	}
	_, err := c.Do(ctx, "/jobs/", ipp.NewRequest(ipp.OpCUPSMoveJob).
		Op(ipp.URI("job-uri", jobURI(id))).
		Job(ipp.URI("job-printer-uri", PrinterURI(to))), nil)
	return err
}

// Print sends doc to the queue as a new job and returns its id. format is the
// document's MIME type. The document is streamed, never held whole. When doc
// fails midway the job is not created.
func (c *Client) Print(ctx context.Context, printer, name, format string, o JobOptions, doc io.Reader) (int, error) {
	if printer == "" {
		return 0, errors.New("no printer to print on")
	}
	req := ipp.NewRequest(ipp.OpPrintJob).Op(
		ipp.URI("printer-uri", PrinterURI(printer)),
		ipp.Name("job-name", clipName(name)),
		ipp.Mime("document-format", format))
	if o.Copies != 0 {
		req.Job(ipp.Int("copies", o.Copies))
	}
	if o.Sides != "" {
		req.Job(ipp.Keyword("sides", o.Sides))
	}
	if o.Color != "" {
		req.Job(ipp.Keyword("print-color-mode", o.Color))
	}
	if o.Media != "" && o.PageSize == "" {
		req.Job(ipp.Keyword("media", o.Media))
	}
	if o.Tray != "" {
		req.Job(ipp.Name("InputSlot", o.Tray))
	}
	if o.Type != "" {
		req.Job(ipp.Name("MediaType", o.Type))
	}
	if o.PageSize != "" {
		req.Job(ipp.Name("PageSize", o.PageSize))
	}
	if len(o.Ranges) > 0 {
		rs := make([]ipp.Range, len(o.Ranges))
		for i, r := range o.Ranges {
			rs[i] = ipp.Range{Lower: r[0], Upper: r[1]}
		}
		// With several pages on a sheet, page-ranges counts the finished sides:
		// "1-3" of four per sheet would print twelve pages. input-page-ranges
		// counts the pages of the document.
		name := "page-ranges"
		if o.NumberUp > 1 {
			name = "input-page-ranges"
		}
		req.Job(ipp.RangeOfInteger(name, rs...))
	}
	if o.NumberUp != 0 {
		req.Job(ipp.Int("number-up", o.NumberUp))
	}
	if o.Scaling != "" {
		req.Job(ipp.Keyword("print-scaling", o.Scaling))
	}
	if o.Quality != 0 {
		req.Job(ipp.Enum("print-quality", o.Quality))
	}
	if o.Hold {
		req.Job(ipp.Keyword("job-hold-until", "indefinite"))
	}
	res, err := c.Do(ctx, "/printers/"+url.PathEscape(printer), req, doc)
	if err != nil {
		return 0, err
	}
	for _, g := range res.Of(ipp.GroupJob) {
		if id, ok := g.Int("job-id"); ok {
			return id, nil
		}
	}
	return 0, fmt.Errorf("CUPS accepted the job but sent no job id")
}

// PrintTestPage prints CUPS's own test page on the queue.
func (c *Client) PrintTestPage(ctx context.Context, printer string, hold bool) (int, error) {
	return c.Print(ctx, printer, "Test Page", testPageFormat, JobOptions{Hold: hold}, strings.NewReader(testPageBanner))
}

// clipName makes name valid UTF-8, with U+FFFD for each run of bytes that is
// not, and cuts it to what an IPP name value can hold, on a rune boundary.
func clipName(name string) string {
	name = strings.ToValidUTF8(name, "\uFFFD")
	if len(name) <= maxJobName {
		return name
	}
	n := maxJobName
	for !utf8.RuneStart(name[n]) { // name is valid, so at most three steps
		n--
	}
	return name[:n]
}
