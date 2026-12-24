package sim_test

import (
	"errors"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/marlin"
	"github.com/fimarkaj/printherd/internal/sim"
)

// fast runs the firmware clock 100x faster than real time.
var fast = sim.Options{Second: 10 * time.Millisecond, HeatRate: 100}

const timeout = 2 * time.Second

// host drives the sim by hand. A background goroutine reads lines so the
// sim never blocks on output; err receives the read error that ended it.
type host struct {
	t     *testing.T
	c     io.ReadWriteCloser
	lines chan string
	err   chan error
}

func dial(t *testing.T, p *sim.Printer) *host {
	t.Helper()
	c, err := p.Open()
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	h := &host{t: t, c: c, lines: make(chan string, 256), err: make(chan error, 1)}
	go func() {
		var buf []byte
		b := make([]byte, 256)
		for {
			n, err := c.Read(b)
			buf = append(buf, b[:n]...)
			for {
				i := strings.IndexByte(string(buf), '\n')
				if i < 0 {
					break
				}
				h.lines <- string(buf[:i])
				buf = buf[i+1:]
			}
			if err != nil {
				h.err <- err
				return
			}
		}
	}()
	t.Cleanup(func() { c.Close() })
	return h
}

// connect opens the printer, waits for "start" and resets line numbers.
func connect(t *testing.T, p *sim.Printer) *host {
	t.Helper()
	h := dial(t, p)
	h.expect("start")
	h.send(0, "M110 N0")
	h.expect("ok")
	return h
}

func (h *host) write(s string) {
	h.t.Helper()
	if _, err := io.WriteString(h.c, s); err != nil {
		h.t.Fatalf("write %q: %v", s, err)
	}
}

func (h *host) send(n int, cmd string) { h.t.Helper(); h.write(marlin.Encode(n, cmd)) }

func (h *host) next() string {
	h.t.Helper()
	select {
	case l := <-h.lines:
		return l
	case err := <-h.err:
		h.t.Fatalf("link closed: %v", err)
	case <-time.After(timeout):
		h.t.Fatal("timed out waiting for a line")
	}
	return ""
}

func (h *host) expect(want ...string) {
	h.t.Helper()
	for _, w := range want {
		if got := h.next(); got != w {
			h.t.Fatalf("got %q, want %q", got, w)
		}
	}
}

// untilOK returns the lines received before the next plain "ok".
func (h *host) untilOK() []string {
	h.t.Helper()
	var before []string
	for {
		l := h.next()
		if l == "ok" {
			return before
		}
		before = append(before, l)
	}
}

// quiet fails if any line arrives within d.
func (h *host) quiet(d time.Duration) {
	h.t.Helper()
	select {
	case l := <-h.lines:
		h.t.Fatalf("unexpected line %q", l)
	case <-time.After(d):
	}
}

func TestStartOnOpen(t *testing.T) {
	p := sim.New(sim.Options{BootLines: []string{"echo:SD card ok"}})
	h := dial(t, p)
	h.expect("start", "echo:SD card ok")
	if !p.Status().Connected {
		t.Fatal("Status.Connected = false after Open")
	}
}

func TestBootDelayDropsEarlyLines(t *testing.T) {
	p := sim.New(sim.Options{BootDelay: 50 * time.Millisecond})
	h := dial(t, p)
	h.send(0, "M110 N0") // lost: the firmware is still booting
	h.expect("start")
	h.quiet(30 * time.Millisecond)
	h.send(0, "M110 N0")
	h.expect("ok")
	if got := p.Received(); !reflect.DeepEqual(got, []string{"M110 N0"}) {
		t.Fatalf("Received = %q", got)
	}
}

func TestOKAndLineNumbers(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	h.send(1, "G28 ; home")
	h.expect("ok")
	h.send(2, "G1 X10 Y10")
	h.expect("ok")
	h.write("M117 unnumbered\n") // unnumbered lines are accepted unchecked
	h.expect("ok")
	if got := p.Status().LastLine; got != 2 {
		t.Fatalf("LastLine = %d, want 2", got)
	}
	want := []string{"M110 N0", "G28", "G1 X10 Y10", "M117 unnumbered"}
	if got := p.Received(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Received = %q, want %q", got, want)
	}
}

func TestM110ResetsLineNumber(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	h.send(1, "G28")
	h.expect("ok")
	h.send(7, "M110 N100") // M110 is accepted whatever its own N
	h.expect("ok")
	h.send(101, "G28")
	h.expect("ok")
}

