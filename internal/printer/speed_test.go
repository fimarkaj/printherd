package printer

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/sim"
)

// Speed: every job starts at 100% (M220 S100 before the file's first
// line), and SetSpeed sends M220 between the file's lines, clamped to
// MinSpeed..MaxSpeed, only while a job is printing, pausing or paused.

// jobStartCmds is what every job sends before the file's first line.
var jobStartCmds = []string{"M220 S100"}

func TestJobStartsAtFullSpeed(t *testing.T) {
	src := moves(20)
	sp := sim.New(fast)
	p, ch := startIdle(t, sp, &recorder{}, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	s := waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	if got, want := received(sp), concat(handshakeCmds, jobStartCmds, commands(src)); !slices.Equal(got, want) {
		t.Errorf("printer ran %q, want %q", got, want)
	}
	if s.Job.Speed != 100 {
		t.Errorf("Job.Speed = %d, want 100", s.Job.Speed)
	}
}

// startBusyJob starts a 150-line job whose 50th line keeps the printer
// busy for a moment, so requests land mid-job. It returns once that line
// has been sent.
func startBusyJob(t *testing.T) (*Printer, <-chan Snapshot, *sim.Printer, []string) {
	t.Helper()
	src := moves(150)
	cmds := commands(src)
	// Before the printer, so that its folder is removed after the printer has
	// closed the file: Windows does not delete an open one.
	path := writeGcode(t, src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(cmds[49], func() { sp.Busy(300*time.Millisecond, "") })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(path); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	return p, ch, sp, cmds
}

func TestSetSpeedBetweenLines(t *testing.T) {
	p, ch, sp, cmds := startBusyJob(t)
	if err := p.SetSpeed(120); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "speed 120 shown", func(s Snapshot) bool { return s.Job.Speed == 120 })
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	// The M220 goes after the line in flight and before the next file
	// line; no file line is lost or repeated.
	want := concat(handshakeCmds, jobStartCmds, cmds[:50], []string{"M220 S120"}, cmds[50:])
	if got := received(sp); !slices.Equal(got, want) {
		t.Errorf("printer ran %q,\nwant %q", got, want)
	}
}

func TestSetSpeedIsClamped(t *testing.T) {
	p, ch, sp, _ := startBusyJob(t)
	for _, c := range []struct{ ask, want int }{{500, MaxSpeed}, {10, MinSpeed}, {-3, MinSpeed}} {
		if err := p.SetSpeed(c.ask); err != nil {
			t.Fatal(err)
		}
		waitFor(t, ch, "clamped speed", func(s Snapshot) bool { return s.Job.Speed == c.want })
	}
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	var m220 []string
	for _, c := range received(sp) {
		if len(c) > 4 && c[:4] == "M220" {
			m220 = append(m220, c)
		}
	}
	if want := []string{"M220 S100", "M220 S200", "M220 S50", "M220 S50"}; !slices.Equal(m220, want) {
		t.Errorf("speed commands %q, want %q", m220, want)
	}
}

func TestSetSpeedWhilePaused(t *testing.T) {
	p, ch, sp, _ := startBusyJob(t)
	if err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "paused", inState(StatePaused))
	if err := p.SetSpeed(80); err != nil {
		t.Fatalf("SetSpeed while paused = %v", err)
	}
	waitFor(t, ch, "speed 80", func(s Snapshot) bool { return s.Job.Speed == 80 })
	// The status changes when the line is queued, a moment before the
	// printer has it.
	for end := time.Now().Add(5 * time.Second); !slices.Contains(received(sp), "M220 S80") && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if got := received(sp); !slices.Contains(got, "M220 S80") || slices.Contains(got, "M602") {
		t.Errorf("printer ran %q: want M220 S80 sent while still paused", got)
	}
	if err := p.Cancel(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "idle", inState(StateIdle))
}

func TestSetSpeedRefusedWithoutAJob(t *testing.T) {
	sp := sim.New(fast)
	p, _ := startIdle(t, sp, &recorder{}, testTiming)
	if err := p.SetSpeed(120); !errors.Is(err, ErrNoJob) {
		t.Errorf("SetSpeed when idle = %v, want ErrNoJob", err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := received(sp); !slices.Equal(got, handshakeCmds) {
		t.Errorf("printer ran %q, want only the handshake", got)
	}
}

func TestSetSpeedRefusedWhileNeedingAttention(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(cmds[49], func() { sp.Busy(2*testTiming.failTimeout, "paused for user") })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	waitFor(t, ch, "needs attention", inState(StateNeedsAttention))
	if err := p.SetSpeed(120); !errors.Is(err, ErrNeedsAttention) {
		t.Errorf("SetSpeed while needing attention = %v, want ErrNeedsAttention", err)
	}
	if err := p.Cancel(); err != nil {
		t.Fatal(err)
	}
}
