// SPDX-License-Identifier: AGPL-3.0-or-later

package scan

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func needPDFText(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("pdftotext is not installed; skipping")
	}
}

func pdfText(t *testing.T, doc []byte) string {
	t.Helper()
	cmd := exec.Command("pdftotext", "-", "-")
	cmd.Stdin = bytes.NewReader(doc)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("pdftotext: %v", err)
	}
	return string(out)
}

// only gives every page the same words.
func only(words []Word) func(Page) ([]Word, error) {
	return func(Page) ([]Word, error) { return words, nil }
}

func pdfContents(t *testing.T, doc []byte) []string {
	t.Helper()
	re := regexp.MustCompile(`(?s)<< /Length \d+ >>\nstream\n(.*?)\nendstream`)
	ms := re.FindAllSubmatch(doc, -1)
	if len(ms) == 0 {
		t.Fatalf("no content stream in PDF:\n%s", doc)
	}
	var out []string
	for _, m := range ms {
		out = append(out, string(m[1]))
	}
	return out
}

func TestSearchablePDF(t *testing.T) {
	needPDFText(t)
	files := map[string][]byte{"a": grayJPEG(t, 8, 6)}
	pages := []Page{{File: "a", Width: 2480, Height: 3508, DPI: 300}}
	words := []Word{
		{Text: "Grüße", X: 0.10, Y: 0.10, W: 0.12, H: 0.035},
		{Text: "Müller", X: 0.23, Y: 0.10, W: 0.12, H: 0.035},
		{Text: "Zweite", X: 0.10, Y: 0.25, W: 0.12, H: 0.035},
		{Text: "Zeile", X: 0.23, Y: 0.25, W: 0.10, H: 0.035},
	}
	var doc bytes.Buffer
	err := writeSearchablePDF(&doc, pages, func(p Page) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(files[p.File])), nil
	}, only(words))
	if err != nil {
		t.Fatal(err)
	}
	b := doc.Bytes()
	for _, want := range []string{"/BaseFont /Helvetica", "/Encoding /WinAnsiEncoding", "3 Tr", "/Font << /F1 "} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("PDF lacks %q", want)
		}
	}
	got := pdfText(t, b)
	if !strings.Contains(got, "Grüße") || !strings.Contains(got, "Müller") {
		t.Errorf("pdftotext did not find the umlauts:\n%s", got)
	}
	if !strings.Contains(got, "Grüße Müller") || !strings.Contains(got, "Zweite Zeile") {
		t.Errorf("pdftotext did not find the lines:\n%s", got)
	}
	if strings.Index(got, "Grüße") > strings.Index(got, "Zweite") {
		t.Errorf("words are not in reading order:\n%s", got)
	}

	// A character outside WinAnsi becomes ?, and parentheses and a backslash
	// are escaped.
	words = []Word{
		{Text: "中文", X: 0.1, Y: 0.1, W: 0.1, H: 0.04},
		{Text: `a(b)\c`, X: 0.1, Y: 0.3, W: 0.2, H: 0.04},
		{Text: "", X: 0.1, Y: 0.5, W: 0.1, H: 0.04},
		{Text: "draußen", X: 0.1, Y: 0.7, W: 0.2, H: 0.04},
	}
	doc.Reset()
	if err := writeSearchablePDF(&doc, pages, func(p Page) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(files[p.File])), nil
	}, only(words)); err != nil {
		t.Fatal(err)
	}
	got = pdfText(t, doc.Bytes())
	if !strings.Contains(got, "?") || !strings.Contains(got, "draußen") {
		t.Errorf("encoding is wrong:\n%s", got)
	}
	if !strings.Contains(got, `a(b)\c`) {
		t.Errorf("escapes are wrong:\n%s", got)
	}
}

