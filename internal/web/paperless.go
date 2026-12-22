// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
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
	// Paperless to file its documents.
	sendWaitCap = 30 * time.Minute
	// sendSettle is how long a send that has some documents, but not all its
	// pages, waits for the next document. Paperless files the parts of a
	// split stack one by one, so the later ones may come minutes after the
	// first.
	sendSettle = 5 * time.Minute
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
	partialFormat   = "Paperless made %s with %d of the %s you sent. Separator sheets do not count. Check them in Paperless: if nothing is missing, discard this scan; if something is, drop the pages that arrived and send the rest."
	changedFormat   = "Paperless made %s with %d of the %s you sent. This scan has changed since, so check which of its pages are still missing there before you send or discard it."
	sendFailedText  = "Could not send the scan: "
	sendBrokenText  = "Could not send the scan. Try again."
	corrInDoubtText = "Paperless may not have made the correspondent: send again, and skrá looks the name up first."
)

// errOverdue ends a wait that reached the cap with no document filed.
var errOverdue = errors.New("the send is overdue")

// errPartial ends a wait that has some documents, but fewer pages than were
// sent, and no more are coming.
var errPartial = errors.New("the send is partial")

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

// filedDoc is one document a filed send made: its title, its page in
// Paperless, its archive serial number and its pages.
type filedDoc struct {
	Title, URL string
	ASN, Pages int
}

// ASNText is the document's number as the receipt says it.
func (d filedDoc) ASNText() string {
	if d.ASN > 0 {
		return fmt.Sprintf("%s %d", asnPrefix, d.ASN)
	}
	return "no ASN"
}

// PagesText counts the document's pages. Pages is 0 while Paperless has not
// counted them.
func (d filedDoc) PagesText() string { return plural(d.Pages, "page", "pages") }

// filedSend is a send that Paperless filed: its title, the documents it made
// and the archive serial numbers that were on the scan but on no document.
type filedSend struct {
	Title   string
	Docs    []filedDoc
	Missing []string
}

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
func (s *Server) lists(ctx context.Context, d *desk) (*paperlessLists, error) {
	d.plMu.Lock()
	l := d.plLists
	d.plMu.Unlock()
	if l != nil && s.now().Sub(l.at) < paperlessListTTL {
		return l, nil
	}
	ctx, cancel := context.WithTimeout(ctx, paperlessTimeout)
	defer cancel()
	p := d.paperless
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
	d.plMu.Lock()
	d.plLists = l
	d.plMu.Unlock()
	return l, nil
}

// dropLists forgets the lists, so the next request fetches them again.
func (d *desk) dropLists() {
	d.plMu.Lock()
	d.plLists = nil
	d.plMu.Unlock()
}

