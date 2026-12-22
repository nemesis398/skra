// SPDX-License-Identifier: AGPL-3.0-or-later

package printer

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/ipp"
)

// Job is what a printer says about a job of its own and about itself. State is the
// IPP job-state, as in cups.Job.
type Job struct {
	State   int
	Reasons []string // what the printer waits for, such as media-needed-error
}

// Direct sends jobs to printers without a queue in between, for what CUPS has no
// way to say. Resolver is for dnssd addresses, as in Query.
type Direct struct{ Resolver Resolver }

// ErrUnsure says that the printer may have the job although it did not say so: the
// document was on its way when the connection broke off.
var ErrUnsure = errors.New("the printer may have taken the job")

// Send prints doc on the printer at deviceURI and returns the number that the
// printer gives the job. The printer must take attrs as they
// are or refuse the job. An error that is not ErrUnsure means that nothing prints.
func (d Direct) Send(ctx context.Context, deviceURI, user, name, format string, attrs []ipp.Attr, doc []byte) (int, error) {
	uri, err := address(ctx, deviceURI, d.Resolver)
	if err != nil {
		return 0, err
	}
	res, err := post(ctx, uri, func(printerURI string) *ipp.Request {
		return ipp.NewRequest(ipp.OpPrintJob).
			Op(ipp.URI("printer-uri", printerURI), ipp.Name("requesting-user-name", user), ipp.Name("job-name", cups.ClipName(name)),
				ipp.Bool("ipp-attribute-fidelity", true), ipp.Mime("document-format", format)).
			Job(attrs...)
	}, doc)
	if err != nil {
		var refused *ipp.StatusError
		var op *net.OpError
		if errors.As(err, &refused) || errors.Is(err, ErrOwnQueue) || errors.As(err, &op) && op.Op == "dial" {
			return 0, err
		}
		return 0, fmt.Errorf("%w: %w", ErrUnsure, err)
	}
	for _, g := range res.Of(ipp.GroupJob) {
		if id, ok := g.Int("job-id"); ok {
			return id, nil
		}
	}
	return 0, fmt.Errorf("%w: it gave the job no number", ErrUnsure)
}

// Cancel takes a job that Send started back from the printer at deviceURI.
func (d Direct) Cancel(ctx context.Context, deviceURI, user string, id int) error {
	uri, err := address(ctx, deviceURI, d.Resolver)
	if err != nil {
		return err
	}
	_, err = post(ctx, uri, func(printerURI string) *ipp.Request {
		return ipp.NewRequest(ipp.OpCancelJob).
			Op(ipp.URI("printer-uri", printerURI), ipp.Int("job-id", id), ipp.Name("requesting-user-name", user))
	}, nil)
	return err
}

// ErrNoState says that the printer answered about a job, but not how it stands.
var ErrNoState = errors.New("the printer does not say how the job stands")

// JobState asks the printer at deviceURI about a job that Send started there.
func (d Direct) JobState(ctx context.Context, deviceURI, user string, id int) (Job, error) {
	uri, err := address(ctx, deviceURI, d.Resolver)
	if err != nil {
		return Job{}, err
	}
	res, err := post(ctx, uri, func(printerURI string) *ipp.Request {
		return ipp.NewRequest(ipp.OpGetJobAttributes).
			Op(ipp.URI("printer-uri", printerURI), ipp.Int("job-id", id), ipp.Name("requesting-user-name", user),
				ipp.Keyword("requested-attributes", "job-state"))
	}, nil)
	if err != nil {
		return Job{}, err
	}
	var j Job
	for _, g := range res.Of(ipp.GroupJob) {
		if v, ok := g.Int("job-state"); ok {
			j.State = v
		}
	}
	if j.State == 0 {
		return Job{}, ErrNoState
	}
	res, err = post(ctx, uri, func(printerURI string) *ipp.Request {
		return ipp.NewRequest(ipp.OpGetPrinterAttributes).
			Op(ipp.URI("printer-uri", printerURI), ipp.Keyword("requested-attributes", "printer-state-reasons"))
	}, nil)
	if err != nil {
		return j, nil // the job is what was asked about
	}
	for _, g := range res.Of(ipp.GroupPrinter) {
		for _, reason := range g.Strings("printer-state-reasons") {
			if reason != "none" {
				j.Reasons = append(j.Reasons, reason)
			}
		}
	}
	return j, nil
}
