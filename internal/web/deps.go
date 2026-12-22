// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"io"
	"time"

	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/escl"
	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/paperless"
	"github.com/nemesis398/skra/internal/printer"
	"github.com/nemesis398/skra/internal/scan"
	"github.com/nemesis398/skra/internal/store"
)

// CUPS lists the *cups.Client methods the web layer calls, so tests can
// stand in a fake. Later tasks add the methods their handlers need.
type CUPS interface {
	Printers(ctx context.Context) ([]cups.Printer, error)
	Default(ctx context.Context) (string, error)
	Jobs(ctx context.Context, which string, limit int) ([]cups.Job, error)

	Hold(ctx context.Context, id int) error
	Release(ctx context.Context, id int) error
	Cancel(ctx context.Context, id int) error
	Restart(ctx context.Context, id int) error
	Move(ctx context.Context, id int, to string) error
	Options(ctx context.Context, printer string) (cups.QueueOptions, error)
	PPD(ctx context.Context, printer string) ([]byte, error)
	SetPPD(ctx context.Context, printer string, ppd []byte) error
	Print(ctx context.Context, printer, name, format string, o cups.JobOptions, doc io.Reader) (int, error)
	PrintTestPage(ctx context.Context, printer string, hold bool) (int, error)

	Modify(ctx context.Context, name string, ch cups.Changes) error
	Delete(ctx context.Context, name string) error
	SetDefault(ctx context.Context, name string) error
	Accept(ctx context.Context, name string, on bool) error
	Pause(ctx context.Context, name string, on bool) error
	CancelAll(ctx context.Context, name string) error
	MoveAll(ctx context.Context, from, to string) error
	Command(ctx context.Context, printer, command string) (int, error)

	Devices(ctx context.Context, timeout time.Duration) ([]cups.Device, error)
	PPDs(ctx context.Context, deviceID, make string) ([]cups.PPD, error)
	Add(ctx context.Context, spec cups.AddSpec) error

	LogLevel(ctx context.Context) (string, error)
	SetLogLevel(ctx context.Context, level, password string) error
}

var _ CUPS = (*cups.Client)(nil)

// ScannerClient lists the *escl.Client methods the Scan tab calls, so tests
// can stand in the fake scanner or a client of their own.
type ScannerClient interface {
	Capabilities(ctx context.Context) (escl.Caps, error)
	Status(ctx context.Context) (escl.Status, error)
	Start(ctx context.Context, s escl.Settings) (job string, err error)
	NextPage(ctx context.Context, job string) (io.ReadCloser, error)
	Cancel(ctx context.Context, job string) error
}

var _ ScannerClient = (*escl.Client)(nil)

// Paperless lists the *paperless.Client methods the Scan tab calls, so tests
// can stand in the fake Paperless or a client of their own.
type Paperless interface {
	ByASN(ctx context.Context, asn int) (paperless.Document, bool, error)
	HighestASN(ctx context.Context, from, to int) (int, error)
	Account(ctx context.Context) (string, error)
	DocumentTypes(ctx context.Context) ([]paperless.Item, error)
	Correspondents(ctx context.Context) ([]paperless.Item, error)
	CreateCorrespondent(ctx context.Context, name string) (paperless.Item, error)
	Upload(ctx context.Context, u paperless.Upload, pdf io.Reader, size int64) (task string, err error)
	FindByFileName(ctx context.Context, name string) ([]paperless.Document, error)
	DocumentURL(id int) string
}

var _ Paperless = (*paperless.Client)(nil)

// Helpers lists the outside programs the Scan tab reads pages with, so a
// test can stand in a fake. Later tasks add the methods their pages need.
type Helpers interface {
	Codes(ctx context.Context, picture string) ([]helper.Code, error)
	Upright(ctx context.Context, picture string) (int, bool, error)
	Words(ctx context.Context, picture string, dpi int) ([]helper.Word, error)
}

var _ Helpers = helper.Set{}

// Deps are the collaborators the handlers use. Query asks one printer for its
// live status; it may be nil, and then no printer is ever queried. ReadLog
// returns the last n lines of the CUPS journal; it may be nil, and then
// cups.ReadLog runs journalctl. Tests set it so none of them does.
//
// Resolver resolves a dnssd address that is added or set in the settings, so
// that the name of a queue this machine's CUPS shares itself is refused. It
// may be nil, and then a dnssd address is taken without that check; the live
// status query still never connects there.
//
// Scanners lists the scanners the Scan tab offers, and reports whether a
// scanner was seen but did not answer in time; it may be nil, and then there
// are none. Scanner makes a client for the scanner at an eSCL root; it
// may be nil, and then escl.New does. Scans keeps the scans while they are
// open; it may be nil, and then nothing can be scanned. Paperless is where a
// scan may be sent; it is nil when the config names no Paperless, and then
// the Scan tab offers none.
type Deps struct {
	CUPS     CUPS
	Store    *store.Store
	Query    func(ctx context.Context, deviceURI string) printer.Live
	ReadLog  func(ctx context.Context, n int) ([]string, error)
	Resolver printer.Resolver

	Scanners func(ctx context.Context) ([]escl.Scanner, bool)
	Scanner  func(url string) (ScannerClient, error)
	Scans    *scan.Store

	Paperless Paperless

	// Cards prints borderless cards straight on a printer; nil means that none
	// are offered.
	Cards CardPrinter

	// Helpers are the outside programs that read pages; nil means no page is
	// read for codes or turned upright.
	Helpers Helpers

	// Presets is the path of presets.json. Empty means there are no presets: the
	// Scan tab shows no preset row and the presets routes answer 404.
	Presets string

	// Desk gives what belongs to a person, and is called the first time that
	// person comes, for different persons also at once. An error, or scans that
	// cannot be listed, answers the request with 500, and the next one calls it
	// again. Nil means the one desk of the configured user, made from
	// Scans, Presets and Paperless above and the folders of the config; with
	// Desk set, those three are not used.
	Desk func(Person) (DeskDeps, error)
}
