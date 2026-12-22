// SPDX-License-Identifier: AGPL-3.0-or-later

// Package paperless talks to Paperless-ngx.
package paperless

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// ReadToken returns the API token in the file at path, trimmed of surrounding
// whitespace. It follows a symlink and checks the file it points to. The file
// must exist, be a regular file, carry no group or other permission bit and
// not be empty. No error holds any part of the file's content.
func ReadToken(path string) (string, error) {
	fail := func(problem string) (string, error) {
		return "", fmt.Errorf("the Paperless token file %s %s; make it with install -m 0600 /dev/null %s && cat > %s, then paste the token, press Enter and Ctrl+D", path, problem, path, path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fail("cannot be read (" + reason(err) + ")")
	}
	if !info.Mode().IsRegular() {
		return fail("is not a regular file")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fail(fmt.Sprintf("has mode %04o and is open to others", info.Mode().Perm()))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fail("cannot be read (" + reason(err) + ")")
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return fail("is empty")
	}
	return token, nil
}

// reason is the system's words for err without the path it was given.
func reason(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}
