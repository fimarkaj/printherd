package web

// Identify and the naming wizard: ways to tell which physical printer a
// card is, without unplugging anything.
//
//	POST /printers/{id}/identify       M117 "I am <name>" and three beeps
//	POST /printers/{id}/name-me        start or refresh the wizard's call
//	POST /printers/{id}/name-me/stop   stop it
//	POST /name-me/stop                 stop every printer's call
//	GET  /settings/name-printers       the wizard page
//
// Everything goes through the printer's own link (printer.Announce): no
// port is opened or reopened, and a printing printer gets only the LCD
// message, never a beep.
//
// The wizard's call on one printer shows "Name me" on its LCD and, while
// the printer is idle, beeps about every 2 s. The page refreshes it with
// POST name-me every few seconds; it is a lease, so a closed tab or a lost
// network ends the beeping by itself within leaseFor. It also ends when
// the printer is renamed, when the page moves on or leaves, and when a
// job starts on a printer that was beeping. After a job started, further
// refreshes are refused until the page starts a new call (fresh=1) or stops
// this one, so a page left open does not start beeping again when the
// print ends.

import (
	"encoding/json"
	"errors"
	"html/template"
	"log"
	"net/http"
	"sort"
	"time"

	"github.com/fimarkaj/printherd/internal/printer"
)

// beepsPerIdentify is how many beeps one Identify sounds on an idle printer.
const beepsPerIdentify = 3

// Timing of the wizard's call. Tests shrink them.
const (
	defaultBeepEvery = 2 * time.Second
	defaultLeaseFor  = 8 * time.Second
)

// nameMeCall is the wizard's call on one printer.
type nameMeCall struct {
	stop     chan struct{}
	deadline time.Time // guarded by server.nmMu
}

// announceError answers a failed Identify or wizard call. It reports
// whether err was one.
func (s *server) announceError(w http.ResponseWriter, id string, err error) bool {
	name := s.name(id)
	switch {
	case err == nil:
		return false
	case errors.Is(err, printer.ErrNotConnected):
		http.Error(w, name+" is not connected.", http.StatusConflict)
	case errors.Is(err, printer.ErrNotIdle):
		http.Error(w, name+" is in an error state. Clear the error first.", http.StatusConflict)
	case errors.Is(err, printer.ErrClosed):
		http.Error(w, name+" is shutting down.", http.StatusServiceUnavailable)
	default:
		http.Error(w, oneLine(err.Error()), http.StatusInternalServerError)
	}
	return true
}

// identify shows "I am <name>" on the printer's LCD and beeps three times;
// a printer that is printing only gets the message.
func (s *server) identify(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	p := s.printer(id)
	if p == nil {
		http.Error(w, "Unknown printer.", http.StatusNotFound)
		return
	}
	name := s.name(id)
	if s.announceError(w, id, p.Announce("I am "+name, beepsPerIdentify)) {
		return
	}
	log.Printf("web: identify %s", name)
	w.WriteHeader(http.StatusNoContent)
}

