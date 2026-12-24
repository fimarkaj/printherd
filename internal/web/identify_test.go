package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/printer"
	"github.com/fimarkaj/printherd/internal/sim"
)

// Identify and the naming wizard, against the simulated printer: the
// commands that reach the firmware, in order, and when they stop.

const beepCmd = "M300 S880 P200"

// rig is one simulated printer behind a dashboard with no login.
type rig struct {
	t   *testing.T
	s   *server
	srv *httptest.Server
	sp  *sim.Printer
	p   *printer.Printer
	// hit is closed when the printer has been sent the trigger line
	// given to newRig.
	hit chan struct{}
}

// hookConn lets a test see every line sent to the printer.
type hookConn struct {
	io.ReadWriteCloser
	hook func(line string)
}

func (c hookConn) Write(b []byte) (int, error) {
	n, err := c.ReadWriteCloser.Write(b)
	c.hook(string(b))
	return n, err
}

// newRig starts printer "SIM01" and the dashboard. When the printer is
// sent a line containing trigger, the printer goes busy for busyFor, which
// holds a job mid-print for that long. The wizard's timing is shortened:
// a call beeps every 20 ms and its lease lasts 150 ms.
func newRig(t *testing.T, trigger string, busyFor time.Duration) *rig {
	t.Helper()
	r := &rig{t: t, sp: sim.New(simOpts), hit: make(chan struct{})}
	var once sync.Once
	open := func() (io.ReadWriteCloser, error) {
		c, err := r.sp.Open()
		if err != nil {
			return nil, err
		}
		return hookConn{c, func(line string) {
			if trigger != "" && strings.Contains(line, trigger) {
				once.Do(func() {
					r.sp.Busy(busyFor, "")
					close(r.hit)
				})
			}
		}}, nil
	}
	r.p = printer.New("SIM01", open)
	t.Cleanup(r.p.Close)
	s, h := newServer(Deps{Printers: map[string]*printer.Printer{"SIM01": r.p}})
	s.beepEvery, s.leaseFor = 20*time.Millisecond, 150*time.Millisecond
	r.s = s
	r.srv = httptest.NewServer(h)
	t.Cleanup(r.srv.Close)
	r.waitState(printer.StateIdle)
	return r
}

func (r *rig) waitState(st printer.State) {
	r.t.Helper()
	waitUntil(r.t, string(st), func() bool { return r.p.Status().State == st })
}