func TestPDFWithoutTextIsUnchanged(t *testing.T) {
	files := map[string][]byte{"a": jpegBytes(t, 8, 6)}
	pages := []Page{{File: "a", Width: 8, Height: 6, DPI: 300}}
	const golden = "JVBERi0xLjQKJeLjz9MKMyAwIG9iago8PCAvVHlwZSAvWE9iamVjdCAvU3VidHlwZSAvSW1hZ2UgL1dpZHRoIDggL0hlaWdodCA2IC9Db2xvclNwYWNlIC9EZXZpY2VSR0IgL0JpdHNQZXJDb21wb25lbnQgOCAvRmlsdGVyIC9EQ1REZWNvZGUgL0xlbmd0aCA0IDAgUiA+PgpzdHJlYW0K/9j/2wCEAAgGBgcGBQgHBwcJCQgKDBQNDAsLDBkSEw8UHRofHh0aHBwgJC4nICIsIxwcKDcpLDAxNDQ0Hyc5PTgyPC4zNDIBCQkJDAsMGA0NGDIhHCEyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMv/AABEIAAYACAMBIgACEQEDEQH/xAGiAAABBQEBAQEBAQAAAAAAAAAAAQIDBAUGBwgJCgsQAAIBAwMCBAMFBQQEAAABfQECAwAEEQUSITFBBhNRYQcicRQygZGhCCNCscEVUtHwJDNicoIJChYXGBkaJSYnKCkqNDU2Nzg5OkNERUZHSElKU1RVVldYWVpjZGVmZ2hpanN0dXZ3eHl6g4SFhoeIiYqSk5SVlpeYmZqio6Slpqeoqaqys7S1tre4ubrCw8TFxsfIycrS09TV1tfY2drh4uPk5ebn6Onq8fLz9PX29/j5+gEAAwEBAQEBAQEBAQAAAAAAAAECAwQFBgcICQoLEQACAQIEBAMEBwUEBAABAncAAQIDEQQFITEGEkFRB2FxEyIygQgUQpGhscEJIzNS8BVictEKFiQ04SXxFxgZGiYnKCkqNTY3ODk6Q0RFRkdISUpTVFVWV1hZWmNkZWZnaGlqc3R1dnd4eXqCg4SFhoeIiYqSk5SVlpeYmZqio6Slpqeoqaqys7S1tre4ubrCw8TFxsfIycrS09TV1tfY2dri4+Tl5ufo6ery8/T19vf4+fr/2gAMAwEAAhEDEQA/APn+iiigD//ZCmVuZHN0cmVhbQplbmRvYmoKNCAwIG9iago1OTcKZW5kb2JqCjUgMCBvYmoKPDwgL0xlbmd0aCAzMiA+PgpzdHJlYW0KcSAxLjkyIDAgMCAxLjQ0IDAgMCBjbSAvSW0wIERvIFEKZW5kc3RyZWFtCmVuZG9iago2IDAgb2JqCjw8IC9UeXBlIC9QYWdlIC9QYXJlbnQgMiAwIFIgL01lZGlhQm94IFswIDAgMS45MiAxLjQ0XSAvUmVzb3VyY2VzIDw8IC9YT2JqZWN0IDw8IC9JbTAgMyAwIFIgPj4gPj4gL0NvbnRlbnRzIDUgMCBSID4+CmVuZG9iagoyIDAgb2JqCjw8IC9UeXBlIC9QYWdlcyAvS2lkcyBbNiAwIFIgXSAvQ291bnQgMSA+PgplbmRvYmoKMSAwIG9iago8PCAvVHlwZSAvQ2F0YWxvZyAvUGFnZXMgMiAwIFIgPj4KZW5kb2JqCnhyZWYKMCA3CjAwMDAwMDAwMDAgNjU1MzUgZiAKMDAwMDAwMTA2OCAwMDAwMCBuIAowMDAwMDAxMDEwIDAwMDAwIG4gCjAwMDAwMDAwMTUgMDAwMDAgbiAKMDAwMDAwMDc3NyAwMDAwMCBuIAowMDAwMDAwNzk2IDAwMDAwIG4gCjAwMDAwMDA4NzggMDAwMDAgbiAKdHJhaWxlcgo8PCAvU2l6ZSA3IC9Sb290IDEgMCBSID4+CnN0YXJ0eHJlZgoxMTE3CiUlRU9GCg=="
	want, err := base64.StdEncoding.DecodeString(golden)
	if err != nil {
		t.Fatal(err)
	}
	open := func(p Page) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(files[p.File])), nil
	}
	var doc bytes.Buffer
	if err := WritePDF(&doc, pages, open); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(doc.Bytes(), want) {
		t.Errorf("PDF without text changed (%d bytes, want %d)", doc.Len(), len(want))
	}
	doc.Reset()
	if err := writeSearchablePDF(&doc, pages, open, only(nil)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(doc.Bytes(), want) {
		t.Error("a page without words changed the PDF")
	}
}

// parseTextPlace returns the first word's text and where its Td point lands in
// the page content space, applying the content stream's cm matrix.
func parseTextPlace(t *testing.T, content string) (text string, x, y float64) {
	t.Helper()
	if i := strings.Index(content, "/Im0 Do Q"); i >= 0 {
		content = content[i+len("/Im0 Do Q"):]
	}
	cm := regexp.MustCompile(`q ([0-9.-]+) ([0-9.-]+) ([0-9.-]+) ([0-9.-]+) ([0-9.-]+) ([0-9.-]+) cm`).FindStringSubmatch(content)
	a, b, c, d, e, f := 1.0, 0.0, 0.0, 1.0, 0.0, 0.0
	if cm != nil {
		a, _ = strconv.ParseFloat(cm[1], 64)
		b, _ = strconv.ParseFloat(cm[2], 64)
		c, _ = strconv.ParseFloat(cm[3], 64)
		d, _ = strconv.ParseFloat(cm[4], 64)
		e, _ = strconv.ParseFloat(cm[5], 64)
		f, _ = strconv.ParseFloat(cm[6], 64)
	}
	td := regexp.MustCompile(`BT 3 Tr /F1 [0-9.]+ Tf [0-9.]+ Tz ([0-9.-]+) ([0-9.-]+) Td \((.*?)\) Tj ET`).FindStringSubmatch(content)
	if td == nil {
		t.Fatalf("no text in content stream:\n%s", content)
	}
	tx, _ := strconv.ParseFloat(td[1], 64)
	ty, _ := strconv.ParseFloat(td[2], 64)
	return strings.TrimSpace(td[3]), a*tx + c*ty + e, b*tx + d*ty + f
}

