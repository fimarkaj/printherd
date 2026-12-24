package web

// Linked Pis, the main Pi's side. Another printherd Pi listed in Settings >
// Linked Pis ("Pi 2") is polled every linkPoll for its printer cards over
// its link API (link_api.go), with that Pi's API key. Its printers then
// appear here as normal cards, labelled with the Pi, under the id
// "<slug>:<id on that Pi>" (slug "pi2" for "Pi 2"). Actions on them are
// forwarded to it (forwardAction), the dashboard's Start asks it for its own
// bed-clear token (start.go), and PrusaSlicer uploads for its printers are
// streamed to its /printer/<name>/api/files/local (forwardPrinterAPI).
//
// The dashboard and the live stream only ever read the cached cards, so a
// slow or dead linked Pi never holds up a page or a local printer. With no
// good answer for linkOffline its cards say "Pi 2 offline", lose their
// buttons, and every action for it is refused at once; the first good
// answer brings them back. A linked Pi that refuses the key, or runs a
// build without the link API, says so on its card instead; uploads to an
// older build are still forwarded.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fimarkaj/printherd/internal/config"
	"github.com/fimarkaj/printherd/internal/library"
)

const (
	// defaultLinkPoll is how often each linked Pi is asked for its cards.
	defaultLinkPoll = 2 * time.Second
	// defaultLinkOffline is how long without a good answer before its
	// cards say offline. With the poll interval the cards turn within
	// linkOffline+linkPoll = 8 s.
	defaultLinkOffline = 6 * time.Second
	// defaultLinkTimeout bounds one status poll.
	defaultLinkTimeout = 3 * time.Second
	// linkActionTimeout bounds a forwarded button press.
	linkActionTimeout = 10 * time.Second
	// linkPrepareTimeout bounds a forwarded /start/prepare: the linked Pi
	// copies the file from its library before it answers.
	linkPrepareTimeout = 2 * time.Minute
	// linkUploadHeaderTimeout is how long a forwarded upload may wait for
	// the linked Pi's answer once the whole file is sent (it saves the
	// file to its library, and with print=true stages a copy).
	linkUploadHeaderTimeout = 3 * time.Minute
	// reservedTTL is how long names a main Pi sent with its poll stay
	// reserved on this Pi without a newer poll.
	reservedTTL = 10 * time.Minute
)

// Link problems shown on a linked Pi's cards.
const (
	linkOK       = ""
	linkDown     = "down" // no answer, or an error answer
	linkKeyWrong = "key"  // 401/403: the key is not that Pi's
	// An older printherd has no /link/v1: it answers 404, or (its login
	// guard) a redirect to /login.
	linkOldBuild = "oldbuild"
)

// linkActions are the card buttons forwarded to a linked Pi. "identify" is
// the hook for the Identify button (POST /printers/{id}/identify): it is
// forwarded as soon as both Pis have a build with that route.
var linkActions = map[string]bool{
	"pause": true, "resume": true, "cancel": true, "clear-error": true,
	"restart": true, "speed": true, "rename": true, "dismiss": true,
	"identify": true,
}

// linkState is what the main Pi knows about one linked Pi.
type linkState struct {
	pi      config.LinkedPi
	cards   []cardView // as the linked Pi sent them: its own ids
	lastOK  time.Time  // last good answer, or when the link was added
	problem string     // the last answer's problem, linkOK if it was good
	offline bool       // no good answer for linkOffline (or a bad key / old build)
	polling bool
	// alertIDs maps the linked Pi's alert numbers to this Pi's, so the
	// page, which plays each alert number once, never mixes them up.
	alertIDs map[int64]int64
	// shown is the cards as last shown, to notify only on a change.
	shown string
}

// usable reports whether actions can be sent to it: one missed poll does
// not count, only linkOffline without an answer.
func (l *linkState) usable() bool {
	return !l.offline && (l.problem == linkOK || l.problem == linkDown)
}

// downText is what its cards say while it cannot be used.
func (l *linkState) downText() string {
	switch {
	case l.problem == linkKeyWrong:
		return l.pi.Label + ": API key rejected"
	case l.problem == linkOldBuild:
		return l.pi.Label + " runs an older printherd"
	case l.offline:
		return l.pi.Label + " offline"
	}
	return l.pi.Label + ": connecting…"
}

