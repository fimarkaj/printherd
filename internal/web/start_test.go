package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/library"
	"github.com/fimarkaj/printherd/internal/printer"
	"github.com/fimarkaj/printherd/internal/sim"
)

func (f *dashFixture) form(path string, vals url.Values) (int, string) {
	f.t.Helper()
	return f.req("POST", path, strings.NewReader(vals.Encode()), "application/x-www-form-urlencoded")
}

// prepare asks the bed-clear question for file on ids and fails the test
// unless the server issues a token.
func (f *dashFixture) prepare(file string, ids ...string) prepareView {
	f.t.Helper()
	code, body := f.form("/start/prepare", url.Values{"file": {file}, "printer": ids})
	if code != http.StatusOK {
		f.t.Fatalf("prepare %s on %v = %d %s", file, ids, code, body)
	}
	var v prepareView
	if err := json.Unmarshal([]byte(body), &v); err != nil || v.Token == "" {
		f.t.Fatalf("prepare answer %q: %v", body, err)
	}
	return v
}

func (f *dashFixture) confirm(token string, extra url.Values) (int, startView) {
	f.t.Helper()
	vals := url.Values{"token": {token}}
	for k, v := range extra {
		vals[k] = v
	}
	code, body := f.form("/start", vals)
	var v startView
	if code == http.StatusOK || code == http.StatusConflict {
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			f.t.Fatalf("start answer %d %q: %v", code, body, err)
		}
	}
	return code, v
}

// shortJob is a file that finishes in a moment on the sim.
func (f *dashFixture) shortJob() string {
	f.t.Helper()
	f.writeLib("short.gcode", "M73 P0 R1\nG28\nG1 X10 Y10\nM73 P100 R0\n")
	return "short.gcode"
}

// longJob is a file that stays printing: its M109 never completes on the
// slow-heating sim.
func (f *dashFixture) longJob() string {
	f.t.Helper()
	var b strings.Builder
	b.WriteString("M73 P0 R42\nM109 S215\n")
	for i := range 50 {
		fmt.Fprintf(&b, "G1 X%d Y1\n", i)
	}
	f.writeLib("long.gcode", b.String())
	return "long.gcode"
}

