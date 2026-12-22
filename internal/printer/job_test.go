// SPDX-License-Identifier: AGPL-3.0-or-later

package printer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nemesis398/skra/internal/ipp"
)

// groups is an IPP message with a job and a printer group, which a request encodes
// in the same way.
func groups(job, printer []ipp.Attr) []byte {
	return ipp.NewRequest(0).Job(job...).Printer(printer...).Encode()
}

func fakePrinter(t *testing.T, do http.HandlerFunc) (deviceURI string) {
	t.Helper()
	srv := httptest.NewServer(do)
	t.Cleanup(srv.Close)
	return "ipp" + strings.TrimPrefix(srv.URL, "http") + "/ipp/print"
}

func TestSend(t *testing.T) {
	doc := bytes.Repeat([]byte("raster"), 5000)
	var got []byte
	uri := fakePrinter(t, func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		if r.ContentLength != int64(len(got)) || r.URL.Path != "/ipp/print" || r.Header.Get("Content-Type") != "application/ipp" {
			t.Errorf("request: %v bytes announced, %d sent, to %s as %s", r.ContentLength, len(got), r.URL.Path, r.Header.Get("Content-Type"))
		}
		w.Write(groups([]ipp.Attr{ipp.Int("job-id", 243), ipp.Enum("job-state", 5)}, nil))
	})
	attrs := []ipp.Attr{ipp.Enum("print-quality", 5)}
	id, err := new(Direct).Send(context.Background(), uri, "skra", "a card", "image/pwg-raster", attrs, doc)
	if err != nil || id != 243 {
		t.Fatalf("Send = %d, %v", id, err)
	}
	if !bytes.HasSuffix(got, doc) {
		t.Error("the document is not at the end of the request")
	}
	res, err := ipp.Decode(got)
	if err != nil {
		t.Fatal(err)
	}
	op, job := res.Of(ipp.GroupOperation)[0], res.Of(ipp.GroupJob)
	if res.Status != ipp.OpPrintJob || op.String("job-name") != "a card" || op.String("document-format") != "image/pwg-raster" {
		t.Errorf("operation %#x: %+v", res.Status, op)
	}
	if v, ok := op.Bool("ipp-attribute-fidelity"); !ok || !v {
		t.Error("the printer may change what it is told")
	}
	if len(job) != 1 {
		t.Fatalf("job groups: %+v", job)
	}
	if v, _ := job[0].Int("print-quality"); v != 5 {
		t.Errorf("job attributes: %+v", job[0])
	}
}

func TestSendRefused(t *testing.T) {
	refused := ipp.NewRequest(0x040b).Encode() // attributes or values not supported
	uri := fakePrinter(t, func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body); w.Write(refused) })
	var status *ipp.StatusError
	if _, err := new(Direct).Send(context.Background(), uri, "skra", "a card", "image/pwg-raster", nil, []byte("x")); !errors.As(err, &status) || status.Status != 0x040b {
		t.Errorf("Send = %v, want the printer's status", err)
	}
	for _, own := range []string{"ipp://localhost/printers/a", "ipp://127.0.0.1:631/printers/a"} {
		if _, err := new(Direct).Send(context.Background(), own, "skra", "a card", "image/pwg-raster", nil, nil); !errors.Is(err, ErrOwnQueue) {
			t.Errorf("Send to %s = %v, want ErrOwnQueue", own, err)
		}
	}
	if _, err := new(Direct).Send(context.Background(), "usb://Brother/MFC", "skra", "a card", "image/pwg-raster", nil, nil); err == nil {
		t.Error("a USB printer has no address to send to")
	}
}

// TestSendUnsure: only a printer that got nothing, or that said no, is known not to
// print.
func TestSendUnsure(t *testing.T) {
	send := func(uri string) error {
		_, err := new(Direct).Send(context.Background(), uri, "skra", "a card", "image/pwg-raster", nil, []byte("x"))
		return err
	}
	breaks := fakePrinter(t, func(_ http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		panic(http.ErrAbortHandler)
	})
	noNumber := fakePrinter(t, func(w http.ResponseWriter, _ *http.Request) { w.Write(groups(nil, nil)) })
	for _, uri := range []string{breaks, noNumber} {
		if err := send(uri); !errors.Is(err, ErrUnsure) {
			t.Errorf("Send = %v, want ErrUnsure", err)
		}
	}
	gone := httptest.NewServer(nil)
	gone.Close()
	refused := fakePrinter(t, func(w http.ResponseWriter, _ *http.Request) { w.Write(ipp.NewRequest(0x040b).Encode()) })
	for _, uri := range []string{"ipp" + strings.TrimPrefix(gone.URL, "http"), refused} {
		if err := send(uri); err == nil || errors.Is(err, ErrUnsure) {
			t.Errorf("Send = %v, want an error that is sure", err)
		}
	}
}

func TestCancel(t *testing.T) {
	uri := fakePrinter(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		req, err := ipp.Decode(raw)
		if err != nil {
			t.Error(err)
			return
		}
		if id, _ := req.Of(ipp.GroupOperation)[0].Int("job-id"); req.Status != ipp.OpCancelJob || id != 230 {
			t.Errorf("operation %#x for job %d", req.Status, id)
		}
		w.Write(groups(nil, nil))
	})
	if err := new(Direct).Cancel(context.Background(), uri, "skra", 230); err != nil {
		t.Error(err)
	}
}

func TestJobState(t *testing.T) {
	uri := fakePrinter(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		req, err := ipp.Decode(raw)
		if err != nil {
			t.Error(err)
			return
		}
		if req.Status == ipp.OpGetJobAttributes {
			if id, _ := req.Of(ipp.GroupOperation)[0].Int("job-id"); id != 230 {
				t.Errorf("asked about job %d", id)
			}
			w.Write(groups([]ipp.Attr{ipp.Enum("job-state", 6)}, nil))
			return
		}
		w.Write(groups(nil, []ipp.Attr{ipp.Keyword("printer-state-reasons", "media-empty-error", "media-needed-error")}))
	})
	mute := fakePrinter(t, func(w http.ResponseWriter, _ *http.Request) { w.Write(groups(nil, nil)) })
	if _, err := new(Direct).JobState(context.Background(), mute, "skra", 230); !errors.Is(err, ErrNoState) {
		t.Errorf("an answer without a state: %v", err)
	}
	j, err := new(Direct).JobState(context.Background(), uri, "skra", 230)
	if err != nil || j.State != 6 || len(j.Reasons) != 2 || j.Reasons[1] != "media-needed-error" {
		t.Errorf("JobState = %+v, %v", j, err)
	}
}