func TestRejectedLines(t *testing.T) {
	tests := []struct {
		name, line, err string
	}{
		{"bad checksum", "N1 G28*0\n", "checksum mismatch"},
		{"skipped line", marlin.Encode(2, "G28"), "Line Number is not Last Line Number+1"},
		{"repeated line", marlin.Encode(0, "G28"), "Line Number is not Last Line Number+1"},
		{"no checksum", "N1 G28\n", "No Checksum with line number"},
		{"checksum without number", "G28*39\n", "No Line Number with checksum"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := sim.New(fast)
			h := connect(t, p)
			h.write(tt.line)
			h.expect("Error:"+tt.err+", Last Line: 0", "Resend: 1", "ok")
			if r := marlin.ParseResponse("Resend: 1"); r != (marlin.Resend{Line: 1}) {
				t.Fatalf("ParseResponse = %#v", r)
			}
			h.send(1, "G28")
			h.expect("ok")
			if got := p.Received(); !reflect.DeepEqual(got, []string{"M110 N0", "G28"}) {
				t.Fatalf("Received = %q", got)
			}
		})
	}
}

func TestHeatAndWait(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	h.send(1, "M104 S210")
	h.expect("ok")
	h.send(2, "M140 S60")
	h.expect("ok")
	if s := p.Status(); s.NozzleTarget != 210 || s.BedTarget != 60 {
		t.Fatalf("targets = %v/%v, want 210/60", s.NozzleTarget, s.BedTarget)
	}

	h.send(3, "M109 S215")
	for _, l := range h.untilOK() {
		if _, ok := marlin.ParseResponse(l).(marlin.Temperature); !ok {
			t.Fatalf("unexpected line during M109: %q", l)
		}
	}
	if s := p.Status(); math.Abs(s.Nozzle-215) > 1 {
		t.Fatalf("Nozzle = %v after M109 S215", s.Nozzle)
	}

	h.send(4, "M190 S60")
	h.untilOK()
	if s := p.Status(); math.Abs(s.Bed-60) > 1 {
		t.Fatalf("Bed = %v after M190 S60", s.Bed)
	}

	// Heaters off: they cool back toward ambient.
	h.send(5, "M104 S0")
	h.expect("ok")
	time.Sleep(50 * time.Millisecond)
	if s := p.Status(); s.Nozzle >= 215 {
		t.Fatalf("Nozzle = %v, want cooling", s.Nozzle)
	}
}

func TestM105(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	h.send(1, "M140 S60")
	h.expect("ok")
	h.send(2, "M105")
	// The MK3 answers M105 on the ok line itself.
	l := h.next()
	got, ok := marlin.ParseResponse(l).(marlin.OK)
	if !ok || got.Temp == nil {
		t.Fatalf("M105 reply %q parsed as %#v, want OK with Temp", l, marlin.ParseResponse(l))
	}
	if got.Temp.Nozzle != 22 || got.Temp.NozzleTarget != 0 || got.Temp.BedTarget != 60 {
		t.Fatalf("Temp = %+v", *got.Temp)
	}
}

func TestAutoReport(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	h.send(1, "M155 S1")
	h.expect("ok")
	if got := p.Status().AutoReport; got != fast.Second {
		t.Fatalf("AutoReport = %v, want %v", got, fast.Second)
	}
	for i := 0; i < 3; i++ {
		if _, ok := marlin.ParseResponse(h.next()).(marlin.Temperature); !ok {
			t.Fatalf("report %d is not a temperature line", i)
		}
	}
	h.send(2, "M155 S0")
	h.untilOK()
	h.quiet(5 * fast.Second)
}

func TestPauseResume(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	h.send(1, "M601")
	h.expect("ok", "//action:paused")
	if !p.Status().Paused {
		t.Fatal("not paused after M601")
	}
	// Commands sent while paused still run.
	h.send(2, "M105")
	if _, ok := marlin.ParseResponse(h.next()).(marlin.OK); !ok {
		t.Fatal("M105 while paused got no ok")
	}
	// M602 winds the line counter back to the line after M601, asks for
	// it, says resumed, and acknowledges itself.
	h.send(3, "M602")
	h.expect("Resend: 2", "ok", "//action:resumed", "ok")
	if p.Status().Paused {
		t.Fatal("still paused after M602")
	}
	h.send(2, "G1 X1")
	h.expect("ok")
	if got := p.Status().LastLine; got != 2 {
		t.Fatalf("LastLine = %d after resuming, want 2", got)
	}
}

