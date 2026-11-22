// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nemesis398/skra/internal/paperless"
	"github.com/nemesis398/skra/internal/scan"
)

const (
	// paperlessListTTL is how long the account and the two lists of the
	// save row are kept before Paperless is asked again.
	paperlessListTTL = 5 * time.Minute
	// paperlessTimeout bounds one question to Paperless outside the upload.
	paperlessTimeout = 10 * time.Second
	// uploadTimeout bounds the upload of one scan.
	uploadTimeout = 10 * time.Minute
	// sendWaitCap is how long after its upload began a send waits for
	// Paperless to file the document.
	sendWaitCap = 30 * time.Minute
	// A wait looks for the document after sendPollFirst, then twice as
	// long each time, up to sendPollMax.
	sendPollFirst = 2 * time.Second
	sendPollMax   = 30 * time.Second
	// paperlessMaxRunes is Paperless's limit on a title and a name.
	paperlessMaxRunes = 128
	// filedKept is how many filed sends the scan fragment shows.
	filedKept = 5
)

const (
	sentText        = "Sent to Paperless, waiting for it to file the document."
	badIDText       = "Pick the document type and the correspondent again."
	overdueFormat   = "Paperless took the file at %s but has not filed it. Look in Paperless before you send it again."
	sendFailedText  = "Could not send the scan: "
	sendBrokenText  = "Could not send the scan. Try again."
	corrInDoubtText = "Paperless may not have made the correspondent: send again, and skrá looks the name up first."
)

// errOverdue ends a wait that reached the cap.
var errOverdue = errors.New("the send is overdue")

// waitEnding, when a test sets it, runs in a wait that went overdue once it
// recorded that, so the test can send again as the wait ends.
var waitEnding func()

// paperlessLists is what the save row offers: the account and the lists, as
// fetched at a time.
type paperlessLists struct {
	at                    time.Time
	account               string
	types, correspondents []paperless.Item
}

// paperlessView is the save row's Paperless part. Err is why Paperless gave
// no lists, empty when it did.
type paperlessView struct {
	Host, Account, Err    string
	Types, Correspondents []paperless.Item
}

// filedSend is a send that Paperless filed, with the page of its document.
type filedSend struct{ Title, URL string }

func (s *Server) paperlessRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /scan/paperless", s.paperlessForm)
	mux.HandleFunc("POST /scan/{id}/send", s.sendScan)
}

// paperlessHost is the host of the configured Paperless, for the save row.
func (s *Server) paperlessHost() string {
	if s.cfg.Paperless == nil {
		return ""
	}
	if u, err := url.Parse(s.cfg.Paperless.URL); err == nil {
		return u.Host
	}
	return ""
}

// lists is the account and the lists, from the cache while they are fresh.
// A failure is not kept, so the next request asks again.
func (s *Server) lists(ctx context.Context) (*paperlessLists, error) {
	s.plMu.Lock()
	l := s.plLists
	s.plMu.Unlock()
	if l != nil && s.now().Sub(l.at) < paperlessListTTL {
		return l, nil
	}
	ctx, cancel := context.WithTimeout(ctx, paperlessTimeout)
	defer cancel()
	p := s.deps.Paperless
	l = &paperlessLists{at: s.now()}
	var err error
	if l.account, err = p.Account(ctx); err != nil {
		return nil, err
	}
	if l.types, err = p.DocumentTypes(ctx); err != nil {
		return nil, err
	}
	if l.correspondents, err = p.Correspondents(ctx); err != nil {
		return nil, err
	}
	s.plMu.Lock()
	s.plLists = l
	s.plMu.Unlock()
	return l, nil
}

// dropLists forgets the lists, so the next request fetches them again.
func (s *Server) dropLists() {
	s.plMu.Lock()
	s.plLists = nil
	s.plMu.Unlock()
}

