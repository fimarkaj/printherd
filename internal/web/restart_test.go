package web

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/printer"
)

// Restart shows only where the printer accepts it: idle, error,
// disconnected, or connection_lost once the job is marked interrupted. It
// always asks first; the question says when a print was lost.
func TestCardRestartOnlyWhenAllowed(t *testing.T) {
	s, _ := newServer(Deps{})
	s.names["P01"] = "A2"
	running := printer.Job{File: "a.gcode", State: printer.JobRunning, MinutesLeft: -1}
	for st := range stateLabels {
		v := s.card("P01", printer.Snapshot{State: st, Job: running})
		want := st == printer.StateIdle || st == printer.StateError || st == printer.StateDisconnected
		if v.CanRestart != want {
			t.Errorf("%s: CanRestart = %v, want %v", st, v.CanRestart, want)
		}
		if want && v.RestartConfirm != "Restart A2?" {
			t.Errorf("%s: RestartConfirm = %q, want %q", st, v.RestartConfirm, "Restart A2?")
		}
	}

	lost := printer.Snapshot{State: printer.StateConnectionLost, Job: printer.Job{File: "a.gcode", State: printer.JobInterrupted}}
	v := s.card("P01", lost)
	if !v.CanRestart || v.RestartConfirm != "A2's print is lost. Restart the printer?" {
		t.Errorf("connection_lost with the job interrupted: CanRestart %v, RestartConfirm %q", v.CanRestart, v.RestartConfirm)
	}
	// A link lost during an SD print leaves no interrupted job: that print
	// may still be running, so only Clear error is offered.
	v = s.card("P01", printer.Snapshot{State: printer.StateConnectionLost, Job: printer.Job{File: "a.gcode", State: printer.JobFinished}})
	if v.CanRestart {
		t.Error("connection_lost without an interrupted job: Restart shown")
	}
}

func TestRestartRoute(t *testing.T) {
	f := newDash(t)
	// A corrupted line leaves a firmware error on the card; the reset and
	// the new "start" clear it.
	f.sims["SIM02"].CorruptNext(1)
	if err := f.printers["SIM02"].StartJob(f.writeLib("short.gcode", "G28\nG1 X1\n")); err != nil {
		t.Fatal(err)
	}
	f.waitSnap("SIM02", "the job to finish with an error shown", func(s printer.Snapshot) bool {
		return s.State == printer.StateIdle && s.Job.State == printer.JobFinished && s.LastError != ""
	})

	if code, body := f.post("/printers/SIM02/restart"); code != http.StatusNoContent {
		t.Fatalf("restart = %d %s", code, body)
	}
	f.waitSnap("SIM02", "idle again with the error cleared", func(s printer.Snapshot) bool {
		return s.State == printer.StateIdle && s.LastError == ""
	})
	if got := f.sims["SIM02"].Received(); slices.Contains(got, "G28") {
		t.Errorf("after the restart printer ran %q: want a fresh session", got)
	}
}

func TestRestartRefusedWhilePrinting(t *testing.T) {
	f := newDash(t)
	f.startLongJob("SIM01")
	code, body := f.post("/printers/SIM01/restart")
	if code != http.StatusConflict || !strings.Contains(body, "Cancel the print first") {
		t.Errorf("restart while printing = %d %q, want 409 asking to cancel first", code, body)
	}
	if s := f.printers["SIM01"].Status(); s.State != printer.StatePrinting {
		t.Errorf("state %q after a refused restart, want still printing", s.State)
	}
	if code, _ := f.post("/printers/NOPE/restart"); code != http.StatusNotFound {
		t.Errorf("restart on an unknown printer = %d, want 404", code)
	}
}

// After a link lost mid-print, Restart is the person's say-so to reset
// the printer and reconnect, and it acknowledges the alert.
func TestRestartAfterConnectionLost(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	f.startConfirmed(f.longJob(), "SIM01")
	st.waitCard("SIM01", "printing", cardState(printer.StatePrinting))
	f.sims["SIM01"].Disconnect()
	// The alert and the state reach the card separately, in any order.
	v := st.waitCard("SIM01", "connection lost alert and state", func(v cardView) bool {
		return hasAlert(alertConnectionLost)(v) && v.State == string(printer.StateConnectionLost)
	})
	if !v.CanRestart || v.RestartConfirm != "SIM01's print is lost. Restart the printer?" {
		t.Errorf("connection lost card: CanRestart %v, RestartConfirm %q", v.CanRestart, v.RestartConfirm)
	}
	if code, body := f.post("/printers/SIM01/restart"); code != http.StatusNoContent {
		t.Fatalf("restart = %d %s", code, body)
	}
	st.waitCard("SIM01", "idle, alert cleared", func(v cardView) bool {
		return v.State == string(printer.StateIdle) && v.Alert == "" && v.JobLabel == "Print interrupted"
	})
}

func TestRestartNeedsLoginAndSameOrigin(t *testing.T) {
	f := newDash(t)
	f.sims["SIM02"].CorruptNext(1)
	if err := f.printers["SIM02"].StartJob(f.writeLib("short.gcode", "G28\nG1 X1\n")); err != nil {
		t.Fatal(err)
	}
	f.waitSnap("SIM02", "an error shown", func(s printer.Snapshot) bool {
		return s.State == printer.StateIdle && s.LastError != ""
	})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Post(f.srv.URL+"/printers/SIM02/restart", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("restart without login = %d, want redirect to login", resp.StatusCode)
	}
	req, _ := http.NewRequest("POST", f.srv.URL+"/printers/SIM02/restart", nil)
	req.Header.Set("X-Test-Auth", "ok")
	req.Header.Set("Origin", "http://evil.example")
	if code, _ := do(t, req); code != http.StatusForbidden {
		t.Errorf("cross-site restart = %d, want 403", code)
	}
	time.Sleep(200 * time.Millisecond)
	if s := f.printers["SIM02"].Status(); s.LastError == "" || s.State != printer.StateIdle {
		t.Errorf("after refused requests: state %q, LastError %q; want the printer untouched", s.State, s.LastError)
	}
}

// The panel asks before restarting, with the card's own question: the
// admin's page carries the Restart button, the script fills in the question.
func TestDashboardRestartButton(t *testing.T) {
	f := newDash(t)
	f.startLongJob("SIM01")
	_, body := f.req("GET", "/", nil, "")
	if !strings.Contains(body, `data-action="restart" data-confirm=""`) {
		t.Error("the admin's dashboard has no Restart button template")
	}
	_, js := f.req("GET", "/static/dashboard.js", nil, "")
	if !strings.Contains(js, "restartConfirm") || !strings.Contains(js, "canRestart") {
		t.Error("dashboard.js does not use canRestart and restartConfirm")
	}
	v := f.s.card("SIM02", f.printers["SIM02"].Status())
	if !v.CanRestart || v.RestartConfirm != "Restart SIM02?" {
		t.Errorf("idle card: CanRestart %v, RestartConfirm %q", v.CanRestart, v.RestartConfirm)
	}
}