// paperlessForm answers the save row's Paperless part. It is a request of
// its own, so a Paperless that is slow or away does not hold the Scan tab.
func (s *Server) paperlessForm(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	if d.paperless == nil {
		http.NotFound(w, r)
		return
	}
	v := paperlessView{Host: s.paperlessHost()}
	if l, err := s.lists(r.Context(), d); err != nil {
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

// sendQuestions is everything a person should know before sess goes to
// Paperless, which asks puts to them: what its codes say, that Paperless drops
// a separator sheet even when it is kept here, and that pages have blacked out
// areas, as what is under them is lost to the archive.
func (s *Server) sendQuestions(d *desk, sess *scan.Session) []string {
	var qs []string
	for _, n := range d.codeNeeds(sess) {
		qs = append(qs, n.Text)
	}
	var black, kept []int
	for i, p := range sess.PageList() {
		if !p.Skip && p.Separator && p.KeepSeparator {
			kept = append(kept, i+1)
		}
		if !p.Skip && len(p.Boxes) > 0 {
			black = append(black, i+1)
		}
	}
	switch {
	case len(kept) == 1:
		qs = append(qs, "You kept "+pageList(kept)+", but it has the code of a separator sheet. Paperless splits there and drops such a page.")
	case len(kept) > 1:
		qs = append(qs, "You kept "+pageList(kept)+", but they have the code of a separator sheet. Paperless splits there and drops such pages.")
	}
	if len(black) > 0 {
		has := " has"
		if len(black) > 1 {
			has = " have"
		}
		where := pageList(black)
		qs = append(qs, "P"+where[1:]+has+" blacked out areas. What is under them will be missing in Paperless.")
	}
	return qs
}

// sendScan sends the scan to Paperless as one PDF and starts the wait for
// the document. The claim holds the scan for the upload only; the send in
// the session locks it after that. A send refused before anything could
// reach Paperless unlocks the scan again.
func (s *Server) sendScan(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	if d.paperless == nil {
		http.NotFound(w, r)
		return
	}
	sess, unclaim, ok := d.claimSend(w, r.PathValue("id"))
	if !ok {
		return
	}
	// Released once, as the claim may be another request's after that.
	var once sync.Once
	release := func() { once.Do(unclaim) }
	defer release()
	title := sendTitle(r.PostFormValue("title"), s.now())
	docType, ok1 := formID(r.PostFormValue("document_type"))
	corr, ok2 := formID(r.PostFormValue("correspondent"))
	if !ok1 || !ok2 {
		scanReply(w, http.StatusBadRequest, badIDText, "need")
		return
	}
	before := sess.OutPages()
	if !d.waitLook(r.Context(), sess) {
		return
	}
	n := len(sess.OutPages())
	if n == 0 {
		scanReply(w, http.StatusBadRequest, noOutText(sess), "need")
		return
	}
	detail := sendDetail(title, n, sess.ID)
	if asks(w, r, append(d.lostQuestions(sess, before, true), s.sendQuestions(d, sess)...), "Send it anyway?") {
		return
	}
	if name := cutRunes(strings.TrimSpace(r.PostFormValue("correspondent_new")), paperlessMaxRunes); name != "" && corr == 0 {
		ctx, cancel := context.WithTimeout(r.Context(), paperlessTimeout)
		item, err := d.paperless.CreateCorrespondent(ctx, name)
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
		d.dropLists()
	}
	send, err := sess.BeginSend(title, docType, corr, s.now())
	switch {
	case errors.Is(err, scan.ErrSending):
		scanReply(w, http.StatusConflict, err.Error(), "need")
		return
	case errors.Is(err, scan.ErrGone):
		d.forget(sess.ID)
		scanReply(w, http.StatusNotFound, scanGoneText, "need")
		return
	case err != nil:
		log.Printf("skra: recording the send of scan %s: %v", sess.ID, err)
		scanReply(w, http.StatusInternalServerError, sendBrokenText, "bad")
		return
	}
	d.sendBegun(sess.ID)
	task, err := s.upload(d, sess, send)
	var pe *paperless.Error
	switch {
	case err == nil:
		if err := sess.Accept(task); err != nil {
			log.Printf("skra: recording the task of scan %s: %v", sess.ID, err)
		}
		s.startWait(d, sess, send)
		release()
		d.refresh()
		scanReply(w, http.StatusOK, sentText, "")
	case errors.As(err, &pe) && pe.Kind == paperless.InDoubt:
		s.startWait(d, sess, send)
		release()
		d.refresh()
		scanReply(w, http.StatusAccepted, pe.Error(), "away")
	default:
		if err := sess.CancelSend(); err != nil {
			log.Printf("skra: calling off the send of scan %s: %v", sess.ID, err)
		}
		s.sendRefused(w, r, err, detail)
	}
}

// upload sends the PDF of the scan to Paperless from a file of its own that
// has no name, so the upload has a length and the PDF is never all in
// memory. It does not end with the request: a tab that closes during the
// upload leaves the send to the wait.
func (s *Server) upload(d *desk, sess *scan.Session, send scan.Send) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), uploadTimeout)
	defer cancel()
	f, size, err := sess.SendPDF()
	if err != nil {
		return "", err
	}
	defer f.Close()
	return d.paperless.Upload(ctx, paperless.Upload{FileName: send.FileName, Title: send.Title,
		DocumentType: send.DocumentType, Correspondent: send.Correspondent}, f, size)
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
			s.desk(r).dropLists()
			class = "need"
		}
	} else {
		log.Printf("skra: sending a scan to Paperless: %v", err)
	}
	s.record(r, "scan.send", "Paperless", detail, errors.New(msg))
	scanReply(w, status, msg, class)
}