// refusal is the one line an action for it is refused with.
func (l *linkState) refusal() string {
	switch l.problem {
	case linkKeyWrong:
		return l.pi.Label + " refused the API key. Copy the key from " + l.pi.Label + "'s settings page into Settings > Linked Pis."
	case linkOldBuild:
		return l.pi.Label + " runs an older printherd that cannot be controlled from here yet. Use " + l.pi.Label + "'s own dashboard."
	}
	return l.pi.Label + " offline: it is not answering, so nothing was sent to it."
}

func remoteID(slug, id string) string { return slug + ":" + id }

// splitRemoteID splits "<slug>:<id>"; ok is false for a local id.
func splitRemoteID(id string) (slug, rid string, ok bool) {
	return strings.Cut(id, ":")
}

func newLinkClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                  nil, // LAN only: never through a proxy
			DialContext:            (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
			ResponseHeaderTimeout:  linkUploadHeaderTimeout,
			MaxResponseHeaderBytes: 64 << 10,
			MaxIdleConnsPerHost:    4,
			IdleConnTimeout:        time.Minute,
		},
		// Never follow a redirect: the API key must not go anywhere but
		// the configured address.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// runLinks keeps the linked Pis polled until the server is done. Changes in
// Settings > Linked Pis are picked up on the next tick: no restart.
func (s *server) runLinks() {
	t := time.NewTicker(s.linkPoll)
	defer t.Stop()
	for {
		s.syncLinks()
		s.pollLinks()
		s.checkLinks()
		select {
		case <-s.done:
			return
		case <-s.linkStop:
			return
		case <-t.C:
		case <-s.linkKick:
		}
	}
}

// kickLinks polls again now, after a forwarded action, so its card updates
// quickly.
func (s *server) kickLinks() {
	select {
	case s.linkKick <- struct{}{}:
	default:
	}
}

// syncLinks follows the configured list.
func (s *server) syncLinks() {
	var want []config.LinkedPi
	s.cfg.View(func(c *config.Config) { want = append(want, c.LinkedPis...) })
	changed := false
	s.mu.Lock()
	seen := map[string]bool{}
	var order []string
	for _, pi := range want {
		slug := pi.Slug()
		if slug == "" || seen[slug] {
			continue
		}
		seen[slug] = true
		order = append(order, slug)
		l := s.links[slug]
		if l == nil || l.pi.URL != pi.URL || l.pi.APIKey != pi.APIKey {
			s.links[slug] = &linkState{pi: pi, lastOK: time.Now(), alertIDs: map[int64]int64{}}
			changed = true
		} else if l.pi.Label != pi.Label {
			l.pi.Label = pi.Label
			changed = true
		}
	}
	for slug := range s.links {
		if !seen[slug] {
			delete(s.links, slug)
			changed = true
		}
	}
	s.linkOrder = order
	s.mu.Unlock()
	if changed {
		s.notify()
	}
}

// pollLinks starts a poll of every linked Pi that has none in flight.
func (s *server) pollLinks() {
	s.mu.Lock()
	var start []*linkState
	for _, slug := range s.linkOrder {
		if l := s.links[slug]; !l.polling {
			l.polling = true
			start = append(start, l)
		}
	}
	s.mu.Unlock()
	for _, l := range start {
		go s.pollLink(l)
	}
}

// linkPrintersReply is GET /link/v1/printers.
type linkPrintersReply struct {
	Printers []cardView `json:"printers"`
}

