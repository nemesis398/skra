// SPDX-License-Identifier: AGPL-3.0-or-later

package paperless

import (
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Kind says what went wrong with a Paperless request, and so whether the
// request may have reached Paperless.
type Kind int

const (
	// Unreachable: nothing reached Paperless (DNS, connection refused, TLS,
	// or an answer that is not Paperless's).
	Unreachable Kind = iota + 1
	// TokenRefused: Paperless answered 401 or 403.
	TokenRefused
	// Refused: Paperless answered with a 4xx other than these and its reason.
	Refused
	// TooBig: the proxy in front of Paperless answered 413.
	TooBig
	// BadField: a document type or correspondent id does not exist.
	BadField
	// InDoubt: the request body had begun to go out and no answer came, so
	// Paperless may have it.
	InDoubt
)

var kindNames = map[Kind]string{
	Unreachable:  "unreachable",
	TokenRefused: "token refused",
	Refused:      "refused",
	TooBig:       "too big",
	BadField:     "bad field",
	InDoubt:      "in doubt",
}

func (k Kind) String() string {
	if s, ok := kindNames[k]; ok {
		return s
	}
	return "unknown"
}

// detailMax is how many characters of Paperless's message an Error keeps.
const detailMax = 200

// Error is a failed Paperless request. Field is document_type or
// correspondent for BadField. Detail is Paperless's message or the network's
// reason, shortened; it never holds a request or header value.
type Error struct {
	Kind   Kind
	Field  string
	Detail string
}

func (e *Error) Error() string {
	switch e.Kind {
	case Unreachable:
		return "Paperless does not answer at that host: at home, or with NetBird on, send again; or save to the folder."
	case TokenRefused:
		return "Paperless refused the token: make a new one on the profile page and write it to the token file."
	case Refused:
		if e.Detail == "" {
			return "Paperless refused it without a reason: save to the folder, or look in Paperless's log."
		}
		return "Paperless refused it and says: " + strings.TrimSuffix(e.Detail, ".") + "."
	case TooBig:
		return "The scan is too big for Paperless's door: save it to the folder, or send it in parts."
	case BadField:
		what := "document type"
		if e.Field == "correspondent" {
			what = "correspondent"
		}
		return "The " + what + " you picked no longer exists in Paperless: pick it again."
	case InDoubt:
		return "Paperless may have the file, but its answer was lost: skrá waits for it to appear."
	}
	return "Paperless failed in a way skrá does not know."
}

// statusDetail is the detail for an answer whose body is not Paperless's
// JSON, such as a proxy's HTML page: the status alone.
func statusDetail(status int) string {
	return strings.TrimSpace("Paperless answered " + strconv.Itoa(status) + " " + http.StatusText(status))
}

// newError builds an Error whose detail is one line, has token removed and
// is cut to detailMax characters on a rune boundary.
func newError(kind Kind, field, detail, token string) *Error {
	if token != "" {
		detail = strings.ReplaceAll(detail, token, "…")
	}
	detail = strings.Join(strings.Fields(detail), " ")
	if utf8.RuneCountInString(detail) > detailMax {
		detail = string([]rune(detail)[:detailMax-1]) + "…"
	}
	return &Error{Kind: kind, Field: field, Detail: detail}
}
