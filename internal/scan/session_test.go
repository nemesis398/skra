// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nemesis398/skra/internal/escl"
)

var (
	testScanner  = escl.Scanner{Name: "Office", URL: "http://192.0.2.7:80/eSCL", UUID: "u-1", Declared: true}
	testSettings = escl.Settings{Source: "Feeder", Duplex: true, Color: "RGB24", Resolution: 300, Width: 2480, Height: 3508}
)

// jpegBytes is a small JPEG of w by h pixels.
func jpegBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return st, dir
}

func newSession(t *testing.T, st *Store) *Session {
	t.Helper()
	s, err := st.New(testScanner, testSettings)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func addPages(t *testing.T, s *Session, n int) {
	t.Helper()
	for range n {
		if _, err := s.AddPage(bytes.NewReader(jpegBytes(t, 8, 6))); err != nil {
			t.Fatal(err)
		}
	}
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestSessionModes(t *testing.T) {
	// A loose umask must not widen anything.
	old := umaskZero()
	defer old()
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)

	scans := filepath.Join(dir, "scans")
	if m := mode(t, scans); m != 0o700 {
		t.Errorf("scans dir mode = %o, want 700", m)
	}
	sd := filepath.Join(scans, s.ID)
	if m := mode(t, sd); m != 0o700 {
		t.Errorf("session dir mode = %o, want 700", m)
	}
	if m := mode(t, filepath.Join(sd, "001.jpg")); m != 0o600 {
		t.Errorf("page mode = %o, want 600", m)
	}
	if m := mode(t, filepath.Join(sd, "session.json")); m != 0o600 {
		t.Errorf("session.json mode = %o, want 600", m)
	}
	ents, err := os.ReadDir(sd)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 2 {
		t.Errorf("session dir holds %d entries, want 2 (no temp files left)", len(ents))
	}
}

func TestOpenTightensExistingDir(t *testing.T) {
	dir := t.TempDir()
	scans := filepath.Join(dir, "scans")
	if err := os.Mkdir(scans, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(scans, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, scans); m != 0o700 {
		t.Errorf("scans dir mode = %o, want 700", m)
	}
}

func TestSessionSurvivesReopen(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 3)
	if err := s.Rotate(3, 90); err != nil {
		t.Fatal(err)
	}
	if err := s.Drop(2); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	list, err := st2.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("List = %d sessions, want 1", len(list))
	}
	got := list[0]
	if got.ID != s.ID || got.Scanner != testScanner || got.Settings != testSettings {
		t.Errorf("session = %+v / %+v / %+v, want the one stored", got.ID, got.Scanner, got.Settings)
	}
	if !got.Created.Equal(s.Created) {
		t.Errorf("Created = %v, want %v", got.Created, s.Created)
	}
	pages := got.PageList()
	if len(pages) != 2 || pages[0].File != "001.jpg" || pages[1].File != "003.jpg" {
		t.Fatalf("pages = %+v, want 001.jpg and 003.jpg", pages)
	}
	if pages[0].Rotate != 0 || pages[1].Rotate != 90 {
		t.Errorf("rotations = %d, %d; want 0, 90", pages[0].Rotate, pages[1].Rotate)
	}
	if pages[0].Width != 8 || pages[0].Height != 6 || pages[0].DPI != 300 {
		t.Errorf("page 1 = %+v, want 8x6 at 300 dpi", pages[0])
	}
	// The counter survives too: the dropped number 2 and the used 3 stay gone.
	p, err := got.AddPage(bytes.NewReader(jpegBytes(t, 4, 4)))
	if err != nil {
		t.Fatal(err)
	}
	if p.File != "004.jpg" {
		t.Errorf("next page = %s, want 004.jpg", p.File)
	}
}

func TestGetReturnsTheSameSession(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	g, err := st.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if g != s {
		t.Error("Get returned another *Session for the same id")
	}
	list, err := st.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0] != s {
		t.Error("List returned another *Session for the same id")
	}
}

func TestListOldestFirst(t *testing.T) {
	st, _ := newStore(t)
	for range 3 {
		newSession(t, st)
	}
	list, err := st.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("List = %d, want 3", len(list))
	}
	for i := 1; i < len(list); i++ {
		if list[i].Created.Before(list[i-1].Created) {
			t.Errorf("list[%d] is older than list[%d]", i, i-1)
		}
	}
}

func TestRotateWraps(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)
	for range 4 {
		if err := s.Rotate(1, 90); err != nil {
			t.Fatal(err)
		}
	}
	if r := s.PageList()[0].Rotate; r != 0 {
		t.Errorf("after four turns Rotate = %d, want 0", r)
	}
	if err := s.Rotate(1, -90); err != nil {
		t.Fatal(err)
	}
	if r := s.PageList()[0].Rotate; r != 270 {
		t.Errorf("after -90 Rotate = %d, want 270", r)
	}
	for _, by := range []int{0, 45, 180, 360, -180} {
		if err := s.Rotate(1, by); err == nil {
			t.Errorf("Rotate by %d was taken", by)
		}
	}
	if r := s.PageList()[0].Rotate; r != 270 {
		t.Errorf("a refused turn changed Rotate to %d", r)
	}
	for _, n := range []int{0, 2, -1} {
		if err := s.Rotate(n, 90); err == nil {
			t.Errorf("Rotate of page %d was taken", n)
		}
	}
}