func (r *rig) post(path string) (int, string) {
	r.t.Helper()
	resp, err := http.Post(r.srv.URL+path, "application/x-www-form-urlencoded", nil)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (r *rig) rename(name string) (int, string) {
	r.t.Helper()
	resp, err := http.PostForm(r.srv.URL+"/printers/SIM01/rename", url.Values{"name": {name}})
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// ran is what the printer was sent after its handshake.
func (r *rig) ran() []string {
	var out []string
	for _, c := range r.sp.Received() {
		switch c {
		case "M110 N0", "M155 S2", "M27", "M105":
			continue
		}
		out = append(out, c)
	}
	return out
}

func (r *rig) count(cmd string) int {
	n := 0
	for _, c := range r.ran() {
		if c == cmd {
			n++
		}
	}
	return n
}

func (r *rig) calling() bool { return r.s.nameMeCalling("SIM01") }

// startJob streams n moves, "G1 X0 Y1" and on.
func (r *rig) startJob(n int) []string {
	r.t.Helper()
	var lines []string
	for i := range n {
		lines = append(lines, fmt.Sprintf("G1 X%d Y1", i))
	}
	path := filepath.Join(r.t.TempDir(), "moves.gcode")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		r.t.Fatal(err)
	}
	if err := r.p.StartJob(path); err != nil {
		r.t.Fatal(err)
	}
	return lines
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(dashWait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// keepCalling refreshes the wizard's call every 40 ms until stopped, like
// the page does.
func (r *rig) keepCalling() (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		fresh := "1"
		for {
			// The name is the one the page was loaded with.
			http.PostForm(r.srv.URL+"/printers/SIM01/name-me", url.Values{"name": {"SIM01"}, "fresh": {fresh}})
			fresh = ""
			select {
			case <-done:
				return
			case <-time.After(40 * time.Millisecond):
			}
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { close(done); wg.Wait() }) }
}

// stays checks that cond holds for the whole of d.
func stays(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if !cond() {
			t.Fatalf("%s did not hold", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ---- Identify --------------------------------------------------------------

func TestIdentifyIdlePrinterShowsNameAndBeepsThreeTimes(t *testing.T) {
	r := newRig(t, "", 0)
	if code, body := r.post("/printers/SIM01/identify"); code != http.StatusNoContent {
		t.Fatalf("identify = %d %s", code, body)
	}
	want := []string{"M117 I am SIM01", beepCmd, beepCmd, beepCmd}
	waitUntil(t, "the message and three beeps", func() bool { return slices.Equal(r.ran(), want) })
	stays(t, "exactly those commands", 100*time.Millisecond, func() bool { return slices.Equal(r.ran(), want) })
}

func TestIdentifyUsesTheCurrentName(t *testing.T) {
	r := newRig(t, "", 0)
	if code, body := r.rename("7"); code != http.StatusNoContent {
		t.Fatalf("rename = %d %s", code, body)
	}
	r.post("/printers/SIM01/identify")
	waitUntil(t, "M117 I am 7", func() bool { return slices.Contains(r.ran(), "M117 I am 7") })
}

// Mid-print: only the message, between two streamed lines; the file
// arrives whole and in order, and nothing beeps.
func TestIdentifyMidPrintSendsOnlyTheMessageAndKeepsTheStream(t *testing.T) {
	r := newRig(t, "G1 X49 Y1*", 400*time.Millisecond)
	lines := r.startJob(200)
	select {
	case <-r.hit:
	case <-time.After(dashWait):
		t.Fatal("the job never reached line 49")
	}
	if code, body := r.post("/printers/SIM01/identify"); code != http.StatusNoContent {
		t.Fatalf("identify mid-print = %d %s", code, body)
	}
	waitUntil(t, "the job to finish", func() bool { return r.p.Status().Job.State == printer.JobFinished })
	// The message went in after the line that was in flight, before the
	// next one; all the file's lines are there, once each and in order.
	got := r.ran()
	at := slices.Index(got, "M117 I am SIM01")
	if at < 0 || slices.Contains(got[at+1:], "M117 I am SIM01") {
		t.Fatalf("want the message exactly once, ran %d commands", len(got))
	}
	if i := slices.Index(got, "G1 X49 Y1"); at < i {
		t.Errorf("the message went in at %d, before line 49 at %d", at, i)
	}
	rest := slices.Delete(slices.Clone(got), at, at+1)
	if want := slices.Concat([]string{"M220 S100"}, lines); !slices.Equal(rest, want) {
		t.Errorf("the stream is not the file in order: ran %d commands, want %d", len(rest), len(want))
	}
	if slices.Contains(got, beepCmd) {
		t.Error("a printing printer beeped")
	}
}

func TestIdentifyRefusals(t *testing.T) {
	off := printer.New("OFF", func() (io.ReadWriteCloser, error) { return nil, errors.New("no such device") })
	t.Cleanup(off.Close)
	s, h := newServer(Deps{Printers: map[string]*printer.Printer{"OFF": off}})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	waitUntil(t, "the printer to be disconnected", func() bool { return off.Status().State == printer.StateDisconnected })

	resp, err := http.Post(srv.URL+"/printers/OFF/identify", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(b), "not connected") {
		t.Errorf("identify on a disconnected printer = %d %q, want 409 not connected", resp.StatusCode, b)
	}
	// The wizard's call is refused the same way and starts nothing.
	resp, _ = http.Post(srv.URL+"/printers/OFF/name-me", "", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || s.nameMeCalling("OFF") {
		t.Errorf("name-me on a disconnected printer = %d (calling %v), want 409 and no call", resp.StatusCode, s.nameMeCalling("OFF"))
	}
	resp, _ = http.Post(srv.URL+"/printers/NOPE/identify", "", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("identify on an unknown printer = %d, want 404", resp.StatusCode)
	}
	resp, _ = http.Get(srv.URL + "/printers/OFF/identify")
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET identify = %d, want 405", resp.StatusCode)
	}
	// The server is fine afterwards, and the card says the printer is off.
	resp, err = http.Get(srv.URL + "/")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("dashboard after the refusals: %v %v", resp, err)
	}
	resp.Body.Close()
	if v := s.card("OFF", off.Status()); v.CanIdentify {
		t.Error("a disconnected printer's card offers Identify")
	}
}

func TestIdentifyNeedsLoginAndSameOrigin(t *testing.T) {
	f := newDash(t)
	f.waitState("SIM01", printer.StateIdle)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, path := range []string{"/printers/SIM01/identify", "/printers/SIM01/name-me", "/name-me/stop"} {
		resp, err := client.Post(f.srv.URL+path, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther {
			t.Errorf("%s without login = %d, want 303 to /login", path, resp.StatusCode)
		}
		req, _ := http.NewRequest("POST", f.srv.URL+path, nil)
		req.Header.Set("X-Test-Auth", "ok")
		req.Header.Set("Origin", "http://evil.example")
		if code, _ := do(t, req); code != http.StatusForbidden {
			t.Errorf("cross-site %s = %d, want 403", path, code)
		}
	}
	if got := f.simCommands("SIM01"); len(got) != 0 {
		t.Errorf("refused requests reached the printer: %q", got)
	}
	// The wizard page itself is behind the login.
	resp, err := client.Get(f.srv.URL + "/settings/name-printers")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("wizard page without login = %d, want 303", resp.StatusCode)
	}
	if code, body := f.req("GET", "/settings/name-printers", nil, ""); code != 200 || !strings.Contains(body, "Name the printers") || !strings.Contains(body, `"SIM01"`) {
		t.Errorf("wizard page = %d, missing its title or the printers: %.200s", code, body)
	}
}

// ---- the naming wizard -----------------------------------------------------

// An idle printer shows "Name me" and keeps beeping for as long as the
// page keeps asking.
func TestWizardBeepsAnIdlePrinterWhilePageKeepsAsking(t *testing.T) {
	r := newRig(t, "", 0)
	stop := r.keepCalling()
	defer stop()
	waitUntil(t, "the first message", func() bool { return len(r.ran()) > 0 && r.ran()[0] == "M117 Name me" })
	waitUntil(t, "five beeps", func() bool { return r.count(beepCmd) >= 5 })
	// Well past one lease: still beeping, because the page keeps asking.
	n := r.count(beepCmd)
	time.Sleep(300 * time.Millisecond)
	if r.count(beepCmd) <= n+3 {
		t.Errorf("beeps went from %d to %d in 300 ms, want a steady stream", n, r.count(beepCmd))
	}
	if !r.calling() {
		t.Error("the call ended while the page was still asking")
	}
}

func TestWizardBeepingStopsWhenPrinterIsRenamed(t *testing.T) {
	r := newRig(t, "", 0)
	stop := r.keepCalling()
	defer stop()
	waitUntil(t, "beeping", func() bool { return r.count(beepCmd) >= 3 })
	if code, body := r.rename("4"); code != http.StatusNoContent {
		t.Fatalf("rename = %d %s", code, body)
	}
	if r.calling() {
		t.Error("the call is still on after the rename")
	}
	// A beep already on its way may still land; after that, no more, even
	// though the page keeps asking for a moment (it stops asking when it
	// moves to the next printer).
	time.Sleep(60 * time.Millisecond)
	stop()
	n := r.count(beepCmd)
	stays(t, "the beep count", 250*time.Millisecond, func() bool { return r.count(beepCmd) == n })
}

func TestWizardBeepingStopsWhenPageLeaves(t *testing.T) {
	r := newRig(t, "", 0)
	stop := r.keepCalling()
	waitUntil(t, "beeping", func() bool { return r.count(beepCmd) >= 3 })
	stop() // the page goes away without a word: the lease runs out
	waitUntil(t, "the lease to run out", func() bool { return !r.calling() })
	time.Sleep(60 * time.Millisecond)
	n := r.count(beepCmd)
	stays(t, "the beep count after the lease ended", 250*time.Millisecond, func() bool { return r.count(beepCmd) == n })

	// A page that does say goodbye (pagehide's beacon) stops it at once.
	stop = r.keepCalling()
	waitUntil(t, "beeping again", func() bool { return r.calling() })
	stop()
	if code, _ := r.post("/name-me/stop"); code != http.StatusNoContent {
		t.Fatalf("stop = %d", code)
	}
	if r.calling() {
		t.Error("the call is still on after /name-me/stop")
	}
	time.Sleep(60 * time.Millisecond)
	n = r.count(beepCmd)
	stays(t, "the beep count after stop", 250*time.Millisecond, func() bool { return r.count(beepCmd) == n })
}

// Starting a job on a printer that was beeping ends the call for good: it
// does not start beeping again when the job ends.
func TestWizardBeepingStopsWhenAJobStarts(t *testing.T) {
	r := newRig(t, "G1 X9 Y1*", 400*time.Millisecond)
	stop := r.keepCalling()
	defer stop()
	waitUntil(t, "beeping", func() bool { return r.count(beepCmd) >= 3 })
	lines := r.startJob(30)
	waitUntil(t, "the call to end", func() bool { return !r.calling() })
	waitUntil(t, "the job to finish", func() bool { return r.p.Status().Job.State == printer.JobFinished })
	// Idle again, and the page is still asking, yet nothing beeps.
	time.Sleep(60 * time.Millisecond)
	n := r.count(beepCmd)
	stays(t, "the beep count after the job", 300*time.Millisecond, func() bool { return r.count(beepCmd) == n })
	// And the file went through whole and in order, with only wizard
	// commands around it.
	var file []string
	for _, c := range r.ran() {
		if strings.HasPrefix(c, "G1 ") {
			file = append(file, c)
		}
	}
	if !slices.Equal(file, lines) {
		t.Errorf("the file arrived as %q, want %q", file, lines)
	}
}

// A printing printer gets the message and no beep, and the call waits for
// it to become idle.
func TestWizardOnAPrintingPrinterIsMessageOnly(t *testing.T) {
	r := newRig(t, "G1 X9 Y1*", 500*time.Millisecond)
	lines := r.startJob(30)
	<-r.hit
	if code, body := r.post("/printers/SIM01/name-me"); code != http.StatusNoContent {
		t.Fatalf("name-me on a printing printer = %d %s", code, body)
	}
	stop := r.keepCalling()
	defer stop()
	waitUntil(t, "the job to finish", func() bool { return r.p.Status().Job.State == printer.JobFinished })
	if r.count("M117 Name me") < 1 {
		t.Error("the printing printer did not get the message")
	}
	// Until the job ended it never beeped: every beep is after the last
	// file line.
	ran := r.ran()
	last := slices.Index(ran, lines[len(lines)-1])
	for i, c := range ran {
		if c == beepCmd && i < last {
			t.Fatalf("a printing printer beeped at command %d of %d", i, len(ran))
		}
	}
	// Idle now and still being called: it beeps, as an idle printer does.
	waitUntil(t, "beeping once idle", func() bool { return r.count(beepCmd) >= 2 })
}
