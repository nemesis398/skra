// SPDX-License-Identifier: AGPL-3.0-or-later

package folders

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestResolve(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	linkedReal := filepath.Join(base, "linked-real")
	linked := filepath.Join(base, "linked")
	outside := filepath.Join(base, "out")
	for _, d := range []string{
		filepath.Join(root, "sub"),
		filepath.Join(root, ".hidden"),
		filepath.Join(root, "a\nb"),
		filepath.Join(linkedReal, "sub"),
		outside,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		filepath.Join(base, "linked"):   linkedReal,
		filepath.Join(root, "out-link"): outside,
		filepath.Join(root, "in-link"):  filepath.Join(root, "sub"),
		filepath.Join(root, "loop"):     "loop",
		filepath.Join(root, "dangling"): filepath.Join(outside, "gone"),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	tree := Tree{Roots: []Root{
		{Name: "Home", Path: root},
		{Name: "Linked", Path: linked},
	}}

	tests := []struct {
		name    string
		path    string
		want    string
		wantErr bool
		outside bool
	}{
		{name: "the root itself", path: root, want: root},
		{name: "a folder in it", path: filepath.Join(root, "sub"), want: filepath.Join(root, "sub")},
		{name: "dot dot inside", path: root + "/sub/../sub", want: filepath.Join(root, "sub")},
		{name: "dot dot out", path: root + "/../out", wantErr: true, outside: true},
		{name: "a link out", path: filepath.Join(root, "out-link"), wantErr: true, outside: true},
		{name: "a link inside", path: filepath.Join(root, "in-link"), want: filepath.Join(root, "in-link")},
		{name: "a link loop", path: filepath.Join(root, "loop"), wantErr: true},
		{name: "a hidden folder", path: filepath.Join(root, ".hidden"), wantErr: true, outside: true},
		{name: "a file", path: filepath.Join(root, "file"), wantErr: true},
		{name: "a name with a newline", path: filepath.Join(root, "a\nb"), wantErr: true, outside: true},
		{name: "a root that is a link itself", path: filepath.Join(linked, "sub"), want: filepath.Join(linked, "sub")},
		{name: "a relative path", path: "sub", wantErr: true, outside: true},
		{name: "a file outside", path: filepath.Join(outside, "file"), wantErr: true, outside: true},
		{name: "nothing outside", path: filepath.Join(outside, "nope"), wantErr: true, outside: true},
		{name: "an empty path", path: "", wantErr: true, outside: true},
		{name: "nothing behind a link out", path: filepath.Join(root, "out-link", "nope"), wantErr: true, outside: true},
		{name: "below a file behind a link out", path: filepath.Join(root, "out-link", "file", "x"), wantErr: true, outside: true},
		{name: "a dangling link", path: filepath.Join(root, "dangling"), wantErr: true, outside: true},
		{name: "below a dangling link", path: filepath.Join(root, "dangling", "x"), wantErr: true, outside: true},
		{name: "the target of a root that is a link", path: filepath.Join(linkedReal, "sub"), want: filepath.Join(linkedReal, "sub")},
		{name: "another way to a root", path: "/proc/self/root" + filepath.Join(root, "sub"), wantErr: true, outside: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tree.Resolve(tt.path)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Resolve(%q) error = %v, want error %v", tt.path, err, tt.wantErr)
			}
			if err != nil {
				if tt.outside && !errors.Is(err, ErrOutside) {
					t.Errorf("Resolve(%q) error = %v, want ErrOutside", tt.path, err)
				}
				return
			}
			if got != tt.want {
				t.Errorf("Resolve(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

// A refusal tells no more than the person knows: a folder that is gone inside
// a root is gone, and the hidden folder behind a visible link is not named.
func TestRefusalsNameNoHiddenFolder(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".secret"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".secret", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	tree := Tree{Roots: []Root{{Name: "Home", Path: root}}}
	for _, path := range []string{"link", "link/nope"} {
		if _, err := tree.Resolve(filepath.Join(root, path)); err != ErrOutside {
			t.Errorf("Resolve(%q) error = %v, want ErrOutside and nothing else", path, err)
		}
	}
	for _, path := range []string{"nope", "nope/deeper"} {
		if _, err := tree.Resolve(filepath.Join(root, path)); !errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrOutside) {
			t.Errorf("Resolve(%q) error = %v, want one that says it is not there", path, err)
		}
	}
}

func TestFoldersNeedARoot(t *testing.T) {
	dir := t.TempDir()
	for _, tree := range []Tree{{}, {Roots: []Root{}}} {
		if _, err := tree.Resolve(dir); !errors.Is(err, ErrOutside) {
			t.Errorf("Resolve without roots: error = %v, want ErrOutside", err)
		}
		if _, _, err := tree.List(dir); !errors.Is(err, ErrOutside) {
			t.Errorf("List without roots: error = %v, want ErrOutside", err)
		}
		if _, err := tree.Make(dir, "new"); !errors.Is(err, ErrOutside) {
			t.Errorf("Make without roots: error = %v, want ErrOutside", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "new")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Make without roots created the folder: stat error = %v", err)
		}
	}
}

func TestSwappedLinkLeadsNowhere(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	inside := filepath.Join(root, "inside")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(filepath.Join(inside, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(inside, link); err != nil {
		t.Fatal(err)
	}
	tree := Tree{Roots: []Root{{Name: "Home", Path: root}}}

	got, err := tree.Resolve(link)
	if err != nil {
		t.Fatalf("Resolve before the swap: %v", err)
	}
	if got != link {
		t.Fatalf("Resolve before the swap = %q, want %q", got, link)
	}

	open, err := tree.Open(link)
	if err != nil {
		t.Fatalf("Open before the swap: %v", err)
	}
	defer open.Close()

	// Replace the link in one rename, as a race would see it.
	swap := filepath.Join(root, "swap")
	if err := os.Symlink(outside, swap); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(swap, link); err != nil {
		t.Fatal(err)
	}

	// A folder opened before the swap is still the one that was checked.
	if err := os.WriteFile(fmt.Sprintf("/proc/self/fd/%d/scan.pdf", open.Fd()), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(inside, "scan.pdf")); err != nil {
		t.Errorf("the file is not in the folder that was opened: %v", err)
	}
	if _, err := tree.Open(link); !errors.Is(err, ErrOutside) {
		t.Errorf("Open after the swap: error = %v, want ErrOutside", err)
	}

	for _, parent := range []string{link, got} {
		if _, err := tree.Make(parent, "new"); !errors.Is(err, ErrOutside) {
			t.Errorf("Make(%q, \"new\") after the swap: error = %v, want ErrOutside", parent, err)
		}
		if dirs, _, err := tree.List(parent); !errors.Is(err, ErrOutside) {
			t.Errorf("List(%q) after the swap: error = %v, dirs = %v, want ErrOutside", parent, err, dirs)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Make after the swap wrote outside the root: stat error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(inside, "new")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Make after the swap wrote into the old target: stat error = %v", err)
	}
}

func TestList(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{
		filepath.Join(root, "A"),
		filepath.Join(root, "b", "deeper"),
		filepath.Join(root, ".hidden"),
		filepath.Join(outside, "secret"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		filepath.Join(root, "in-link"):  filepath.Join(root, "b"),
		filepath.Join(root, "rel-link"): "b",
		filepath.Join(root, "out-link"): outside,
		filepath.Join(root, "loop"):     "loop",
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	tree := Tree{Roots: []Root{{Name: "Home", Path: root}}}

	dirs, more, err := tree.List(root)
	if err != nil {
		t.Fatalf("List(root): %v", err)
	}
	if want := []string{"A", "b", "in-link", "rel-link"}; !slices.Equal(dirs, want) {
		t.Errorf("List(root) = %v, want %v", dirs, want)
	}
	if more {
		t.Error("List(root) says there are more folders")
	}

	dirs, more, err = tree.List(filepath.Join(root, "b"))
	if err != nil {
		t.Fatalf("List(b): %v", err)
	}
	if want := []string{"deeper"}; !slices.Equal(dirs, want) || more {
		t.Errorf("List(b) = %v, more = %v, want %v", dirs, more, want)
	}

	if _, _, err := tree.List(filepath.Join(root, ".hidden")); !errors.Is(err, ErrOutside) {
		t.Errorf("List(hidden): error = %v, want ErrOutside", err)
	}
	if _, _, err := tree.List(filepath.Join(root, "file")); err == nil {
		t.Error("List(file): want an error")
	}
	if _, _, err := tree.List(""); !errors.Is(err, ErrOutside) {
		t.Errorf("List(\"\"): error = %v, want ErrOutside", err)
	}
}

func TestListLimit(t *testing.T) {
	root := t.TempDir()
	for i := range 501 {
		name := filepath.Join(root, "d"+string(rune('a'+i/26))+string(rune('a'+i%26)))
		if err := os.Mkdir(name, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tree := Tree{Roots: []Root{{Name: "Home", Path: root}}}
	dirs, more, err := tree.List(root)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(dirs) != 500 || !more {
		t.Errorf("List returned %d folders, more = %v, want 500 and true", len(dirs), more)
	}
}

func TestMake(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	sub := filepath.Join(root, "sub")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{sub, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tree := Tree{Roots: []Root{{Name: "Home", Path: root}}}

	got, err := tree.Make(root, "Fresh")
	if err != nil {
		t.Fatalf("Make(root, Fresh): %v", err)
	}
	want := filepath.Join(root, "Fresh")
	if got != want {
		t.Errorf("Make(root, Fresh) = %q, want %q", got, want)
	}
	if info, err := os.Stat(want); err != nil || !info.IsDir() {
		t.Errorf("Make did not make the folder: info = %v, err = %v", info, err)
	}

	got, err = tree.Make(sub, "deeper")
	if err != nil {
		t.Fatalf("Make(sub, deeper): %v", err)
	}
	if want := filepath.Join(sub, "deeper"); got != want {
		t.Errorf("Make(sub, deeper) = %q, want %q", got, want)
	}

	if _, err := tree.Make(root, "Fresh"); err == nil {
		t.Error("Make over an existing folder: want an error")
	}
	for _, name := range []string{"", ".", "..", ".hidden", "a/b", "a\nb"} {
		if _, err := tree.Make(root, name); err == nil {
			t.Errorf("Make(root, %q): want an error", name)
		}
	}
	if _, err := tree.Make(outside, "new"); !errors.Is(err, ErrOutside) {
		t.Errorf("Make(outside, new): error = %v, want ErrOutside", err)
	}
	if _, err := tree.Make(filepath.Join(root, "nope"), "new"); err == nil {
		t.Error("Make in a folder that is not there: want an error")
	}
}