// TestDropWithAnOrphan: once the manifest is saved without the page, it is
// dropped, whatever becomes of its file.
func TestDropWithAnOrphan(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 2)
	file := filepath.Join(dir, "scans", s.ID, "001.jpg")
	// A directory that is not empty cannot be removed as a file.
	if err := errors.Join(os.Remove(file), os.MkdirAll(filepath.Join(file, "x"), 0o700)); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(old)
	if err := s.Drop(1); err != nil {
		t.Errorf("Drop: %v, want the page dropped", err)
	}
	if pages := s.PageList(); len(pages) != 1 || pages[0].File != "002.jpg" {
		t.Errorf("pages = %+v, want only 002.jpg", pages)
	}
	if !strings.Contains(logged.String(), "001.jpg") {
		t.Errorf("log = %q, want the file that stays", logged.String())
	}
}

// TestDropRemovesTheRenders: the rendered pictures of a page show it too, so
// they go with it, and those of the other pages stay.
func TestDropRemovesTheRenders(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 2)
	var renders []string
	for i := range 2 {
		if err := s.Update(i+1, "", func(p *Page) error { p.MirrorX = true; return nil }); err != nil {
			t.Fatal(err)
		}
		p := s.PageList()[i]
		rc, _, err := s.OpenPage(p)
		if err != nil {
			t.Fatal(err)
		}
		rc.Close()
		renders = append(renders, filepath.Join(dir, "scans", s.ID,
			fmt.Sprintf("%s.render-%s-%s.tmp", manifestName, p.File, p.EditKey())))
		if _, err := os.Stat(renders[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Drop(1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(renders[0]); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the rendered picture of the dropped page is still there: %v", err)
	}
	if _, err := os.Stat(renders[1]); err != nil {
		t.Errorf("the rendered picture of the other page: %v", err)
	}
}

func TestDropRenumbersNothingOnDisk(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 3)
	sd := filepath.Join(dir, "scans", s.ID)
	if err := s.Drop(2); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sd, "002.jpg")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("002.jpg still there: %v", err)
	}
	for _, f := range []string{"001.jpg", "003.jpg"} {
		if _, err := os.Stat(filepath.Join(sd, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	pages := s.PageList()
	if len(pages) != 2 || pages[0].File != "001.jpg" || pages[1].File != "003.jpg" {
		t.Errorf("pages = %+v", pages)
	}
	// Position 2 now is the file 003.jpg.
	p, err := s.PagePath(2)
	if err != nil {
		t.Fatal(err)
	}
	if p != filepath.Join(sd, "003.jpg") {
		t.Errorf("PagePath(2) = %s", p)
	}
	// A dropped number is not used again.
	np, err := s.AddPage(bytes.NewReader(jpegBytes(t, 4, 4)))
	if err != nil {
		t.Fatal(err)
	}
	if np.File != "004.jpg" {
		t.Errorf("new page = %s, want 004.jpg", np.File)
	}
	for _, n := range []int{0, 4, -1} {
		if err := s.Drop(n); err == nil {
			t.Errorf("Drop of page %d was taken", n)
		}
		if _, err := s.PagePath(n); err == nil {
			t.Errorf("PagePath of page %d was given", n)
		}
	}
}

func TestAddPageRefusesNonJPEG(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	junk := make([]byte, 10)
	if _, err := rand.Read(junk); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"png": pngBuf.Bytes(), "random": junk, "empty": nil} {
		if _, err := s.AddPage(bytes.NewReader(data)); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	if n := len(s.PageList()); n != 0 {
		t.Errorf("%d pages after refusals", n)
	}
	ents, err := os.ReadDir(filepath.Join(dir, "scans", s.ID))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Name() != "session.json" {
			t.Errorf("left behind: %s", e.Name())
		}
	}
	// A refusal does not use up a number.
	p, err := s.AddPage(bytes.NewReader(jpegBytes(t, 4, 4)))
	if err != nil {
		t.Fatal(err)
	}
	if p.File != "001.jpg" {
		t.Errorf("page after refusals = %s, want 001.jpg", p.File)
	}
}

type failingReader struct{ n int }

func (f *failingReader) Read(p []byte) (int, error) {
	if f.n == 0 {
		return 0, errors.New("scanner went away")
	}
	f.n--
	return copy(p, "xx"), nil
}

func TestAddPageReadErrorLeavesNoFile(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	if _, err := s.AddPage(io.MultiReader(bytes.NewReader(jpegBytes(t, 8, 6)), &failingReader{n: 1})); err == nil {
		t.Fatal("a broken read was taken")
	}
	ents, _ := os.ReadDir(filepath.Join(dir, "scans", s.ID))
	if len(ents) != 1 {
		t.Errorf("%d entries left, want only session.json", len(ents))
	}
}

func TestAddPageCaps(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	small := jpegBytes(t, 1, 1)
	for i := range maxPages {
		if _, err := s.AddPage(bytes.NewReader(small)); err != nil {
			t.Fatalf("page %d: %v", i+1, err)
		}
	}
	if _, err := s.AddPage(bytes.NewReader(small)); err == nil {
		t.Error("page 201 was taken")
	}
	// Dropping makes room again, under a number never used before.
	if err := s.Drop(1); err != nil {
		t.Fatal(err)
	}
	p, err := s.AddPage(bytes.NewReader(small))
	if err != nil {
		t.Fatal(err)
	}
	if p.File != "201.jpg" {
		t.Errorf("page = %s, want 201.jpg", p.File)
	}
}

func TestAddPageRefusesAnOversizedPage(t *testing.T) {
	old := maxPageBytes
	maxPageBytes = 100
	defer func() { maxPageBytes = old }()
	st, dir := newStore(t)
	s := newSession(t, st)
	if _, err := s.AddPage(bytes.NewReader(jpegBytes(t, 64, 64))); err == nil {
		t.Fatal("an oversized page was taken")
	}
	ents, _ := os.ReadDir(filepath.Join(dir, "scans", s.ID))
	if len(ents) != 1 {
		t.Errorf("%d entries left, want only session.json", len(ents))
	}
}

func TestDiscardRemovesEverything(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 2)
	if err := st.Discard(s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "scans", s.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("session dir still there: %v", err)
	}
	if _, err := st.Get(s.ID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Get after Discard = %v, want not-exist", err)
	}
	list, err := st.List()
	if err != nil || len(list) != 0 {
		t.Errorf("List = %v, %v; want empty", list, err)
	}
	// A holder of the old *Session cannot bring it back.
	if _, err := s.AddPage(bytes.NewReader(jpegBytes(t, 4, 4))); err == nil {
		t.Error("AddPage on a discarded session was taken")
	}
	if _, err := os.Stat(filepath.Join(dir, "scans", s.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("session dir came back: %v", err)
	}
	if err := s.Rotate(1, 90); err == nil {
		t.Error("Rotate on a discarded session was taken")
	}
	if err := st.Discard(s.ID); err == nil {
		t.Error("a second Discard succeeded")
	}
}

func TestIDsCannotEscape(t *testing.T) {
	st, dir := newStore(t)
	if err := os.Mkdir(filepath.Join(dir, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	ids := []string{"../x", "", "a/b", "..", ".", "/etc", strings.Repeat("A", 32), strings.Repeat("a", 31), strings.Repeat("a", 33), "../scans/" + strings.Repeat("a", 32)}
	for _, id := range ids {
		if _, err := st.Get(id); err == nil {
			t.Errorf("Get(%q) was taken", id)
		}
		if err := st.Discard(id); err == nil {
			t.Errorf("Discard(%q) was taken", id)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "x")); err != nil {
		t.Errorf("Discard reached outside the scans directory: %v", err)
	}
}

func TestIDsAreRandomHex(t *testing.T) {
	st, _ := newStore(t)
	a, b := newSession(t, st), newSession(t, st)
	if a.ID == b.ID || !validID(a.ID) || !validID(b.ID) {
		t.Errorf("ids %q, %q", a.ID, b.ID)
	}
}

func TestLoadRefusesATamperedManifest(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)
	mf := filepath.Join(dir, "scans", s.ID, "session.json")
	data, err := os.ReadFile(mf)
	if err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(string(data), "001.jpg", "../../x.jpg", 1)
	if bad == string(data) {
		t.Fatal("test did not alter the manifest")
	}
	if err := os.WriteFile(mf, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st2.Get(s.ID); err == nil {
		t.Error("a manifest naming a file outside the session was taken")
	}
	// One broken session does not hide the others.
	other := newSession(t, st2)
	list, err := st2.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != other.ID {
		t.Errorf("List = %d sessions, want just the sound one", len(list))
	}
}

func TestReopenRemovesAnOrphanedPage(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)
	orphan := filepath.Join(dir, "scans", s.ID, "002.jpg")
	if err := os.WriteFile(orphan, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	g, err := st2.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("orphan still there: %v", err)
	}
	p, err := g.AddPage(bytes.NewReader(jpegBytes(t, 4, 4)))
	if err != nil {
		t.Fatal(err)
	}
	if p.File != "002.jpg" {
		t.Errorf("page = %s, want 002.jpg", p.File)
	}
}

func TestConcurrentUse(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 2)
	data := jpegBytes(t, 8, 6)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(3)
		go func() {
			defer wg.Done()
			if _, err := s.AddPage(bytes.NewReader(data)); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if err := s.Rotate(1, 90); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			_ = s.PageList()
			if g, err := st.Get(s.ID); err != nil || g != s {
				t.Errorf("Get = %v, %v", g, err)
			}
		}()
	}
	wg.Wait()
	if n := len(s.PageList()); n != 6 {
		t.Errorf("%d pages, want 6", n)
	}
}

