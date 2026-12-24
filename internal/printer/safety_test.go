package printer

import (
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/sim"
)

// waitReceived waits until the printer has run exactly want.
func waitReceived(t *testing.T, sp *sim.Printer, want []string, what string) {
	t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for !reflect.DeepEqual(received(sp), want) {
		if time.Now().After(deadline) {
			got := received(sp)
			t.Fatalf("%s: printer ran ...%q, want ...%q", what, got[max(len(got)-8, 0):], want[max(len(want)-8, 0):])
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A job that fails while the link is still up turns the heaters and fan
// off. Here every answer from the printer is lost from line 50 on, so the
// job fails on the ok timeout; the printer itself keeps running commands,
// and its answers get through again from the failure's M110 N0 on.
func TestJobFailureTurnsHeatersOff(t *testing.T) {
	src := append([]string{"M104 S215", "M140 S60"}, moves(100)...)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	var mute atomic.Bool
	var m110 atomic.Int32
	tp := rec.tap()
	tp.keep = func(string) bool { return !mute.Load() }
	rec.hook = func(cmd string) {
		switch {
		case cmd == cmds[50]:
			mute.Store(true)
		case cmd == "M110 N0" && m110.Add(1) == 2: // the first is the handshake
			mute.Store(false)
		}
	}
	p, ch := start(t, tapped(sp, tp), testTiming)
	waitFor(t, ch, "idle", inState(StateIdle))
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	s := waitFor(t, ch, "the job to fail", jobIn(JobFailed))
	if s.State != StateError || !strings.Contains(s.LastError, "stopped responding") {
		t.Errorf("state %q, LastError %q; want error, stopped responding", s.State, s.LastError)
	}
	waitReceived(t, sp, concat(handshakeCmds, jobStartCmds, cmds[:51], []string{"M110 N0"}, heatersOff), "after the failure")
	if st := sp.Status(); st.NozzleTarget != 0 || st.BedTarget != 0 {
		t.Errorf("heater targets %v/%v after the failure, want 0/0", st.NozzleTarget, st.BedTarget)
	}
	time.Sleep(3 * testTiming.okTimeout)
	if got := received(sp); got[len(got)-1] != heatersOff[len(heatersOff)-1] {
		t.Errorf("printer ran %q after heaters off, want nothing more", got[len(got)-1])
	}
	if s := p.Status(); s.State != StateError || !strings.Contains(s.LastError, "stopped responding") {
		t.Errorf("after heaters off: state %q, LastError %q; want the failure kept until ClearError", s.State, s.LastError)
	}
}

// Pause on the printer's knob only asks the host. printherd stops
// streaming, shows paused and sends M601; Resume on the knob gets M602.
func TestKnobPauseResume(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	// Command 49 is in flight when the knob is turned.
	hook, sent := signalAt(cmds[49], func() { sp.Busy(300*time.Millisecond, ""); sp.KnobPause() })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	s := waitFor(t, ch, "paused", inState(StatePaused))
	if s.Job.State != JobPaused {
		t.Errorf("job %q, want paused", s.Job.State)
	}
	waitReceived(t, sp, concat(handshakeCmds, jobStartCmds, cmds[:50], []string{"M601"}), "after the knob pause")
	if !sp.Status().Paused {
		t.Error("firmware not paused")
	}
	time.Sleep(4 * testTiming.okTimeout)
	if n := rec.count(cmds[50]); n != 0 {
		t.Errorf("streamed %q while paused", cmds[50])
	}

	sp.KnobResume()
	s = waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	if s.State != StateIdle || s.LastError != "" {
		t.Errorf("state %q, LastError %q; want idle, no error", s.State, s.LastError)
	}
	if got, want := received(sp), concat(handshakeCmds, jobStartCmds, cmds[:50], []string{"M601", "M602"}, cmds[50:]); !reflect.DeepEqual(got, want) {
		t.Error("printer did not run the file, M601, M602 and the rest of the file in order")
	}
}

// Stop on the knob: the firmware stops by itself, drops the line waiting
// to run with an ok, and says "//action:cancel" right after. printherd
// stops streaming (that ok must not let the next file line out), cancels
// the job, numbers lines from 0 again (the handshake) and sends heaters
// off.
func TestKnobStop(t *testing.T) {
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
	time.Sleep(20 * time.Millisecond) // command 49 reaches the printer and waits
	sp.KnobStop()

	s := waitFor(t, ch, "the job to be cancelled", jobIn(JobCancelled))
	if s.State == StateError {
		t.Errorf("state error after a knob stop, LastError %q", s.LastError)
	}
	s = waitFor(t, ch, "idle", inState(StateIdle))
	if s.Job.State != JobCancelled || s.LastError != "" {
		t.Errorf("job %q, LastError %q; want cancelled, no error", s.Job.State, s.LastError)
	}
	waitReceived(t, sp, concat(handshakeCmds, jobStartCmds, cmds[:49], handshakeCmds, heatersOff), "after the knob stop")
	time.Sleep(4 * testTiming.okTimeout)
	if got := received(sp); !reflect.DeepEqual(got, concat(handshakeCmds, jobStartCmds, cmds[:49], handshakeCmds, heatersOff)) {
		t.Errorf("printer ran %q after heaters off", got[len(handshakeCmds)+len(jobStartCmds)+49+len(handshakeCmds)+len(heatersOff):])
	}
	if n := rec.count(cmds[49]); n != 1 {
		t.Errorf("sent %q %d times, want once", cmds[49], n)
	}
	if n := rec.count(cmds[50]); n != 0 {
		t.Errorf("streamed %q after the stop", cmds[50])
	}
}

// The firmware pausing and resuming by itself, as during M600, is mirrored
// without sending M601 or M602.
func TestPrinterPausedItself(t *testing.T) {
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(cmds[49], func() { sp.Busy(200*time.Millisecond, "paused for user"); sp.Say("//action:paused") })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	waitFor(t, ch, "paused", inState(StatePaused))
	time.Sleep(400 * time.Millisecond) // command 49's ok has come
	if n := rec.count(cmds[50]); n != 0 {
		t.Errorf("streamed %q while the printer was paused", cmds[50])
	}
	sp.Say("// action:resumed") // the older spelling
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	if n := rec.count("M601") + rec.count("M602"); n != 0 {
		t.Errorf("sent M601 or M602 %d times, want none: the printer did it", n)
	}
	if got := received(sp); !reflect.DeepEqual(got, concat(handshakeCmds, jobStartCmds, cmds)) {
		t.Error("printer did not run the whole file in order")
	}
}

// An M601 in the file pauses the job. The firmware says "//action:paused"
// only after M601's ok, and no line may slip out in between.
func TestFileM601PausesJob(t *testing.T) {
	src := concat(moves(30), []string{"M601 ; pause for an insert"}, moves(30))
	cmds := commands(src)
	at := slices.Index(cmds, "M601")
	sp := sim.New(fast)
	rec := &recorder{}
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	s := waitFor(t, ch, "paused", inState(StatePaused))
	if s.Job.State != JobPaused {
		t.Errorf("job %q, want paused", s.Job.State)
	}
	waitReceived(t, sp, concat(handshakeCmds, jobStartCmds, cmds[:at+1]), "at the pause")
	time.Sleep(4 * testTiming.okTimeout)
	if n := len(rec.all()); n != len(handshakeCmds)+len(jobStartCmds)+at+1 {
		t.Errorf("sent %d lines, want %d: nothing after M601 while paused", n, len(handshakeCmds)+len(jobStartCmds)+at+1)
	}
	if err := p.Resume(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	if got, want := received(sp), concat(handshakeCmds, jobStartCmds, cmds[:at+1], []string{"M602"}, cmds[at+1:]); !reflect.DeepEqual(got, want) {
		t.Error("printer did not run the file up to M601, M602 and the rest in order")
	}
}

// Cancel while paused stops the print where it is with M603 and heaters
// off. M602 is never sent: it would reheat and put the nozzle back on the
// part. The firmware does not stay paused.
func TestCancelWhilePausedStopsInPlace(t *testing.T) {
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
	// Wait for the printer to pause; how many lines ran by then depends on
	// timing.
	deadline := time.Now().Add(waitTimeout)
	for !sp.Status().Paused {
		if time.Now().After(deadline) {
			t.Fatal("printer never paused")
		}
		time.Sleep(5 * time.Millisecond)
	}
	before := received(sp)
	if err := p.Cancel(); err != nil {
		t.Fatal(err)
	}
	s := waitFor(t, ch, "idle after the cancel", inState(StateIdle))
	if s.Job.State != JobCancelled {
		t.Errorf("job %q, want cancelled", s.Job.State)
	}
	if got, want := received(sp), concat(before, pausedCancelSequence); !reflect.DeepEqual(got, want) {
		t.Errorf("printer ran ...%q, want ...M601, then %q", got[len(before)-1:], pausedCancelSequence)
	}
	if n := rec.count("M602"); n != 0 {
		t.Error("sent M602 while cancelling a paused job")
	}
	if st := sp.Status(); st.Paused || st.NozzleTarget != 0 || st.BedTarget != 0 {
		t.Errorf("after the cancel: paused %v, targets %v/%v; want not paused, 0/0", st.Paused, st.NozzleTarget, st.BedTarget)
	}
	time.Sleep(4 * testTiming.okTimeout)
	if s := p.Status(); s.State != StateIdle || s.LastError != "" {
		t.Errorf("state %q, LastError %q; want idle, no error", s.State, s.LastError)
	}
}

// M602 reheats the nozzle the pause turned off, sending only short
// temperature lines until its ok. That can take minutes, and must not
// look like a lost ok.
func TestResumeReheatDoesNotFailJob(t *testing.T) {
	opts := fast
	opts.HeatRate = 1.5 // 150 °C a second: the reheat takes about a second
	src := append([]string{"M109 S215"}, moves(100)...)
	cmds := commands(src)
	sp := sim.New(opts)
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
	deadline := time.Now().Add(waitTimeout)
	for st := sp.Status(); !st.Paused || st.Nozzle > 40; st = sp.Status() {
		if time.Now().After(deadline) {
			t.Fatalf("printer never paused and cooled: %+v", st)
		}
		time.Sleep(5 * time.Millisecond)
	}
	resumed := time.Now()
	if err := p.Resume(); err != nil {
		t.Fatal(err)
	}
	s := waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	if took, min := time.Since(resumed), testTiming.okTimeout+testTiming.failTimeout; took < min {
		t.Fatalf("the reheat took %v, want longer than okTimeout+failTimeout (%v) for the test to mean anything", took, min)
	}
	if s.LastError != "" {
		t.Errorf("LastError %q, want none", s.LastError)
	}
	if n := rec.count("M602"); n != 1 {
		t.Errorf("sent M602 %d times, want once: the reheat is not a lost ok", n)
	}
}
