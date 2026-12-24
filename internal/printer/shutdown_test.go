package printer

import (
	"strings"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/sim"
)

// Firmware safety shutdowns (MINTEMP, MAXTEMP, thermal runaway, "Printer
// stopped due to errors", kill()) fail the job and leave the printer in
// error until it restarts or someone uses Clear error. printherd never
// sends M999.

const bedMinTemp = "Heaters switched off. MINTEMP BED triggered!"

func noM999(t *testing.T, sp *sim.Printer, rec *recorder) {
	t.Helper()
	for _, c := range rec.all() {
		if strings.HasPrefix(cmdOf(c), "M999") {
			t.Errorf("sent %q; printherd never sends M999", c)
		}
	}
}

func TestBedMinTempMidJobFailsTheJob(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(cmds[49], func() { sp.Busy(time.Hour, "") })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	path := writeGcode(t, src)
	if err := p.StartJob(path); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	time.Sleep(20 * time.Millisecond)
	sp.Shutdown(bedMinTemp)
	s := waitFor(t, ch, "the job to fail", jobIn(JobFailed))
	if s.State != StateError || s.Cause != CauseSafety || !strings.Contains(s.LastError, "MINTEMP BED") {
		t.Errorf("state %q, cause %q, LastError %q; want a safety error naming MINTEMP BED", s.State, s.Cause, s.LastError)
	}
	if s.Job.StoppedAtPrinter {
		t.Error("a safety shutdown is shown as stopped at the printer")
	}
	// Start is refused, and stays refused after the second error line.
	time.Sleep(3 * testTiming.okTimeout)
	if err := p.StartJob(path); err != ErrNotIdle {
		t.Errorf("StartJob after a shutdown = %v, want ErrNotIdle", err)
	}
	if s := p.Status(); s.State != StateError || !strings.Contains(s.LastError, "MINTEMP BED") {
		t.Errorf("later: state %q, LastError %q; want the first error kept", s.State, s.LastError)
	}
	noM999(t, sp, rec)
	// Clear error returns to idle once the printer accepts commands again.
	sp.Recover()
	if err := p.ClearError(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "idle after Clear error", inState(StateIdle))
	noM999(t, sp, rec) // not from Clear error either
}

func TestHotendThermalRunawayMidJob(t *testing.T) {
	src := append([]string{"M104 S215", "M140 S60"}, moves(100)...)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(cmds[60], func() { sp.Busy(time.Hour, "") })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 60")
	time.Sleep(20 * time.Millisecond)
	sp.Shutdown("Thermal Runaway, system stopped! Heater_ID: 0")
	s := waitFor(t, ch, "the job to fail", jobIn(JobFailed))
	if s.State != StateError || !strings.Contains(s.LastError, "Thermal Runaway") {
		t.Errorf("state %q, LastError %q; want error naming the thermal runaway", s.State, s.LastError)
	}
	waitSim(t, "heaters off", func() bool { st := sp.Status(); return st.NozzleTarget == 0 && st.BedTarget == 0 })
	noM999(t, sp, rec)
}

// A shutdown line without the "Error:" prefix counts too.
func TestShutdownLineWithoutErrorPrefix(t *testing.T) {
	sp := sim.New(fast)
	p, ch := startIdle(t, sp, &recorder{}, testTiming)
	_ = p
	sp.Say("Heaters switched off. MAXTEMP triggered!")
	s := waitFor(t, ch, "error", inState(StateError))
	if !strings.Contains(s.LastError, "MAXTEMP") {
		t.Errorf("LastError %q, want MAXTEMP", s.LastError)
	}
}

func TestShutdownWhileIdleIsAnError(t *testing.T) {
	sp := sim.New(fast)
	rec := &recorder{}
	p, ch := startIdle(t, sp, rec, testTiming)
	path := writeGcode(t, moves(5))
	sp.Shutdown(bedMinTemp)
	s := waitFor(t, ch, "error", inState(StateError))
	if !strings.Contains(s.LastError, "MINTEMP BED") {
		t.Errorf("LastError %q, want MINTEMP BED", s.LastError)
	}
	if err := p.StartJob(path); err != ErrNotIdle {
		t.Errorf("StartJob = %v, want ErrNotIdle", err)
	}
	if s := p.Status(); s.Cause != CauseSafety || !strings.Contains(s.LastError, "MINTEMP BED") {
		t.Errorf("after a refused start: cause %q, LastError %q; want the shutdown still shown", s.Cause, s.LastError)
	}
	noM999(t, sp, rec)
	sp.Recover()
	if err := p.ClearError(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "idle", inState(StateIdle))
	time.Sleep(3 * testTiming.pollInterval)
	if s := p.Status(); s.State != StateIdle {
		t.Errorf("state %q after Clear error, want idle", s.State)
	}
	noM999(t, sp, rec) // not from Clear error either
}

// A reset at the printer (a "start" on the same link) ends the error.
func TestShutdownEndsWhenFirmwareRestarts(t *testing.T) {
	sp := sim.New(fast)
	rb := &rebooter{sp: sp}
	_, ch := start(t, rb.open, testTiming)
	waitFor(t, ch, "idle", inState(StateIdle))
	sp.Shutdown(bedMinTemp)
	waitFor(t, ch, "error", inState(StateError))
	rb.reboot(t)
	waitFor(t, ch, "idle after the reset", inState(StateIdle))
}

// Restart ends it too.
func TestShutdownEndsWithRestart(t *testing.T) {
	sp := sim.New(fast)
	p, ch := startIdle(t, sp, &recorder{}, testTiming)
	sp.Shutdown(bedMinTemp)
	waitFor(t, ch, "error", inState(StateError))
	if err := p.Restart(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "idle after Restart", func(s Snapshot) bool { return s.State == StateIdle && s.LastError == "" })
}

// A genuine knob Stop is still a plain stop.
func TestKnobStopIsNotAShutdown(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(cmds[49], func() { sp.Busy(time.Hour, "") })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	time.Sleep(20 * time.Millisecond)
	sp.KnobStop()
	s := waitFor(t, ch, "the job to end", jobIn(JobCancelled))
	if !s.Job.StoppedAtPrinter {
		t.Error("knob stop not shown as stopped at the printer")
	}
	s = waitFor(t, ch, "idle", inState(StateIdle))
	if s.LastError != "" {
		t.Errorf("LastError %q after a knob stop", s.LastError)
	}
}

func TestIsShutdownMessage(t *testing.T) {
	for _, m := range []string{
		"Heaters switched off. MINTEMP BED triggered!",
		"Heaters switched off. MAXTEMP triggered!",
		"Thermal Runaway, system stopped! Heater_ID: bed",
		"Printer stopped due to errors. Fix the error and use M999 to restart.",
		"Printer halted. kill() called!",
	} {
		if !isShutdownMessage(m) {
			t.Errorf("%q not recognised", m)
		}
	}
	for _, m := range []string{"checksum mismatch, Last Line: 4", "Line Number is not Last Line Number+1, Last Line: 0", "T:21.0 /0.0", "echo:busy: processing"} {
		if isShutdownMessage(m) {
			t.Errorf("%q wrongly recognised", m)
		}
	}
}