// sendNow is the time a send is begun at.
var sendNow = time.Date(2026, 11, 14, 9, 41, 7, 0, time.UTC)

// sendName is the name of the file of the n-th send of a session with the id.
func sendName(id string, n int) string {
	return "skra-" + id + "-" + strconv.Itoa(n) + ".pdf"
}

// TestBeginSendLocks: a scan on its way to Paperless cannot be changed.
func TestBeginSendLocks(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 2)
	before := s.PageList()

	got, err := s.BeginSend("Invoice", 3, 7, sendNow)
	if err != nil {
		t.Fatal(err)
	}
	if got.N != 1 {
		t.Errorf("N = %d, want 1", got.N)
	}
	if want := sendName(s.ID, 1); got.FileName != want {
		t.Errorf("FileName = %q, want %q", got.FileName, want)
	}
	if got.Title != "Invoice" || got.DocumentType != 3 || got.Correspondent != 7 {
		t.Errorf("send = %+v, want the title, the type and the correspondent", got)
	}
	if got.State != Sending {
		t.Errorf("State = %q, want %q", got.State, Sending)
	}
	if !got.At.Equal(sendNow) {
		t.Errorf("At = %v, want %v", got.At, sendNow)
	}
	if got.Task != "" {
		t.Errorf("Task = %q, want none", got.Task)
	}

	// A second send is refused, and so is every change to the pages.
	if _, err := s.BeginSend("Again", 1, 1, sendNow); !errors.Is(err, ErrSending) {
		t.Errorf("a second BeginSend = %v, want ErrSending", err)
	}
	if err := s.Rotate(1, 90); !errors.Is(err, ErrSending) {
		t.Errorf("Rotate while sending = %v, want ErrSending", err)
	}
	if err := s.Drop(1); !errors.Is(err, ErrSending) {
		t.Errorf("Drop while sending = %v, want ErrSending", err)
	}
	if _, err := s.AddPage(bytes.NewReader(jpegBytes(t, 8, 6))); !errors.Is(err, ErrSending) {
		t.Errorf("AddPage while sending = %v, want ErrSending", err)
	}
	if after := s.PageList(); len(after) != len(before) || after[0].Rotate != before[0].Rotate {
		t.Errorf("pages = %+v, want %+v unchanged", after, before)
	}
	// The refused send did not count.
	rec, ok := s.Send()
	if !ok || rec.N != 1 {
		t.Errorf("send = %+v, %v; want the first send", rec, ok)
	}
}