// assertNoJob checks, for a moment, that name never starts a job.
func (f *dashFixture) assertNoJob(name string) {
	f.t.Helper()
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		if s := f.printers[name].Status(); s.Job.State != "" || s.State != printer.StateIdle {
			f.t.Fatalf("%s started without a confirmed start: %+v", name, s)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestStartWithoutTokenIsRejected(t *testing.T) {
	f := newDash(t)
	f.shortJob()
	for _, vals := range []url.Values{
		{},
		{"token": {""}},
		{"token": {"0123456789abcdef0123456789abcdef"}},
		// Naming the printer and file directly is not a way in.
		{"file": {"short.gcode"}, "printer": {"SIM01"}},
	} {
		code, body := f.form("/start", vals)
		if code != http.StatusForbidden {
			t.Errorf("POST /start %v = %d %s, want 403", vals, code, body)
		}
	}
	f.assertNoJob("SIM01")
}

func TestStartUsedTokenIsRejected(t *testing.T) {
	f := newDash(t)
	q := f.prepare(f.shortJob(), "SIM01")
	if q.Question != "Is the bed clear on: SIM01?" {
		t.Errorf("question = %q", q.Question)
	}
	code, v := f.confirm(q.Token, nil)
	if code != http.StatusOK || len(v.Started) != 1 || v.Started[0] != "SIM01" || len(v.Failed) != 0 {
		t.Fatalf("first start = %d %+v", code, v)
	}
	f.waitSnap("SIM01", "short job finished", func(s printer.Snapshot) bool {
		return s.State == printer.StateIdle && s.Job.State == printer.JobFinished
	})
	before := len(f.sims["SIM01"].Received())

	code, body := f.form("/start", url.Values{"token": {q.Token}})
	if code != http.StatusForbidden {
		t.Fatalf("second use of a token = %d %s, want 403", code, body)
	}
	time.Sleep(200 * time.Millisecond)
	s := f.printers["SIM01"].Status()
	if s.Job.State != printer.JobFinished || s.State != printer.StateIdle {
		t.Errorf("a used token started something: %+v", s)
	}
	if got := f.sims["SIM01"].Received(); len(got) > before+5 {
		// Status polling may add a line or two; a whole job would be more.
		t.Errorf("printer received %d more lines after a reused token", len(got)-before)
	}
}

func TestStartExpiredTokenIsRejected(t *testing.T) {
	f := newDash(t)
	q := f.prepare(f.shortJob(), "SIM01")
	f.s.mu.Lock()
	f.s.now = func() time.Time { return time.Now().Add(startTokenTTL + time.Second) }
	f.s.mu.Unlock()
	if code, _ := f.form("/start", url.Values{"token": {q.Token}}); code != http.StatusForbidden {
		t.Errorf("expired token = %d, want 403", code)
	}
	f.assertNoJob("SIM01")
}

func TestMultiStartStartsExactlyTheConfirmedPrinters(t *testing.T) {
	f := newDash(t)
	file := f.longJob()
	q := f.prepare(file, f.unnamed, "SIM01", "SIM01")
	want := "Is the bed clear on: SIM01, " + f.unnamed + "?"
	if q.Question != want || len(q.Printers) != 2 {
		t.Errorf("question = %q, printers %v; want %q", q.Question, q.Printers, want)
	}
	// A printer slipped into the confirmation is ignored: the token alone
	// decides.
	code, v := f.confirm(q.Token, url.Values{"printer": {"SIM02"}, "file": {"other.gcode"}})
	if code != http.StatusOK || len(v.Started) != 2 || len(v.Failed) != 0 {
		t.Fatalf("multi-start = %d %+v", code, v)
	}
	for _, name := range []string{"SIM01", f.unnamed} {
		s := f.waitState(name, printer.StatePrinting)
		if s.Job.File != file {
			t.Errorf("%s printing %q", name, s.Job.File)
		}
	}
	f.assertNoJob("SIM02")
}

func TestMultiStartReportsAPrinterThatBecameBusy(t *testing.T) {
	f := newDash(t)
	file := f.longJob()
	q := f.prepare(file, "SIM01", "SIM02")
	// SIM02 gets busy between the question and the answer.
	if err := f.printers["SIM02"].StartJob(filepath.Join(f.lib.Dir(), file)); err != nil {
		t.Fatal(err)
	}
	code, v := f.confirm(q.Token, nil)
	if code != http.StatusOK || len(v.Started) != 1 || v.Started[0] != "SIM01" || len(v.Failed) != 1 || v.Failed[0].Printer != "SIM02" {
		t.Errorf("start = %d %+v", code, v)
	}
}

func TestPrepareRejects(t *testing.T) {
	f := newDash(t)
	f.shortJob()
	f.startLongJob("SIM02")
	for _, c := range []struct {
		name string
		vals url.Values
		want int
	}{
		{"no printer", url.Values{"file": {"short.gcode"}}, http.StatusBadRequest},
		{"no file", url.Values{"printer": {"SIM01"}}, http.StatusBadRequest},
		{"unknown printer", url.Values{"file": {"short.gcode"}, "printer": {"SIM01", "P99"}}, http.StatusNotFound},
		{"missing file", url.Values{"file": {"nope.gcode"}, "printer": {"SIM01"}}, http.StatusNotFound},
		{"traversal", url.Values{"file": {"../config.json"}, "printer": {"SIM01"}}, http.StatusBadRequest},
		{"busy printer", url.Values{"file": {"short.gcode"}, "printer": {"SIM01", "SIM02"}}, http.StatusConflict},
	} {
		code, body := f.form("/start/prepare", c.vals)
		if code != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, code, body, c.want)
		}
		if c.name == "busy printer" && !strings.Contains(body, "SIM02 (printing)") {
			t.Errorf("busy message %q does not name SIM02", body)
		}
	}
	f.assertNoJob("SIM01")
}

