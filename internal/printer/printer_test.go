package printer

import (
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/sim"
)

// fast runs the sim's firmware clock 100x faster than real time, so M155 S2
// reports every 20 ms.
var fast = sim.Options{Second: 10 * time.Millisecond, HeatRate: 100, Ambient: 23.5}

// testTiming shrinks the actor's intervals in the same proportion.
var testTiming = timing{
	startTimeout:  2 * time.Second,
	tempTimeout:   100 * time.Millisecond,
	pollInterval:  40 * time.Millisecond,
	retryInterval: 100 * time.Millisecond,
	retryMax:      1200 * time.Millisecond,
	okTimeout:     150 * time.Millisecond,
	failTimeout:   450 * time.Millisecond,
	closeTimeout:  500 * time.Millisecond,
}

const waitTimeout = 3 * time.Second

func start(t *testing.T, open func() (io.ReadWriteCloser, error), tm timing) (*Printer, <-chan Snapshot) {
	t.Helper()
	p := newPrinter("P01", open, tm)
	t.Cleanup(p.Close)
	return p, p.Subscribe()
}

// waitFor reads snapshots until cond holds.
func waitFor(t *testing.T, ch <-chan Snapshot, what string, cond func(Snapshot) bool) Snapshot {
	t.Helper()
	deadline := time.After(waitTimeout)
	var last Snapshot
	for {
		select {
		case s, ok := <-ch:
			if !ok {
				t.Fatalf("subscription closed waiting for %s", what)
			}
			if cond(s) {
				return s
			}
			last = s
		case <-deadline:
			t.Fatalf("timed out waiting for %s; last snapshot %+v", what, last)
		}
	}
}

func inState(st State) func(Snapshot) bool {
	return func(s Snapshot) bool { return s.State == st }
}

// tap wraps a link: onWrite sees each line before it reaches the printer,
// and keep (if set) filters the lines the printer sends back.
type tap struct {
	rwc     io.ReadWriteCloser
	onWrite func(line string)
	keep    func(line string) bool

	pending, out []byte
}

func (t *tap) Write(b []byte) (int, error) {
	if t.onWrite != nil {
		t.onWrite(string(b))
	}
	return t.rwc.Write(b)
}

func (t *tap) Read(b []byte) (int, error) {
	if t.keep == nil {
		return t.rwc.Read(b)
	}
	buf := make([]byte, 256)
	for len(t.out) == 0 {
		n, err := t.rwc.Read(buf)
		t.pending = append(t.pending, buf[:n]...)
		for {
			i := slices.Index(t.pending, '\n')
			if i < 0 {
				break
			}
			if line := t.pending[:i+1]; t.keep(strings.TrimSpace(string(line))) {
				t.out = append(t.out, line...)
			}
			t.pending = t.pending[i+1:]
		}
		if err != nil && len(t.out) == 0 {
			return 0, err
		}
	}
	n := copy(b, t.out)
	t.out = t.out[n:]
	return n, nil
}

func (t *tap) Close() error { return t.rwc.Close() }

func tapped(sp *sim.Printer, tp *tap) func() (io.ReadWriteCloser, error) {
	return func() (io.ReadWriteCloser, error) {
		c, err := sp.Open()
		if err != nil {
			return nil, err
		}
		// Each link gets its own buffers: the previous link's reader may
		// still be finishing.
		return &tap{rwc: c, onWrite: tp.onWrite, keep: tp.keep}, nil
	}
}

func TestHandshake(t *testing.T) {
	opts := fast
	opts.BootDelay = 50 * time.Millisecond // lines sent before "start" are lost
	sp := sim.New(opts)
	tm := testTiming
	tm.okTimeout = time.Hour // a lost early line would stall, not be retried
	p, ch := start(t, sp.Open, tm)

	waitFor(t, ch, "idle", inState(StateIdle))
	if got, want := sp.Received(), []string{"M110 N0", "M155 S2", "M27"}; !reflect.DeepEqual(got, want) {
		t.Errorf("printer received %q, want %q", got, want)
	}
	if got := sp.Status().AutoReport; got != 2*opts.Second {
		t.Errorf("auto-report interval %v, want %v", got, 2*opts.Second)
	}
	if s := p.Status(); s.Name != "P01" || s.State != StateIdle || s.LastError != "" {
		t.Errorf("Status() = %+v", s)
	}
}

