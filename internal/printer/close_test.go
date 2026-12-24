package printer

import (
	"slices"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/sim"
)

// Close is what stopping or restarting the service does to every printer.
// During a job it tries to turn the heaters off first, and gives up after
// closeTimeout.

// closeIn closes p and fails if that takes much longer than closeTimeout.
func closeIn(t *testing.T, p *Printer) time.Duration {
	t.Helper()
	began := time.Now()
	p.Close()
	d := time.Since(began)
	if d > testTiming.closeTimeout+time.Second {
		t.Errorf("Close took %v, limit %v", d, testTiming.closeTimeout)
	}
	return d
}

func heatersAreOff(t *testing.T, sp *sim.Printer) {
	t.Helper()
	if st := sp.Status(); st.NozzleTarget != 0 || st.BedTarget != 0 {
		t.Errorf("targets after Close: nozzle %v, bed %v; want 0, 0", st.NozzleTarget, st.BedTarget)
	}
}

// startHotJob starts a job that heats without waiting and is then busy for
// busy at its 50th move. It returns once that move is sent.
func startHotJob(t *testing.T, busy time.Duration) (*Printer, <-chan Snapshot, *sim.Printer, []string) {
	t.Helper()
	src := append([]string{"M104 S215", "M140 S60"}, moves(5000)...)
	cmds := commands(src)
	path := writeGcode(t, src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(cmds[51], func() { sp.Busy(busy, "") })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(path); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "move 49")
	return p, ch, sp, cmds[:52]
}

func TestCloseDuringJobTurnsHeatersOff(t *testing.T) {
	p, _, sp, sent := startHotJob(t, 100*time.Millisecond)
	closeIn(t, p)
	heatersAreOff(t, sp)
	// The line in flight ends first, and nothing more of the file is sent.
	if got, want := received(sp), concat(handshakeCmds, jobStartCmds, sent, heatersOff); !slices.Equal(got, want) {
		t.Errorf("printer ran %q,\nwant %q", got, want)
	}
	if s := p.Status(); s.State != StateDisconnected || s.Job.State != JobInterrupted {
		t.Errorf("after Close: state %q, job %q; want disconnected, interrupted", s.State, s.Job.State)
	}
}

// A paused print keeps its bed hot. It is not resumed to turn that off.
func TestCloseWhilePausedTurnsHeatersOff(t *testing.T) {
	p, ch, sp, sent := startHotJob(t, 50*time.Millisecond)
	if err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "paused", inState(StatePaused))
	closeIn(t, p)
	heatersAreOff(t, sp)
	if got, want := received(sp), concat(handshakeCmds, jobStartCmds, sent, []string{"M601"}, heatersOff); !slices.Equal(got, want) {
		t.Errorf("printer ran %q,\nwant %q", got, want)
	}
}

// A pause and a resume still waiting to be sent are dropped.
func TestCloseDropsQueuedResume(t *testing.T) {
	p, _, sp, sent := startHotJob(t, 100*time.Millisecond)
	for _, f := range []func() error{p.Pause, p.Resume} {
		if err := f(); err != nil {
			t.Fatal(err)
		}
	}
	closeIn(t, p)
	heatersAreOff(t, sp)
	if got, want := received(sp), concat(handshakeCmds, jobStartCmds, sent, heatersOff); !slices.Equal(got, want) {
		t.Errorf("printer ran %q,\nwant %q", got, want)
	}
}

func TestCloseDuringCancelTurnsHeatersOff(t *testing.T) {
	p, _, sp, sent := startHotJob(t, 100*time.Millisecond)
	if err := p.Cancel(); err != nil {
		t.Fatal(err)
	}
	closeIn(t, p)
	heatersAreOff(t, sp)
	if got, want := received(sp), concat(handshakeCmds, jobStartCmds, sent, heatersOff); !slices.Equal(got, want) {
		t.Errorf("printer ran %q,\nwant %q", got, want)
	}
	if s := p.Status(); s.Job.State != JobCancelled {
		t.Errorf("job %q after Close, want still cancelled", s.Job.State)
	}
}

// A bad cable: the firmware asks for heaters-off lines again.
func TestCloseResendsRejectedHeatersOff(t *testing.T) {
	p, _, sp, _ := startHotJob(t, 100*time.Millisecond)
	sp.CorruptNext(2)
	closeIn(t, p)
	heatersAreOff(t, sp)
}

// A printer that does not finish its line, such as a heat-up, gets nothing
// more: one line in flight, always. Close does not wait for it forever.
func TestCloseGivesUpOnABusyPrinter(t *testing.T) {
	p, _, sp, sent := startHotJob(t, time.Hour)
	if d := closeIn(t, p); d < testTiming.closeTimeout {
		t.Errorf("Close gave up after %v, before its limit %v", d, testTiming.closeTimeout)
	}
	got, want := received(sp), concat(handshakeCmds, jobStartCmds, sent)
	if len(got) > len(want) || !slices.Equal(got, want[:len(got)]) {
		t.Errorf("printer ran %q,\nwant no more than %q", got, want)
	}
	if s := p.Status(); s.State != StateDisconnected || s.Job.State != JobInterrupted {
		t.Errorf("after Close: state %q, job %q; want disconnected, interrupted", s.State, s.Job.State)
	}
}

// Requests that arrive during the attempt are refused, not left hanging.
func TestRequestsWhileClosing(t *testing.T) {
	p, ch, sp, _ := startHotJob(t, 200*time.Millisecond)
	closed := make(chan struct{})
	go func() { p.Close(); close(closed) }()
	waitFor(t, ch, "the job to end", jobIn(JobInterrupted))
	for name, f := range map[string]func() error{"ClearError": p.ClearError, "Restart": p.Restart, "Resume": p.Resume} {
		if err := f(); err != ErrClosed {
			t.Errorf("%s while closing = %v, want ErrClosed", name, err)
		}
	}
	<-closed
	heatersAreOff(t, sp)
}

// Without a job there is nothing to turn off: an idle printer may be
// preheated by hand, and a print from its SD card is not ours.
func TestCloseWithoutAJobSendsNothing(t *testing.T) {
	for _, sd := range []bool{false, true} {
		sp := sim.New(fast)
		if sd {
			sp.SetSDPrint(10, 100)
		}
		p, ch := start(t, sp.Open, testTiming)
		want := StateIdle
		if sd {
			want = StateSDPrinting
		}
		waitFor(t, ch, string(want), inState(want))
		p.Close()
		if got := received(sp); !slices.Equal(got, handshakeCmds) {
			t.Errorf("sd %v: printer ran %q, want only the handshake", sd, got)
		}
	}
}
