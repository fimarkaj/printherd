package web

// The start flow. Every start, from a card, from "Start selected" or from a
// "Ready to start" file, is two requests:
//
//  1. POST /start/prepare with "file" and one or more "printer" ids. The
//     server checks that every printer is idle, copies the file from the
//     library into the staging dir (library.Stage), and answers
//     {"token", "question": "Is the bed clear on: P01, P04, P07?", ...}.
//  2. The page shows that question. Only "Yes" sends POST /start with the
//     token, which starts exactly the printers the token was issued for,
//     all from that one staged copy. The request cannot name others.
//
// Printers on linked Pis print from their own Pi's library. This Pi sends
// its file's size and SHA-256 along, and the linked Pi refuses when its
// copy differs. "from=card" in step 1 says that the file was chosen on the
// printer's own card, so it is the linked Pi's file that is meant.
//
// Printers never read the library, so a share that drops off, or a file
// that is deleted, mid-print or while the question is open does not affect
// a print. Each job holds the
// copy until it ends; the library removes it an hour later.
//
// A token works once and expires after startTokenTTL, so there is no way to
// start a print without the question having been shown for those printers.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fimarkaj/printherd/internal/library"
	"github.com/fimarkaj/printherd/internal/printer"
)

const (
	// startTokenTTL is how long the bed-clear question stays answerable.
	startTokenTTL = 2 * time.Minute
	// maxStartTokens bounds the outstanding questions; the oldest is
	// dropped beyond it.
	maxStartTokens = 64
)

// pendingStart is one bed-clear question waiting for its answer.
type pendingStart struct {
	ids  []string  // this Pi's printers
	at   []askedAt // for each of ids
	file string
	// staged is the copy this Pi's printers print from; nil when the start
	// is only for printers on linked Pis.
	staged *library.Staged
	// remote are the linked Pis' own bed-clear tokens for their printers
	// in this start, spent when this one is.
	remote  []remoteStart
	expires time.Time
	seq     int64 // issue order; the lowest is dropped first
}

// askedAt is the printer a bed-clear question was about, and how many prints
// had started on it. After another one the answer says nothing about the bed.
type askedAt struct {
	p      *printer.Printer
	starts int
}

// remoteStart is a linked Pi's part of a start.
type remoteStart struct {
	slug  string
	token string
	names []string // display names, for failures
}

// discard drops a staged copy, if there is one.
func discard(st *library.Staged) {
	if st != nil {
		st.Discard()
	}
}

