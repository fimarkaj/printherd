package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/printer"
)

func newTestServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// startConfirmed starts file on name through the bed-clear flow.
func (f *dashFixture) startConfirmed(file, name string) {
	f.t.Helper()
	q := f.prepare(file, name)
	if code, v := f.confirm(q.Token, nil); code != http.StatusOK || len(v.Started) != 1 {
		f.t.Fatalf("start %s on %s = %d %+v", file, name, code, v)
	}
}

func hasAlert(kind string) func(cardView) bool {
	return func(v cardView) bool { return v.Alert == kind }
}

func TestAlertOnFinished(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	st.waitCard("SIM01", "first card", func(cardView) bool { return true })
	f.startConfirmed(f.shortJob(), "SIM01")
	v := st.waitCard("SIM01", "finished alert", hasAlert(alertFinished))
	if v.AlertID == 0 || v.AlertText != "SIM01 finished short.gcode." {
		t.Errorf("finished card = %+v", v)
	}
	if !strings.Contains((cardView{State: v.State, Alert: v.Alert}).Class(), "alert-finished") {
		t.Error("card class does not change color")
	}
	first := v.AlertID

	// Dismiss clears it.
	if code, _ := f.post("/printers/SIM01/dismiss"); code != http.StatusNoContent {
		t.Fatalf("dismiss = %d", code)
	}
	st.waitCard("SIM01", "alert dismissed", func(v cardView) bool { return v.Alert == "" })

	// The next finished print is a new alert with a new number, so the
	// browser plays it again.
	f.startConfirmed("short.gcode", "SIM01")
	v = st.waitCard("SIM01", "second finished alert", hasAlert(alertFinished))
	if v.AlertID <= first {
		t.Errorf("second alert id %d, first %d", v.AlertID, first)
	}
}

func TestAlertOnConnectionLost(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	f.startConfirmed(f.longJob(), "SIM01")
	st.waitCard("SIM01", "printing", cardState(printer.StatePrinting))
	f.sims["SIM01"].Disconnect()
	v := st.waitCard("SIM01", "connection lost alert", hasAlert(alertConnectionLost))
	if !strings.Contains(v.AlertText, "lost its USB connection during long.gcode") {
		t.Errorf("alert text = %q", v.AlertText)
	}
	// Clear error acknowledges the alert too.
	if code, _ := f.post("/printers/SIM01/clear-error"); code != http.StatusNoContent {
		t.Fatalf("clear-error = %d", code)
	}
	st.waitCard("SIM01", "alert cleared", func(v cardView) bool { return v.Alert == "" })
}

func TestAlertOnInterrupted(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	f.startConfirmed(f.longJob(), "SIM02")
	st.waitCard("SIM02", "printing", cardState(printer.StatePrinting))
	// The printer rebooting mid-print interrupts the job.
	f.sims["SIM02"].Restart()
	v := st.waitCard("SIM02", "interrupted alert", hasAlert(alertInterrupted))
	if !strings.Contains(v.AlertText, "long.gcode was interrupted") || !strings.Contains(v.AlertText, "restarted") {
		t.Errorf("alert text = %q", v.AlertText)
	}
}

func TestNoAlertOnCancel(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	f.startConfirmed(f.longJob(), "SIM01")
	st.waitCard("SIM01", "printing", cardState(printer.StatePrinting))
	if code, _ := f.post("/printers/SIM01/cancel"); code != http.StatusNoContent {
		t.Fatal("cancel failed")
	}
	// The cancel sequence waits behind the M109 the slow sim never
	// finishes, so the job is cancelled but the printer not yet idle.
	v := st.waitCard("SIM01", "cancelled", func(v cardView) bool { return v.JobLabel == "Cancelled" })
	time.Sleep(200 * time.Millisecond)
	if v.Alert != "" {
		t.Errorf("cancel raised an alert: %+v", v)
	}
	if _, ok := f.s.alertFor("SIM01"); ok {
		t.Error("cancel raised an alert")
	}
}