// nameMe starts the wizard's call on a printer, or refreshes its lease.
// Form fields, both optional: name is the name the page believes the
// printer has (a refresh that arrives after a rename is refused, so it
// cannot start a call on the renamed printer), and fresh=1 marks the first
// request for this printer, which may start a call even after a print
// ended an earlier one.
func (s *server) nameMe(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	p := s.printer(id)
	if p == nil {
		http.Error(w, "Unknown printer.", http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if n := r.FormValue("name"); n != "" && n != s.name(id) {
		http.Error(w, "This printer is now called "+s.name(id)+".", http.StatusConflict)
		return
	}
	s.nmMu.Lock()
	if r.FormValue("fresh") == "1" {
		delete(s.nameMeOff, id)
	} else if s.nameMeOff[id] {
		s.nmMu.Unlock()
		http.Error(w, s.name(id)+" started a print, so it is not being called any more.", http.StatusConflict)
		return
	}
	call := s.nameMeCalls[id]
	if call != nil {
		call.deadline = time.Now().Add(s.leaseFor)
		s.nmMu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.nmMu.Unlock()

	// A new call shows its message at once, so a printer that cannot be
	// reached is reported to the page right away.
	state := p.Status().State
	beeps := 0
	if state == printer.StateIdle {
		beeps = 1
	}
	if s.announceError(w, id, p.Announce(nameMeText, beeps)) {
		return
	}
	call = &nameMeCall{stop: make(chan struct{}), deadline: time.Now().Add(s.leaseFor)}
	s.nmMu.Lock()
	if s.nameMeCalls[id] != nil { // another request got in first
		s.nmMu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.nameMeCalls[id] = call
	s.nmMu.Unlock()
	go s.runNameMe(id, p, call, beeps > 0)
	w.WriteHeader(http.StatusNoContent)
}

// nameMeText is what the wizard shows on the printer's LCD.
const nameMeText = "Name me"

// runNameMe repeats the call while its lease lasts. beeping is true when
// the first round beeped: the printer was idle. A beeping printer that
// stops being idle (a job started) ends the call; a printer that was busy
// at first only waits, and starts beeping if it becomes idle.
func (s *server) runNameMe(id string, p *printer.Printer, call *nameMeCall, beeping bool) {
	defer s.endNameMe(id, call)
	tick := time.NewTicker(s.beepEvery)
	defer tick.Stop()
	for {
		select {
		case <-call.stop:
			return
		case <-s.done:
			return
		case <-tick.C:
		}
		s.nmMu.Lock()
		expired := !time.Now().Before(call.deadline)
		s.nmMu.Unlock()
		if expired {
			log.Printf("web: name-me for %s ended: the page stopped asking", s.name(id))
			return
		}
		if p.Status().State != printer.StateIdle {
			if beeping {
				log.Printf("web: name-me for %s ended: it is not idle any more", s.name(id))
				s.nmMu.Lock()
				s.nameMeOff[id] = true
				s.nmMu.Unlock()
				return
			}
			continue
		}
		// Announce only beeps when the printer is idle, so a job that
		// starts between the check and the command still hears nothing.
		if err := p.Announce(nameMeText, 1); err != nil {
			if errors.Is(err, printer.ErrClosed) {
				return
			}
			continue
		}
		beeping = true
	}
}

// endNameMe forgets call, unless it was already replaced.
func (s *server) endNameMe(id string, call *nameMeCall) {
	s.nmMu.Lock()
	if s.nameMeCalls[id] == call {
		delete(s.nameMeCalls, id)
	}
	s.nmMu.Unlock()
}

// stopNameMe ends the wizard's call on printer id, if there is one.
func (s *server) stopNameMe(id string) {
	s.nmMu.Lock()
	call := s.nameMeCalls[id]
	delete(s.nameMeCalls, id)
	delete(s.nameMeOff, id)
	s.nmMu.Unlock()
	if call != nil {
		close(call.stop)
	}
}

func (s *server) stopAllNameMe() {
	s.nmMu.Lock()
	ids := make([]string, 0, len(s.nameMeCalls)+len(s.nameMeOff))
	for id := range s.nameMeCalls {
		ids = append(ids, id)
	}
	for id := range s.nameMeOff {
		ids = append(ids, id)
	}
	s.nmMu.Unlock()
	for _, id := range ids {
		s.stopNameMe(id)
	}
}

func (s *server) nameMeStop(w http.ResponseWriter, r *http.Request) {
	if id := r.PathValue("id"); id != "" {
		s.stopNameMe(id)
	} else {
		s.stopAllNameMe()
	}
	w.WriteHeader(http.StatusNoContent)
}

// nameMeCalling reports whether the wizard is calling on printer id.
func (s *server) nameMeCalling(id string) bool {
	s.nmMu.Lock()
	defer s.nmMu.Unlock()
	return s.nameMeCalls[id] != nil
}

// ---- the wizard page -------------------------------------------------------

// wizardPrinter is one printer the wizard goes through.
type wizardPrinter struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
	// Olds are the printer's old names.
	Olds []string `json:"olds"`
}

// nameWizard serves /settings/name-printers. The printers are in the page
// as JSON; the script walks through them one at a time.
func (s *server) nameWizard(w http.ResponseWriter, r *http.Request) {
	var list []wizardPrinter
	for _, e := range s.list() {
		s.mu.Lock()
		olds := append([]string{}, s.olds[e.id]...)
		s.mu.Unlock()
		list = append(list, wizardPrinter{ID: e.id, Name: s.name(e.id), State: string(e.p.Status().State), Olds: olds})
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	if list == nil {
		list = []wizardPrinter{}
	}
	// json.Marshal escapes <, > and &, so this cannot end the script early.
	data, _ := json.Marshal(list)
	renderPage(w, http.StatusOK, "name-printers.html", struct {
		pageInfo
		JSON template.JS
		// FromSetup: the page leads back to the setup page. A fixed flag,
		// never an address from the request.
		FromSetup bool
	}{pageFor(r, "settings"), template.JS(data), r.URL.Query().Get("from") == "setup"})
}
