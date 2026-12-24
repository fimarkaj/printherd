package printer

import (
	"errors"
	"io"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/sim"
)

// Announce (M117 on the LCD, M300 beeps) goes through the printer's own
// link, the way the speed buttons do: after the line in flight, before the
// next line of a job. It never opens a port, and a printer that is not
// idle never beeps.

var beep = []string{"M300 S880 P200"}

func TestAnnounceIdlePrinterShowsMessageAndBeeps(t *testing.T) {
	sp := sim.New(fast)
	p, _ := startIdle(t, sp, &recorder{}, testTiming)
	if err := p.Announce("I am 7", 3); err != nil {
		t.Fatal(err)
	}
	want := concat(handshakeCmds, []string{"M117 I am 7"}, beep, beep, beep)
	deadline := time.Now().Add(waitTimeout)
	for !slices.Equal(received(sp), want) {
		if time.Now().After(deadline) {
			t.Fatalf("printer ran %q, want %q", received(sp), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Mid-print only the message goes out, between two streamed lines; the
// file arrives whole and in order.
func TestAnnounceMidPrintSendsOnlyTheMessageAndKeepsTheStream(t *testing.T) {
	p, ch, sp, cmds := startBusyJob(t)
	if err := p.Announce("I am 7", 3); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "the job to finish", jobIn(JobFinished))
	want := concat(handshakeCmds, jobStartCmds, cmds[:50], []string{"M117 I am 7"}, cmds[50:])
	if got := received(sp); !slices.Equal(got, want) {
		t.Errorf("printer ran %q,\nwant %q", got, want)
	}
}

// A paused printer is not idle either: message only.
func TestAnnouncePausedPrinterNeverBeeps(t *testing.T) {
	p, ch, sp, _ := startBusyJob(t)
	if err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ch, "paused", inState(StatePaused))
	if err := p.Announce("I am 7", 3); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(waitTimeout)
	for !slices.Contains(received(sp), "M117 I am 7") {
		if time.Now().After(deadline) {
			t.Fatal("the message never arrived")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if slices.Contains(received(sp), beep[0]) {
		t.Error("a paused printer beeped")
	}
}

func TestAnnounceSDPrintMessageOnly(t *testing.T) {
	sp := sim.New(fast)
	sp.SetSDPrint(10, 100)
	p, ch := start(t, sp.Open, testTiming)
	waitFor(t, ch, "sd printing", inState(StateSDPrinting))
	if err := p.Announce("Name me", 2); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(waitTimeout)
	for !slices.Contains(received(sp), "M117 Name me") {
		if time.Now().After(deadline) {
			t.Fatal("the message never arrived")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if slices.Contains(received(sp), beep[0]) {
		t.Error("a printer printing from its SD card beeped")
	}
}

// With no link the answer is ErrNotConnected, and the port is not opened:
// not for Announce, and not by anything it does.
func TestAnnounceWithoutLinkDoesNotOpenThePort(t *testing.T) {
	var opens atomic.Int32
	tm := testTiming
	tm.retryInterval = time.Hour
	p, ch := start(t, func() (io.ReadWriteCloser, error) {
		opens.Add(1)
		return nil, errors.New("no such device")
	}, tm)
	waitFor(t, ch, "disconnected", inState(StateDisconnected))
	if err := p.Announce("I am 7", 3); !errors.Is(err, ErrNotConnected) {
		t.Errorf("Announce on a disconnected printer = %v, want ErrNotConnected", err)
	}
	if n := opens.Load(); n != 1 {
		t.Errorf("the port was opened %d times, want 1 (the actor's own first attempt)", n)
	}
}

// A link lost during a print leaves the printer in connection_lost: Announce
// is refused there and does not reopen anything.
func TestAnnounceAfterLinkLostDuringPrint(t *testing.T) {
	p, ch, sp, _ := startBusyJob(t)
	sp.Disconnect()
	waitFor(t, ch, "connection lost", inState(StateConnectionLost))
	if err := p.Announce("I am 7", 3); !errors.Is(err, ErrNotConnected) {
		t.Errorf("Announce after the link was lost = %v, want ErrNotConnected", err)
	}
	if p.Status().State != StateConnectionLost {
		t.Errorf("state = %s: Announce must not reconnect", p.Status().State)
	}
}

func TestAnnounceAfterClose(t *testing.T) {
	sp := sim.New(fast)
	p, _ := startIdle(t, sp, &recorder{}, testTiming)
	p.Close()
	if err := p.Announce("x", 1); !errors.Is(err, ErrClosed) {
		t.Errorf("Announce after Close = %v, want ErrClosed", err)
	}
}

func TestLCDText(t *testing.T) {
	for in, want := range map[string]string{
		"I am 7":          "I am 7",
		"  padded  ":      "padded",
		"a;b*c":           "a b c",
		"line\nbreak\x00": "linebreak",
		"naïve":           "nave",
		"0123456789012345678901234567890123456789ABC": "0123456789012345678901234567890123456789",
	} {
		if got := lcdText(in); got != want {
			t.Errorf("lcdText(%q) = %q, want %q", in, got, want)
		}
	}
}
