package printer

import (
	"bytes"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/sim"
)

// What the printer itself reports during a USB job: knob actions, the
// firmware pausing and resuming, filament runout and "paused for user".

// waitSim polls the sim until cond holds.
func waitSim(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// heldStill fails if the printer runs anything new for d.
func heldStill(t *testing.T, sp *sim.Printer, d time.Duration, what string) {
	t.Helper()
	before := received(sp)
	time.Sleep(d)
	if got := received(sp); !reflect.DeepEqual(got, before) {
		t.Errorf("printer ran %q while %s", got[len(before):], what)
	}
}

func TestKnobPauseThenDashboardResume(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "3.14"
		if legacy {
			name = "3.13"
		}
		t.Run(name, func(t *testing.T) {
			src := moves(150)
			cmds := commands(src)
			opts := fast
			opts.LegacyActions = legacy
			sp := sim.New(opts)
			rec := &recorder{}
			hook, sent := signalAt(cmds[49], func() { sp.Busy(200*time.Millisecond, "") })
			rec.hook = hook
			p, ch := startIdle(t, sp, rec, testTiming)
			if err := p.StartJob(writeGcode(t, src)); err != nil {
				t.Fatal(err)
			}
			waitSignal(t, sent, "command 49")
			sp.KnobPause()
			s := waitFor(t, ch, "the knob pause to take", inState(StatePaused))
			if s.Job.State != JobPaused {
				t.Errorf("job %q, want paused", s.Job.State)
			}
			if !sp.Status().Paused {
				t.Error("the printer did not pause: no M601")
			}
			heldStill(t, sp, 4*testTiming.okTimeout, "paused at the knob")
			if want := concat(handshakeCmds, jobStartCmds, cmds[:50], []string{"M601"}); !reflect.DeepEqual(received(sp), want) {
				t.Errorf("before resume printer ran ...%q, want the file up to the line in flight, then M601", received(sp)[max(len(received(sp))-3, 0):])
			}

			if err := p.Resume(); err != nil {
				t.Fatalf("Resume: %v", err)
			}
			waitFor(t, ch, "the job to finish", jobIn(JobFinished))
			// The sim rewinds its line counter on M602 and rejects any line
			// numbered otherwise, so a clean run means the host renumbered.
			want := concat(handshakeCmds, jobStartCmds, cmds[:50], []string{"M601", "M602"}, cmds[50:])
			if got := received(sp); !reflect.DeepEqual(got, want) {
				t.Error("printer did not run the file, M601, M602 and the rest of the file in order")
			}
			if s := p.Status(); s.LastError != "" {
				t.Errorf("LastError %q after resuming, want none", s.LastError)
			}
		})
	}
}

func TestKnobResume(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(cmds[49], nil)
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	if err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "paused", inState(StatePaused))
	sp.KnobResume()
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	got := received(sp)
	i := slices.Index(got, "M601")
	if i < 0 || i+1 >= len(got) || got[i+1] != "M602" {
		t.Fatalf("knob resume did not send M602 right after the pause: ...%q", got[max(i-1, 0):min(i+3, len(got))])
	}
	if want := concat(got[:i], []string{"M601", "M602"}, cmds[i-len(handshakeCmds)-len(jobStartCmds):]); !reflect.DeepEqual(got, want) {
		t.Error("printer did not run the rest of the file after the knob resume")
	}
	if sp.Status().Paused {
		t.Error("printer still paused")
	}
}

