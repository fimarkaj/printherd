package web

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/printer"
)

// Cards and alerts for what the printer reports on its own during a USB
// job: a runout or other wait for a person, a stop at the knob, and a
// pause the printer has not confirmed yet.

func TestAlertOnNeedsAttention(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	f.startConfirmed(f.longJob(), "SIM01")
	st.waitCard("SIM01", "printing", cardState(printer.StatePrinting))

	f.sims["SIM01"].RunOut()
	// The alert and the state reach the card separately, in any order.
	v := st.waitCard("SIM01", "needs attention alert and state", func(v cardView) bool {
		return hasAlert(alertNeedsAttention)(v) && v.State == string(printer.StateNeedsAttention)
	})
	if v.State != string(printer.StateNeedsAttention) || v.StateLabel != "Needs attention" {
		t.Errorf("card state %q (%q), want needs_attention", v.State, v.StateLabel)
	}
	if !strings.Contains(v.Attention, "runout") {
		t.Errorf("card attention %q, want the runout", v.Attention)
	}
	if !strings.Contains(v.AlertText, "SIM01 needs attention: long.gcode is on hold.") || !strings.Contains(v.AlertText, "runout") {
		t.Errorf("alert text %q", v.AlertText)
	}
	if v.CanPause || v.CanResume || !v.CanCancel {
		t.Errorf("buttons pause %v resume %v cancel %v; want only cancel", v.CanPause, v.CanResume, v.CanCancel)
	}
	if !strings.Contains(v.Class(), "alert-needs_attention") || !strings.Contains(v.Class(), "state-needs_attention") {
		t.Errorf("card class %q does not change color", v.Class())
	}
	for _, action := range []string{"pause", "resume"} {
		code, body := f.post("/printers/SIM01/" + action)
		if code != http.StatusConflict || !strings.Contains(body, "waiting for someone at the printer") {
			t.Errorf("%s during runout = %d %q, want 409 and why", action, code, body)
		}
	}

	// Dealt with at the printer: the card goes back to printing and the
	// alert goes by itself.
	f.sims["SIM01"].FinishFilamentChange()
	v = st.waitCard("SIM01", "printing again without the alert", func(v cardView) bool {
		return v.State == string(printer.StatePrinting) && v.Alert == ""
	})
	if v.Attention != "" {
		t.Errorf("card attention %q after the change, want none", v.Attention)
	}
}

func TestAlertOnStoppedAtPrinter(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	f.startConfirmed(f.longJob(), "SIM02")
	st.waitCard("SIM02", "printing", cardState(printer.StatePrinting))
	f.sims["SIM02"].KnobCancel()
	v := st.waitCard("SIM02", "stopped alert and state", func(v cardView) bool {
		return hasAlert(alertStopped)(v) && v.State == string(printer.StateIdle)
	})
	if v.AlertText != "SIM02: long.gcode was stopped at the printer." {
		t.Errorf("alert text %q", v.AlertText)
	}
	if v.JobLabel != "Stopped at printer" {
		t.Errorf("job label %q, want Stopped at printer", v.JobLabel)
	}
}

func TestPausingCard(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	// The long job's M109 never finishes, so M601 waits behind it: the
	// pause is asked for and never confirmed.
	f.startConfirmed(f.longJob(), "SIM01")
	st.waitCard("SIM01", "printing", cardState(printer.StatePrinting))
	if code, body := f.post("/printers/SIM01/pause"); code != http.StatusNoContent {
		t.Fatalf("pause = %d %q", code, body)
	}
	v := st.waitCard("SIM01", "pausing", cardState(printer.StatePausing))
	if v.StateLabel != "Pausing…" || v.CanPause || v.CanResume || !v.CanCancel {
		t.Errorf("pausing card = %+v; want label Pausing…, only cancel", v)
	}
	time.Sleep(300 * time.Millisecond)
	if s := f.printers["SIM01"].Status(); s.State != printer.StatePausing {
		t.Errorf("state %q before the printer confirmed, want pausing", s.State)
	}
	if v.Alert != "" {
		t.Errorf("pausing raised an alert: %q", v.Alert)
	}
}

func TestAlertKindsHostActions(t *testing.T) {
	running := printer.Snapshot{State: printer.StatePrinting, Job: printer.Job{File: "a.gcode", State: printer.JobRunning}}
	attention := printer.Snapshot{State: printer.StateNeedsAttention, Attention: "Filament runout", Job: printer.Job{File: "a.gcode", State: printer.JobPaused}}
	paused := printer.Snapshot{State: printer.StatePaused, Job: printer.Job{File: "a.gcode", State: printer.JobPaused}}
	stopped := printer.Snapshot{State: printer.StateIdle, Job: printer.Job{File: "a.gcode", State: printer.JobCancelled, StoppedAtPrinter: true}}
	for _, c := range []struct {
		name      string
		prev, cur printer.Snapshot
		want      string
	}{
		{"needs attention", running, attention, alertNeedsAttention},
		{"still needs attention", attention, attention, ""},
		{"from paused to needs attention", paused, attention, alertNeedsAttention},
		{"attention dealt with", attention, running, ""},
		{"stopped at the printer", running, stopped, alertStopped},
		{"paused", running, paused, ""},
	} {
		if got := alertKind(c.prev, c.cur, true); got != c.want {
			t.Errorf("%s: alertKind = %q, want %q", c.name, got, c.want)
		}
	}
	for _, c := range []struct {
		a    alert
		want string
	}{
		{alert{Kind: alertNeedsAttention, File: "a.gcode", Err: "Filament runout."}, "P01 needs attention: a.gcode is on hold. Filament runout."},
		{alert{Kind: alertStopped, File: "a.gcode"}, "P01: a.gcode was stopped at the printer."},
	} {
		if got := alertText("P01", c.a); got != c.want {
			t.Errorf("alertText(%+v) = %q, want %q", c.a, got, c.want)
		}
	}
}

// A cancel waits for the line in flight. The card must not look like a
// print that goes on, and must say that the heaters can still be on.
func TestCancellingCard(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	// The long job's M109 never finishes, so the cancel waits behind it.
	f.startConfirmed(f.longJob(), "SIM01")
	st.waitCard("SIM01", "printing", cardState(printer.StatePrinting))
	if code, body := f.post("/printers/SIM01/cancel"); code != http.StatusNoContent {
		t.Fatalf("cancel = %d %q", code, body)
	}
	v := st.waitCard("SIM01", "cancelling", func(v cardView) bool { return v.Cancelling })
	if v.StateLabel != "Cancelling…" || v.CanPause || v.CanResume || v.CanCancel || v.CanSpeed || v.CanStart ||
		!strings.Contains(v.Note, "heaters can still be on") {
		t.Errorf("cancelling card = %+v; want its own label, no buttons and a word about the heaters", v)
	}
	for _, action := range []string{"cancel", "pause"} {
		code, body := f.post("/printers/SIM01/" + action)
		if code != http.StatusConflict || !strings.Contains(body, "already cancelling") || !strings.Contains(body, "power switch") {
			t.Errorf("%s while cancelling = %d %q, want 409 and what goes on", action, code, body)
		}
	}
}