// paperlessForm answers the save row's Paperless part. It is a request of
// its own, so a Paperless that is slow or away does not hold the Scan tab.
func (s *Server) paperlessForm(w http.ResponseWriter, r *http.Request) {
	if s.deps.Paperless == nil {
		http.NotFound(w, r)
		return
	}
	v := paperlessView{Host: s.paperlessHost()}
	if l, err := s.lists(r.Context()); err != nil {
		v.Err = sendErrText(err)
	} else {
		v.Account, v.Types, v.Correspondents = l.account, l.types, l.correspondents
	}
	s.fragment(w, "paperless", v, renderFailedText)
}

// sendErrText is the sentence for a failed Paperless request.
func sendErrText(err error) string {
	var pe *paperless.Error
	if errors.As(err, &pe) {
		return pe.Error()
	}
	return sendFailedText + err.Error()
}

// cutRunes cuts s to at most n runes.
func cutRunes(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

// sendTitle is the title a send gives the document: the typed one, or the
// date and time of now, cut to Paperless's limit.
func sendTitle(typed string, now time.Time) string {
	t := strings.TrimSpace(typed)
	if t == "" {
		t = "Scan " + now.Format("2006-01-02 15:04")
	}
	return cutRunes(t, paperlessMaxRunes)
}

// formID reads an id field of the send form: empty is 0, which is not sent.
func formID(v string) (int, bool) {
	if v = strings.TrimSpace(v); v == "" {
		return 0, true
	}
	id, err := strconv.Atoi(v)
	return id, err == nil && id > 0
}

// sendDetail is what an event of a send says about it.
func sendDetail(title string, n int, id string) string {
	return title + " · " + plural(n, "page", "pages") + " · scan " + id
}

// sendScan sends the scan to Paperless as one PDF and starts the wait for
// the document. The claim holds the scan for the upload only; the send in
// the session locks it after that. A send refused before anything could
// reach Paperless unlocks the scan again.
func (s *Server) sendScan(w http.ResponseWriter, r *http.Request) {
	if s.deps.Paperless == nil {
		http.NotFound(w, r)
		return
	}
	sess, unclaim, ok := s.claimSend(w, r.PathValue("id"))
	if !ok {
		return
	}
	// Released once, as the claim may be another request's after that.
	var once sync.Once
	release := func() { once.Do(unclaim) }
	defer release()
	n := len(sess.PageList())
	if n == 0 {
		scanReply(w, http.StatusBadRequest, noPagesText, "need")
		return
	}
	title := sendTitle(r.PostFormValue("title"), s.now())
	detail := sendDetail(title, n, sess.ID)
	docType, ok1 := formID(r.PostFormValue("document_type"))
	corr, ok2 := formID(r.PostFormValue("correspondent"))
	if !ok1 || !ok2 {
		scanReply(w, http.StatusBadRequest, badIDText, "need")
		return
	}
	if name := cutRunes(strings.TrimSpace(r.PostFormValue("correspondent_new")), paperlessMaxRunes); name != "" && corr == 0 {
		ctx, cancel := context.WithTimeout(r.Context(), paperlessTimeout)
		item, err := s.deps.Paperless.CreateCorrespondent(ctx, name)
		cancel()
		var pe *paperless.Error
		switch {
		case errors.As(err, &pe) && pe.Kind == paperless.InDoubt:
			// Nothing was uploaded, so there is nothing to wait for.
			s.record(r, "scan.send", "Paperless", detail, errors.New(corrInDoubtText))
			scanReply(w, http.StatusBadGateway, corrInDoubtText, "away")
			return
		case err != nil:
			s.sendRefused(w, r, err, detail)
			return
		}
		corr = item.ID
		s.dropLists()
	}
	send, err := sess.BeginSend(title, docType, corr, s.now())
	switch {
	case errors.Is(err, scan.ErrSending):
		scanReply(w, http.StatusConflict, err.Error(), "need")
		return
	case errors.Is(err, scan.ErrGone):
		s.forget(sess.ID)
		scanReply(w, http.StatusNotFound, scanGoneText, "need")
		return
	case err != nil:
		log.Printf("skra: recording the send of scan %s: %v", sess.ID, err)
		scanReply(w, http.StatusInternalServerError, sendBrokenText, "bad")
		return
	}
	task, err := s.upload(sess, send)
	var pe *paperless.Error
	switch {
	case err == nil:
		if err := sess.Accept(task); err != nil {
			log.Printf("skra: recording the task of scan %s: %v", sess.ID, err)
		}
		s.startWait(sess, send)
		release()
		s.hub.Refresh()
		scanReply(w, http.StatusOK, sentText, "")
	case errors.As(err, &pe) && pe.Kind == paperless.InDoubt:
		s.startWait(sess, send)
		release()
		s.hub.Refresh()
		scanReply(w, http.StatusAccepted, pe.Error(), "away")
	default:
		if err := sess.CancelSend(); err != nil {
			log.Printf("skra: calling off the send of scan %s: %v", sess.ID, err)
		}
		s.sendRefused(w, r, err, detail)
	}
}

// upload streams the PDF of the scan to Paperless through a pipe, so the
// PDF is never all in memory. It does not end with the request: a tab that
// closes during the upload leaves the send to the wait.
func (s *Server) upload(sess *scan.Session, send scan.Send) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), uploadTimeout)
	defer cancel()
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(scan.WritePDFOf(sess, pw)) }()
	defer pr.Close() // ends the writer when the upload stopped reading
	return s.deps.Paperless.Upload(ctx, paperless.Upload{FileName: send.FileName, Title: send.Title,
		DocumentType: send.DocumentType, Correspondent: send.Correspondent}, pr)
}