func TestPauseWaitsForPlannedMoves(t *testing.T) {
	p := sim.New(sim.Options{Second: fast.Second, PauseDelay: 10 * fast.Second, BusyInterval: 2 * fast.Second})
	h := connect(t, p)
	h.send(1, "M601")
	h.expect("echo:busy: processing")
	if p.Status().Paused {
		t.Fatal("paused before the planned moves finished")
	}
	before := h.untilOK()
	for _, l := range before {
		if l != "echo:busy: processing" {
			t.Fatalf("unexpected line %q before M601's ok", l)
		}
	}
	h.expect("//action:paused")
	if !p.Status().Paused {
		t.Fatal("not paused after M601's ok")
	}
}

func TestLegacyActions(t *testing.T) {
	p := sim.New(sim.Options{Second: fast.Second, LegacyActions: true})
	h := connect(t, p)
	h.send(1, "M601")
	h.expect("ok", "// action:paused")
	p.KnobPause()
	h.expect("// action:pause")
}

func TestKnobPauseResume(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	p.KnobPause()
	h.expect("//action:pause")
	if p.Status().Paused {
		t.Fatal("knob pause paused the printer itself; the host must")
	}
	p.KnobResume()
	h.expect("//action:resume")
}

func TestKnobCancel(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	h.send(1, "M601")
	h.expect("ok", "//action:paused")
	// Hold a command, then stop at the knob: it is dropped (with an ok,
	// as cmdqueue_reset does; TestKnobStop checks those) and never runs.
	p.Busy(time.Hour, "")
	h.expect("echo:busy: processing")
	h.send(2, "G1 X5")
	time.Sleep(3 * fast.Second)
	p.KnobCancel()
	for l := h.next(); l != "//action:cancel"; l = h.next() {
		if l != "echo:busy: processing" && l != "ok" {
			t.Fatalf("unexpected line %q before the cancel", l)
		}
	}
	if p.Status().Paused {
		t.Fatal("still paused after a knob cancel")
	}
	h.quiet(5 * fast.Second)
	if got := p.Received(); slices.Contains(got, "G1 X5") {
		t.Fatalf("held command ran after the cancel: %q", got)
	}
}

func TestRunOut(t *testing.T) {
	p := sim.New(sim.Options{Second: fast.Second, BusyInterval: 2 * fast.Second})
	h := connect(t, p)
	h.send(1, "G1 X1")
	h.expect("ok")
	p.RunOut()
	h.expect("//action:notification Filament runout detected!", "Resend: 2", "ok",
		"//action:paused", "echo:busy: paused for user", "echo:busy: paused for user")
	if !p.Status().FilamentChange {
		t.Fatal("Status.FilamentChange = false during the change")
	}
	// Commands wait until the user is done.
	h.send(2, "G1 X2")
	for range 3 {
		h.expect("echo:busy: paused for user")
	}
	p.FinishFilamentChange()
	for {
		l := h.next()
		if l == "//action:resumed" {
			break
		}
		if l != "echo:busy: paused for user" {
			t.Fatalf("unexpected line %q before resumed", l)
		}
	}
	h.expect("ok")
	if got := p.Received(); got[len(got)-1] != "G1 X2" {
		t.Fatalf("last command %q, want G1 X2", got[len(got)-1])
	}
}

// M601 turns the nozzle off; M602 heats it back in the MK3's wait loop,
// with no ok until it is there.
func TestPauseCoolsResumeReheats(t *testing.T) {
	opts := fast
	opts.HeatRate = 20
	p := sim.New(opts)
	h := connect(t, p)
	h.send(1, "M109 S100")
	h.untilOK()
	h.send(2, "M601")
	h.expect("ok", "//action:paused")
	if st := p.Status(); st.NozzleTarget != 0 {
		t.Fatalf("nozzle target %v while paused, want 0", st.NozzleTarget)
	}
	for p.Status().Nozzle > 60 {
		time.Sleep(fast.Second)
	}
	h.send(3, "M602")
	// Reheat reports, then the rewind to the line after M601 (Resend and
	// ok), then "resumed" and M602's own ok.
	before := h.untilOK()
	if len(before) < 2 || before[len(before)-1] != "Resend: 3" {
		t.Fatalf("M602 sent %q before the first ok, want wait reports and Resend: 3", before)
	}
	h.expect("//action:resumed", "ok")
	for _, l := range before[:len(before)-1] {
		if !strings.HasPrefix(l, "T:") || !strings.HasSuffix(l, " E:0 W:?") {
			t.Errorf("reheat report %q, want the short T:.. E:0 W:? form", l)
		}
	}
	if st := p.Status(); st.NozzleTarget != 100 || st.Nozzle < 99 {
		t.Errorf("after M602 nozzle %v/%v, want 100/100", st.Nozzle, st.NozzleTarget)
	}
}

