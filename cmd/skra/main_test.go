// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/config"
)

// Only a service that its socket started exits when idle, after idle_exit;
// one started by hand stays, whatever idle_exit says.
func TestIdleFor(t *testing.T) {
	load := func(body string) config.Config {
		t.Helper()
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	for _, tc := range []struct {
		name      string
		activated bool
		cfg       config.Config
		want      time.Duration
	}{
		{"socket-activated with the default", true, load(`{}`), 5 * time.Minute},
		{"socket-activated with 90s", true, load(`{"idle_exit":"90s"}`), 90 * time.Second},
		{"socket-activated with 0s", true, load(`{"idle_exit":"0s"}`), 0},
		{"started by hand with the default", false, load(`{}`), 0},
		{"started by hand with 90s", false, load(`{"idle_exit":"90s"}`), 0},
	} {
		if got := idleFor(tc.activated, tc.cfg); got != tc.want {
			t.Errorf("%s: idleFor = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// What a killed skrá left of its temporary files goes at the next start, a link
// to elsewhere is not followed, and everything made from then on lies there.
func TestOwnTemp(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir()) // set back at the end
	state, elsewhere := t.TempDir(), t.TempDir()
	kept := filepath.Join(elsewhere, "kept")
	if err := os.WriteFile(kept, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(state, "tmp")
	if err := os.Symlink(elsewhere, dir); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := ownTemp(state); err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
			t.Fatalf("the directory: %v, %v", info, err)
		}
		if ents, _ := os.ReadDir(dir); len(ents) != 0 {
			t.Fatalf("still there after a start: %v", ents)
		}
		left, err := os.MkdirTemp("", "skra-draw-")
		if err != nil || filepath.Dir(left) != dir {
			t.Fatalf("a temporary directory is %s, %v; want it in %s", left, err, dir)
		}
		if err := os.WriteFile(filepath.Join(left, "page.jpg"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("a file behind the link: %v", err)
	}
}

// Two processes on one state directory would remove each other's files.
func TestLockState(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	unlock, err := lockState(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockState(state); err == nil || !strings.Contains(err.Error(), "another skrá uses the state directory "+state) {
		t.Errorf("a second one: %v", err)
	}
	unlock()
	again, err := lockState(state)
	if err != nil {
		t.Fatalf("after the first ended: %v", err)
	}
	again()
}