type prepareView struct {
	Token    string   `json:"token"`
	File     string   `json:"file"`
	Printers []string `json:"printers"` // display names, in question order
	Question string   `json:"question"`
	// Warning, if set, is shown under the question; "Yes" still starts.
	Warning string `json:"warning,omitempty"`
	// Size and SHA256 answer a main Pi that sent its own file's (see
	// remotePrepare): they are those of the copy that will be printed, and
	// show that this Pi compared them.
	Size   int64  `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

type startFailure struct {
	Printer string `json:"printer"`
	Error   string `json:"error"`
}

type startView struct {
	Started []string       `json:"started"`
	Failed  []startFailure `json:"failed"`
}

func newStartToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on Linux or Windows
	}
	return hex.EncodeToString(b)
}

const noEndMarkerWarning = "This file doesn't look like a complete PrusaSlicer file: PrusaSlicer's end marker is missing. It may be cut short. Start only if you trust it."

// notInLibrary follows the file's name. A main Pi recognises it in a linked
// Pi's answer, also an older one's, so the words must stay.
const notInLibrary = " is not in the library."

// sameFileHelp says how to print a file on a printer of a linked Pi that
// does not have it.
const sameFileHelp = "Send the file to that printer from PrusaSlicer, or let both Pis use the same shared folder."

func bedClearQuestion(names []string) string {
	return "Is the bed clear on: " + strings.Join(names, ", ") + "?"
}

// prepareStart checks a start request and issues the bed-clear question.
func (s *server) prepareStart(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Malformed start request.", http.StatusBadRequest)
		return
	}
	file := r.PostForm.Get("file") // as it is: a name can start with a space
	var ids []string
	seen := map[string]bool{}
	for _, id := range r.PostForm["printer"] {
		if id = strings.TrimSpace(id); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		http.Error(w, "Choose at least one printer.", http.StatusBadRequest)
		return
	}
	if file == "" {
		http.Error(w, "Choose a file to print.", http.StatusBadRequest)
		return
	}
	if s.lib == nil || s.lib.Available() != nil {
		http.Error(w, offlineText(s.lib)+" No file can be printed.", http.StatusConflict)
		return
	}
	if err := library.ValidPath(file); err != nil {
		http.Error(w, fmt.Sprintf("Invalid file name %q.", file), http.StatusBadRequest)
		return
	}

	type named struct {
		id, name string
		at       askedAt
	}
	var targets []named
	var busy []string
	// Printers on linked Pis, by slug, in the order first named.
	remoteIDs := map[string][]string{}
	var slugs []string
	// ours: these linked Pis must print the file of this Pi's library. The
	// exception is a file chosen on a linked printer's own card ("Ready to
	// start", "Print again"): that one is in the linked Pi's library, and
	// this Pi may have none or another of that name.
	ours := map[string]bool{}
	fromCard := r.PostForm.Get("from") == "card"
	for _, id := range ids {
		if slug, rid, ok := splitRemoteID(id); ok {
			ls, known := s.linkSnap(slug)
			c, found := ls.card(rid)
			switch {
			case !known || !found:
				http.Error(w, fmt.Sprintf("Unknown printer %q.", id), http.StatusNotFound)
				return
			case !ls.usable:
				busy = append(busy, fmt.Sprintf("%s (%s)", c.Name, strings.ToLower(ls.pi.Label+" offline")))
			case c.State != string(printer.StateIdle):
				busy = append(busy, fmt.Sprintf("%s (%s)", c.Name, strings.ToLower(c.StateLabel)))
			}
			if remoteIDs[slug] == nil {
				slugs = append(slugs, slug)
			}
			remoteIDs[slug] = append(remoteIDs[slug], rid)
			if !fromCard || (c.Ready != file && c.File != file) {
				ours[slug] = true
			}
			continue
		}
		p := s.printer(id)
		if p == nil {
			http.Error(w, fmt.Sprintf("Unknown printer %q.", id), http.StatusNotFound)
			return
		}
		name := s.name(id)
		snap := p.Status()
		if st := snap.State; st != printer.StateIdle {
			label := stateLabels[st]
			if label == "" {
				label = string(st)
			}
			busy = append(busy, fmt.Sprintf("%s (%s)", name, strings.ToLower(label)))
		}
		targets = append(targets, named{id, name, askedAt{p, snap.Starts}})
	}
	if len(busy) > 0 {
		http.Error(w, "Not ready to start: "+strings.Join(busy, ", ")+". Only idle printers can start.", http.StatusConflict)
		return
	}
	// Every printer can start: copy the file once for all of this Pi's.
	var staged *library.Staged
	var err error
	if len(targets) > 0 {
		staged, err = s.lib.Stage(file)
	}
	// The file as this Pi has it, for the linked Pis to compare with theirs.
	var fp library.Fingerprint
	if err == nil && len(ours) > 0 {
		if staged != nil {
			fp, err = staged.Fingerprint()
		} else {
			fp, err = s.lib.Fingerprint(file)
		}
		if err != nil {
			discard(staged)
		}
	}
	switch {
	case errors.Is(err, library.ErrNotFound):
		http.Error(w, file+notInLibrary, http.StatusNotFound)
		return
	case errors.Is(err, library.ErrOffline):
		http.Error(w, offlineText(s.lib)+" No file can be printed.", http.StatusConflict)
		return
	case errors.Is(err, library.ErrStillCopying):
		http.Error(w, fmt.Sprintf("Start refused: %s is still being copied, try again in a moment.", file), http.StatusConflict)
		return
	case errors.Is(err, library.ErrZeroFilled):
		http.Error(w, fmt.Sprintf("Start refused: %s is still being copied or damaged (it contains a run of empty bytes). Wait for the copy to finish, or export it again.", file), http.StatusConflict)
		return
	case errors.Is(err, library.ErrLongLine):
		http.Error(w, "Start refused: "+file+" is not G-code that a printer can read: one of its lines is far too long. Export it again from PrusaSlicer.", http.StatusConflict)
		return
	case errors.Is(err, library.ErrTooBig):
		http.Error(w, "Start refused: "+file+" is larger than printherd can print. "+tooBigText, http.StatusRequestEntityTooLarge)
		return
	case errors.Is(err, library.ErrStagingFull):
		log.Printf("web: staging %s: %v", file, err)
		http.Error(w, "Start refused: not enough free memory on the Pi for a copy of "+file+". Copies of finished prints are removed after an hour; try again later, or slice a smaller file.", http.StatusConflict)
		return
	case err != nil:
		log.Printf("web: staging %s: %v", file, err)
		http.Error(w, fmt.Sprintf("Could not copy %s for printing: %s", file, oneLine(err.Error())), http.StatusInternalServerError)
		return
	}
	// A main Pi says which file it means: it must be the one that was just
	// copied here, because printers print from that copy.
	var checked library.Fingerprint
	if want := r.PostForm.Get("sha256"); want != "" && staged != nil {
		if checked, err = staged.Fingerprint(); err != nil {
			discard(staged)
			log.Printf("web: checking the copy of %s: %v", file, err)
			http.Error(w, fmt.Sprintf("Could not check the copy of %s: %s", file, oneLine(err.Error())), http.StatusInternalServerError)
			return
		}
		size := r.PostForm.Get("size")
		if !strings.EqualFold(checked.SHA256, want) || (size != "" && size != strconv.FormatInt(checked.Size, 10)) {
			discard(staged)
			log.Printf("web: start of %s refused: the main Pi has a different file of that name", file)
			http.Error(w, "Start refused: the file called "+file+" in the linked Pi's own library is a different file. "+sameFileHelp, http.StatusConflict)
			return
		}
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].name < targets[j].name })
	ps := pendingStart{file: file, staged: staged}
	names := make([]string, 0, len(ids))
	for _, t := range targets {
		ps.ids = append(ps.ids, t.id)
		ps.at = append(ps.at, t.at)
		names = append(names, t.name)
	}
	warning := staged != nil && staged.MissingEndMarker()
	// Each linked Pi asks its own bed-clear question for its printers and
	// copies the file of that name from its own library (the same one when
	// both Pis mount the same share), after checking that it is the same
	// file; its token is spent when this one is.
	for _, slug := range slugs {
		ls, _ := s.linkSnap(slug)
		var same *library.Fingerprint
		if ours[slug] {
			same = &fp
		}
		rv, err := s.remotePrepare(ls.pi, file, same, remoteIDs[slug])
		if err != nil {
			// Questions already issued on other Pis expire there by themselves.
			discard(staged)
			var le errLinkStart
			status := http.StatusBadGateway
			if errors.As(err, &le) {
				status = le.status
			}
			http.Error(w, err.Error(), status)
			return
		}
		ps.remote = append(ps.remote, remoteStart{slug: slug, token: rv.Token, names: rv.Printers})
		names = append(names, rv.Printers...)
		warning = warning || rv.Warning != ""
	}
	sort.Strings(names)

	tok := newStartToken()
	var dropped []*library.Staged
	s.mu.Lock()
	now := s.now()
	for k, v := range s.tokens {
		if now.After(v.expires) {
			delete(s.tokens, k)
			dropped = append(dropped, v.staged)
		}
	}
	for len(s.tokens) >= maxStartTokens {
		oldest := ""
		for k, v := range s.tokens {
			if oldest == "" || v.seq < s.tokens[oldest].seq {
				oldest = k
			}
		}
		dropped = append(dropped, s.tokens[oldest].staged)
		delete(s.tokens, oldest)
	}
	s.tokenSeq++
	ps.seq = s.tokenSeq
	ps.expires = now.Add(startTokenTTL)
	s.tokens[tok] = ps
	s.mu.Unlock()
	// A dropped question's copy will never print: free the RAM now.
	for _, st := range dropped {
		discard(st)
	}
	time.AfterFunc(startTokenTTL, func() { s.expireStart(tok) })

	w.Header().Set("Cache-Control", "no-store")
	v := prepareView{Token: tok, File: file, Printers: names, Question: bedClearQuestion(names),
		Size: checked.Size, SHA256: checked.SHA256}
	if warning {
		v.Warning = noEndMarkerWarning
	}
	writeJSON(w, http.StatusOK, v)
}

// expireStart drops an unanswered bed-clear question and its staged copy.
func (s *server) expireStart(tok string) {
	s.mu.Lock()
	ps, ok := s.tokens[tok]
	delete(s.tokens, tok)
	s.mu.Unlock()
	if ok {
		discard(ps.staged)
	}
}

// confirmStart is "Yes, the bed is clear": it spends the token and starts
// the printers it was issued for.
func (s *server) confirmStart(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Malformed start request.", http.StatusBadRequest)
		return
	}
	tok := r.PostForm.Get("token")
	s.mu.Lock()
	ps, ok := s.tokens[tok]
	// Spent whatever happens next: a token never works twice.
	delete(s.tokens, tok)
	expired := s.now().After(ps.expires)
	s.mu.Unlock()
	if ok && expired {
		discard(ps.staged)
	}
	if !ok || tok == "" || expired {
		http.Error(w, "Start refused: the bed-clear question was not answered, was already used, or has expired. Press Start again.", http.StatusForbidden)
		return
	}
	// The library is not needed any more: every printer streams from the
	// copy staged at prepare.
	errs := make([]error, len(ps.ids))
	var wg sync.WaitGroup
	for i, id := range ps.ids {
		p := s.printer(id)
		if p == nil {
			errs[i] = errors.New("unknown printer")
			continue
		}
		if p != ps.at[i].p {
			errs[i] = printer.ErrStartedSince // cannot tell: ask again
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if errs[i] = ps.staged.Hold(); errs[i] != nil {
				return
			}
			errs[i] = p.StartJob(ps.staged.Path(), printer.JobName(ps.file), printer.JobSource("browser"), printer.IfStarts(ps.at[i].starts), printer.OnJobEnd(ps.staged.Release))
			if errs[i] != nil {
				ps.staged.Release()
				return
			}
			s.setJobCopy(id, ps.file, ps.staged)
			s.jobStarted(id)
		}()
	}
	// Linked Pis start their printers with their own tokens.
	remote := make([]startView, len(ps.remote))
	for i, rs := range ps.remote {
		wg.Add(1)
		go func() {
			defer wg.Done()
			remote[i] = s.remoteConfirm(rs)
		}()
	}
	wg.Wait()
	if len(ps.remote) > 0 {
		s.kickLinks()
	}

	v := startView{Started: []string{}, Failed: []startFailure{}}
	localStarted := false
	for i, id := range ps.ids {
		name := s.name(id)
		if errs[i] == nil {
			localStarted = true
			v.Started = append(v.Started, name)
			if s.lib != nil {
				s.lib.ClearReady(name)
			}
			log.Printf("web: started %s on %s (bed clear confirmed)", ps.file, name)
			continue
		}
		msg := startError(name, ps.file, errs[i])
		log.Printf("web: start %s on %s failed: %v", ps.file, name, errs[i])
		v.Failed = append(v.Failed, startFailure{Printer: name, Error: msg})
	}
	for i, rv := range remote {
		for _, n := range rv.Started {
			log.Printf("web: started %s on %s (bed clear confirmed, forwarded)", ps.file, n)
		}
		for _, f := range rv.Failed {
			log.Printf("web: start %s on %s (linked Pi %s) failed: %s", ps.file, f.Printer, ps.remote[i].slug, f.Error)
		}
		v.Started = append(v.Started, rv.Started...)
		v.Failed = append(v.Failed, rv.Failed...)
	}
	s.notify()
	status := http.StatusOK
	if len(v.Started) == 0 {
		status = http.StatusConflict
	}
	if !localStarted {
		discard(ps.staged)
	}
	writeJSON(w, status, v)
}

func startError(name, file string, err error) string {
	switch {
	case errors.Is(err, printer.ErrNotIdle):
		return name + " is not idle any more."
	case errors.Is(err, printer.ErrStartedSince):
		return "Another print was started on " + name + " after this question. Look at the bed, and press Start again."
	case errors.Is(err, printer.ErrClosed):
		return name + " is shutting down."
	case errors.Is(err, library.ErrStagedGone):
		return "The copy of " + file + " made for this start is gone. Press Start again."
	}
	return name + ": " + oneLine(err.Error())
}

// ErrIncompleteFile is returned by StartUpload for a file without
// PrusaSlicer's end marker: it may have been cut short, so it is not
// started without someone seeing the warning on the dashboard.
var ErrIncompleteFile = errors.New("file does not end like a complete PrusaSlicer file")

// ErrDirectStartOff is returned by StartUpload while no admin allows
// PrusaSlicer to start prints directly.
var ErrDirectStartOff = errors.New("starting directly from PrusaSlicer is switched off in Settings")

// StartUpload starts file on the printer shown as name, right away and
// without the bed-clear question: PrusaSlicer's "upload and print". It is
// the only start without the question, and starts nothing
// (ErrDirectStartOff) unless this Pi's own setting allows it, also for an
// upload that a main Pi forwarded. It
// stages a copy and streams from it like a dashboard start. It returns an
// error, and starts nothing, when the printer is unknown or not idle, the
// library is offline, the file is still being copied or damaged, or it
// lacks PrusaSlicer's end marker (ErrIncompleteFile).
func (srv *Server) StartUpload(name, file string) error {
	s := srv.s
	if s.cfg == nil || !s.cfg.DirectStart() {
		return ErrDirectStartOff
	}
	if s.lib == nil {
		return library.ErrOffline
	}
	// An old name works as well as the current one; the ready file and the
	// log use the current name.
	id, current, ok := s.resolve(name)
	if !ok {
		return fmt.Errorf("unknown printer %q", name)
	}
	name = current
	p := s.printer(id)
	if p == nil {
		return fmt.Errorf("unknown printer %q", name)
	}
	if st := p.Status().State; st != printer.StateIdle {
		return fmt.Errorf("%w: %s is %s", printer.ErrNotIdle, name, st)
	}
	staged, err := s.lib.Stage(file)
	if err != nil {
		return err
	}
	if staged.MissingEndMarker() {
		staged.Discard()
		return ErrIncompleteFile
	}
	if err := staged.Hold(); err != nil {
		staged.Discard()
		return err
	}
	if err := p.StartJob(staged.Path(), printer.JobName(file), printer.JobSource("prusaslicer"), printer.OnJobEnd(staged.Release)); err != nil {
		staged.Release()
		staged.Discard()
		return err
	}
	s.setJobCopy(id, file, staged)
	s.jobStarted(id)
	s.lib.ClearReady(name)
	log.Printf("web: started %s on %s from PrusaSlicer upload and print (no bed-clear question)", file, name)
	s.notify()
	return nil
}