func TestKnobPauseAndResumeOnlyAsk(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	p.KnobPause()
	h.expect("//action:pause")
	if p.Status().Paused {
		t.Error("knob pause paused the firmware; it only asks the host")
	}
	p.KnobResume()
	h.expect("//action:resume")
}

// A stop from the knob drops the command waiting to run, with an ok and
// its line number counted, just before "//action:cancel".
func TestKnobStop(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	h.send(1, "M104 S200")
	h.send(2, "M140 S60")
	h.expect("ok", "ok")
	p.Busy(time.Hour, "")
	h.expect("echo:busy: processing")
	h.send(3, "G1 X10")
	time.Sleep(10 * fast.Second) // let it arrive and wait
	p.KnobStop()
	l := h.next()
	for strings.HasPrefix(l, "echo:busy:") {
		l = h.next()
	}
	if l != "ok" {
		t.Fatalf("got %q, want the ok for the dropped line", l)
	}
	h.expect("//action:cancel")
	h.quiet(5 * fast.Second) // and no more busy: the stop ended it
	st := p.Status()
	if st.NozzleTarget != 0 || st.BedTarget != 0 || st.LastLine != 3 {
		t.Errorf("after stop: targets %v/%v, last line %d; want 0/0, 3", st.NozzleTarget, st.BedTarget, st.LastLine)
	}
	if got := p.Received(); slices.Contains(got, "G1 X10") {
		t.Errorf("ran %q; the dropped line must not run", got)
	}
}

// M603 stops a paused print where it is: ok, then "//action:cancel", the
// pause and the saved temperature cleared, heaters off.
func TestM603StopsPausedPrint(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	h.send(1, "M104 S200")
	h.expect("ok")
	h.send(2, "M601")
	h.expect("ok", "//action:paused")
	h.send(3, "M603")
	h.expect("ok", "//action:cancel")
	if st := p.Status(); st.Paused || st.NozzleTarget != 0 {
		t.Errorf("after M603: paused %v, nozzle target %v; want not paused, 0", st.Paused, st.NozzleTarget)
	}
	h.send(4, "M602") // nothing to resume: no reheat
	h.expect("ok")
	if st := p.Status(); st.NozzleTarget != 0 {
		t.Errorf("M602 after M603 set the nozzle to %v", st.NozzleTarget)
	}
}

func TestM27(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	h.send(1, "M27")
	h.expect("Not SD printing", "ok")

	p.SetSDPrint(1234, 56789)
	h.send(2, "M27")
	want := marlin.SDProgress{Done: 1234, Total: 56789}
	if got := marlin.ParseResponse(h.next()); got != want {
		t.Fatalf("M27 = %#v, want %#v", got, want)
	}
	h.expect("ok")
}

func TestFaultCorruptNext(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	p.CorruptNext(2)
	for i := 0; i < 2; i++ {
		h.send(1, "G28")
		h.expect("Error:checksum mismatch, Last Line: 0", "Resend: 1", "ok")
	}
	h.send(1, "G28")
	h.expect("ok")
	if got := p.Received(); !reflect.DeepEqual(got, []string{"M110 N0", "G28"}) {
		t.Fatalf("Received = %q", got)
	}
}

func TestFaultDropNextOK(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	p.DropNextOK()
	h.send(1, "G28")
	h.quiet(100 * time.Millisecond)
	// The command ran even though its ok was lost.
	if got := p.Status().LastLine; got != 1 {
		t.Fatalf("LastLine = %d, want 1", got)
	}
	h.send(2, "G1 Z5")
	h.expect("ok")
	if got := p.Received(); !reflect.DeepEqual(got, []string{"M110 N0", "G28", "G1 Z5"}) {
		t.Fatalf("Received = %q", got)
	}
}

func TestFaultEmitGarbage(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	p.EmitGarbage()
	l := h.next()
	if _, ok := marlin.ParseResponse(l).(marlin.Other); !ok {
		t.Fatalf("garbage %q parsed as %#v", l, marlin.ParseResponse(l))
	}
	h.send(1, "G28")
	h.expect("ok")
}