// sendWait is one wait for Paperless to file a send of pages pages: it looks
// with find until the documents it finds hold that many pages, refuses the
// token, or ends partial or overdue. It looks once before it checks the cap,
// so a wait resumed after the cap still looks once.
type sendWait struct {
	find  func(ctx context.Context) ([]paperless.Document, error)
	pages int
	at    time.Time
	now   func() time.Time
}

// run returns the documents when they hold all the pages. It returns them
// with errPartial when some are there, the pages fall short, and either a look
// that answered found nothing new for sendSettle or the cap after at has
// passed; with the cap passed and no document, it returns errOverdue. A look
// that failed never ends the wait on the settle time, as it saw nothing. It
// returns the token's refusal with the documents seen before it, if any, or
// the end of ctx.
func (sw sendWait) run(ctx context.Context) ([]paperless.Document, error) {
	deadline := sw.at.Add(sendWaitCap)
	every := sendPollFirst
	var seen []paperless.Document // what the last look found
	var changed time.Time         // when a look first found it
	for {
		fctx, cancel := context.WithTimeout(ctx, paperlessTimeout)
		docs, err := sw.find(fctx)
		cancel()
		answered := err == nil
		var pe *paperless.Error
		switch {
		case answered && len(docs) > 0 && pagesOf(docs) >= sw.pages:
			return docs, nil
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.As(err, &pe) && pe.Kind == paperless.TokenRefused:
			return seen, err
		}
		now := sw.now()
		if answered && (len(docs) != len(seen) || pagesOf(docs) != pagesOf(seen)) {
			seen, changed = docs, now
		}
		left := deadline.Sub(now)
		// The settle time counts only on a look that answered, and then it
		// is still to come, or the wait ends: the wait below is never zero.
		settle := changed.Add(sendSettle).Sub(now)
		waiting := answered && len(seen) > 0
		switch {
		case len(seen) > 0 && (left <= 0 || waiting && settle <= 0):
			return seen, errPartial
		case left <= 0:
			return nil, errOverdue
		}
		wait := min(every, left)
		if waiting {
			wait = min(wait, settle)
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
		every = min(2*every, sendPollMax)
	}
}

// pagesOf is the pages of docs together.
func pagesOf(docs []paperless.Document) int {
	n := 0
	for _, d := range docs {
		n += d.Pages
	}
	return n
}

// startWait waits in the background for Paperless to file the send, and
// holds the idle clock until the wait ends. A scan has one wait at a time.
func (s *Server) startWait(d *desk, sess *scan.Session, send scan.Send) {
	d.plMu.Lock()
	if d.waiting[sess.ID] {
		d.plMu.Unlock()
		return
	}
	d.waiting[sess.ID] = true
	d.plMu.Unlock()
	release := s.holdIdle()
	// The pages are locked while the send waits, so these are the pages sent,
	// without the ones left out.
	pages := len(sess.OutPages())
	s.waits.Add(1)
	go func() {
		defer s.waits.Done()
		defer release()
		sw := sendWait{at: send.At, now: s.now, pages: pages, find: func(ctx context.Context) ([]paperless.Document, error) {
			return d.paperless.FindByFileName(ctx, send.FileName)
		}}
		docs, err := sw.run(s.waitCtx)
		// The scan is let go before the send is marked overdue, which frees
		// it, so a send pressed from then on starts a wait of its own.
		d.plMu.Lock()
		delete(d.waiting, sess.ID)
		d.plMu.Unlock()
		switch {
		case err == nil:
			s.sendFiled(d, sess, send, docs)
		case s.waitCtx.Err() != nil: // the server stops
		case errors.Is(err, errPartial):
			s.sendPartial(d, sess, send, docs, "")
		case len(docs) > 0:
			// The token was refused after some documents came: they are in
			// Paperless, so the send is partial, with the refusal first.
			s.sendPartial(d, sess, send, docs, sendErrText(err))
		default:
			s.sendOverdue(d, sess, send, err)
			if waitEnding != nil {
				waitEnding()
			}
		}
	}()
}

// missingASNText names a number that was on the scan and on no document.
func missingASNText(asn int) string {
	return fmt.Sprintf("%s %d was on the scan, but no document has it.", asnPrefix, asn)
}

// sendFiled deletes the scan whose documents Paperless filed. One document
// stands in its line; several open a list, one row each. The numbers read on
// the pages are taken before the scan goes, so a wait resumed after a restart
// still knows them.
func (s *Server) sendFiled(d *desk, sess *scan.Session, send scan.Send, docs []paperless.Document) {
	pages := sess.OutPages()
	var scanned []int
	for _, p := range pages {
		if p.ASN > 0 && !slices.Contains(scanned, p.ASN) {
			scanned = append(scanned, p.ASN)
		}
	}
	detail := sendDetail(send.Title, len(pages), sess.ID)
	ids := make([]string, len(docs))
	rows := make([]filedDoc, len(docs))
	got := make(map[int]bool, len(docs))
	for i, doc := range docs {
		ids[i] = "#" + strconv.Itoa(doc.ID)
		if doc.ASN > 0 {
			ids[i] += " ASN " + strconv.Itoa(doc.ASN)
			got[doc.ASN] = true
		}
		rows[i] = filedDoc{Title: doc.Title, URL: d.paperless.DocumentURL(doc.ID), ASN: doc.ASN, Pages: doc.Pages}
	}
	var missing []string
	for _, asn := range scanned {
		if !got[asn] {
			text := missingASNText(asn)
			missing = append(missing, text)
			detail += " · " + text
		}
	}
	s.recordWait(d, "Paperless "+strings.Join(ids, ", "), detail, nil)
	if err := d.scans.Discard(sess.ID); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("skra: deleting the filed scan %s: %v", sess.ID, err)
	}
	d.forget(sess.ID)
	title := send.Title
	if len(docs) > 1 {
		title += ", " + plural(len(docs), "document", "documents")
	}
	d.plMu.Lock()
	d.filed = append([]filedSend{{Title: title, Docs: rows, Missing: missing}}, d.filed...)
	if len(d.filed) > filedKept {
		d.filed = d.filed[:filedKept]
	}
	d.plMu.Unlock()
	d.refresh()
}