func TestStartClearsTheOldAlert(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	f.startConfirmed(f.shortJob(), "SIM01")
	st.waitCard("SIM01", "finished alert", hasAlert(alertFinished))
	f.startConfirmed(f.longJob(), "SIM01")
	v := st.waitCard("SIM01", "printing without alert", func(v cardView) bool {
		return v.State == string(printer.StatePrinting) && v.Alert == ""
	})
	if v.AlertText != "" {
		t.Errorf("card = %+v", v)
	}
}

// TestAlertKinds covers every terminal state, including a failed job, which
// the sim cannot produce quickly (it takes the 40 s lost-ok timeout).
func TestAlertKinds(t *testing.T) {
	running := printer.Snapshot{State: printer.StatePrinting, Job: printer.Job{File: "a.gcode", State: printer.JobRunning}}
	for _, c := range []struct {
		name   string
		cur    printer.Snapshot
		active bool
		want   string
	}{
		{"finished", printer.Snapshot{State: printer.StateIdle, Job: printer.Job{State: printer.JobFinished}}, true, alertFinished},
		{"failed", printer.Snapshot{State: printer.StateError, Job: printer.Job{State: printer.JobFailed}}, true, alertFailed},
		{"interrupted", printer.Snapshot{State: printer.StateError, Job: printer.Job{State: printer.JobInterrupted}}, true, alertInterrupted},
		{"connection lost", printer.Snapshot{State: printer.StateConnectionLost, Job: printer.Job{State: printer.JobInterrupted}}, true, alertConnectionLost},
		{"cancelled", printer.Snapshot{State: printer.StatePrinting, Job: printer.Job{State: printer.JobCancelled}}, true, ""},
		{"shutdown", printer.Snapshot{State: printer.StateDisconnected, Job: printer.Job{State: printer.JobInterrupted}}, true, ""},
		{"still running", running, true, ""},
	} {
		if got := alertKind(running, c.cur, c.active); got != c.want {
			t.Errorf("%s: alertKind = %q, want %q", c.name, got, c.want)
		}
	}
	for _, c := range []struct {
		a    alert
		want string
	}{
		{alert{Kind: alertFinished, File: "a.gcode"}, "P01 finished a.gcode."},
		{alert{Kind: alertFailed, File: "a.gcode", Err: "no response\nfrom printer"}, "P01: a.gcode failed. no response from printer"},
		{alert{Kind: alertInterrupted, File: "a.gcode", Err: "printer restarted during print"}, "P01: a.gcode was interrupted. printer restarted during print"},
		{alert{Kind: alertConnectionLost, File: "a.gcode"}, "P01 lost its USB connection during a.gcode. The print is interrupted."},
	} {
		if got := alertText("P01", c.a); got != c.want {
			t.Errorf("alertText(%+v) = %q, want %q", c.a, got, c.want)
		}
	}
}

// TestAlertForAJobTheWatcherNeverSawRunning: a job that started and ended
// between two snapshots still alerts when its outcome is new, and a repeat
// of an old snapshot (temperatures changing) never does.
func TestAlertForAJobTheWatcherNeverSawRunning(t *testing.T) {
	idle := printer.Snapshot{State: printer.StateIdle}
	done := printer.Snapshot{State: printer.StateIdle, Job: printer.Job{File: "a.gcode", State: printer.JobFinished, Size: 10}}
	if got := alertKind(idle, done, false); got != alertFinished {
		t.Errorf("first job finished unseen: %q", got)
	}
	failed := printer.Snapshot{State: printer.StateError, Job: printer.Job{File: "a.gcode", State: printer.JobFailed, Size: 10}}
	if got := alertKind(done, failed, false); got != alertFailed {
		t.Errorf("next job failed unseen: %q", got)
	}
	warmer := done
	warmer.Temp.Nozzle = 30
	if got := alertKind(done, warmer, false); got != "" {
		t.Errorf("a temperature update on an old finished job alerted: %q", got)
	}
}
