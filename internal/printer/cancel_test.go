package printer

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/marlin"
	"github.com/fimarkaj/printherd/internal/sim"
)

// Pause and resume wait behind the line in flight. A cancel must take back
// what was not sent yet: M602 after it would reheat and go back to the part.
func TestCancelDropsQueuedPauseAndResume(t *testing.T) {
	p, ch, sp, cmds := startBusyJob(t)
	for _, f := range []func() error{p.Pause, p.Resume, p.Cancel} {
		if err := f(); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, ch, "idle after cancel", func(s Snapshot) bool { return s.State == StateIdle && s.Job.State == JobCancelled })
	want := concat(handshakeCmds, jobStartCmds, cmds[:50], cancelSequence)
	if got := received(sp); !slices.Equal(got, want) {
		t.Errorf("printer ran %q,\nwant %q", got, want)
	}
}

// With M601 already sent, the firmware pauses whatever comes next: the
// queued M602 is dropped, and the paused print is stopped where it is.
func TestCancelWhilePausingDropsResume(t *testing.T) {
	opts := fast
	opts.PauseDelay = 300 * time.Millisecond
	src := moves(150)
	path := writeGcode(t, src)
	sp := sim.New(opts)
	rec := &recorder{}
	hook, sent := signalAt("M601", nil)
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(path); err != nil {
		t.Fatal(err)
	}
	if err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "M601")
	if err := p.Resume(); err != nil {
		t.Fatal(err)
	}
	if err := p.Cancel(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "idle after cancel", func(s Snapshot) bool { return s.State == StateIdle && s.Job.State == JobCancelled })
	got := received(sp)
	if i := slices.Index(got, "M601"); i < 0 || !slices.Equal(got[i+1:], pausedCancelSequence) {
		t.Errorf("printer ran %q; want M601, then only %q", got, pausedCancelSequence)
	}
}

// A bad cable can make the firmware reject the cancel sequence itself. The
// heaters must still be turned off while the link is up.
func TestRejectedCancelTurnsHeatersOff(t *testing.T) {
	path := writeGcode(t, append([]string{"M104 S215", "M140 S60"}, moves(5000)...))
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt("G1 X49 Y1 E0.05", nil)
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(path); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	sp.CorruptNext(maxRejects + 1)
	if err := p.Cancel(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "error", inState(StateError))
	waitSim(t, "heaters off", func() bool { st := sp.Status(); return st.NozzleTarget == 0 && st.BedTarget == 0 })
}

// After a missed reboot the stale line is still in flight and the handshake
// has not run: the printer is not ready for a job.
func TestStartRefusedWhileRebootPending(t *testing.T) {
	path := writeGcode(t, moves(5))
	sp := sim.New(fast)
	tm := testTiming
	tm.okTimeout, tm.failTimeout = time.Second, time.Second
	p, ch := startIdle(t, sp, &recorder{}, tm)
	sp.Busy(300*time.Millisecond, "")
	if err := p.Announce("x", 0); err != nil {
		t.Fatal(err)
	}
	sp.Say("//action:dump_available")
	waitFor(t, ch, "the reboot noticed", inState(StateConnecting))
	if err := p.StartJob(path); err != ErrNotIdle {
		t.Errorf("StartJob = %v, want ErrNotIdle", err)
	}
}

func TestIfStarts(t *testing.T) {
	path := writeGcode(t, moves(5))
	sp := sim.New(fast)
	tm := testTiming
	tm.sdPoll = 20 * time.Millisecond
	p, ch := startIdle(t, sp, &recorder{}, tm)
	n := p.Status().Starts
	if err := p.StartJob(path, IfStarts(n)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "finished", jobIn(JobFinished))
	if err := p.StartJob(path, IfStarts(n)); err != ErrStartedSince {
		t.Errorf("StartJob after another print = %v, want ErrStartedSince", err)
	}
	// A print from the printer's own SD card leaves a part too.
	n = p.Status().Starts
	sp.SetSDPrint(10, 100)
	waitFor(t, ch, "sd print", inState(StateSDPrinting))
	if got := p.Status().Starts; got != n+1 {
		t.Errorf("Starts after an SD print = %d, want %d", got, n+1)
	}
}

// Comments may be long; a command may not.
func TestLongLines(t *testing.T) {
	long := strings.Repeat("A", 300<<10)
	run := func(name string, src []string, want JobState) (*sim.Printer, Snapshot) {
		path := writeGcode(t, src)
		sp := sim.New(fast)
		p, ch := startIdle(t, sp, &recorder{}, testTiming)
		if err := p.StartJob(path); err != nil {
			t.Fatal(err)
		}
		return sp, waitFor(t, ch, name, jobIn(want))
	}
	max := "M117 " + strings.Repeat("A", marlin.MaxCommand-5)
	sp, s := run("a long comment", []string{"G1 X1 ;" + long, ";" + long, strings.Repeat("\n", 600<<10), max, "G1 X2"}, JobFinished)
	if got, want := received(sp), concat(handshakeCmds, jobStartCmds, []string{"G1 X1", max, "G1 X2"}); !slices.Equal(got, want) {
		t.Errorf("printer ran %d commands, want %d: G1 X1, the longest M117, G1 X2", len(got), len(want))
	}
	if s.Job.Bytes != s.Job.Size {
		t.Errorf("read %d of %d bytes", s.Job.Bytes, s.Job.Size)
	}
	sp, s = run("a long command", []string{"M104 S215", "M117 " + long, "G1 X2"}, JobFailed)
	if s.State != StateError || s.Cause != CauseFile || !strings.Contains(s.LastError, "too long") {
		t.Errorf("state %q, cause %q, error %q; want the file blamed", s.State, s.Cause, s.LastError)
	}
	waitSim(t, "heaters off", func() bool { return sp.Status().NozzleTarget == 0 })
}

// A file with nothing to send must not keep a cancel waiting.
func TestCancelDuringBlankLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blank.gcode")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(f, "M104 S215\n"); err != nil {
		t.Fatal(err)
	}
	// Sparse: read as one line of NUL bytes after the ';', which is comment.
	if _, err := io.WriteString(f, ";"); err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 30); err != nil {
		t.Skip("no sparse files here: ", err)
	}
	f.Close()
	sp := sim.New(fast)
	p, ch := startIdle(t, sp, &recorder{}, testTiming)
	if err := p.StartJob(path); err != nil {
		t.Fatal(err)
	}
	waitSim(t, "the heater on", func() bool { return sp.Status().NozzleTarget == 215 })
	if err := p.Cancel(); err != nil {
		t.Fatalf("Cancel = %v; want it handled while the comment is read", err)
	}
	waitFor(t, ch, "idle after cancel", func(s Snapshot) bool { return s.State == StateIdle && s.Job.State == JobCancelled })
	if sp.Status().NozzleTarget != 0 {
		t.Error("the nozzle is still heated after a cancel")
	}
}
