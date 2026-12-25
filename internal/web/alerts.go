package web

// Alerts: when a print finishes, fails, is interrupted, loses its USB
// connection, is stopped at the printer, or needs someone at the printer
// (filament runout, a filament change, the printer waiting at its
// screen), the printer's card carries an alert until someone dismisses
// it, clears the error, or starts the next print. A needs-attention alert
// also goes away by itself once the printer carries on. Each alert has a number
// that is new every time one fires; the page plays a sound and shows a
// browser notification for a number it has not seen before, so a reload or
// a reconnected stream never repeats an old alert.

import (
	"log"
	"net/http"

	"github.com/fimarkaj/printherd/internal/printer"
)

// Alert kinds; also the card's alert-<kind> CSS class.
const (
	alertFinished       = "finished"
	alertFailed         = "failed"
	alertInterrupted    = "interrupted"
	alertConnectionLost = "connection_lost"
	alertNeedsAttention = "needs_attention"
	alertStopped        = "stopped_at_printer"
)

// alert is what fired on a printer's card.
type alert struct {
	ID   int64
	Kind string
	File string
	Err  string
	// SD: the link was lost during a print from the printer's SD card.
	SD bool
}

// jobActive reports whether js is a job still going (needs_attention
// counts: its job is paused).
func jobActive(js printer.JobState) bool {
	return js == printer.JobRunning || js == printer.JobPaused
}

// alertKind decides whether going from prev to cur fires an alert. active
// is whether the watcher saw a job running before cur. A job that started
// and ended between two snapshots the watcher read still counts when its
// outcome differs from prev's job; only a job identical in file, size and
// outcome to the previous one and shorter than the watcher's wake-up can
// go unnoticed, which no real print is.
func alertKind(prev, cur printer.Snapshot, active bool) string {
	if cur.State == printer.StateConnectionLost && prev.State != printer.StateConnectionLost {
		return alertConnectionLost
	}
	if cur.State == printer.StateNeedsAttention && prev.State != printer.StateNeedsAttention {
		return alertNeedsAttention
	}
	changed := prev.Job.State != cur.Job.State || prev.Job.File != cur.Job.File || prev.Job.Size != cur.Job.Size
	// Disconnected with a job just ended is the program closing the
	// printer (shutdown), not something to alert about.
	if !(active || changed) || cur.State == printer.StateDisconnected {
		return ""
	}
	switch cur.Job.State {
	case printer.JobFinished:
		return alertFinished
	case printer.JobFailed:
		return alertFailed
	case printer.JobInterrupted:
		return alertInterrupted
	case printer.JobCancelled:
		// Stopped at the printer: whoever watches the dashboard did not
		// do it. Cancelled from the dashboard is their own doing.
		if cur.Job.StoppedAtPrinter {
			return alertStopped
		}
	}
	return ""
}

// watch follows one printer for the life of its actor and raises alerts.
func (s *server) watch(id string, p *printer.Printer) {
	ch := p.Subscribe()
	defer p.Unsubscribe(ch)
	prev, ok := <-ch
	if !ok {
		return
	}
	active := jobActive(prev.Job.State)
	for {
		var cur printer.Snapshot
		select {
		case cur, ok = <-ch:
			if !ok {
				return
			}
		case <-s.done:
			return
		}
		if jobActive(cur.Job.State) {
			active = true
		}
		if kind := alertKind(prev, cur, active); kind != "" {
			s.raise(id, kind, cur)
		} else if prev.State == printer.StateNeedsAttention && cur.State != printer.StateNeedsAttention {
			// Someone dealt with it at the printer.
			s.clearAlertKind(id, alertNeedsAttention)
		}
		if !jobActive(cur.Job.State) {
			active = false
		}
		prev = cur
	}
}

func (s *server) raise(id, kind string, snap printer.Snapshot) {
	s.mu.Lock()
	s.alertSeq++
	a := alert{ID: s.alertSeq, Kind: kind, File: snap.Job.File, Err: snap.LastError}
	if kind == alertNeedsAttention {
		a.Err = snap.Attention
	}
	if snap.SDHeld {
		a.SD, a.File = true, ""
	}
	s.alerts[id] = a
	name := s.names[id]
	s.mu.Unlock()
	log.Printf("web: alert on %s: %s", name, alertText(name, a))
	s.notify()
}

// jobStarted is called after a confirmed start succeeded on id: the new
// print replaces the old alert.
func (s *server) jobStarted(id string) {
	s.mu.Lock()
	delete(s.alerts, id)
	s.mu.Unlock()
}

func (s *server) clearAlert(id string) {
	s.mu.Lock()
	_, had := s.alerts[id]
	delete(s.alerts, id)
	s.mu.Unlock()
	if had {
		s.notify()
	}
}

// clearAlertKind clears a card's alert if it is of kind.
func (s *server) clearAlertKind(id, kind string) {
	s.mu.Lock()
	a, had := s.alerts[id]
	had = had && a.Kind == kind
	if had {
		delete(s.alerts, id)
	}
	s.mu.Unlock()
	if had {
		s.notify()
	}
}

func (s *server) alertFor(id string) (alert, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.alerts[id]
	return a, ok
}

// dismiss clears a card's alert.
func (s *server) dismiss(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.printer(id) == nil {
		http.Error(w, "Unknown printer.", http.StatusNotFound)
		return
	}
	s.clearAlert(id)
	w.WriteHeader(http.StatusNoContent)
}

// alertText is the one line the card and the browser notification show.
func alertText(name string, a alert) string {
	file := a.File
	if file == "" {
		file = "the print"
	}
	detail := ""
	if a.Err != "" {
		detail = " " + oneLine(a.Err)
	}
	switch a.Kind {
	case alertFinished:
		return name + " finished " + file + "."
	case alertFailed:
		return name + ": " + file + " failed." + detail
	case alertInterrupted:
		return name + ": " + file + " was interrupted." + detail
	case alertNeedsAttention:
		return name + " needs attention: " + file + " is on hold." + detail
	case alertStopped:
		return name + ": " + file + " was stopped at the printer." + detail
	case alertConnectionLost:
		if a.SD {
			return name + " lost its USB connection during a print from its SD card. It may still be printing."
		}
		if a.File == "" {
			return name + " lost its USB connection."
		}
		return name + " lost its USB connection during " + file + ". The print is interrupted."
	}
	return ""
}
