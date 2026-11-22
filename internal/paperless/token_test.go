// SPDX-License-Identifier: AGPL-3.0-or-later

package paperless

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadToken(t *testing.T) {
	const secret = "secret-token-value"
	tests := []struct {
		name    string
		setup   func(t *testing.T, dir string) string
		want    string
		wantErr bool
	}{
		{"missing", func(t *testing.T, dir string) string { return filepath.Join(dir, "none") }, "", true},
		{"empty", file("", 0o600), "", true},
		{"whitespace only", file(" \n\t\n", 0o600), "", true},
		{"group readable", file(secret, 0o640), "", true},
		{"other readable", file(secret, 0o604), "", true},
		{"group writable", file(secret, 0o620), "", true},
		{"directory", func(t *testing.T, dir string) string {
			p := filepath.Join(dir, "d")
			if err := os.Mkdir(p, 0o700); err != nil {
				t.Fatal(err)
			}
			return p
		}, "", true},
		{"symlink to 0600 file", func(t *testing.T, dir string) string {
			target := file(secret+"\n", 0o600)(t, dir)
			link := filepath.Join(dir, "link")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			return link
		}, secret, false},
		{"symlink to 0644 file", func(t *testing.T, dir string) string {
			target := file(secret, 0o644)(t, dir)
			link := filepath.Join(dir, "link")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			return link
		}, "", true},
		{"trimmed", file("abc123\n", 0o600), "abc123", false},
		{"0400", file("abc123", 0o400), "abc123", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := tc.setup(t, t.TempDir())
			got, err := ReadToken(path)
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("ReadToken: %v", err)
				}
				if got != tc.want {
					t.Errorf("token = %q, want %q", got, tc.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("ReadToken(%q) = %q, nil", path, got)
			}
			if got != "" {
				t.Errorf("token = %q on error", got)
			}
			msg := err.Error()
			for _, want := range []string{
				path,
				"install -m 0600 /dev/null " + path,
				"rbw get 'Paperless - API token' mboehme > " + path,
			} {
				if !strings.Contains(msg, want) {
					t.Errorf("error %q lacks %q", msg, want)
				}
			}
			if strings.Contains(msg, secret) {
				t.Errorf("error %q leaks the token", msg)
			}
		})
	}
}

// file returns a setup that writes content to a new file with mode.
func file(content string, mode os.FileMode) func(t *testing.T, dir string) string {
	return func(t *testing.T, dir string) string {
		t.Helper()
		p := filepath.Join(dir, "token")
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
}
