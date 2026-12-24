package printer

import (
	"errors"
	"io"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/sim"
)

// Restart: closing and reopening the link resets the board through DTR,
// like its reset button, and the printer reconnects through "start" and
// the handshake. It is a person's choice, refused while a job is running.

// counted opens sp and counts the opens; every open resets the sim.
func counted(sp *sim.Printer, rec *recorder) (func() (io.ReadWriteCloser, error), *atomic.Int32) {
	var n atomic.Int32
	return func() (io.ReadWriteCloser, error) {
		n.Add(1)
		return tapped(sp, rec.tap())()
	}, &n
}

func TestRestartFromIdle(t *testing.T) {
	sp := sim.New(fast)
	open, opens := counted(sp, &recorder{})
	p, ch := start(t, open, testTiming)
	waitFor(t, ch, "idle", inState(StateIdle))

	if err := p.Restart(); err != nil {
		t.Fatalf("Restart when idle = %v", err)
	}
	waitSim(t, "the port reopened", func() bool { return opens.Load() == 2 })
	s := waitFor(t, ch, "idle after the restart", func(s Snapshot) bool {
		return s.State == StateIdle && slices.Equal(received(sp), handshakeCmds)
	})
	if got := received(sp); !slices.Equal(got, handshakeCmds) {
		t.Errorf("after the restart printer ran %q, want a fresh handshake %q", got, handshakeCmds)
	}
	if s.LastError != "" {
		t.Errorf("LastError = %q after a restart, want none", s.LastError)
	}
	waitFor(t, ch, "temperatures after the restart", func(n Snapshot) bool { return n.TempAt.After(s.Updated) })
	if n := opens.Load(); n != 2 {
		t.Errorf("opened the port %d times, want 2: one reopen resets the printer", n)
	}
}

// A printer that stopped answering mid-job is stuck in error. Restart
// resets it and it comes back idle with the error cleared; the failed job
// is kept in the snapshot.
func TestRestartFromErrorClearsIt(t *testing.T) {
	src := moves(100)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, frozen := signalAt(cmds[50], sp.Freeze)
	rec.hook = hook
	open, opens := counted(sp, rec)
	p, ch := start(t, open, testTiming)
	waitFor(t, ch, "idle", inState(StateIdle))
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, frozen, "the freeze")
	waitFor(t, ch, "error", func(s Snapshot) bool { return s.State == StateError && s.Job.State == JobFailed })

	if err := p.Restart(); err != nil {
		t.Fatalf("Restart in error = %v", err)
	}
	s := waitFor(t, ch, "idle after the restart", func(s Snapshot) bool {
		return s.State == StateIdle && opens.Load() == 2
	})
	if s.LastError != "" || s.Job.State != JobFailed {
		t.Errorf("after the restart: LastError %q, job %q; want no error, the failed job kept", s.LastError, s.Job.State)
	}
	if got := received(sp); !slices.Equal(got, handshakeCmds) {
		t.Errorf("after the restart printer ran %q, want only the handshake", got)
	}
	if err := p.StartJob(writeGcode(t, moves(3))); err != nil {
		t.Errorf("StartJob after the restart = %v", err)
	}
}

// Restart would reset the board under a running print, so it is refused
// in every job state, and the job carries on untouched.
func TestRestartRefusedDuringAJob(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(cmds[49], func() { sp.Busy(300*time.Millisecond, "") })
	rec.hook = hook
	open, opens := counted(sp, rec)
	p, ch := start(t, open, testTiming)
	waitFor(t, ch, "idle", inState(StateIdle))
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	refused := func(st State) {
		t.Helper()
		if err := p.Restart(); !errors.Is(err, ErrPrinting) {
			t.Errorf("Restart while %s = %v, want ErrPrinting", st, err)
		}
	}
	refused(StatePrinting)
	if err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "pausing", inState(StatePausing)) // M601 waits behind the busy line
	refused(StatePausing)
	waitFor(t, ch, "paused", inState(StatePaused))
	refused(StatePaused)
	if err := p.Resume(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	if n := opens.Load(); n != 1 {
		t.Errorf("opened the port %d times, want 1: a refused Restart must not touch the link", n)
	}
	want := concat(handshakeCmds, jobStartCmds, cmds[:50], []string{"M601", "M602"}, cmds[50:])
	if got := received(sp); !slices.Equal(got, want) {
		t.Errorf("printer ran %q,\nwant %q", got, want)
	}
}

func TestRestartRefusedWhileNeedingAttention(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(cmds[49], func() { sp.Busy(2*testTiming.failTimeout, "paused for user") })
	rec.hook = hook
	open, opens := counted(sp, rec)
	p, ch := start(t, open, testTiming)
	waitFor(t, ch, "idle", inState(StateIdle))
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	waitFor(t, ch, "needs attention", inState(StateNeedsAttention))
	if err := p.Restart(); !errors.Is(err, ErrPrinting) {
		t.Errorf("Restart while needing attention = %v, want ErrPrinting", err)
	}
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	if n := opens.Load(); n != 1 {
		t.Errorf("opened the port %d times, want 1", n)
	}
}

// Resetting the board would also kill a print from the printer's own SD
// card; once it has finished, Restart works again.
func TestRestartRefusedDuringSDPrint(t *testing.T) {
	sp := sim.New(fast)
	sp.SetSDPrint(250, 1000)
	open, opens := counted(sp, &recorder{})
	p, ch := start(t, open, sdTiming())
	waitFor(t, ch, "sd_printing", inState(StateSDPrinting))
	if err := p.Restart(); !errors.Is(err, ErrSDPrinting) {
		t.Errorf("Restart during an SD print = %v, want ErrSDPrinting", err)
	}
	sp.SetSDPrint(0, 0)
	waitFor(t, ch, "idle once the SD print ends", inState(StateIdle))
	if n := opens.Load(); n != 1 {
		t.Fatalf("opened the port %d times, want 1", n)
	}
	if err := p.Restart(); err != nil {
		t.Errorf("Restart after the SD print = %v", err)
	}
	waitSim(t, "the port reopened", func() bool { return opens.Load() == 2 })
}