func rotateBackPoint(X, Y float64, deg int) (float64, float64) {
	switch deg {
	case 90:
		return Y, 1 - X
	case 180:
		return 1 - X, 1 - Y
	case 270:
		return 1 - Y, X
	}
	return X, Y
}

func TestSearchablePDFTurns(t *testing.T) {
	files := map[string][]byte{"a": grayJPEG(t, 8, 6)}
	words := []Word{
		{Text: "Erste", X: 0.10, Y: 0.10, W: 0.12, H: 0.035},
		{Text: "Zeile", X: 0.23, Y: 0.10, W: 0.12, H: 0.035},
		{Text: "Zweite", X: 0.10, Y: 0.30, W: 0.12, H: 0.035},
	}
	for _, deg := range []int{0, 90, 180, 270} {
		t.Run(fmt.Sprintf("rotate%d", deg), func(t *testing.T) {
			p := Page{File: "a", Width: 2480, Height: 3508, DPI: 300, Rotate: deg}
			var doc bytes.Buffer
			err := writeSearchablePDF(&doc, []Page{p}, func(Page) (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(files["a"])), nil
			}, only(words))
			if err != nil {
				t.Fatal(err)
			}
			contents := pdfContents(t, doc.Bytes())
			var content string
			for _, c := range contents {
				if strings.Contains(c, "3 Tr") {
					content = c
					break
				}
			}
			if content == "" {
				t.Fatalf("no text content stream")
			}
			text, cx, cy := parseTextPlace(t, content)
			if text != "Erste" {
				t.Errorf("first word is %q, want Erste", text)
			}
			const wPt, hPt = 2480 * 72.0 / 300, 3508 * 72.0 / 300
			// The word's box in fractions of the page as shown.
			w := words[0]
			ex, ey := rotateBackPoint(w.X, w.Y+w.H, deg)
			wantX, wantY := ex*wPt, (1-ey)*hPt
			if math.Abs(cx-wantX) > 0.02 || math.Abs(cy-wantY) > 0.02 {
				t.Errorf("word lands at %.2f, %.2f in content, want %.2f, %.2f", cx, cy, wantX, wantY)
			}
			if _, err := exec.LookPath("pdftotext"); err == nil {
				got := pdfText(t, doc.Bytes())
				fields := strings.Fields(got)
				want := []string{"Erste", "Zeile", "Zweite"}
				if len(fields) < len(want) || strings.Join(fields[:3], " ") != strings.Join(want, " ") {
					t.Errorf("pdftotext gave %q, want %q in order", got, want)
				}
			}
		})
	}
}

func TestSaveSearchable(t *testing.T) {
	st, _ := newStore(t)
	s := newSession(t, st)
	addPages(t, s, 3)
	folder := t.TempDir()
	read := func(p Page) ([]Word, error) {
		if p.File == "002.jpg" {
			return nil, nil
		}
		return []Word{{Text: "Seite " + p.File, X: 0.1, Y: 0.1, W: 0.2, H: 0.05}}, nil
	}
	paths, err := SaveSearchable(s, folder, "Search", "pdf", [][]Page{s.OutPages()}, nil, saveNow, read)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if len(paths) != 1 {
		t.Fatalf("paths = %v, want one", paths)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("/BaseFont /Helvetica")) {
		t.Error("PDF has no font")
	}
	contents := pdfContents(t, data)
	if len(contents) != 3 {
		t.Fatalf("%d content streams, want 3", len(contents))
	}
	if strings.Contains(contents[1], "3 Tr") {
		t.Error("the page without words got text")
	}
	if !strings.Contains(contents[0], "3 Tr") || !strings.Contains(contents[2], "3 Tr") {
		t.Error("a page with words has no text")
	}
	// An error of the reading ends the save.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dir := t.TempDir()
	_, err = SaveSearchable(s, dir, "Cancel", "pdf", [][]Page{s.OutPages()}, nil, saveNow, func(Page) ([]Word, error) { return nil, ctx.Err() })
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if ents, _ := filepath.Glob(filepath.Join(dir, "*")); len(ents) != 0 {
		t.Errorf("a canceled save left %v", ents)
	}
}