// TestAcceptKeepsTheLock: an accepted send keeps the pages locked.
func TestAcceptKeepsTheLock(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)

	if err := s.Accept("task-1"); err == nil {
		t.Fatal("Accept without a send was taken")
	}
	if _, err := s.BeginSend("Invoice", 1, 1, sendNow); err != nil {
		t.Fatal(err)
	}
	if err := s.Accept("task-1"); err != nil {
		t.Fatal(err)
	}
	rec, ok := s.Send()
	if !ok {
		t.Fatal("no send after Accept")
	}
	if rec.State != Accepted {
		t.Errorf("State = %q, want %q", rec.State, Accepted)
	}
	if rec.Task != "task-1" {
		t.Errorf("Task = %q, want task-1", rec.Task)
	}
	// Still locked.
	if err := s.Rotate(1, 90); !errors.Is(err, ErrSending) {
		t.Errorf("Rotate after Accept = %v, want ErrSending", err)
	}
	if _, err := s.BeginSend("Again", 1, 1, sendNow); !errors.Is(err, ErrSending) {
		t.Errorf("a second BeginSend after Accept = %v, want ErrSending", err)
	}
	// A second Accept has nothing to accept.
	if err := s.Accept("task-2"); err == nil {
		t.Error("a second Accept was taken")
	}
}

// TestSendSurvivesReload: the send is in the manifest, so it is there after a
// restart.
func TestSendSurvivesReload(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)
	if _, err := s.BeginSend("Invoice", 4, 9, sendNow); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := st2.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := got.Send()
	if !ok {
		t.Fatal("no send after the reload")
	}
	if rec.N != 1 || rec.FileName != sendName(s.ID, 1) {
		t.Errorf("send = %+v, want the first send of the session", rec)
	}
	if rec.State != Sending {
		t.Errorf("State = %q, want %q", rec.State, Sending)
	}
	if rec.Title != "Invoice" || rec.DocumentType != 4 || rec.Correspondent != 9 {
		t.Errorf("send = %+v, want the title, the type and the correspondent", rec)
	}
	if !rec.At.Equal(sendNow) {
		t.Errorf("At = %v, want %v", rec.At, sendNow)
	}
	// The lock is there too.
	if err := got.Rotate(1, 90); !errors.Is(err, ErrSending) {
		t.Errorf("Rotate after the reload = %v, want ErrSending", err)
	}
}