func (s *server) pollLink(l *linkState) {
	s.mu.Lock()
	pi := l.pi
	slug := pi.Slug()
	reserve := s.namesExceptLinkLocked(slug)
	s.mu.Unlock()

	q := url.Values{"reserve": reserve}
	req, err := http.NewRequest(http.MethodGet, pi.URL+"/link/v1/printers?"+q.Encode(), nil)
	problem := linkDown
	var cards []cardView
	if err == nil {
		req.Header.Set("X-Api-Key", pi.APIKey)
		var res *http.Response
		res, err = s.linkClient.Do(req)
		if err == nil {
			switch {
			case res.StatusCode == http.StatusOK:
				if cards, err = decodeList[cardView](io.LimitReader(res.Body, 4<<20), "printers", 4*maxLinkedCards); err == nil {
					problem = linkOK
				}
			case res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusUnauthorized:
				problem = linkKeyWrong
			case res.StatusCode == http.StatusNotFound || (res.StatusCode >= 300 && res.StatusCode < 400):
				problem = linkOldBuild
			}
			io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
			res.Body.Close()
		}
	}

	s.mu.Lock()
	l.polling = false
	if s.links[slug] != l {
		// Removed or changed in Settings while this poll ran.
		s.mu.Unlock()
		return
	}
	was := l.problem
	l.problem = problem
	if problem == linkOK {
		l.lastOK = time.Now()
		l.offline = false
		l.cards = cleanCards(cards)
		s.mapAlertsLocked(l)
	} else if problem != linkDown {
		l.offline = true
	}
	why := l.downText()
	s.mu.Unlock()
	if was != problem {
		switch {
		case problem == linkOK:
			log.Printf("web: linked Pi %s (%s) answering", pi.Label, pi.URL)
		case problem == linkDown && err != nil:
			log.Printf("web: linked Pi %s (%s) not answering: %v", pi.Label, pi.URL, err)
		default:
			log.Printf("web: linked Pi %s (%s): %s", pi.Label, pi.URL, why)
		}
	}
	s.checkLinks()
}

// mapAlertsLocked gives each of the linked Pi's alerts a number of this
// Pi's own.
func (s *server) mapAlertsLocked(l *linkState) {
	keep := map[int64]int64{}
	for _, c := range l.cards {
		if c.AlertID == 0 {
			continue
		}
		id, ok := l.alertIDs[c.AlertID]
		if !ok {
			s.alertSeq++
			id = s.alertSeq
		}
		keep[c.AlertID] = id
	}
	l.alertIDs = keep
}

// checkLinks marks linked Pis offline after linkOffline without a good
// answer, and wakes the live streams when any card changed.
func (s *server) checkLinks() {
	s.mu.Lock()
	now := time.Now()
	changed := false
	for _, slug := range s.linkOrder {
		l := s.links[slug]
		if l.problem == linkOK || l.problem == linkDown {
			off := now.Sub(l.lastOK) >= s.linkOffline
			if off && !l.offline {
				log.Printf("web: linked Pi %s offline: no answer for %s", l.pi.Label, now.Sub(l.lastOK).Round(time.Second))
			}
			l.offline = off
		}
		b, _ := json.Marshal(s.linkCardsLocked(l))
		if string(b) != l.shown {
			l.shown = string(b)
			changed = true
		}
	}
	s.mu.Unlock()
	if changed {
		s.notify()
	}
}

// remoteCards are every linked Pi's cards as this dashboard shows them.
func (s *server) remoteCards() []cardView {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []cardView
	for _, slug := range s.linkOrder {
		out = append(out, s.linkCardsLocked(s.links[slug])...)
	}
	return out
}

// linkCardsLocked turns a linked Pi's cards into this dashboard's: ids
// prefixed, the Pi named, alerts renumbered, name clashes marked, and while
// it cannot be used, every button gone and the state saying why. A linked
// Pi that never answered shows one card under its own label.
func (s *server) linkCardsLocked(l *linkState) []cardView {
	slug := l.pi.Slug()
	if len(l.cards) == 0 {
		if l.usable() {
			return nil // answering, with no printers
		}
		c := blankCard()
		c.ID, c.Name, c.Pi = remoteID(slug, ""), l.pi.Label, l.pi.Label
		disable(&c, l.downText())
		c.derive()
		return []cardView{c}
	}
	out := make([]cardView, 0, len(l.cards))
	for _, c := range l.cards {
		c.ID = remoteID(slug, c.ID)
		c.Pi = l.pi.Label
		c.AlertID = l.alertIDs[c.AlertID]
		// The 3D ghost view loads the job's staged copy from the Pi that
		// runs the job. That path is on the linked Pi, not here (here it
		// would name another printer or none), so no ghost for its cards.
		c.GcodeURL, c.Acked = "", 0
		c.Clash = s.linkClashLocked(c.Name, slug)
		if !l.usable() {
			disable(&c, l.downText())
		}
		c.derive()
		out = append(out, c)
	}
	return out
}