func TestMissingStartTimesOut(t *testing.T) {
	opts := fast
	opts.BootDelay = time.Hour
	sp := sim.New(opts)
	tm := testTiming
	tm.startTimeout = 100 * time.Millisecond
	tm.retryInterval = time.Hour
	p, ch := start(t, sp.Open, tm)

	s := waitFor(t, ch, "error", inState(StateError))
	if s.LastError != "No answer. Is the printer switched on?" || s.Cause != CauseNoAnswer {
		t.Errorf("LastError = %q, cause %q; want a plain question", s.LastError, s.Cause)
	}
	if sp.Status().Connected {
		t.Error("port still open after the start timeout")
	}
	if p.Status().State != StateError {
		t.Errorf("Status().State = %q, want error", p.Status().State)
	}
}

func TestTemperaturesArrive(t *testing.T) {
	sp := sim.New(fast)
	_, ch := start(t, sp.Open, testTiming)

	s := waitFor(t, ch, "a temperature", func(s Snapshot) bool { return !s.TempAt.IsZero() })
	if s.Temp.Nozzle != 23.5 || s.Temp.Bed != 23.5 {
		t.Errorf("temps = %+v, want nozzle and bed at 23.5", s.Temp)
	}
	first := s.TempAt
	waitFor(t, ch, "a later temperature", func(s Snapshot) bool { return s.TempAt.After(first) })
	if slices.Contains(sp.Received(), "M105") {
		t.Error("polled M105 although auto-reports were arriving")
	}
}

func TestFallsBackToM105WhenAutoReportStops(t *testing.T) {
	sp := sim.New(fast)
	// Hide auto-report lines; M105 replies arrive on the ok line and pass.
	tp := &tap{keep: func(l string) bool { return !strings.HasPrefix(l, "T:") }}
	p, ch := start(t, tapped(sp, tp), testTiming)

	waitFor(t, ch, "idle", inState(StateIdle))
	s := waitFor(t, ch, "a polled temperature", func(s Snapshot) bool { return !s.TempAt.IsZero() })
	if s.Temp.Nozzle != 23.5 {
		t.Errorf("nozzle = %v, want 23.5", s.Temp.Nozzle)
	}
	first := s.TempAt
	waitFor(t, ch, "a second poll", func(s Snapshot) bool { return s.TempAt.After(first) })
	if !slices.Contains(sp.Received(), "M105") {
		t.Errorf("printer received %q, want M105 polls", sp.Received())
	}
	if p.Status().State != StateIdle {
		t.Errorf("state %q, want idle", p.Status().State)
	}
}

func TestReconnectsAfterDisconnectWhileIdle(t *testing.T) {
	sp := sim.New(fast)
	var mu sync.Mutex
	var unplugged bool
	var failed []time.Time
	open := func() (io.ReadWriteCloser, error) {
		mu.Lock()
		defer mu.Unlock()
		if unplugged {
			failed = append(failed, time.Now())
			return nil, errors.New("no such device")
		}
		return sp.Open()
	}
	_, ch := start(t, open, testTiming)
	waitFor(t, ch, "idle", inState(StateIdle))

	mu.Lock()
	unplugged = true
	mu.Unlock()
	sp.Disconnect()
	s := waitFor(t, ch, "disconnected", inState(StateDisconnected))
	if s.LastError == "" || !s.TempAt.IsZero() {
		t.Errorf("after disconnect: %+v, want a LastError and no temperature", s)
	}

	deadline := time.Now().Add(waitTimeout)
	for {
		mu.Lock()
		n := len(failed)
		mu.Unlock()
		if n >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d reconnect attempts", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	for i := 1; i < len(failed); i++ {
		if gap := failed[i].Sub(failed[i-1]); gap < testTiming.retryInterval {
			t.Errorf("attempts %d and %d only %v apart, want >= %v", i-1, i, gap, testTiming.retryInterval)
		}
	}
	unplugged = false
	mu.Unlock()

	waitFor(t, ch, "idle again", inState(StateIdle))
	if got, want := sp.Received(), []string{"M110 N0", "M155 S2", "M27"}; !reflect.DeepEqual(got, want) {
		t.Errorf("after reconnect printer received %q, want %q", got, want)
	}
	waitFor(t, ch, "temperatures again", func(s Snapshot) bool { return !s.TempAt.IsZero() })
}