// TestCancelSendUnlocksAndKeepsN: a clean refusal frees the pages, but the
// count of sends goes on, so the next file has another number.
func TestCancelSendUnlocksAndKeepsN(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)
	if _, err := s.BeginSend("Invoice", 1, 1, sendNow); err != nil {
		t.Fatal(err)
	}
	if err := s.CancelSend(); err != nil {
		t.Fatal(err)
	}
	if err := s.Rotate(1, 90); err != nil {
		t.Errorf("Rotate after CancelSend = %v, want no error", err)
	}
	next, err := s.BeginSend("Invoice", 1, 1, sendNow)
	if err != nil {
		t.Fatal(err)
	}
	if next.N != 2 {
		t.Errorf("N = %d, want 2", next.N)
	}
	if want := sendName(s.ID, 2); next.FileName != want {
		t.Errorf("FileName = %q, want %q", next.FileName, want)
	}
}

// TestOverdueUnlocks: a send that was not filed in time frees the pages.
func TestOverdueUnlocks(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)
	if _, err := s.BeginSend("Invoice", 1, 1, sendNow); err != nil {
		t.Fatal(err)
	}
	if err := s.Overdue(); err != nil {
		t.Fatal(err)
	}
	if err := s.Rotate(1, 90); err != nil {
		t.Errorf("Rotate after Overdue = %v, want no error", err)
	}
	rec, ok := s.Send()
	if !ok {
		t.Fatal("no send after Overdue")
	}
	if rec.State != Overdue {
		t.Errorf("State = %q, want %q", rec.State, Overdue)
	}
	if rec.N != 1 {
		t.Errorf("N = %d, want 1", rec.N)
	}
	next, err := s.BeginSend("Invoice", 1, 1, sendNow)
	if err != nil {
		t.Fatal(err)
	}
	if next.N != 2 {
		t.Errorf("N = %d, want 2", next.N)
	}
	if want := sendName(s.ID, 2); next.FileName != want {
		t.Errorf("FileName = %q, want %q", next.FileName, want)
	}
}

// TestOldManifestLoads: a manifest from before the send was known loads and
// leaves the pages free.
func TestOldManifestLoads(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)

	mf := filepath.Join(dir, "scans", s.ID, "session.json")
	data, err := os.ReadFile(mf)
	if err != nil {
		t.Fatal(err)
	}
	var old map[string]any
	if err := json.Unmarshal(data, &old); err != nil {
		t.Fatal(err)
	}
	delete(old, "Send")
	oldData, err := json.MarshalIndent(old, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mf, oldData, 0o600); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := st2.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rec, ok := got.Send(); ok {
		t.Errorf("send = %+v, want none", rec)
	}
	if err := got.Rotate(1, 90); err != nil {
		t.Errorf("Rotate on an old manifest = %v, want no error", err)
	}
}

// TestCancelSendOnlyWhileSending: a send can be called off only while it is
// on its way. Once Paperless has taken the document, or it has run out of
// time, the pages stay as they are.
func TestCancelSendOnlyWhileSending(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		st, _ := newStore(t)
		s := newSession(t, st)
		addPages(t, s, 1)
		if _, err := s.BeginSend("Invoice", 1, 1, sendNow); err != nil {
			t.Fatal(err)
		}
		if err := s.Accept("task-1"); err != nil {
			t.Fatal(err)
		}
		// Paperless has the document, so the send cannot be called off.
		if err := s.CancelSend(); err == nil {
			t.Error("CancelSend after Accept was taken")
		}
		if err := s.Rotate(1, 90); !errors.Is(err, ErrSending) {
			t.Errorf("Rotate after Accept = %v, want ErrSending", err)
		}
		rec, ok := s.Send()
		if !ok || rec.State != Accepted {
			t.Errorf("send = %+v, %v; want it accepted still", rec, ok)
		}
	})

	t.Run("overdue", func(t *testing.T) {
		st, _ := newStore(t)
		s := newSession(t, st)
		addPages(t, s, 1)
		if _, err := s.BeginSend("Invoice", 1, 1, sendNow); err != nil {
			t.Fatal(err)
		}
		if err := s.Overdue(); err != nil {
			t.Fatal(err)
		}
		if err := s.CancelSend(); err == nil {
			t.Error("CancelSend after Overdue was taken")
		}
		rec, ok := s.Send()
		if !ok || rec.State != Overdue {
			t.Errorf("send = %+v, %v; want it overdue still", rec, ok)
		}
	})

	t.Run("cancelled", func(t *testing.T) {
		st, _ := newStore(t)
		s := newSession(t, st)
		addPages(t, s, 1)
		if _, err := s.BeginSend("Invoice", 1, 1, sendNow); err != nil {
			t.Fatal(err)
		}
		if err := s.CancelSend(); err != nil {
			t.Fatal(err)
		}
		// A send that was called off is done.
		if err := s.CancelSend(); err == nil {
			t.Error("a second CancelSend was taken")
		}
		rec, ok := s.Send()
		if !ok || rec.State != "" {
			t.Errorf("send = %+v, %v; want it cancelled still", rec, ok)
		}
	})
}