// disable takes every button off a card (every Can* field, including ones
// added later) and shows why.
func disable(c *cardView, why string) {
	v := reflect.ValueOf(c).Elem()
	t := v.Type()
	for i := range t.NumField() {
		if f := v.Field(i); f.Kind() == reflect.Bool && strings.HasPrefix(t.Field(i).Name, "Can") {
			f.SetBool(false)
		}
	}
	c.State, c.StateLabel = "offline", why
	c.RestartConfirm, c.Speed = "", ""
	c.Alert, c.AlertID, c.AlertText = "", 0, ""
}

// namesExceptLinkLocked is every printer name this Pi knows, except the
// linked Pi slug's own: what that Pi must not rename a printer to.
func (s *server) namesExceptLinkLocked(slug string) []string {
	var out []string
	for _, n := range s.names {
		out = append(out, n)
	}
	// Old names still work in PrusaSlicer URLs here, so Pi 2 must not take
	// them either (names.go).
	for _, olds := range s.olds {
		out = append(out, olds...)
	}
	for other, l := range s.links {
		if other == slug {
			continue
		}
		for _, c := range l.cards {
			out = append(out, c.Name)
		}
	}
	sort.Strings(out)
	return out
}

// usedElsewhereLocked says where else name is used: "" when nowhere but
// (possibly) on the Pi with slug exceptSlug ("" for this Pi). It checks
// this Pi's printers (unless exceptSlug is ""), every other linked Pi's
// last known cards, and the names a main Pi reserved on this one.
func (s *server) usedElsewhereLocked(name, exceptSlug string) string {
	if exceptSlug != "" {
		for _, n := range s.names {
			if strings.EqualFold(n, name) {
				return "this Pi"
			}
		}
	}
	for _, slug := range s.linkOrder {
		if slug == exceptSlug {
			continue
		}
		l := s.links[slug]
		for _, c := range l.cards {
			if strings.EqualFold(c.Name, name) {
				return l.pi.Label
			}
		}
	}
	if s.reservedAt.Add(reservedTTL).After(time.Now()) && s.reserved[strings.ToLower(name)] {
		return "another Pi"
	}
	return ""
}

// linkClashLocked is the warning for a card whose name is also used on another
// Pi, or "".
func (s *server) linkClashLocked(name, slug string) string {
	if where := s.usedElsewhereLocked(name, slug); where != "" {
		return "Name also used on " + where + ": rename one of them. PrusaSlicer uploads to " + name + " are refused until then."
	}
	return ""
}

// linkSnapshot is a copy of what is needed to talk to a linked Pi.
type linkSnapshot struct {
	pi     config.LinkedPi
	usable bool
	refuse string
	cards  []cardView
}

func (s *server) linkSnap(slug string) (linkSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.links[slug]
	if l == nil {
		return linkSnapshot{}, false
	}
	return linkSnapshot{pi: l.pi, usable: l.usable(), refuse: l.refusal(), cards: append([]cardView(nil), l.cards...)}, true
}

func (ls linkSnapshot) card(rid string) (cardView, bool) {
	for _, c := range ls.cards {
		if c.ID == rid {
			return c, true
		}
	}
	return cardView{}, false
}

// remoteCall sends one request to a linked Pi's link API and returns its
// status, content type and body (at most 64 kB).
func (s *server) remoteCall(pi config.LinkedPi, timeout time.Duration, method, path, contentType string, body []byte) (int, string, []byte, error) {
	req, err := http.NewRequest(method, pi.URL+path, bytes.NewReader(body))
	if err != nil {
		return 0, "", nil, err
	}
	req.Header.Set("X-Api-Key", pi.APIKey)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	c := *s.linkClient
	c.Timeout = timeout
	res, err := c.Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return 0, "", nil, err
	}
	return res.StatusCode, res.Header.Get("Content-Type"), b, nil
}