func TestChecksumResend(t *testing.T) {
	sp := sim.New(fast)
	sp.CorruptNext(2) // both handshake lines arrive garbled once
	var mu sync.Mutex
	var writes []string
	tp := &tap{onWrite: func(l string) { mu.Lock(); writes = append(writes, l); mu.Unlock() }}
	_, ch := start(t, tapped(sp, tp), testTiming)

	s := waitFor(t, ch, "idle", inState(StateIdle))
	if !slices.Contains(sp.Received(), "M155 S2") {
		t.Errorf("printer received %q, want M155 S2", sp.Received())
	}
	if !strings.Contains(s.LastError, "checksum") {
		t.Errorf("LastError = %q, want the checksum error", s.LastError)
	}
	mu.Lock()
	defer mu.Unlock()
	if n := countPrefix(writes, "N1 M155 S2*"); n != 2 {
		t.Errorf("sent N1 M155 S2 %d times, want 2 (once plus one resend): %q", n, writes)
	}
}

func TestDroppedOKIsRecovered(t *testing.T) {
	sp := sim.New(fast)
	var mu sync.Mutex
	var writes []string
	// M155's ok is lost, but M155 itself runs, so auto-reports arrive
	// every 20 ms from then on: the lost ok must be caught during normal
	// traffic, not only on a silent link.
	tp := &tap{onWrite: func(l string) {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(l, "M155") && countPrefix(writes, "N1 M155") == 0 {
			sp.DropNextOK()
		}
		writes = append(writes, l)
	}}
	p, ch := start(t, tapped(sp, tp), testTiming)

	waitFor(t, ch, "idle", inState(StateIdle))
	if sp.Status().AutoReport == 0 {
		t.Error("auto-report is off; the test needs it on")
	}
	if s := p.Status(); s.LastError != "" {
		t.Errorf("LastError = %q, want none: a recovered lost ok is not an error", s.LastError)
	}
	if got := countPrefix(sp.Received(), "M155 S2"); got != 1 {
		t.Errorf("printer ran M155 S2 %d times, want 1", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if n := countPrefix(writes, "N1 M155 S2*"); n != 2 {
		t.Errorf("sent N1 M155 S2 %d times, want 2 (once plus one after the ok timeout)", n)
	}
}

func TestBusyNeverTimesOut(t *testing.T) {
	opts := fast
	opts.BusyInterval = 30 * time.Millisecond
	sp := sim.New(opts)
	var mu sync.Mutex
	var writes []string
	tp := &tap{onWrite: func(l string) {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(l, "M155") && countPrefix(writes, "N1 M155") == 0 {
			// Busy for well past okTimeout, with keepalives in between.
			sp.Busy(4*testTiming.okTimeout, "paused for user")
		}
		writes = append(writes, l)
	}}
	_, ch := start(t, tapped(sp, tp), testTiming)

	waitFor(t, ch, "idle", inState(StateIdle))
	mu.Lock()
	defer mu.Unlock()
	if n := countPrefix(writes, "N1 M155 S2*"); n != 1 {
		t.Errorf("sent N1 M155 S2 %d times, want 1: busy must not time out", n)
	}
}

func TestGarbageLinesAreIgnored(t *testing.T) {
	sp := sim.New(fast)
	p, ch := start(t, sp.Open, testTiming)
	waitFor(t, ch, "idle", inState(StateIdle))

	for range 3 {
		sp.EmitGarbage()
	}
	after := time.Now()
	waitFor(t, ch, "a temperature after the garbage", func(s Snapshot) bool { return s.TempAt.After(after) })
	if s := p.Status(); s.State != StateIdle || s.LastError != "" {
		t.Errorf("after garbage: %+v, want idle with no error", s)
	}
}

func TestSlowSubscriberDoesNotBlock(t *testing.T) {
	sp := sim.New(fast)
	p, ch := start(t, sp.Open, testTiming)
	slow := p.Subscribe() // never read until the end

	waitFor(t, ch, "idle", inState(StateIdle))
	var last time.Time
	for range 5 {
		s := waitFor(t, ch, "a newer temperature", func(s Snapshot) bool { return s.TempAt.After(last) })
		last = s.TempAt
	}
	s := <-slow
	if s.State != StateIdle || s.TempAt.IsZero() {
		t.Errorf("slow subscriber got %+v, want a recent idle snapshot", s)
	}

	p.Unsubscribe(slow)
	if _, ok := <-slow; ok {
		t.Error("Unsubscribe left the channel open")
	}
}

func TestCloseEndsEverything(t *testing.T) {
	sp := sim.New(fast)
	p := newPrinter("P01", sp.Open, testTiming)
	ch := p.Subscribe()
	waitFor(t, ch, "idle", inState(StateIdle))

	p.Close()
	if sp.Status().Connected {
		t.Error("port still open after Close")
	}
	if s := p.Status(); s.State != StateDisconnected {
		t.Errorf("state after Close = %q, want disconnected", s.State)
	}
	for range ch {
	}
	if _, ok := <-p.Subscribe(); ok {
		t.Error("Subscribe after Close returned an open channel")
	}
	p.Close() // idempotent
}

func TestLongHeatUpDoesNotTimeOut(t *testing.T) {
	// In firmware seconds (10 ms here): the real 10 s ok timeout, and a
	// 15 s M109 heat-up.
	tm := testTiming
	tm.okTimeout = 10 * fast.Second
	opts := fast
	opts.HeatRate = 12 // 23.5 -> 203.5 takes 15 firmware seconds
	sp := sim.New(opts)

	var mu sync.Mutex
	var writes []string
	var heatStart time.Time
	tp := &tap{onWrite: func(l string) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(l, "N1 M109") && heatStart.IsZero() {
			heatStart = time.Now()
		}
		writes = append(writes, l)
	}}
	// Line 1 is M109: until the nozzle reaches 203.5 the firmware sends
	// only temperature lines, with no busy and no ok. M155 comes after
	// it, so there are no auto-reports to muddy the test.
	p := newPrinter("P01", tapped(sp, tp), tm, withSetup("M109 S203.5"))
	t.Cleanup(p.Close)
	ch := p.Subscribe()

	waitFor(t, ch, "a temperature during the heat-up", func(s Snapshot) bool { return s.Temp.Nozzle > 100 })
	waitFor(t, ch, "idle after the heat-up", inState(StateIdle))
	mu.Lock()
	defer mu.Unlock()
	if took := time.Since(heatStart); took < 14*fast.Second {
		t.Errorf("heat-up took only %v, want about 15 firmware seconds (%v)", took, 15*fast.Second)
	}
	if n := countPrefix(writes, "N1 M109"); n != 1 {
		t.Errorf("sent N1 M109 %d times, want 1: temperature lines must hold off the ok timeout", n)
	}
	if got, want := sp.Received(), []string{"M110 N0", "M109 S203.5", "M155 S2", "M27"}; !reflect.DeepEqual(got, want) {
		t.Errorf("printer received %q, want %q", got, want)
	}
	if s := p.Status(); s.LastError != "" {
		t.Errorf("LastError = %q, want none", s.LastError)
	}
}

// rebooter is a link whose printer can be power-cycled behind the host's
// back: the host keeps the same port open while the sim starts a new
// session, resets its firmware state and says "start".
type rebooter struct {
	sp      *sim.Printer
	onWrite func(line string) // called with mu held

	mu  sync.Mutex
	c   io.ReadWriteCloser
	gen int
}

func (r *rebooter) open() (io.ReadWriteCloser, error) {
	c, err := r.sp.Open()
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.c = c
	r.mu.Unlock()
	return r, nil
}

func (r *rebooter) reboot(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.c.Close()
	c, err := r.sp.Open()
	if err != nil {
		t.Fatalf("reopen sim: %v", err)
	}
	r.c = c
	r.gen++
}

func (r *rebooter) Read(b []byte) (int, error) {
	for {
		r.mu.Lock()
		c, gen := r.c, r.gen
		r.mu.Unlock()
		n, err := c.Read(b)
		if err != nil && n == 0 {
			r.mu.Lock()
			swapped := r.gen != gen
			r.mu.Unlock()
			if swapped {
				continue // the old session closed under a reboot
			}
		}
		return n, err
	}
}

func (r *rebooter) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.onWrite != nil {
		r.onWrite(string(b))
	}
	return r.c.Write(b)
}