// TestBeginSendOnADiscardedScan: a scan that was thrown away cannot go to
// Paperless.
func TestBeginSendOnADiscardedScan(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)
	if err := st.Discard(s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginSend("Invoice", 1, 1, sendNow); !errors.Is(err, ErrGone) {
		t.Errorf("BeginSend on a discarded scan = %v, want ErrGone", err)
	}
	if rec, ok := s.Send(); ok {
		t.Errorf("send = %+v, want none", rec)
	}
}

// signalReader says when the read has begun, so that a test knows that a
// call is inside it.
type signalReader struct {
	r       io.Reader
	started chan struct{}
	once    sync.Once
}

func (s *signalReader) Read(p []byte) (int, error) {
	s.once.Do(func() { close(s.started) })
	return s.r.Read(p)
}

// TestPageStreamingInWhenASendBegins: a page that is on its way in when the
// send begins does not join the scan, as the pages must not change under a
// document that is on its way.
func TestPageStreamingInWhenASendBegins(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)

	pr, pw := io.Pipe()
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := s.AddPage(&signalReader{r: pr, started: started})
		done <- err
	}()
	// The page is now inside the read of AddPage.
	<-started
	if _, err := s.BeginSend("Invoice", 1, 1, sendNow); err != nil {
		t.Fatal(err)
	}

	// Let the page in.
	if _, err := pw.Write(jpegBytes(t, 8, 6)); err != nil {
		t.Fatal(err)
	}
	if err := pw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrSending) {
		t.Errorf("AddPage = %v, want ErrSending", err)
	}
	if pages := s.PageList(); len(pages) != 0 {
		t.Errorf("pages = %+v, want none", pages)
	}
	if got := names(t, filepath.Join(dir, "scans", s.ID)); len(got) != 1 || got[0] != manifestName {
		t.Errorf("session dir holds %q, want only %s", got, manifestName)
	}
}

// TestFailedBeginSendChangesNothing: a send that cannot be written down
// leaves the scan as it was.
func TestFailedBeginSendChangesNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the root writes to a directory without write rights")
	}
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)
	sd := filepath.Join(dir, "scans", s.ID)
	if err := os.Chmod(sd, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sd, 0o700) })

	if _, err := s.BeginSend("Invoice", 1, 1, sendNow); err == nil {
		t.Error("BeginSend on a scan that cannot be written was taken")
	}
	if rec, ok := s.Send(); ok {
		t.Errorf("send = %+v, want none", rec)
	}

	if err := os.Chmod(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Rotate(1, 90); err != nil {
		t.Errorf("Rotate after the failed send = %v, want no error", err)
	}
}

// manifestJSON is a manifest as it stands on disk, with the given send
// record.
func manifestJSON(id, send string) string {
	return fmt.Sprintf(`{
  "ID": %q,
  "Scanner": {"Name": "Office", "URL": "http://192.0.2.7:80/eSCL", "UUID": "u-1", "Declared": true},
  "Settings": {"Source": "Feeder", "Duplex": true, "Color": "RGB24", "Resolution": 300, "Width": 2480, "Height": 3508},
  "Pages": [{"File": "001.jpg", "Rotate": 0, "Width": 8, "Height": 6, "DPI": 300}],
  "Created": "2026-11-14T09:41:07Z",
  "Next": 2,
  "Send": %s
}`, id, send)
}

// TestLoadRefusesABadSend: a send that is not sound is refused, as a later
// task looks the document up in Paperless by the name of the file.
func TestLoadRefusesABadSend(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)
	mf := filepath.Join(dir, "scans", s.ID, manifestName)

	cases := []struct {
		name  string
		n     int
		file  string
		state string
	}{
		{"no number", 0, "skra-%s-0.pdf", "sending"},
		{"a negative number", -1, "skra-%s--1.pdf", "sending"},
		{"another number in the name", 1, "skra-%s-2.pdf", "sending"},
		{"another extension", 1, "skra-%s-1.pdfx", "sending"},
		{"no name at all", 1, "", "sending"},
		{"an unknown state", 1, "skra-%s-1.pdf", "done"},
		{"a state in another case", 1, "skra-%s-1.pdf", "Sending"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			send := fmt.Sprintf(`{"N": %d, "FileName": %q, "Title": "Invoice", "DocumentType": 3, "Correspondent": 7, "State": %q, "Task": "", "At": "2026-11-14T09:41:07Z"}`,
				tc.n, fmt.Sprintf(tc.file, s.ID), tc.state)
			if err := os.WriteFile(mf, []byte(manifestJSON(s.ID, send)), 0o600); err != nil {
				t.Fatal(err)
			}
			st2, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st2.Get(s.ID); err == nil {
				t.Error("a manifest with a bad send was taken")
			}
		})
	}

	// A sound send still loads.
	send := fmt.Sprintf(`{"N": 1, "FileName": %q, "Title": "Invoice", "DocumentType": 3, "Correspondent": 7, "State": "sending", "Task": "", "At": "2026-11-14T09:41:07Z"}`,
		sendName(s.ID, 1))
	if err := os.WriteFile(mf, []byte(manifestJSON(s.ID, send)), 0o600); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := st2.Get(s.ID)
	if err != nil {
		t.Fatalf("a manifest with a sound send was refused: %v", err)
	}
	rec, ok := got.Send()
	if !ok || rec.N != 1 || rec.FileName != sendName(s.ID, 1) || rec.State != Sending {
		t.Errorf("send = %+v, %v; want the first send of the session", rec, ok)
	}
}

