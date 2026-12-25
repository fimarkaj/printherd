package printer

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/marlin"
	"github.com/fimarkaj/printherd/internal/sim"
)

// While a card shows an error, someone can start a print from the printer's
// SD card. M27 keeps being asked so that it is seen (a restart of the program
// would end it), except after a firmware safety stop.

// tooLong is a command no G-code file has: the job fails on the host's side.
var tooLong = "M117 " + strings.Repeat("x", 2*marlin.MaxCommand)

// slowHeat makes an M109 last about two seconds, to reset the printer in.
var slowHeat = sim.Options{Second: 10 * time.Millisecond, HeatRate: 1, Ambient: 23.5}

func sdPollTiming() timing {
	tm := testTiming
	tm.sdPoll = 20 * time.Millisecond
	return tm
}

// sdWhileInError starts an SD print on a printer in error and checks that it
// is seen, that the error stays, and that Restart is refused.
func sdWhileInError(t *testing.T, sp *sim.Printer, p *Printer, ch <-chan Snapshot) {
	t.Helper()
	before := p.Status()
	sp.SetSDPrint(10, 100)
	s := waitFor(t, ch, "the SD print", func(s Snapshot) bool { return s.SD.Total > 0 })
	if s.State != StateError || s.LastError != before.LastError || s.Cause != before.Cause {
		t.Errorf("state %s, error %q: the card must keep its error %q", s.State, s.LastError, before.LastError)
	}
	if err := p.Restart(); !errors.Is(err, ErrSDPrinting) {
		t.Errorf("Restart = %v, want ErrSDPrinting", err)
	}
	if err := p.StartJob(writeGcode(t, []string{"G1 X1"})); !errors.Is(err, ErrNotIdle) {
		t.Errorf("StartJob = %v, want ErrNotIdle", err)
	}
}

func TestSDPrintSeenWhileInError(t *testing.T) {
	for _, tc := range []struct {
		name string
		// fail brings the printer to the error state during a job.
		fail func(t *testing.T, sp *sim.Printer, p *Printer)
	}{
		{"reset during a job", func(t *testing.T, sp *sim.Printer, p *Printer) {
			if err := p.StartJob(writeGcode(t, []string{"M109 S215"})); err != nil {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
			sp.Restart()
		}},
		// The job fails on the host's side, without a new handshake.
		{"failed job", func(t *testing.T, sp *sim.Printer, p *Printer) {
			if err := p.StartJob(writeGcode(t, []string{"G1 X1", tooLong})); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp := sim.New(slowHeat)
			p, ch := startIdle(t, sp, &recorder{}, sdPollTiming())
			tc.fail(t, sp, p)
			waitFor(t, ch, "error", inState(StateError))
			sdWhileInError(t, sp, p, ch)

			// The SD print ends: the error stays, the list is clear.
			sp.SetSDPrint(0, 0)
			waitFor(t, ch, "the SD print over", func(s Snapshot) bool { return s.SD.Total == 0 && s.State == StateError })
			if err := p.ClearError(); err != nil {
				t.Fatal(err)
			}
			waitFor(t, ch, "idle", inState(StateIdle))
		})
	}
}

// ClearError on a live link does not reset the printer: the SD print goes on.
func TestClearErrorDuringSDPrintKeepsIt(t *testing.T) {
	sp := sim.New(fast)
	p, ch := startIdle(t, sp, &recorder{}, sdPollTiming())
	if err := p.StartJob(writeGcode(t, []string{tooLong})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "error", inState(StateError))
	sdWhileInError(t, sp, p, ch)
	if err := p.ClearError(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "sd printing", inState(StateSDPrinting))
}

// Nothing new goes to a printer that stopped itself.
func TestNoSDPollAfterSafetyStop(t *testing.T) {
	stop := func(t *testing.T, sp *sim.Printer, ch <-chan Snapshot) {
		sp.Shutdown(bedMinTemp)
		waitFor(t, ch, "the stop", func(s Snapshot) bool { return s.State == StateError })
	}
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, sp *sim.Printer, p *Printer, ch <-chan Snapshot)
	}{
		{"idle", func(t *testing.T, sp *sim.Printer, p *Printer, ch <-chan Snapshot) {
			stop(t, sp, ch)
		}},
		{"during a job", func(t *testing.T, sp *sim.Printer, p *Printer, ch <-chan Snapshot) {
			if err := p.StartJob(writeGcode(t, []string{"M109 S215"})); err != nil {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
			stop(t, sp, ch)
		}},
		{"already in error", func(t *testing.T, sp *sim.Printer, p *Printer, ch <-chan Snapshot) {
			if err := p.StartJob(writeGcode(t, []string{tooLong})); err != nil {
				t.Fatal(err)
			}
			waitFor(t, ch, "error", inState(StateError))
			sp.Shutdown(bedMinTemp)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp := sim.New(slowHeat)
			rec := &recorder{}
			p, ch := startIdle(t, sp, rec, sdPollTiming())
			tc.run(t, sp, p, ch)
			time.Sleep(200 * time.Millisecond) // the cool-down, if any, ends
			before := rec.count("M27")
			time.Sleep(200 * time.Millisecond) // ten poll periods
			if n := rec.count("M27") - before; n != 0 {
				t.Errorf("%d M27 sent to a stopped printer", n)
			}
			noM999(t, sp, rec)
		})
	}
}