func TestFaultBusy(t *testing.T) {
	tests := []struct{ reason, want string }{
		{"", "processing"},
		{"processing", "processing"},
		{"paused for user", "paused for user"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			p := sim.New(fast)
			h := connect(t, p)
			const d = 150 * time.Millisecond
			start := time.Now()
			p.Busy(d, tt.reason)
			h.send(1, "G28")
			before := h.untilOK()
			if el := time.Since(start); el < d {
				t.Fatalf("ok after %v, want at least %v", el, d)
			}
			if len(before) < 2 {
				t.Fatalf("got %d busy lines, want at least 2: %q", len(before), before)
			}
			for _, l := range before {
				if got := marlin.ParseResponse(l); got != (marlin.Busy{Reason: tt.want}) {
					t.Fatalf("line %q parsed as %#v, want Busy{%q}", l, got, tt.want)
				}
			}
			h.send(2, "G28")
			h.expect("ok")
		})
	}
}

func TestFaultDisconnect(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	h.send(1, "G1 X10")
	h.expect("ok")

	p.Disconnect()
	select {
	case err := <-h.err:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("read error = %v, want io.EOF", err)
		}
	case <-time.After(timeout):
		t.Fatal("read did not fail after Disconnect")
	}
	if _, err := h.c.Read(make([]byte, 8)); err != io.EOF {
		t.Fatalf("Read = %v, want io.EOF", err)
	}
	if _, err := io.WriteString(h.c, marlin.Encode(2, "G1 X20")); err != io.EOF {
		t.Fatalf("Write = %v, want io.EOF", err)
	}
	if p.Status().Connected {
		t.Fatal("Status.Connected = true after Disconnect")
	}

	// Plugging back in resets the printer.
	h2 := dial(t, p)
	h2.expect("start")
	if got := p.Status().LastLine; got != 0 {
		t.Fatalf("LastLine = %d after reset, want 0", got)
	}
	h2.send(1, "G28")
	h2.expect("ok")
}

func TestOpenWhileOpen(t *testing.T) {
	p := sim.New(fast)
	h := dial(t, p)
	if _, err := p.Open(); !errors.Is(err, sim.ErrPortBusy) {
		t.Fatalf("second Open = %v, want ErrPortBusy", err)
	}
	h.c.Close()
	if p.Status().Connected {
		t.Fatal("Status.Connected = true after host Close")
	}
	h2 := dial(t, p)
	h2.expect("start")
}

func TestFaultRestart(t *testing.T) {
	opts := fast
	opts.BootDelay = 50 * time.Millisecond
	p := sim.New(opts)
	h := dial(t, p)
	h.expect("start")
	h.send(0, "M110 N0")
	h.expect("ok")
	h.send(1, "M155 S1")
	h.expect("ok")

	p.Restart()
	// During the reboot the firmware says nothing and drops what it gets.
	h.send(2, "G28")
	h.quiet(30 * time.Millisecond)
	h.expect("start")
	st := p.Status()
	if !st.Connected || st.LastLine != 0 || st.AutoReport != 0 {
		t.Fatalf("after Restart: %+v, want connected with line numbers and auto-report reset", st)
	}
	if got := p.Received(); len(got) != 0 {
		t.Fatalf("Received = %q after Restart, want none", got)
	}
	h.send(1, "G28")
	h.expect("ok")
}

func TestFaultFreeze(t *testing.T) {
	p := sim.New(fast)
	h := connect(t, p)
	h.send(1, "M155 S1")
	h.expect("ok")
	h.next() // an auto-report

	p.Freeze()
	h.send(2, "G28")
	// Drain whatever was already on its way, then expect silence.
	for drained := false; !drained; {
		select {
		case <-h.lines:
		case <-time.After(30 * time.Millisecond):
			drained = true
		}
	}
	h.quiet(100 * time.Millisecond)
	if got := p.Status().LastLine; got != 1 {
		t.Fatalf("LastLine = %d, want 1: a frozen printer runs nothing", got)
	}

	p.Restart()
	h.expect("start")
	h.send(0, "M110 N0")
	h.expect("ok")
}

// A simulator that runs for hours must not remember every line.
func TestForgetKeepsNoRecord(t *testing.T) {
	opts := fast
	opts.Forget = true
	p := sim.New(opts)
	h := connect(t, p)
	h.send(1, "G28")
	h.expect("ok")
	if got := p.Received(); len(got) != 0 {
		t.Errorf("Received = %q, want nothing", got)
	}
	if n := p.Status().LastLine; n != 1 {
		t.Errorf("LastLine = %d, want 1: the command still runs", n)
	}
}