// TestPartialUnlocks: a send that Paperless split, or filed in part, frees the
// pages from each state in which it is locked, and the scan keeps what arrived.
func TestPartialUnlocks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		accept bool
	}{{"sending", false}, {"accepted", true}} {
		t.Run(tc.name, func(t *testing.T) {
			st, dir := newStore(t)
			s := newSession(t, st)
			addPages(t, s, 5)
			if _, err := s.BeginSend("Invoice", 1, 1, sendNow); err != nil {
				t.Fatal(err)
			}
			if tc.accept {
				if err := s.Accept("task-1"); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Partial(1, 2); err != nil {
				t.Fatal(err)
			}
			if err := s.Rotate(1, 90); err != nil {
				t.Errorf("Rotate after Partial = %v, want no error", err)
			}
			rec, ok := s.Send()
			if !ok || rec.State != Partial || rec.Docs != 1 || rec.Filed != 2 || rec.Sent != 5 || rec.N != 1 {
				t.Errorf("send = %+v, %v; want a partial send of 1 document with 2 of 5 pages", rec, ok)
			}
			// The state survives a restart, and the next send gets the next number.
			st2, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			got, err := st2.Get(s.ID)
			if err != nil {
				t.Fatal(err)
			}
			if rec2, _ := got.Send(); rec2.State != Partial || rec2.Docs != 1 || rec2.Filed != 2 || rec2.Sent != 5 {
				t.Errorf("after the reload send = %+v, want %+v", rec2, rec)
			}
			next, err := got.BeginSend("Invoice", 1, 1, sendNow)
			if err != nil || next.N != 2 || next.Docs != 0 || next.Filed != 0 {
				t.Errorf("next send = %+v, %v; want number 2 without a count", next, err)
			}
		})
	}
}

// TestPartialNeedsASendOnItsWay: from any other state Partial refuses and
// changes nothing, and so does a count that cannot be.
func TestPartialNeedsASendOnItsWay(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)
	if err := s.Partial(1, 1); err == nil {
		t.Error("Partial with no send was taken")
	}
	if _, err := s.BeginSend("Invoice", 1, 1, sendNow); err != nil {
		t.Fatal(err)
	}
	if err := s.Partial(0, 0); err == nil {
		t.Error("Partial of no document was taken")
	}
	if err := s.Partial(1, -1); err == nil {
		t.Error("Partial of a negative page count was taken")
	}
	if rec, _ := s.Send(); rec.State != Sending || rec.Docs != 0 {
		t.Errorf("send = %+v, want it sending still", rec)
	}
	if err := s.CancelSend(); err != nil {
		t.Fatal(err)
	}
	if err := s.Partial(1, 1); err == nil {
		t.Error("Partial after a cancelled send was taken")
	}
	if _, err := s.BeginSend("Invoice", 1, 1, sendNow); err != nil {
		t.Fatal(err)
	}
	if err := s.Overdue(); err != nil {
		t.Fatal(err)
	}
	if err := s.Partial(1, 1); err == nil {
		t.Error("Partial after an overdue send was taken")
	}
	if rec, _ := s.Send(); rec.State != Overdue {
		t.Errorf("state = %q, want overdue", rec.State)
	}
}

// TestFailedPartialChangesNothing: a manifest that cannot be written leaves
// the send as it was, still locked.
func TestFailedPartialChangesNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the root writes to a directory without write rights")
	}
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)
	if _, err := s.BeginSend("Invoice", 1, 1, sendNow); err != nil {
		t.Fatal(err)
	}
	sd := filepath.Join(dir, "scans", s.ID)
	if err := os.Chmod(sd, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sd, 0o700) })
	if err := s.Partial(1, 0); err == nil {
		t.Error("Partial on a scan that cannot be written was taken")
	}
	if rec, _ := s.Send(); rec.State != Sending || rec.Docs != 0 || rec.Filed != 0 || rec.Sent != 0 {
		t.Errorf("send = %+v, want it sending without a count", rec)
	}
	if err := s.Rotate(1, 90); !errors.Is(err, ErrSending) {
		t.Errorf("Rotate after the failed Partial = %v, want ErrSending", err)
	}
}

