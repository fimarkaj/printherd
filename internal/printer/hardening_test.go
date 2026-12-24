package printer

import (
	"errors"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/sim"
)

// A line the firmware rejects every time must fail the job after
// maxRejects tries instead of being resent forever.
func TestJobFailsOnLineRejectedEveryTime(t *testing.T) {
	src := moves(50)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	bad := cmds[10]
	hook, _ := signalAt(bad, func() { sp.CorruptNext(1 << 30) }) // every line from here on is garbled
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	s := waitFor(t, ch, "the job to fail", jobIn(JobFailed))
	if s.State != StateError || s.Cause != CauseRejected || !strings.Contains(s.LastError, "rejected") || !strings.Contains(s.LastError, bad) {
		t.Errorf("state %q, LastError %q; want error naming the rejected line %q", s.State, s.LastError, bad)
	}
	if n := rec.count(bad); n > maxRejects+1 {
		t.Errorf("sent %q %d times, want at most %d", bad, n, maxRejects+1)
	}
	time.Sleep(3 * testTiming.okTimeout)
	if n := rec.count(bad); n > maxRejects+1 {
		t.Errorf("still resending after the job failed: %d sends", n)
	}
}

// Outside a job the same flood ends in the error state.
func TestLineRejectedEveryTimeOutsideJob(t *testing.T) {
	sp := sim.New(fast)
	sp.CorruptNext(1 << 30)
	rec := &recorder{}
	_, ch := start(t, tapped(sp, rec.tap()), testTiming)
	s := waitFor(t, ch, "error", inState(StateError))
	if !strings.Contains(s.LastError, "rejected") {
		t.Errorf("LastError %q, want the rejected line named", s.LastError)
	}
	n := len(rec.all())
	time.Sleep(3 * testTiming.okTimeout)
	if m := len(rec.all()); m != n {
		t.Errorf("sent %d more lines after giving up", m-n)
	}
}

// The firmware checksums up to the first '*'; a '*' inside a command must
// not make the line unsendable.
func TestJobStarInsideCommand(t *testing.T) {
	src := []string{"G28", "M117 50*off", "G1 X10"}
	sp := sim.New(fast)
	p, ch := startIdle(t, sp, &recorder{}, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	if got := received(sp); !slices.Contains(got, "M117 50") || !slices.Contains(got, "G1 X10") {
		t.Errorf("printer ran %q, want M117 50 and G1 X10", got)
	}
}

// During M109 the MK3's wait loop sends "T:150.2 E:0 W:?" once a second
// and nothing else. Those lines must keep the wait alive however long the
// heat-up takes.
func TestJobHeatWaitWithPrusaWaitLoop(t *testing.T) {
	tm := testTiming
	tm.okTimeout = 10 * fast.Second
	tm.failTimeout = 30 * fast.Second
	opts := fast
	opts.HeatRate = 3 // 23.5 -> 203.5 takes 60 firmware seconds, longer than ok+fail
	opts.PrusaWaitLoop = true
	sp := sim.New(opts)
	// Hide M105 replies too: only the wait-loop lines show progress.
	tp := &tap{keep: func(l string) bool { return !strings.HasPrefix(l, "ok T:") }}
	var heat atomic.Int32
	tp.onWrite = func(l string) {
		if cmdOf(l) == "M109 S203.5" {
			heat.Add(1)
		}
	}
	p, ch := start(t, tapped(sp, tp), tm)
	waitFor(t, ch, "idle", inState(StateIdle))
	if err := p.StartJob(writeGcode(t, []string{"M109 S203.5", "G1 X1"})); err != nil {
		t.Fatal(err)
	}
	s := waitFor(t, ch, "the job to end", func(s Snapshot) bool {
		return s.Job.State == JobFinished || s.Job.State == JobFailed
	})
	if s.Job.State != JobFinished {
		t.Fatalf("job %q (%s), want finished: wait-loop lines must hold off the ok timeout", s.Job.State, s.LastError)
	}
	if n := heat.Load(); n != 1 {
		t.Errorf("sent M109 %d times, want 1", n)
	}
}

func sdTiming() timing {
	tm := testTiming
	tm.sdPoll = 40 * time.Millisecond
	return tm
}

// A print running from the printer's SD card is found during the
// handshake, never shows as idle, and blocks StartJob.
func TestSDPrintFoundAtConnect(t *testing.T) {
	sp := sim.New(fast)
	sp.SetSDPrint(250, 1000)
	var states []State
	p, ch := start(t, sp.Open, sdTiming())
	s := waitFor(t, ch, "sd_printing", func(s Snapshot) bool {
		states = append(states, s.State)
		return s.State == StateSDPrinting
	})
	if slices.Contains(states, StateIdle) {
		t.Errorf("states %q: an SD print must never show as idle", states)
	}
	if s.SD.Done != 250 || s.SD.Total != 1000 {
		t.Errorf("SD progress %+v, want 250/1000", s.SD)
	}
	if err := p.StartJob(writeGcode(t, moves(3))); !errors.Is(err, ErrNotIdle) {
		t.Errorf("StartJob during an SD print = %v, want ErrNotIdle", err)
	}
	sp.SetSDPrint(0, 0)
	s = waitFor(t, ch, "idle after the SD print", inState(StateIdle))
	if s.SD.Total != 0 {
		t.Errorf("SD progress %+v after the print, want zero", s.SD)
	}
	if err := p.StartJob(writeGcode(t, moves(3))); err != nil {
		t.Errorf("StartJob after the SD print: %v", err)
	}
}

// An SD print started with the knob while idle is found by polling.
func TestSDPrintFoundWhileIdle(t *testing.T) {
	sp := sim.New(fast)
	_, ch := start(t, sp.Open, sdTiming())
	waitFor(t, ch, "idle", inState(StateIdle))
	sp.SetSDPrint(10, 1000)
	waitFor(t, ch, "sd_printing", inState(StateSDPrinting))
	sp.SetSDPrint(600, 1000)
	waitFor(t, ch, "SD progress", func(s Snapshot) bool { return s.SD.Done == 600 })
}

// Reopening the port resets the printer and would kill the SD print, so a
// lost link is held until ClearError, as during a USB job.
func TestSDPrintLinkLostWaitsForClearError(t *testing.T) {
	sp := sim.New(fast)
	sp.SetSDPrint(250, 1000)
	var opens atomic.Int32
	open := func() (io.ReadWriteCloser, error) {
		opens.Add(1)
		return sp.Open()
	}
	p, ch := start(t, open, sdTiming())
	waitFor(t, ch, "sd_printing", inState(StateSDPrinting))
	sp.Disconnect()
	s := waitFor(t, ch, "connection_lost", inState(StateConnectionLost))
	if !strings.Contains(s.LastError, "SD") {
		t.Errorf("LastError %q, want it to mention the SD print", s.LastError)
	}
	time.Sleep(5 * testTiming.retryInterval)
	if n := opens.Load(); n != 1 {
		t.Fatalf("opened the port %d times, want 1: no reconnect during an SD print", n)
	}
	if err := p.ClearError(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "reconnected", func(s Snapshot) bool { return s.State == StateSDPrinting || s.State == StateIdle })
	if n := opens.Load(); n != 2 {
		t.Errorf("opened the port %d times, want 2", n)
	}
}