func TestPrepareLibraryOffline(t *testing.T) {
	f := newDash(t, func(root string, d *Deps) {
		d.Library = offlineShare(root)
	})
	code, body := f.form("/start/prepare", url.Values{"file": {"a.gcode"}, "printer": {"SIM01"}})
	if code != http.StatusConflict || !strings.HasPrefix(body, "Library offline") {
		t.Errorf("prepare with the library offline = %d %q, want 409", code, body)
	}
}

// The share drops while the bed-clear dialog is open: the file was already
// copied at prepare, so the answer still starts the print from that copy.
func TestConfirmWhileLibraryWentOffline(t *testing.T) {
	f := newDash(t)
	file := f.shortJob()
	v := f.prepare(file, "SIM01")
	breakLibrary(t, f.lib)
	if code, body := f.form("/start", url.Values{"token": {v.Token}}); code != http.StatusOK {
		t.Fatalf("confirm with the library offline = %d %q, want 200 from the staged copy", code, body)
	}
	f.waitSnap("SIM01", "the staged job to finish", func(s printer.Snapshot) bool {
		return s.Job.State == printer.JobFinished && s.Job.File == file
	})
}

func TestStartReadyFileUsesTheSameFlow(t *testing.T) {
	f := newDash(t)
	f.writeLib("benchy.gcode", "G28\nG1 X5\n")
	f.lib.SetReady("SIM02", "benchy.gcode")
	if v := f.s.card("SIM02", f.printers["SIM02"].Status()); v.Ready != "benchy.gcode" || !v.CanStart {
		t.Fatalf("ready card = %+v", v)
	}
	q := f.prepare("benchy.gcode", "SIM02")
	if q.Question != "Is the bed clear on: SIM02?" {
		t.Errorf("question = %q", q.Question)
	}
	if _, ok := f.lib.Ready("SIM02"); !ok {
		t.Error("asking the question must not clear the ready file")
	}
	if code, v := f.confirm(q.Token, nil); code != http.StatusOK || len(v.Started) != 1 {
		t.Fatalf("start = %d %+v", code, v)
	}
	if _, ok := f.lib.Ready("SIM02"); ok {
		t.Error("ready file still set after it started")
	}
}