func (r *rebooter) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.c.Close()
}

func TestUnexpectedStartRedoesHandshake(t *testing.T) {
	sp := sim.New(fast)
	var writes []string // guarded by rb.mu
	rb := &rebooter{sp: sp, onWrite: func(l string) { writes = append(writes, l) }}
	p, ch := start(t, rb.open, testTiming)
	waitFor(t, ch, "idle", inState(StateIdle))

	rb.reboot(t)
	rb.mu.Lock()
	before := len(writes)
	rb.mu.Unlock()

	s := waitFor(t, ch, "idle after the restart", func(s Snapshot) bool {
		return s.State == StateIdle && s.LastError == errRestarted
	})
	if got, want := sp.Received(), []string{"M110 N0", "M155 S2", "M27"}; !reflect.DeepEqual(got, want) {
		t.Errorf("rebooted printer received %q, want a fresh handshake %q", got, want)
	}
	if got := sp.Status().AutoReport; got != 2*fast.Second {
		t.Errorf("auto-report after restart = %v, want %v", got, 2*fast.Second)
	}
	rb.mu.Lock()
	after := slices.Clone(writes[before:])
	rb.mu.Unlock()
	if len(after) != 3 || !strings.HasPrefix(after[0], "N0 M110 N0*") || !strings.HasPrefix(after[1], "N1 M155 S2*") || !strings.HasPrefix(after[2], "N2 M27*") {
		t.Errorf("after the restart sent %q, want exactly N0 M110 N0 then N1 M155 S2 and N2 M27, no resends", after)
	}
	waitFor(t, ch, "temperatures after the restart", func(n Snapshot) bool { return n.TempAt.After(s.Updated) })
	if got := p.Status().LastError; got != errRestarted {
		t.Errorf("LastError = %q, want %q", got, errRestarted)
	}
}