// remoteControls sends /printers/<slug>:<id>/<action> to the linked Pi and
// everything else to the dashboard's own routes.
func (s *server) remoteControls(app http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rest, ok := strings.CutPrefix(r.URL.Path, "/printers/"); ok {
			if id, action, ok := strings.Cut(rest, "/"); ok {
				if slug, rid, ok := splitRemoteID(id); ok {
					s.forwardAction(w, r, slug, rid, action)
					return
				}
			}
		}
		app.ServeHTTP(w, r)
	})
}

// forwardAction sends a card button on a linked Pi's card to that Pi, with
// its API key, and passes its answer back.
func (s *server) forwardAction(w http.ResponseWriter, r *http.Request, slug, rid, action string) {
	if r.Method != http.MethodPost || !linkActions[action] || rid == "" || strings.Contains(action, "/") {
		http.NotFound(w, r)
		return
	}
	ls, ok := s.linkSnap(slug)
	if !ok {
		http.Error(w, "Unknown printer.", http.StatusNotFound)
		return
	}
	if !ls.usable {
		http.Error(w, ls.refuse, http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		http.Error(w, "Request too large.", http.StatusRequestEntityTooLarge)
		return
	}
	if action == "rename" {
		form, _ := url.ParseQuery(string(body))
		newName := strings.TrimSpace(form.Get("name"))
		s.mu.Lock()
		where := s.usedElsewhereLocked(newName, slug)
		s.mu.Unlock()
		if newName != "" && where != "" {
			http.Error(w, newName+" is already used by a printer on "+where+".", http.StatusConflict)
			return
		}
	}
	status, ctype, out, err := s.remoteCall(ls.pi, linkActionTimeout, http.MethodPost,
		"/link/v1/printers/"+url.PathEscape(rid)+"/"+action, r.Header.Get("Content-Type"), body)
	if err != nil {
		log.Printf("web: %s on %s at %s failed: %v", action, rid, ls.pi.Label, err)
		http.Error(w, ls.pi.Label+" offline: it did not answer, so "+action+" may not have reached it.", http.StatusServiceUnavailable)
		return
	}
	if status == http.StatusForbidden || status == http.StatusUnauthorized {
		http.Error(w, ls.pi.Label+" refused the API key. Copy the key from "+ls.pi.Label+"'s settings page into Settings > Linked Pis.", http.StatusBadGateway)
		return
	}
	if status < 300 {
		log.Printf("web: %s on %s at %s", action, rid, ls.pi.Label)
	}
	s.kickLinks()
	status, ctype = linkAnswer(status, ctype)
	w.Header().Set("Content-Type", ctype)
	w.WriteHeader(status)
	w.Write(out)
}

// linkForName finds the linked Pi showing a printer under this name, from
// the last cards it sent.
func (s *server) linkForName(name string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, slug := range s.linkOrder {
		for _, c := range s.links[slug].cards {
			if c.Name == name {
				return slug, true
			}
		}
	}
	return "", false
}

// probeLinks asks each linked Pi that answers, or runs an older build,
// whether it has a printer called name (GET /printer/<name>/api/version,
// which every printherd build serves). It finds printers on an older
// build, and a printer renamed since the last poll.
func (s *server) probeLinks(name string) (string, bool) {
	s.mu.Lock()
	var try []config.LinkedPi
	for _, slug := range s.linkOrder {
		l := s.links[slug]
		if !l.offline || l.problem == linkOldBuild {
			try = append(try, l.pi)
		}
	}
	s.mu.Unlock()
	for _, pi := range try {
		status, _, _, err := s.remoteCall(pi, defaultLinkTimeout, http.MethodGet, "/printer/"+url.PathEscape(name)+"/api/version", "", nil)
		if err == nil && status == http.StatusOK {
			return pi.Slug(), true
		}
	}
	return "", false
}

// forwardPrinterAPI serves /printer/<name>/... : PrusaSlicer's address for
// every printer. A local printer goes to api, the local upload API. A
// printer on a linked Pi gets the request streamed to that Pi's
// /printer/<name>/... with that Pi's key, after this Pi's own key is
// checked, and that Pi's answer back as is, so "upload and print" follows
// its own rules.
func (s *server) forwardPrinterAPI(api http.Handler) http.Handler {
	if api == nil {
		api = http.NotFoundHandler()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest, _ := strings.CutPrefix(r.URL.Path, "/printer/")
		name, sub, ok := strings.Cut(rest, "/")
		if !ok || name == "" || s.apiKey == nil || (sub != "api/version" && sub != "api/files/local") {
			api.ServeHTTP(w, r)
			return
		}
		local := s.hasName(name)
		remote, isRemote := s.linkForName(name)
		if local && !isRemote {
			api.ServeHTTP(w, r)
			return
		}
		if !checkKey(s.apiKey(), r.Header.Get("X-Api-Key")) {
			// The local API answers with its usual 403.
			api.ServeHTTP(w, r)
			return
		}
		if local && isRemote {
			l, _ := s.linkSnap(remote)
			apiError(w, http.StatusConflict, fmt.Sprintf("Two printers are called %s, here and on %s. Rename one of them, then send again.", name, l.pi.Label))
			return
		}
		if !isRemote {
			if remote, isRemote = s.probeLinks(name); !isRemote {
				api.ServeHTTP(w, r) // the usual "Unknown printer"
				return
			}
		}
		ls, ok := s.linkSnap(remote)
		if !ok {
			api.ServeHTTP(w, r)
			return
		}
		s.mu.Lock()
		l := s.links[remote]
		down := l != nil && l.offline && l.problem != linkOldBuild
		s.mu.Unlock()
		if down {
			// 4xx: PrusaSlicer does not retry it.
			apiError(w, http.StatusConflict, ls.pi.Label+" offline: "+name+" is on "+ls.pi.Label+", which is not answering. Upload refused.")
			return
		}
		s.proxyUpload(w, r, ls.pi, name, sub)
	})
}