// sendRefused answers a send that reached no document, and records it.
func (s *Server) sendRefused(w http.ResponseWriter, r *http.Request, err error, detail string) {
	msg, status, class := sendErrText(err), http.StatusInternalServerError, "bad"
	var pe *paperless.Error
	if errors.As(err, &pe) {
		status = http.StatusBadGateway
		switch pe.Kind {
		case paperless.TooBig:
			status = http.StatusRequestEntityTooLarge
		case paperless.Unreachable, paperless.InDoubt:
			class = "away"
		case paperless.BadField:
			s.dropLists()
			class = "need"
		}
	} else {
		log.Printf("skra: sending a scan to Paperless: %v", err)
	}
	s.record(r, "scan.send", "Paperless", detail, errors.New(msg))
	scanReply(w, status, msg, class)
}

// sendWait is one wait for Paperless to file a send: it looks with find
// until find finds it, refuses the token, or the cap after at has passed.
// It looks once before it checks the cap, so a wait resumed after the cap
// still looks once.
type sendWait struct {
	find func(ctx context.Context) (id int, found bool, err error)
	at   time.Time
	now  func() time.Time
}

// run returns the document's id, or errOverdue, the token's refusal, or the
// end of ctx.
func (sw sendWait) run(ctx context.Context) (int, error) {
	deadline := sw.at.Add(sendWaitCap)
	every := sendPollFirst
	for {
		fctx, cancel := context.WithTimeout(ctx, paperlessTimeout)
		id, found, err := sw.find(fctx)
		cancel()
		var pe *paperless.Error
		switch {
		case found:
			return id, nil
		case ctx.Err() != nil:
			return 0, ctx.Err()
		case errors.As(err, &pe) && pe.Kind == paperless.TokenRefused:
			return 0, err
		}
		left := deadline.Sub(sw.now())
		if left <= 0 {
			return 0, errOverdue
		}
		t := time.NewTimer(min(every, left))
		select {
		case <-ctx.Done():
			t.Stop()
			return 0, ctx.Err()
		case <-t.C:
		}
		every = min(2*every, sendPollMax)
	}
}

