package printer

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/sim"
)

// endCounter is an OnJobEnd callback that counts its calls.
type endCounter struct {
	n     atomic.Int32
	ended chan struct{}
}

func newEndCounter() *endCounter { return &endCounter{ended: make(chan struct{}, 8)} }

func (e *endCounter) fn() func() {
	return func() {
		e.n.Add(1)
		e.ended <- struct{}{}
	}
}

func (e *endCounter) wait(t *testing.T, what string) {
	t.Helper()
	select {
	case <-e.ended:
	case <-time.After(waitTimeout):
		t.Fatalf("OnJobEnd not called after %s", what)
	}
	// Exactly once.
	time.Sleep(50 * time.Millisecond)
	if n := e.n.Load(); n != 1 {
		t.Errorf("OnJobEnd called %d times after %s, want 1", n, what)
	}
}

func TestOnJobEndWhenJobFinishes(t *testing.T) {
	sp := sim.New(fast)
	p, ch := startIdle(t, sp, &recorder{}, testTiming)
	end := newEndCounter()
	if err := p.StartJob(writeGcode(t, moves(20)), OnJobEnd(end.fn())); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	end.wait(t, "the job finished")
}

func TestOnJobEndWhenCancelled(t *testing.T) {
	src := moves(150)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(commands(src)[49], func() { sp.Busy(300*time.Millisecond, "") })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	end := newEndCounter()
	if err := p.StartJob(writeGcode(t, src), OnJobEnd(end.fn())); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	if n := end.n.Load(); n != 0 {
		t.Fatalf("OnJobEnd called %d times while printing", n)
	}
	if err := p.Cancel(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "idle after the cancel", inState(StateIdle))
	end.wait(t, "the job was cancelled")
}

func TestOnJobEndWhenLinkLost(t *testing.T) {
	src := moves(150)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(commands(src)[49], nil)
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	end := newEndCounter()
	if err := p.StartJob(writeGcode(t, src), OnJobEnd(end.fn())); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	sp.Disconnect()
	waitFor(t, ch, "connection_lost", inState(StateConnectionLost))
	end.wait(t, "the link was lost")
}

func TestOnJobEndNotCalledWhenStartIsRefused(t *testing.T) {
	sp := sim.New(fast)
	p, _ := startIdle(t, sp, &recorder{}, testTiming)
	end := newEndCounter()
	long := writeGcode(t, append([]string{"M109 S215"}, moves(50)...))
	if err := p.StartJob(long); err != nil {
		t.Fatal(err)
	}
	if err := p.StartJob(writeGcode(t, moves(5)), OnJobEnd(end.fn())); !errors.Is(err, ErrNotIdle) {
		t.Fatalf("second StartJob = %v, want ErrNotIdle", err)
	}
	time.Sleep(100 * time.Millisecond)
	if n := end.n.Load(); n != 0 {
		t.Errorf("OnJobEnd called %d times for a job that never started", n)
	}
}

func TestJobNameIsShownInsteadOfTheFileName(t *testing.T) {
	sp := sim.New(fast)
	p, ch := startIdle(t, sp, &recorder{}, testTiming)
	if err := p.StartJob(writeGcode(t, moves(20)), JobName("alice/bracket.gcode")); err != nil {
		t.Fatal(err)
	}
	s := waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	if s.Job.File != "alice/bracket.gcode" {
		t.Errorf("Job.File = %q, want the given name", s.Job.File)
	}
}