// proxyUpload streams the request body to the linked Pi without holding
// it in memory.
func (s *server) proxyUpload(w http.ResponseWriter, r *http.Request, pi config.LinkedPi, name, sub string) {
	target := pi.URL + "/printer/" + url.PathEscape(name) + "/" + sub
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, r.Method, target, r.Body)
	if err != nil {
		apiError(w, http.StatusBadRequest, "Bad request.")
		return
	}
	req.ContentLength = r.ContentLength
	if ct := r.Header.Get("Content-Type"); ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	req.Header.Set("X-Api-Key", pi.APIKey)
	res, err := s.uploadClient.Do(req)
	if tooBig(err) {
		apiError(w, http.StatusRequestEntityTooLarge, tooBigText)
		return
	}
	if err != nil {
		log.Printf("api: forwarding %s %s to %s failed: %v", r.Method, sub, pi.Label, err)
		apiError(w, http.StatusConflict, pi.Label+" offline or unreachable: the upload for "+name+" did not complete. Check "+pi.Label+"'s dashboard before sending again.")
		return
	}
	defer res.Body.Close()
	// The answer has started: the rest of it must not take forever.
	defer time.AfterFunc(linkActionTimeout, cancel).Stop()
	if res.StatusCode == http.StatusForbidden {
		io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		apiError(w, http.StatusConflict, pi.Label+" refused this Pi's stored API key for it. Fix it in Settings > Linked Pis.")
		return
	}
	if r.Method == http.MethodPost {
		log.Printf("api: upload for %s forwarded to %s: HTTP %d", name, pi.Label, res.StatusCode)
		s.kickLinks()
	}
	// A redirect is never passed on: PrusaSlicer could follow it and take
	// this Pi's API key along to wherever it points. 409, because
	// PrusaSlicer sends a 5xx again.
	status, ctype := linkAnswer(res.StatusCode, res.Header.Get("Content-Type"))
	if status == http.StatusBadGateway && res.StatusCode != status {
		apiError(w, http.StatusConflict, pi.Label+" sent an answer this Pi does not understand. Check "+pi.Label+"'s dashboard before sending again.")
		return
	}
	w.Header().Set("Content-Type", ctype)
	if loc := res.Header.Get("Location"); strings.HasPrefix(loc, "/printer/") {
		w.Header().Set("Location", loc)
	}
	w.WriteHeader(status)
	io.Copy(w, io.LimitReader(res.Body, 1<<20))
}