// startWait waits in the background for Paperless to file the send, and
// holds the idle clock until the wait ends. A scan has one wait at a time.
func (s *Server) startWait(sess *scan.Session, send scan.Send) {
	s.plMu.Lock()
	if s.waiting[sess.ID] {
		s.plMu.Unlock()
		return
	}
	s.waiting[sess.ID] = true
	s.plMu.Unlock()
	release := s.holdIdle()
	s.waits.Add(1)
	go func() {
		defer s.waits.Done()
		defer release()
		sw := sendWait{at: send.At, now: s.now, find: func(ctx context.Context) (int, bool, error) {
			return s.deps.Paperless.FindByFileName(ctx, send.FileName)
		}}
		id, err := sw.run(s.waitCtx)
		// The scan is let go before the send is marked overdue, which frees
		// it, so a send pressed from then on starts a wait of its own.
		s.plMu.Lock()
		delete(s.waiting, sess.ID)
		s.plMu.Unlock()
		switch {
		case err == nil:
			s.sendFiled(sess, send, id)
		case s.waitCtx.Err() != nil: // the server stops
		default:
			s.sendOverdue(sess, send, err)
			if waitEnding != nil {
				waitEnding()
			}
		}
	}()
}

// sendFiled deletes the scan whose document Paperless filed.
func (s *Server) sendFiled(sess *scan.Session, send scan.Send, id int) {
	detail := sendDetail(send.Title, len(sess.PageList()), sess.ID)
	s.recordWait("Paperless #"+strconv.Itoa(id), detail, nil)
	if err := s.deps.Scans.Discard(sess.ID); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("skra: deleting the filed scan %s: %v", sess.ID, err)
	}
	s.forget(sess.ID)
	s.plMu.Lock()
	s.filed = append([]filedSend{{Title: send.Title, URL: s.deps.Paperless.DocumentURL(id)}}, s.filed...)
	if len(s.filed) > filedKept {
		s.filed = s.filed[:filedKept]
	}
	s.plMu.Unlock()
	s.hub.Refresh()
}

// sendOverdue frees the scan of a send that Paperless did not file in time,
// or that it stopped taking the token for.
func (s *Server) sendOverdue(sess *scan.Session, send scan.Send, why error) {
	if err := sess.Overdue(); err != nil {
		log.Printf("skra: marking the send of scan %s overdue: %v", sess.ID, err)
	}
	msg := overdueText(send)
	if !errors.Is(why, errOverdue) {
		msg = sendErrText(why)
	}
	s.scanMu.Lock()
	if j := s.scanJobs[sess.ID]; j != nil {
		j.msg, j.class = msg, "need"
	}
	s.scanMu.Unlock()
	s.recordWait("Paperless", sendDetail(send.Title, len(sess.PageList()), sess.ID), errors.New(msg))
	s.hub.Refresh()
}

func overdueText(send scan.Send) string {
	return fmt.Sprintf(overdueFormat, send.At.Local().Format("15:04"))
}

// recordWait records an event of a wait, which has no request of its own;
// a request without a context records with a background one.
func (s *Server) recordWait(target, detail string, err error) {
	s.record(&http.Request{}, "scan.send", target, detail, err)
}

// resumeSends starts the wait of every kept scan whose send is on its way
// or accepted, as one that an earlier process left. Without Paperless in the
// config no wait can run, so such a send is marked overdue instead, which
// frees the scan to be saved or discarded.
func (s *Server) resumeSends() {
	if s.deps.Scans == nil {
		return
	}
	list, err := s.deps.Scans.List()
	if err != nil {
		log.Printf("skra: listing the scans: %v", err)
		return
	}
	for _, sess := range list {
		if send, ok := sess.Send(); ok && (send.State == scan.Sending || send.State == scan.Accepted) {
			if s.deps.Paperless == nil {
				if err := sess.Overdue(); err != nil {
					log.Printf("skra: marking the send of scan %s overdue: %v", sess.ID, err)
				}
				continue
			}
			s.adopt(sess)
			s.startWait(sess, send)
		}
	}
}

// filedSends are the last sends Paperless filed, newest first.
func (s *Server) filedSends() []filedSend {
	s.plMu.Lock()
	defer s.plMu.Unlock()
	return append([]filedSend(nil), s.filed...)
}