func TestKnobCancel(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	// Hold command 49 in the printer's queue; the knob stop drops it.
	hook, sent := signalAt(cmds[49], func() { sp.Busy(time.Hour, "") })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	path := writeGcode(t, src)
	if err := p.StartJob(path); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	time.Sleep(20 * time.Millisecond) // let it reach the printer's queue
	sp.KnobCancel()
	s := waitFor(t, ch, "the job to end", jobIn(JobCancelled))
	if !s.Job.StoppedAtPrinter {
		t.Error("Job.StoppedAtPrinter = false after a knob stop")
	}
	waitFor(t, ch, "idle after the knob stop", inState(StateIdle))
	// Nothing from the file is resent, and the host's own cancel sequence
	// is not sent: the firmware parks on its own. The handshake runs again
	// to renumber lines, then heaters off, to be sure.
	time.Sleep(4 * testTiming.okTimeout)
	want := concat(handshakeCmds, jobStartCmds, cmds[:49], handshakeCmds, heatersOff)
	if got := received(sp); !reflect.DeepEqual(got, want) {
		t.Errorf("printer ran ...%q, want the file up to command 48, then the handshake and heaters off", got[max(len(got)-8, 0):])
	}
	if n := rec.count(cmds[49]); n != 1 {
		t.Errorf("the dropped line was sent %d times, want once", n)
	}
	if s := p.Status(); s.LastError != "" || s.State != StateIdle {
		t.Errorf("after the knob stop: state %q, LastError %q; want idle, none", s.State, s.LastError)
	}
	// The printer takes a new job.
	if err := p.StartJob(path); err != nil {
		t.Fatalf("StartJob after a knob stop: %v", err)
	}
	waitFor(t, ch, "the second job to finish", jobIn(JobFinished))
}

func TestDashboardPauseWaitsForPrinter(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	opts := fast
	// Longer than the ok timeout and the fail timeout: the busy lines
	// while M601 waits keep the job alive.
	opts.PauseDelay = 3 * testTiming.failTimeout
	sp := sim.New(opts)
	rec := &recorder{}
	hook, sent := signalAt(cmds[49], nil)
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	asked := time.Now()
	if err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "pausing", inState(StatePausing))
	s := waitFor(t, ch, "the printer to confirm the pause", func(s Snapshot) bool { return s.State != StatePausing })
	if s.State != StatePaused {
		t.Fatalf("state %q after pausing, want paused (LastError %q)", s.State, s.LastError)
	}
	if d := time.Since(asked); d < opts.PauseDelay*9/10 {
		t.Errorf("paused after %v, before the printer had (%v)", d, opts.PauseDelay)
	}
	if !sp.Status().Paused {
		t.Error("dashboard says paused, printer is not")
	}
	if err := p.Resume(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
}

func TestRunOutNeedsAttention(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(cmds[49], func() { sp.Busy(100*time.Millisecond, "") })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	path := writeGcode(t, src)
	if err := p.StartJob(path); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	time.Sleep(20 * time.Millisecond)
	sp.RunOut()
	s := waitFor(t, ch, "needs attention", inState(StateNeedsAttention))
	if !strings.Contains(s.Attention, "runout") {
		t.Errorf("Attention %q, want it to mention the runout", s.Attention)
	}
	if s.Job.State != JobPaused {
		t.Errorf("job %q during the runout, want paused", s.Job.State)
	}
	// Never times out, never cancels: the printer waits for a person.
	time.Sleep(3 * testTiming.failTimeout)
	if s := p.Status(); s.State != StateNeedsAttention || s.LastError != "" {
		t.Fatalf("after waiting: state %q, LastError %q; want needs_attention, none", s.State, s.LastError)
	}
	if err := p.Pause(); !errors.Is(err, ErrNeedsAttention) {
		t.Errorf("Pause during runout = %v, want ErrNeedsAttention", err)
	}
	if err := p.Resume(); !errors.Is(err, ErrNeedsAttention) {
		t.Errorf("Resume during runout = %v, want ErrNeedsAttention", err)
	}
	if got := received(sp); slices.Contains(got, "M601") || slices.Contains(got, "M602") {
		t.Errorf("host sent pause or resume during the filament change: %q", got[len(got)-3:])
	}

	sp.FinishFilamentChange()
	s = waitFor(t, ch, "printing again", inState(StatePrinting))
	if s.Attention != "" {
		t.Errorf("Attention %q after the change, want none", s.Attention)
	}
	s = waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	if s.LastError != "" {
		t.Errorf("LastError %q, want none", s.LastError)
	}
	// Every line ran exactly once, in order: the runout's rewind lost and
	// doubled nothing.
	if got, want := received(sp), concat(handshakeCmds, jobStartCmds, cmds); !reflect.DeepEqual(got, want) {
		t.Error("printer did not run the whole file once, in order, around the runout")
	}
}

