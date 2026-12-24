package printer

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/sim"
)

// An error the printer got over stays visible after its job, and goes away
// when the next job starts.
func TestLastErrorClearedByTheNextJob(t *testing.T) {
	src := moves(60)
	sp := sim.New(fast)
	rec := &recorder{}
	garbled := false
	rec.hook = func(cmd string) {
		if cmd == commands(src)[30] && !garbled {
			garbled = true
			sp.CorruptNext(1)
		}
	}
	p, ch := startIdle(t, sp, rec, testTiming)
	if err := p.StartJob(writeGcode(t, src)); err != nil {
		t.Fatal(err)
	}
	s := waitFor(t, ch, "the first job to finish", jobIn(JobFinished))
	if !strings.Contains(s.LastError, "checksum") {
		t.Fatalf("LastError %q after the first job, want the checksum error", s.LastError)
	}
	if err := p.StartJob(writeGcode(t, moves(5))); err != nil {
		t.Fatal(err)
	}
	if s := p.Status(); s.LastError != "" {
		t.Errorf("LastError %q once the next job has started, want none", s.LastError)
	}
	waitFor(t, ch, "the second job to finish", jobIn(JobFinished))
	if s := p.Status(); s.LastError != "" {
		t.Errorf("LastError %q after a clean job, want none", s.LastError)
	}
}

// A port that does not open for a known reason says so in the words of the
// open function, until it opens.
func TestPortErrorShownAsItIs(t *testing.T) {
	sp := sim.New(fast)
	blocked := make(chan struct{})
	open := func() (io.ReadWriteCloser, error) {
		select {
		case <-blocked:
			return sp.Open()
		default:
			return nil, &PortError{Msg: "The port is in use.", Err: errors.New("EBUSY")}
		}
	}
	_, ch := start(t, open, testTiming)
	s := waitFor(t, ch, "the port error", func(s Snapshot) bool { return s.State == StateDisconnected && s.LastError != "" })
	if s.LastError != "The port is in use." || s.Cause != CausePort {
		t.Errorf("LastError %q, cause %q", s.LastError, s.Cause)
	}
	close(blocked)
	s = waitFor(t, ch, "idle", inState(StateIdle))
	if s.LastError != "" || s.Cause != "" {
		t.Errorf("once connected: LastError %q, cause %q; want none", s.LastError, s.Cause)
	}
}