// hasName reports whether a local printer is shown under this name.
func (s *server) hasName(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.names {
		if n == name {
			return true
		}
	}
	return false
}

// errLinkStart wraps a linked Pi's refusal of a start, with its status.
type errLinkStart struct {
	status int
	msg    string
}

func (e errLinkStart) Error() string { return e.msg }

// remotePrepare asks a linked Pi for its bed-clear question for file on
// rids (its own ids). With same set, the linked Pi must have that very
// file: it is sent the fingerprint, refuses if its copy differs, and shows
// that it checked by answering with its copy's fingerprint. An older
// printherd ignores the fields and answers without one.
func (s *server) remotePrepare(pi config.LinkedPi, file string, same *library.Fingerprint, rids []string) (prepareView, error) {
	form := url.Values{"file": {file}, "printer": rids}
	if same != nil {
		form.Set("size", strconv.FormatInt(same.Size, 10))
		form.Set("sha256", same.SHA256)
	}
	status, _, out, err := s.remoteCall(pi, linkPrepareTimeout, http.MethodPost, "/link/v1/start/prepare",
		"application/x-www-form-urlencoded", []byte(form.Encode()))
	if err != nil {
		return prepareView{}, errLinkStart{http.StatusServiceUnavailable, pi.Label + " offline: it did not answer, so nothing can start there."}
	}
	if status == http.StatusNotFound && strings.HasSuffix(strings.TrimSpace(string(out)), notInLibrary) {
		return prepareView{}, errLinkStart{status, pi.Label + ": Start refused: " + file + " is not in " + pi.Label + "'s own library. " + sameFileHelp}
	}
	if status != http.StatusOK {
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		return prepareView{}, errLinkStart{status, pi.Label + ": " + oneLine(string(out))}
	}
	var v prepareView
	// It must ask about as many printers as will start.
	if err := json.Unmarshal(out, &v); err != nil || v.Token == "" || len(v.Printers) != len(rids) {
		return prepareView{}, errLinkStart{http.StatusBadGateway, pi.Label + " sent an answer this Pi does not understand."}
	}
	if same != nil && (v.Size != same.Size || !strings.EqualFold(v.SHA256, same.SHA256)) {
		// Its question is never answered and expires there by itself.
		return prepareView{}, errLinkStart{http.StatusConflict, pi.Label + " runs an older printherd that cannot check that it has the same " + file +
			". Nothing was started. Update printherd on " + pi.Label + ", or start the print on " + pi.Label + "'s own dashboard."}
	}
	for i, n := range v.Printers {
		v.Printers[i] = cleanText(n)
	}
	return v, nil
}

// remoteConfirm spends a linked Pi's start token.
func (s *server) remoteConfirm(rs remoteStart) startView {
	v := startView{Started: []string{}, Failed: []startFailure{}}
	fail := func(msg string) startView {
		for _, n := range rs.names {
			v.Failed = append(v.Failed, startFailure{Printer: n, Error: msg})
		}
		return v
	}
	ls, ok := s.linkSnap(rs.slug)
	if !ok {
		return fail("That Pi was removed from Settings > Linked Pis.")
	}
	form := url.Values{"token": {rs.token}}
	status, _, out, err := s.remoteCall(ls.pi, linkActionTimeout, http.MethodPost, "/link/v1/start",
		"application/x-www-form-urlencoded", []byte(form.Encode()))
	if err != nil {
		return fail(ls.pi.Label + " offline: it did not answer. Check its cards before pressing Start again.")
	}
	if err := json.Unmarshal(out, &v); err != nil || (status != http.StatusOK && status != http.StatusConflict) {
		return fail(ls.pi.Label + ": " + oneLine(string(out)))
	}
	for i := range v.Started {
		v.Started[i] = cleanText(v.Started[i])
	}
	for i, f := range v.Failed {
		v.Failed[i] = startFailure{Printer: cleanText(f.Printer), Error: cleanText(f.Error)}
	}
	if v.Started == nil {
		v.Started = []string{}
	}
	if v.Failed == nil {
		v.Failed = []startFailure{}
	}
	return v
}