// sendPartial frees the scan of a send that Paperless made fewer pages of
// than were sent, and says what arrived, after lead if there is one. The scan
// is kept, because a part may have failed in Paperless and then is only on
// paper; whoever looks decides.
func (s *Server) sendPartial(d *desk, sess *scan.Session, send scan.Send, docs []paperless.Document, lead string) {
	// The pages were locked during the wait, so these are the pages sent,
	// without the ones left out.
	now := scan.Send{State: scan.Partial, Docs: len(docs), Filed: pagesOf(docs), Sent: len(sess.OutPages())}
	if err := sess.Partial(now.Docs, now.Filed); err != nil {
		log.Printf("skra: marking the send of scan %s partial: %v", sess.ID, err)
	}
	s.sendUnfiled(d, sess, lead, unfiledText(now, lead), sendDetail(send.Title, now.Sent, sess.ID))
}

// partialText says what a partial send made: the documents, the pages that
// came of the pages sent, and what to do. Once a page was added or dropped it
// says to look again instead.
func partialText(send scan.Send) string {
	format := partialFormat
	if send.Changed {
		format = changedFormat
	}
	return fmt.Sprintf(format, plural(send.Docs, "document", "documents"), send.Filed, plural(send.Sent, "page", "pages"))
}

// unfiledText is what a send says that ended partial or overdue: lead, the
// token's sentence when that ended it, before the partial text, and in place
// of the overdue one. A partial send that changed since says only its own.
func unfiledText(send scan.Send, lead string) string {
	switch send.State {
	case scan.Partial:
		if lead != "" && !send.Changed {
			return lead + " " + partialText(send)
		}
		return partialText(send)
	case scan.Overdue:
		if lead != "" {
			return lead
		}
		return overdueText(send)
	}
	return ""
}

