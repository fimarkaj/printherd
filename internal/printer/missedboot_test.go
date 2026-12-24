package printer

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/sim"
)

// A firmware reboot whose "start" line was lost (garbled by reset noise)
// is still noticed: by a boot-only host action after the handshake, or by
// the numbering error a fresh firmware gives ("Last Line: 0", "Resend: 1").
// Idle, the handshake runs again; during a job the job is interrupted, the
// printer goes to error and nothing from the file is ever sent again.

const dumpAvailable = "//action:dump_available"

func waitHandshake(t *testing.T, sp *sim.Printer, want []string) {
	t.Helper()
	waitReceived(t, sp, want, "the new handshake")
	waitSim(t, "auto-report back on", func() bool { return sp.Status().AutoReport > 0 })
}

func TestMissedRebootIdleDumpAvailable(t *testing.T) {
	sp := sim.New(fast)
	p, ch := startIdle(t, sp, &recorder{}, testTiming)
	sp.RestartMissingStart(dumpAvailable)
	waitHandshake(t, sp, handshakeCmds)
	s := waitFor(t, ch, "idle again", func(s Snapshot) bool { return s.State == StateIdle && s.LastError == errRestarted })
	waitFor(t, ch, "temperatures", func(n Snapshot) bool { return n.TempAt.After(s.Updated) })
	if err := p.StartJob(writeGcode(t, moves(5))); err != nil {
		t.Fatalf("StartJob after the missed reboot: %v", err)
	}
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
}

// The first dump_available belongs to the boot printherd saw: it arrives
// with or before the handshake and must not redo it.
func TestBootDumpAvailableBeforeHandshakeIsNotAReboot(t *testing.T) {
	opts := fast
	opts.BootLines = []string{dumpAvailable}
	sp := sim.New(opts)
	rec := &recorder{}
	startIdle(t, sp, rec, testTiming)
	time.Sleep(3 * testTiming.okTimeout)
	if n := rec.count("M110 N0"); n != 1 {
		t.Errorf("handshake ran %d times, want once", n)
	}
}

// No boot line at all: the idle M105 poll is rejected as "Last Line: 0".
func TestMissedRebootIdleDetectedByNumbering(t *testing.T) {
	sp := sim.New(fast)
	_, ch := startIdle(t, sp, &recorder{}, testTiming)
	sp.RestartMissingStart()
	waitHandshake(t, sp, handshakeCmds)
	waitFor(t, ch, "idle again", func(s Snapshot) bool { return s.State == StateIdle && s.LastError == errRestarted })
}

func TestMissedRebootGarbledStart(t *testing.T) {
	sp := sim.New(fast)
	_, ch := startIdle(t, sp, &recorder{}, testTiming)
	sp.RestartMissingStart("st\xff\x00rt")
	waitHandshake(t, sp, handshakeCmds)
	waitFor(t, ch, "idle again", func(s Snapshot) bool { return s.State == StateIdle && s.LastError == errRestarted })
}

func missedBootMidJob(t *testing.T, bootLines ...string) {
	t.Helper()
	src := moves(150)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	// The reboot happens just before command 49 reaches the printer.
	hook, sent := signalAt(cmds[49], func() { sp.RestartMissingStart(bootLines...) })
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 49")
	s := waitFor(t, ch, "the job to be interrupted", jobIn(JobInterrupted))
	if s.State != StateError || s.LastError != errRestartedJob {
		t.Errorf("state %q, LastError %q; want error, %q", s.State, s.LastError, errRestartedJob)
	}
	waitReceived(t, sp, coolingHandshake, "the handshake with heaters off")
	time.Sleep(6 * testTiming.okTimeout)
	// Never resumed: only the handshake, heaters off and temperature polls
	// follow the reboot.
	if got := received(sp); !reflect.DeepEqual(got, coolingHandshake) {
		t.Errorf("printer ran %q after the reboot, want only %q", got, coolingHandshake)
	}
	if st := p.Status().State; st != StateError {
		t.Errorf("state %q, want error until ClearError", st)
	}
	if err := p.ClearError(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "idle after ClearError", inState(StateIdle))
	short := moves(5)
	if err := p.StartJob(writeGcode(t, short)); err != nil {
		t.Fatalf("StartJob after ClearError: %v", err)
	}
	waitFor(t, ch, "the new job to finish", jobIn(JobFinished))
}

func TestMissedRebootMidJobByNumbering(t *testing.T) { missedBootMidJob(t) }

func TestMissedRebootMidJobDumpAvailable(t *testing.T) { missedBootMidJob(t, dumpAvailable) }

func TestMissedRebootMidJobGarbledStartAndDump(t *testing.T) {
	missedBootMidJob(t, "st\xffrt", dumpAvailable)
}

// The Resend after an M602 resume and M110 renumbering are not reboots.
func TestNoFalseRebootOnResumeAndRenumber(t *testing.T) {
	src := append([]string{"M104 S215"}, moves(100)...)
	cmds := commands(src)
	sp := sim.New(fast)
	rec := &recorder{}
	hook, sent := signalAt(cmds[40], nil)
	rec.hook = hook
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, sent, "command 40")
	if err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "paused", inState(StatePaused))
	if err := p.Resume(); err != nil {
		t.Fatal(err)
	}
	s := waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	if s.LastError != "" {
		t.Errorf("LastError %q after a resume, want none", s.LastError)
	}
	if n := rec.count("M110 N0"); n != 1 {
		t.Errorf("M110 N0 sent %d times, want once (no re-handshake)", n)
	}
	if got := received(sp); !slices.Contains(got, "M602") {
		t.Error("the printer never ran M602")
	}
}

func TestRebootSigns(t *testing.T) {
	for _, tc := range []struct {
		msg  string
		want int
		ok   bool
	}{
		{"Line Number is not Last Line Number+1, Last Line: 0", 0, true},
		{"checksum mismatch, Last Line: 41", 41, true},
		{"No Checksum with line number, Last Line: 7", 7, true},
		{"MINTEMP", 0, false},
	} {
		got, ok := errorLastLine(tc.msg)
		if ok != tc.ok || got != tc.want {
			t.Errorf("errorLastLine(%q) = %d, %v; want %d, %v", tc.msg, got, ok, tc.want, tc.ok)
		}
	}
}

// A bare "Resend: 1" far behind the line in flight cannot be answered from
// the history: the firmware has restarted its count.
func TestResendFarBehindIsAReboot(t *testing.T) {
	src := moves(150)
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
	sp.Say("Resend: 1")
	sp.Say("ok")
	s := waitFor(t, ch, "the job to be interrupted", jobIn(JobInterrupted))
	if s.State != StateError || s.LastError != errRestartedJob {
		t.Errorf("state %q, LastError %q; want error, %q", s.State, s.LastError, errRestartedJob)
	}
}