// TestSessionJSONOfBeforeLoads: a session.json written before Partial existed,
// with an overdue send and no counts, loads as it was; a partial one with a
// count that cannot be is refused.
func TestSessionJSONOfBeforeLoads(t *testing.T) {
	st, dir := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 1)
	mf := filepath.Join(dir, "scans", s.ID, manifestName)
	send := func(state, counts string) string {
		return fmt.Sprintf(`{"N": 1, "FileName": %q, "Title": "Invoice", "DocumentType": 3, "Correspondent": 7, "State": %q, "Task": "t", "At": "2026-11-14T09:41:07Z"%s}`,
			sendName(s.ID, 1), state, counts)
	}
	load := func(send string) (Send, error) {
		if err := os.WriteFile(mf, []byte(manifestJSON(s.ID, send)), 0o600); err != nil {
			t.Fatal(err)
		}
		st2, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		got, err := st2.Get(s.ID)
		if err != nil {
			return Send{}, err
		}
		rec, _ := got.Send()
		return rec, nil
	}
	if rec, err := load(send("overdue", "")); err != nil || rec.State != Overdue || rec.Docs != 0 || rec.Filed != 0 {
		t.Errorf("an old overdue send = %+v, %v", rec, err)
	}
	if rec, err := load(send("partial", `, "Docs": 3, "Filed": 8, "Sent": 10`)); err != nil || rec.State != Partial || rec.Docs != 3 || rec.Filed != 8 || rec.Sent != 10 {
		t.Errorf("a partial send = %+v, %v", rec, err)
	}
	for _, counts := range []string{``, `, "Docs": 0, "Filed": 0, "Sent": 2`, `, "Docs": 1, "Filed": -1, "Sent": 2`} {
		if _, err := load(send("partial", counts)); err == nil {
			t.Errorf("a partial send with %q was taken", counts)
		}
	}
}

// TestPartialChangedByAddAndDrop: a page added to or dropped from a partial
// scan marks the send changed, which a count could not tell from a drop and
// an add; a turn does not, and the mark survives a restart and goes with the
// next send.
func TestPartialChangedByAddAndDrop(t *testing.T) {
	partial := func(t *testing.T) (*Store, string, *Session) {
		st, dir := newStore(t)
		s := newSession(t, st)
		addPages(t, s, 5)
		if _, err := s.BeginSend("Invoice", 1, 1, sendNow); err != nil {
			t.Fatal(err)
		}
		if err := s.Partial(1, 2); err != nil {
			t.Fatal(err)
		}
		return st, dir, s
	}
	changed := func(s *Session) bool { rec, _ := s.Send(); return rec.Changed }

	t.Run("turn", func(t *testing.T) {
		_, _, s := partial(t)
		if err := s.Rotate(1, 90); err != nil {
			t.Fatal(err)
		}
		if changed(s) {
			t.Error("a turn marked the send changed")
		}
	})
	for _, tc := range []struct {
		name string
		do   func(*Session) error
	}{
		{"drop", func(s *Session) error { return s.Drop(2) }},
		{"add", func(s *Session) error { _, err := s.AddPage(bytes.NewReader(jpegBytes(t, 8, 8))); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, dir, s := partial(t)
			if err := tc.do(s); err != nil {
				t.Fatal(err)
			}
			if !changed(s) {
				t.Fatal("the send is not marked changed")
			}
			st2, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			got, err := st2.Get(s.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !changed(got) {
				t.Error("the mark did not survive a restart")
			}
			next, err := got.BeginSend("Invoice", 1, 1, sendNow)
			if err != nil || next.Changed {
				t.Errorf("next send = %+v, %v; want no mark", next, err)
			}
		})
	}
	t.Run("not partial", func(t *testing.T) {
		st, _ := newStore(t)
		s := newSession(t, st)
		addPages(t, s, 2)
		if err := s.Drop(1); err != nil {
			t.Fatal(err)
		}
		if _, err := s.BeginSend("Invoice", 1, 1, sendNow); err != nil {
			t.Fatal(err)
		}
		if err := s.Overdue(); err != nil {
			t.Fatal(err)
		}
		addPages(t, s, 1)
		if changed(s) {
			t.Error("an overdue send was marked changed")
		}
	})
	t.Run("a failed save", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("the root writes to a directory without write rights")
		}
		_, dir, s := partial(t)
		sd := filepath.Join(dir, "scans", s.ID)
		if err := os.Chmod(sd, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(sd, 0o700) })
		if err := s.Drop(1); err == nil {
			t.Fatal("Drop on a scan that cannot be written was taken")
		}
		if changed(s) {
			t.Error("a drop that failed marked the send changed")
		}
	})
}
