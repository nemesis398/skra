// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestOpenModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state", "skra")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %o, want 700", di.Mode().Perm())
	}
	fi, err := os.Stat(filepath.Join(dir, "skra.db"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("db mode = %o, want 600", fi.Mode().Perm())
	}
}

func TestOpenTightensExistingDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "skra")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %o, want 700", di.Mode().Perm())
	}
}

func TestLogAndRecent(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	base := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	want := []Event{
		{At: base, Actor: "mika", Action: "job.cancel", Target: "Office-12", Detail: "", OK: true},
		{At: base.Add(time.Millisecond), Actor: "mika", Action: "printer.add", Target: "Fußball <b>", Detail: `uri "x"`, OK: false},
		{At: base.Add(2 * time.Millisecond), Actor: "mika", Action: "print.file", Target: "A_b.c-1", Detail: "karte.pdf", OK: true},
	}
	for _, e := range want {
		if err := s.Log(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Recent(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d events, want 3", len(got))
	}
	for i, g := range got {
		w := want[len(want)-1-i]
		if !g.At.Equal(w.At) || g.At.Location() != time.UTC {
			t.Errorf("event %d: At = %v, want %v in UTC", i, g.At, w.At)
		}
		if g.Actor != w.Actor || g.Action != w.Action || g.Target != w.Target || g.Detail != w.Detail || g.OK != w.OK {
			t.Errorf("event %d = %+v, want %+v", i, g, w)
		}
	}

	two, err := s.Recent(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(two) != 2 || two[0].Action != "print.file" {
		t.Errorf("Recent(2) = %+v", two)
	}
}

func TestRecentTiesNewestInsertedFirst(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	for _, a := range []string{"job.hold", "job.release", "job.restart"} {
		if err := s.Log(ctx, Event{At: at, Actor: "mika", Action: a, OK: true}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Recent(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Action != "job.restart" || got[2].Action != "job.hold" {
		t.Errorf("order = %v %v %v", got[0].Action, got[1].Action, got[2].Action)
	}
}

func TestLogZeroAtUsesNow(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	before := time.Now().Add(-time.Second)
	if err := s.Log(ctx, Event{Actor: "mika", Action: "job.cancel", OK: true}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Recent(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].At.Before(before) || got[0].At.After(time.Now().Add(time.Second)) {
		t.Errorf("At = %v", got)
	}
}

func TestReopenKeepsEvents(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	if err := s.Log(ctx, Event{At: at, Actor: "mika", Action: "printer.pause", Target: "Office", OK: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Recent(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Action != "printer.pause" || !got[0].At.Equal(at) {
		t.Errorf("got %+v", got)
	}
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != 3 {
		t.Errorf("user_version = %d, %v", v, err)
	}
}

func TestOpenTightensExistingDB(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "skra.db")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("db mode = %o, want 600", fi.Mode().Perm())
	}
}

func TestOpenRefusesANewerSchema(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "skra.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err == nil {
		s.Close()
		t.Fatal("Open took a database from a newer skra")
	}
	if !strings.Contains(err.Error(), "newer than this skra") {
		t.Errorf("err = %v", err)
	}
}

func TestRecentWithNoCountReturnsNothing(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, a := range []string{"job.hold", "job.release"} {
		if err := s.Log(ctx, Event{Actor: "mika", Action: a, OK: true}); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []int{-1, -100, 0} {
		got, err := s.Recent(ctx, n)
		if err != nil || len(got) != 0 {
			t.Errorf("Recent(%d) = %+v, %v; want nothing", n, got, err)
		}
	}
}

func TestOpenInADirWithURICharacters(t *testing.T) {
	ctx := context.Background()
	// "?" and "#" would cut the path short in a SQLite URI, and "%" would be
	// read as an escape.
	for _, name := range []string{"a?b", "a#b", "a%b", "100%25", "a%3fb", "q?_pragma=x#y"} {
		dir := filepath.Join(t.TempDir(), name)
		s, err := Open(dir)
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		if err := s.Log(ctx, Event{Actor: "mika", Action: "job.hold", OK: true}); err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		if err := s.Close(); err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "skra.db")); err != nil {
			t.Errorf("%q: the database is not in the state dir: %v", name, err)
		}
		// Nothing else may have been made beside it by a cut path.
		entries, err := os.ReadDir(filepath.Dir(dir))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 {
			t.Errorf("%q: %d entries beside the state dir, want 1", name, len(entries))
		}
	}
}

func TestOpenTwiceAtOnceOnAFreshDB(t *testing.T) {
	ctx := context.Background()
	for round := range 20 {
		dir := t.TempDir()
		var (
			wg    sync.WaitGroup
			start = make(chan struct{})
			errs  [2]error
			ss    [2]*Store
		)
		for i := range ss {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				ss[i], errs[i] = Open(dir)
			}()
		}
		close(start)
		wg.Wait()
		for i := range ss {
			if errs[i] != nil {
				t.Fatalf("round %d: Open %d: %v", round, i, errs[i])
			}
			if err := ss[i].Log(ctx, Event{Actor: "mika", Action: "job.hold", OK: true}); err != nil {
				t.Fatalf("round %d: Log %d: %v", round, i, err)
			}
			if err := ss[i].Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// ownerOf is the owner of a job, which must be readable.
func ownerOf(t *testing.T, s *Store, id int) string {
	t.Helper()
	who, err := s.JobOwner(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return who
}

func TestJobOwnerIsKept(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for id, who := range map[int]string{12: "anna", 13: "ben", 14: "anna"} {
		if err := s.OwnJob(ctx, id, who); err != nil {
			t.Fatal(err)
		}
	}
	// CUPS starts its numbers over when its spool is emptied: the last one
	// who sent a job of that number has it.
	if err := s.OwnJob(ctx, 14, "ben"); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		for id, want := range map[int]string{12: "anna", 13: "ben", 14: "ben", 15: ""} {
			if got := ownerOf(t, s, id); got != want {
				t.Errorf("%s: owner of job %d = %q, want %q", when, id, got, want)
			}
		}
	}
	check("at once")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	check("after a reopen")
}

// A database of version 1, which has only the events, keeps them and takes the
// owners of jobs from then on.
func TestJobOwnerInADatabaseOfVersion1(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "skra.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE events (
			at     INTEGER NOT NULL,
			actor  TEXT    NOT NULL,
			action TEXT    NOT NULL,
			target TEXT    NOT NULL,
			detail TEXT    NOT NULL,
			ok     INTEGER NOT NULL
		)`,
		`INSERT INTO events VALUES (1700000000000, 'mika', 'print.file', 'Office', 'job 7', 1)`,
		`PRAGMA user_version = 1`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, err := s.Recent(ctx, 10); err != nil || len(got) != 1 || got[0].Actor != "mika" || got[0].Detail != "job 7" {
		t.Errorf("events after the migration = %+v, %v", got, err)
	}
	if got := ownerOf(t, s, 7); got != "" {
		t.Errorf("a job from before has the owner %q", got)
	}
	if err := s.OwnJob(ctx, 8, "mika"); err != nil {
		t.Fatal(err)
	}
	if got := ownerOf(t, s, 8); got != "mika" {
		t.Errorf("owner of job 8 = %q", got)
	}
}

func TestASNRanges(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.ReserveASN(ctx, "anna", 189, 189, 9999)
	if err != nil {
		t.Fatal(err)
	}
	if got != (ASNRange{Person: "anna", First: 190, Last: 378}) {
		t.Errorf("first range = %+v", got)
	}
	if high, err := s.HighestPrinted(ctx); err != nil || high != 378 {
		t.Errorf("HighestPrinted = %d, %v; want 378", high, err)
	}
	if ranges, err := s.PrintedRanges(ctx, "anna"); err != nil || len(ranges) != 1 || ranges[0] != got {
		t.Errorf("PrintedRanges(anna) = %+v, %v", ranges, err)
	}
	if ranges, err := s.PrintedRanges(ctx, "ben"); err != nil || len(ranges) != 0 {
		t.Errorf("PrintedRanges(ben) = %+v, %v", ranges, err)
	}
	got, err = s.ReserveASN(ctx, "ben", 189, 189, 9999)
	if err != nil {
		t.Fatal(err)
	}
	if got != (ASNRange{Person: "ben", First: 379, Last: 567}) {
		t.Errorf("second range = %+v", got)
	}
	// Two callers at once each get their own range.
	start := make(chan struct{})
	var (
		wg   sync.WaitGroup
		rr   [2]ASNRange
		errs [2]error
	)
	for i := range rr {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rr[i], errs[i] = s.ReserveASN(ctx, "mika", 0, 5, 9999)
		}()
	}
	close(start)
	wg.Wait()
	for i := range rr {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
	}
	if rr[0].Last+1 != rr[1].First && rr[1].Last+1 != rr[0].First {
		t.Errorf("concurrent ranges %+v and %+v touch or overlap", rr[0], rr[1])
	}
	// The order does not matter, but the numbers start after 567.
	if !((rr[0].First == 568 && rr[1].First == 573) || (rr[1].First == 568 && rr[0].First == 573)) {
		t.Errorf("concurrent ranges = %+v, %+v; want 568 and 573", rr[0], rr[1])
	}
	high, err := s.HighestPrinted(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReserveASN(ctx, "anna", 0, 189, high+100); !errors.Is(err, ErrRangePastEnd) {
		t.Errorf("ReserveASN past the end: err = %v, want ErrRangePastEnd", err)
	}
	if now, err := s.HighestPrinted(ctx); err != nil || now != high {
		t.Errorf("HighestPrinted after a refusal = %d, %v; want %d", now, err, high)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if now, err := s.HighestPrinted(ctx); err != nil || now != high {
		t.Errorf("HighestPrinted after a reopen = %d, %v; want %d", now, err, high)
	}
	if ranges, err := s.PrintedRanges(ctx, "anna"); err != nil || len(ranges) != 1 || ranges[0].First != 190 {
		t.Errorf("anna's ranges after a reopen = %+v, %v", ranges, err)
	}
}

// A database of version 2, the one before the printed label ranges, keeps its
// events and job owners and takes ranges from then on.
func TestASNRangesInADatabaseOfVersion2(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "skra.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE events (
			at     INTEGER NOT NULL,
			actor  TEXT    NOT NULL,
			action TEXT    NOT NULL,
			target TEXT    NOT NULL,
			detail TEXT    NOT NULL,
			ok     INTEGER NOT NULL
		)`,
		`CREATE TABLE jobs (id INTEGER PRIMARY KEY, person TEXT NOT NULL)`,
		`INSERT INTO events VALUES (1700000000000, 'mika', 'print.file', 'Office', 'job 7', 1)`,
		`INSERT INTO jobs VALUES (7, 'mika')`,
		`PRAGMA user_version = 2`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, err := s.Recent(ctx, 10); err != nil || len(got) != 1 || got[0].Detail != "job 7" {
		t.Errorf("events after the migration = %+v, %v", got, err)
	}
	if got, err := s.JobOwner(ctx, 7); err != nil || got != "mika" {
		t.Errorf("owner of job 7 = %q, %v", got, err)
	}
	if got, err := s.ReserveASN(ctx, "mika", 189, 189, 9999); err != nil || got.First != 190 || got.Last != 378 {
		t.Errorf("ReserveASN = %+v, %v", got, err)
	}
}