// sendChanged says under the scan that a page dropped from a partial send
// changed it, as the text under it told what to do with the pages that were
// there.
func (d *desk) sendChanged(sess *scan.Session) {
	send, ok := sess.Send()
	if !ok || send.State != scan.Partial || !send.Changed {
		return
	}
	d.scanMu.Lock()
	if j := d.scanJobs[sess.ID]; j != nil {
		j.msg, j.class = unfiledText(send, ""), "need"
	}
	d.scanMu.Unlock()
}

// sendBegun drops what the scan said of the send before.
func (d *desk) sendBegun(id string) {
	d.scanMu.Lock()
	if j := d.scanJobs[id]; j != nil {
		j.msg, j.class, j.lead = "", "", ""
	}
	d.scanMu.Unlock()
}

// sendOverdue frees the scan of a send that Paperless did not file in time,
// or that it stopped taking the token for.
func (s *Server) sendOverdue(d *desk, sess *scan.Session, send scan.Send, why error) {
	if err := sess.Overdue(); err != nil {
		log.Printf("skra: marking the send of scan %s overdue: %v", sess.ID, err)
	}
	var lead string
	if !errors.Is(why, errOverdue) {
		lead = sendErrText(why)
	}
	send.State = scan.Overdue
	s.sendUnfiled(d, sess, lead, unfiledText(send, lead), sendDetail(send.Title, len(sess.OutPages()), sess.ID))
}

// sendUnfiled shows msg under a scan whose wait ended without all its pages
// filed, and records it. lead is kept for the line the other tabs get.
func (s *Server) sendUnfiled(d *desk, sess *scan.Session, lead, msg, detail string) {
	d.scanMu.Lock()
	if j := d.scanJobs[sess.ID]; j != nil {
		j.msg, j.class, j.lead = msg, "need", lead
	}
	d.scanMu.Unlock()
	s.recordWait(d, "Paperless", detail, errors.New(msg))
	d.refresh()
}

func overdueText(send scan.Send) string {
	return fmt.Sprintf(overdueFormat, send.At.Local().Format("15:04"))
}

// recordWait records an event of a wait, which has no request of its own, under
// the name of the person whose scan it waits for.
func (s *Server) recordWait(d *desk, target, detail string, err error) {
	s.recordAs(context.Background(), d.person, "scan.send", target, detail, err)
}

// resumeSends resumes the sends of the desks that are there when the server
// starts to serve. A desk made later resumes its own. When the scans of one
// cannot be listed the server starts all the same, and keptScans resumes them.
func (s *Server) resumeSends() {
	s.deskMu.Lock()
	desks := slices.Collect(maps.Values(s.desks))
	s.deskMu.Unlock()
	for _, d := range desks {
		if err := s.resumeDesk(d); err != nil {
			log.Printf("skra: resuming the sends of %q: %v", d.person.Name, err)
			d.unresumed.Store(true)
		}
	}
}

// resumeDesk starts the wait of every kept scan of d whose send is on its way
// or accepted, as one that an earlier process left. A desk without Paperless
// can run no wait, so such a send is marked overdue instead, which frees the
// scan to be saved or discarded. When the scans cannot be listed it returns the
// error and has started nothing.
func (s *Server) resumeDesk(d *desk) error {
	if d.scans == nil {
		return nil
	}
	list, err := d.scans.List()
	if err != nil {
		return fmt.Errorf("listing the scans: %w", err)
	}
	s.resumeList(d, list)
	return nil
}

// resumeList is resumeDesk for the scans in list.
func (s *Server) resumeList(d *desk, list []*scan.Session) {
	for _, sess := range list {
		if send, ok := sess.Send(); ok && (send.State == scan.Sending || send.State == scan.Accepted) {
			if d.paperless == nil {
				if err := sess.Overdue(); err != nil {
					log.Printf("skra: marking the send of scan %s overdue: %v", sess.ID, err)
				}
				continue
			}
			d.adopt(sess)
			s.startWait(d, sess, send)
		}
	}
}

// filedSends are the last sends Paperless filed, newest first.
func (d *desk) filedSends() []filedSend {
	d.plMu.Lock()
	defer d.plMu.Unlock()
	return append([]filedSend(nil), d.filed...)
}