func TestErrorRetryBacksOff(t *testing.T) {
	sp := sim.New(fast)
	tm := testTiming
	tm.startTimeout = 20 * time.Millisecond
	tm.retryInterval = 50 * time.Millisecond // the real 5 s .. 60 s, divided by 100
	tm.retryMax = 600 * time.Millisecond

	var mu sync.Mutex
	hideStart := true
	var attempts []time.Time
	open := func() (io.ReadWriteCloser, error) {
		c, err := sp.Open()
		if err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		attempts = append(attempts, time.Now())
		return &tap{rwc: c, keep: func(l string) bool {
			mu.Lock()
			defer mu.Unlock()
			return !hideStart || l != "start"
		}}, nil
	}
	_, ch := start(t, open, tm)

	waitAttempts := func(n int) []time.Time {
		t.Helper()
		deadline := time.Now().Add(2 * waitTimeout)
		for {
			mu.Lock()
			a := slices.Clone(attempts)
			mu.Unlock()
			if len(a) >= n {
				return a
			}
			if time.Now().After(deadline) {
				t.Fatalf("only %d attempts, want %d", len(a), n)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	a := waitAttempts(7)
	for i, w := range []time.Duration{50, 100, 200, 400, 600, 600} {
		w *= time.Millisecond
		gap := a[i+1].Sub(a[i]) - tm.startTimeout
		if gap < w || gap > w+w/2+100*time.Millisecond {
			t.Errorf("wait before attempt %d = %v, want about %v", i+2, gap, w)
		}
	}

	// A good handshake resets the backoff.
	mu.Lock()
	hideStart = false
	mu.Unlock()
	waitFor(t, ch, "idle", inState(StateIdle))
	mu.Lock()
	hideStart = true
	n := len(attempts)
	mu.Unlock()
	sp.Disconnect()
	waitFor(t, ch, "error after the disconnect", inState(StateError))
	a = waitAttempts(n + 2)
	if gap := a[n+1].Sub(a[n]) - tm.startTimeout; gap > 300*time.Millisecond {
		t.Errorf("wait after a good handshake = %v, want it back near %v", gap, tm.retryInterval)
	}
}

func countPrefix(lines []string, prefix string) int {
	n := 0
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}