func TestStartRoutesNeedLoginAndSameOrigin(t *testing.T) {
	f := newDash(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, path := range []string{"/start/prepare", "/start"} {
		resp, err := client.Post(f.srv.URL+path, "application/x-www-form-urlencoded", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther {
			t.Errorf("POST %s without login = %d", path, resp.StatusCode)
		}
	}
	q := f.prepare(f.shortJob(), "SIM01")
	req, _ := http.NewRequest("POST", f.srv.URL+"/start", strings.NewReader(url.Values{"token": {q.Token}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Test-Auth", "ok")
	req.Header.Set("Origin", "http://evil.example")
	if code, _ := do(t, req); code != http.StatusForbidden {
		t.Errorf("cross-site start = %d, want 403", code)
	}
	f.assertNoJob("SIM01")
}

func TestStartTokensAreBounded(t *testing.T) {
	f := newDash(t)
	f.shortJob()
	first := f.prepare("short.gcode", "SIM01")
	for range maxStartTokens {
		f.prepare("short.gcode", "SIM01")
	}
	f.s.mu.Lock()
	n := len(f.s.tokens)
	f.s.mu.Unlock()
	if n > maxStartTokens {
		t.Errorf("%d tokens outstanding, want at most %d", n, maxStartTokens)
	}
	if code, _ := f.form("/start", url.Values{"token": {first.Token}}); code != http.StatusForbidden {
		t.Errorf("oldest token still works after %d newer ones: %d", maxStartTokens, code)
	}
}

func TestAddPrinterWhileRunning(t *testing.T) {
	root := t.TempDir()
	lib := library.New(filepath.Join(root, "gcode"))
	srv := New(Deps{Library: lib, Auth: fakeAuth{}})
	f := &dashFixture{t: t, lib: lib, s: srv.s, printers: map[string]*printer.Printer{}, sims: map[string]*sim.Printer{}}
	f.srv = newTestServer(t, srv)
	st := f.openEvents()
	st.waitLibrary("initial", func(libraryView) bool { return true })

	sp := sim.New(simOpts)
	p := printer.New("P07", sp.Open)
	t.Cleanup(p.Close)
	f.printers["P07"], f.sims["P07"] = p, sp
	srv.AddPrinter("P07", p)
	srv.AddPrinter("P07", p) // twice is harmless
	st.waitCard("P07", "card for the new printer", cardState(printer.StateIdle))
	if !srv.HasPrinter("P07") || srv.HasPrinter("P08") {
		t.Error("HasPrinter does not match the printers shown")
	}
	if code, body := f.req("GET", "/", nil, ""); code != 200 || !strings.Contains(body, `id="card-P07"`) {
		t.Errorf("dashboard after AddPrinter = %d, card missing", code)
	}
}

func TestHasPrinterFollowsRename(t *testing.T) {
	f := newDash(t)
	srv := &Server{s: f.s}
	if !srv.HasPrinter(f.unnamed) || srv.HasPrinter("P03") {
		t.Fatal("HasPrinter before rename")
	}
	if code, body := f.rename(f.unnamed, "P03"); code != http.StatusNoContent {
		t.Fatalf("rename = %d %s", code, body)
	}
	// The new name works, and so does the old one.
	if !srv.HasPrinter("P03") || !srv.HasPrinter(f.unnamed) {
		t.Error("HasPrinter does not follow the rename")
	}
	if cur, ok := srv.Resolve(f.unnamed); !ok || cur != "P03" {
		t.Errorf("Resolve(old name) = %q, %v; want P03", cur, ok)
	}
}

// "Yes, the bed is clear" says nothing any more once another print ran.
func TestStartAfterAnotherPrintIsRefused(t *testing.T) {
	f := newDash(t)
	old := f.prepare(f.shortJob(), "SIM01")
	f.startConfirmed("short.gcode", "SIM01")
	f.waitSnap("SIM01", "the other print finished", func(s printer.Snapshot) bool {
		return s.State == printer.StateIdle && s.Job.State == printer.JobFinished
	})
	starts := f.printers["SIM01"].Status().Starts
	code, v := f.confirm(old.Token, nil)
	if code != http.StatusConflict || len(v.Started) != 0 || len(v.Failed) != 1 || !strings.Contains(v.Failed[0].Error, "Look at the bed") {
		t.Errorf("old answer = %d %+v, want 409 and a word about the bed", code, v)
	}
	if n := f.printers["SIM01"].Status().Starts; n != starts {
		t.Errorf("%d prints started, want %d", n, starts)
	}
}

// Two names that differ only in a space are two files.
func TestStartKeepsSpacesInTheName(t *testing.T) {
	f := newDash(t)
	f.writeLib("a.gcode", slicedFile)
	if code, body := f.form("/start/prepare", url.Values{"file": {" a.gcode"}, "printer": {"SIM01"}}); code != http.StatusNotFound {
		t.Errorf("a name with a space in front = %d %s, want 404", code, body)
	}
}

func TestStartRefusesALongLine(t *testing.T) {
	f := newDash(t)
	f.writeLib("bad.gcode", "G1 X1\n"+strings.Repeat("A", 1<<20)+"\n"+slicedFile)
	code, body := f.form("/start/prepare", url.Values{"file": {"bad.gcode"}, "printer": {"SIM01"}})
	if code != http.StatusConflict || !strings.Contains(body, "far too long") {
		t.Errorf("prepare = %d %q, want 409 and the reason", code, body)
	}
	f.writeLib("ok.gcode", "G1 X1 ;"+strings.Repeat("A", 1<<20)+"\n"+slicedFile)
	if code, body := f.form("/start/prepare", url.Values{"file": {"ok.gcode"}, "printer": {"SIM01"}}); code != http.StatusOK {
		t.Errorf("a long comment = %d %q, want 200", code, body)
	}
}