func TestRunOutCancelFromDashboard(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(cmds[49], nil)
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	sp.RunOut()
	waitFor(t, ch, "needs attention", inState(StateNeedsAttention))
	if err := p.Cancel(); err != nil {
		t.Fatalf("Cancel during runout: %v", err)
	}
	s := p.Status()
	if s.Job.State != JobCancelled || s.Attention != "" || s.Job.StoppedAtPrinter {
		t.Errorf("after Cancel: job %q, Attention %q, StoppedAtPrinter %v; want cancelled, none, false",
			s.Job.State, s.Attention, s.Job.StoppedAtPrinter)
	}
	// The cancel sequence waits behind the filament change.
	sp.FinishFilamentChange()
	waitFor(t, ch, "idle after the cancel", inState(StateIdle))
	got := received(sp)
	if !slices.Equal(got[len(got)-len(cancelSequence):], cancelSequence) {
		t.Errorf("printer ended with %q, want the cancel sequence", got[max(len(got)-len(cancelSequence), 0):])
	}
}

func TestPausedForUserNeedsAttention(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	// Like an M0 in the file: the printer waits at its screen, longer
	// than the fail timeout, then carries on.
	wait := 2 * testTiming.failTimeout
	hook, sent := signalAt(cmds[49], func() { sp.Busy(wait, "paused for user") })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	s := waitFor(t, ch, "needs attention", inState(StateNeedsAttention))
	if !strings.Contains(s.Attention, "paused for user") {
		t.Errorf("Attention %q, want the busy reason", s.Attention)
	}
	s = waitFor(t, ch, "printing again", inState(StatePrinting))
	if s.Attention != "" || s.LastError != "" {
		t.Errorf("after the wait: Attention %q, LastError %q; want none", s.Attention, s.LastError)
	}
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	if got, want := received(sp), concat(handshakeCmds, jobStartCmds, cmds); !reflect.DeepEqual(got, want) {
		t.Error("printer did not run the whole file once, in order")
	}
}

func TestHostActionsOutsideJobIgnored(t *testing.T) {
	sp := sim.New(fast)
	rec := &recorder{}
	p, ch := startIdle(t, sp, rec, testTiming)
	sp.KnobPause()
	sp.KnobResume()
	sp.KnobCancel()
	sp.EmitGarbage()
	time.Sleep(4 * testTiming.okTimeout)
	if got := received(sp); !reflect.DeepEqual(got, handshakeCmds) {
		t.Errorf("printer ran %q after host actions with no job, want only the handshake", got[len(handshakeCmds):])
	}
	if s := p.Status(); s.State != StateIdle || s.LastError != "" {
		t.Errorf("state %q, LastError %q; want idle, none", s.State, s.LastError)
	}
	// Still works.
	if err := p.StartJob(writeGcode(t, moves(20))); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
}

func TestHostKeepaliveDuringJobOnly(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	tm := testTiming
	tm.hostKeepalive = 50 * time.Millisecond
	hook, sent := signalAt(cmds[49], func() { sp.Busy(300*time.Millisecond, "") })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, tm)
	time.Sleep(4 * tm.hostKeepalive)
	if n := rec.count("M79"); n != 0 {
		t.Errorf("M79 sent %d times while idle, want none", n)
	}
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	if rec.count("M79") == 0 {
		t.Error("no M79 during the job")
	}
	file := slices.DeleteFunc(received(sp), func(c string) bool { return c == "M79" })
	if want := concat(handshakeCmds, jobStartCmds, cmds); !reflect.DeepEqual(file, want) {
		t.Error("M79 disturbed the file")
	}
}

// syncBuffer is a bytes.Buffer safe for the logger and the test at once.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func TestSerialLog(t *testing.T) {
	for _, on := range []bool{false, true} {
		var buf syncBuffer
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
		var opts []Option
		if on {
			opts = append(opts, WithSerialLog())
		}
		sp := sim.New(fast)
		p := newPrinter("P01", sp.Open, testTiming, opts...)
		waitFor(t, p.Subscribe(), "idle", inState(StateIdle))
		p.Close()
		slog.SetDefault(old)
		out := buf.String()
		tx := strings.Contains(out, `dir=tx line="N0 M110 N0*`)
		rx := strings.Contains(out, "dir=rx line=start")
		if tx != on || rx != on {
			t.Errorf("WithSerialLog %v: logged tx %v, rx %v", on, tx, rx)
		}
	}
}
