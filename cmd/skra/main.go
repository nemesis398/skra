// SPDX-License-Identifier: AGPL-3.0-or-later

// Command skra serves the print and scan web interface.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/nemesis398/skra/internal/activation"
	"github.com/nemesis398/skra/internal/config"
	"github.com/nemesis398/skra/internal/cups"
	"github.com/nemesis398/skra/internal/escl"
	"github.com/nemesis398/skra/internal/helper"
	"github.com/nemesis398/skra/internal/paperless"
	"github.com/nemesis398/skra/internal/presets"
	"github.com/nemesis398/skra/internal/printer"
	"github.com/nemesis398/skra/internal/scan"
	"github.com/nemesis398/skra/internal/store"
	"github.com/nemesis398/skra/internal/web"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "skra:", err)
		os.Exit(1)
	}
}

func run() error {
	cfgPath := config.DefaultPath()
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	if cfg.Paperless != nil {
		if _, err := paperless.ReadToken(cfg.Paperless.TokenFile); err != nil {
			return err
		}
	}
	db, err := store.Open(cfg.StateDir)
	if err != nil {
		return err
	}
	defer db.Close()
	scans, err := scan.Open(cfg.StateDir)
	if err != nil {
		return err
	}
	token, err := web.LoadToken(cfg.StateDir)
	if err != nil {
		return err
	}
	ln, activated, err := activation.Listener(cfg.Listen)
	if err != nil {
		return err
	}
	log.Printf("listening on %s (socket-activated: %t)", ln.Addr(), activated)

	deps := web.Deps{
		CUPS:  cups.New(cfg.CUPSSocket, cfg.User),
		Store: db,
		Query: func(ctx context.Context, deviceURI string) printer.Live {
			return printer.Query(ctx, deviceURI, printer.Avahi{})
		},
		Resolver: printer.Avahi{},
		Scanners: func(ctx context.Context) ([]escl.Scanner, bool) {
			return escl.Find(ctx, cfg.Scanners, printer.Avahi{})
		},
		Scanner: func(url string) (web.ScannerClient, error) {
			c, err := escl.New(url)
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		Scans:   scans,
		Helpers: helper.Find(),
	}
	// The presets sit next to the config. The built-ins are written when the
	// file is missing; a file that cannot be written is no reason not to run,
	// as the Scan tab then says the file is not there.
	deps.Presets = filepath.Join(filepath.Dir(cfgPath), "presets.json")
	if err := presets.Init(deps.Presets); err != nil {
		log.Printf("skra: presets: %v", err)
	}
	if cfg.Paperless != nil {
		deps.Paperless = paperless.New(cfg.Paperless.URL, cfg.Paperless.TokenFile, nil)
	}
	return web.New(cfg, deps, token).Serve(ln, idleFor(activated, cfg))
}

// idleFor is how long the service waits with no request before it exits, 0
// for never. Only a service that systemd can start again on the next request
// may exit when idle; one started by hand stays.
func idleFor(activated bool, cfg config.Config) time.Duration {
	if !activated {
		return 0
	}
	return cfg.IdleDuration()
}