// A link lost mid-job leaves the printer in connection_lost with the job
// already marked interrupted. Nothing reconnects by itself; Restart is a
// person's choice to reset the printer and reconnect.
func TestRestartAfterConnectionLost(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(cmds[49], nil)
	rec.hook = hook
	open, opens := counted(sp, rec)
	p, ch := start(t, open, testTiming)
	waitFor(t, ch, "idle", inState(StateIdle))
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	sp.Disconnect()
	waitFor(t, ch, "connection_lost", func(s Snapshot) bool {
		return s.State == StateConnectionLost && s.Job.State == JobInterrupted
	})
	time.Sleep(3 * testTiming.retryInterval)
	if n := opens.Load(); n != 1 {
		t.Fatalf("opened the port %d times before Restart, want 1", n)
	}

	if err := p.Restart(); err != nil {
		t.Fatalf("Restart on connection_lost = %v", err)
	}
	s := waitFor(t, ch, "idle after the restart", func(s Snapshot) bool {
		return s.State == StateIdle && opens.Load() == 2
	})
	if s.LastError != "" || s.Job.State != JobInterrupted {
		t.Errorf("after the restart: LastError %q, job %q; want no error, the interrupted job kept", s.LastError, s.Job.State)
	}
	if got := received(sp); !slices.Equal(got, handshakeCmds) {
		t.Errorf("after the restart printer ran %q, want only the handshake", got)
	}
}

// After a link lost during an SD print the printer waits in
// connection_lost; nothing reconnects by itself. Restart reconnects, as
// ClearError does: both reopen the port the same way.
func TestRestartAfterSDLinkLost(t *testing.T) {
	sp := sim.New(fast)
	sp.SetSDPrint(250, 1000)
	open, opens := counted(sp, &recorder{})
	p, ch := start(t, open, sdTiming())
	waitFor(t, ch, "sd_printing", inState(StateSDPrinting))
	sp.Disconnect()
	waitFor(t, ch, "connection_lost", inState(StateConnectionLost))
	time.Sleep(3 * testTiming.retryInterval)
	if n := opens.Load(); n != 1 {
		t.Fatalf("opened the port %d times before Restart, want 1", n)
	}
	if err := p.Restart(); err != nil {
		t.Fatalf("Restart on connection_lost after an SD print = %v", err)
	}
	waitSim(t, "the port reopened", func() bool { return opens.Load() == 2 })
}

// A cancelled job's cancel sequence is still moving the printer: Restart
// waits for it like for the job.
func TestRestartRefusedWhileCancelling(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(cmds[49], func() { sp.Busy(300*time.Millisecond, "") })
	rec.hook = hook
	open, opens := counted(sp, rec)
	p, ch := start(t, open, testTiming)
	waitFor(t, ch, "idle", inState(StateIdle))
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	if err := p.Cancel(); err != nil {
		t.Fatal(err)
	}
	// The sequence waits behind the busy line in flight.
	if err := p.Restart(); !errors.Is(err, ErrPrinting) {
		t.Errorf("Restart while the cancel sequence runs = %v, want ErrPrinting", err)
	}
	waitFor(t, ch, "idle after the cancel", inState(StateIdle))
	if got := received(sp); !slices.Equal(got[len(got)-len(cancelSequence):], cancelSequence) {
		t.Errorf("printer ran %q, want it to end with the whole cancel sequence", got)
	}
	if n := opens.Load(); n != 1 {
		t.Errorf("opened the port %d times, want 1", n)
	}
	if err := p.Restart(); err != nil {
		t.Errorf("Restart once the cancel is done = %v", err)
	}
}

// Restart during the wait for "start" opens the port again at once.
func TestRestartWhileConnecting(t *testing.T) {
	opts := fast
	opts.BootDelay = time.Hour // this session never boots
	sp := sim.New(opts)
	tm := testTiming
	tm.startTimeout = time.Hour // only Restart can end the wait within the test
	open, opens := counted(sp, &recorder{})
	p, ch := start(t, open, tm)
	waitFor(t, ch, "connecting", inState(StateConnecting))
	if err := p.Restart(); err != nil {
		t.Fatalf("Restart while connecting = %v", err)
	}
	waitSim(t, "the port reopened", func() bool { return opens.Load() == 2 })
}

// While disconnected the actor retries every retryInterval; Restart
// tries again at once instead of waiting out the rest of the gap.
func TestRestartWhileDisconnectedRetriesNow(t *testing.T) {
	sp := sim.New(fast)
	tm := testTiming
	tm.retryInterval = time.Hour // only Restart can bring it back within the test
	open, opens := counted(sp, &recorder{})
	p, ch := start(t, open, tm)
	waitFor(t, ch, "idle", inState(StateIdle))
	sp.Disconnect()
	waitFor(t, ch, "disconnected", inState(StateDisconnected))

	if err := p.Restart(); err != nil {
		t.Fatalf("Restart while disconnected = %v", err)
	}
	waitFor(t, ch, "idle after the restart", func(s Snapshot) bool { return s.State == StateIdle && opens.Load() == 2 })
	if got := received(sp); !slices.Equal(got, handshakeCmds) {
		t.Errorf("after the restart printer ran %q, want only the handshake", got)
	}
}
