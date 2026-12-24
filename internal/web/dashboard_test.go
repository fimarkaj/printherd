package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/config"
	"github.com/fimarkaj/printherd/internal/library"
	"github.com/fimarkaj/printherd/internal/marlin"
	"github.com/fimarkaj/printherd/internal/printer"
	"github.com/fimarkaj/printherd/internal/sim"
)

const dashWait = 5 * time.Second

// simOpts runs the fake firmware's clock 20x fast, and heats so slowly that
// an M109 never completes: a job starting with one stays "printing" until
// the test is done with it.
var simOpts = sim.Options{Second: 50 * time.Millisecond, HeatRate: 0.0001}

// fakeAuth lets a request in when it carries the X-Test-Auth header, and
// otherwise redirects to /login the way the real one does.
type fakeAuth struct{}

func (fakeAuth) Require(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Auth") != "ok" {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func (fakeAuth) Routes() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "auth page %s", r.URL.Path)
	})
}

type dashFixture struct {
	t        *testing.T
	srv      *httptest.Server
	s        *server
	lib      *library.Library
	staging  string // the library's staging dir
	cfg      *config.Config
	sims     map[string]*sim.Printer
	printers map[string]*printer.Printer
	unnamed  string // id of the printer named unnamed-*
	done     chan struct{}
	// eventsDone counts /events handlers that have returned.
	eventsDone atomic.Int32
	mu         sync.Mutex
	renamed    []string
}

// newDash starts SIM01, SIM02 and one unnamed printer, a library, its
// staging dir and a config in separate temp dirs, and the dashboard behind
// fakeAuth. Staged copies are kept an hour, as in production. Guests and
// direct starts from PrusaSlicer are allowed, as on an upgraded install; the
// tests in allow_test.go switch them off.
func newDash(t *testing.T, opt ...func(root string, d *Deps)) *dashFixture {
	t.Helper()
	root := t.TempDir()
	libDir, settingsDir, staging := filepath.Join(root, "share"), filepath.Join(root, "settings"), filepath.Join(root, "staging")
	for _, d := range []string{libDir, settingsDir, staging} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	lib := library.New(libDir, library.Staging(staging, time.Hour))
	cfg, err := config.Load(settingsDir)
	if err != nil {
		t.Fatal(err)
	}
	allow(t, cfg, true, true)
	unnamed, _, err := cfg.PrinterName("CZPX1234")
	if err != nil {
		t.Fatal(err)
	}
	f := &dashFixture{
		t: t, lib: lib, cfg: cfg, unnamed: unnamed, staging: staging,
		sims:     map[string]*sim.Printer{},
		printers: map[string]*printer.Printer{},
		done:     make(chan struct{}),
	}
	for _, name := range []string{"SIM01", "SIM02", unnamed} {
		sp := sim.New(simOpts)
		p := printer.New(name, sp.Open)
		t.Cleanup(p.Close)
		f.sims[name], f.printers[name] = sp, p
	}
	// The API starts uploads through the server built below.
	var built *server
	deps := Deps{
		Printers: f.printers,
		Library:  lib,
		Config:   cfg,
		API: NewAPI(lib, func() string { return testKey }, func(n string) bool { return f.printers[n] != nil },
			WithStart(func(name, file string) error { return (&Server{s: built}).StartUpload(name, file) }),
			WithResolver(func(name string) (string, bool) { return (&Server{s: built}).Resolve(name) })),
		Auth: fakeAuth{},
		Done: f.done,
		OnRename: func(id, old, new string) {
			f.mu.Lock()
			f.renamed = append(f.renamed, id+":"+old+":"+new)
			f.mu.Unlock()
		},
	}
	for _, o := range opt {
		o(root, &deps)
	}
	f.lib = deps.Library
	s, h := newServer(deps)
	built = s
	s.refresh = 100 * time.Millisecond
	f.s = s
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/events" {
			defer f.eventsDone.Add(1)
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(f.srv.Close)
	for name := range f.printers {
		f.waitState(name, printer.StateIdle)
	}
	return f
}

// allow sets the two settings about who may print and how.
func allow(t *testing.T, cfg *config.Config, direct, guests bool) {
	t.Helper()
	if err := cfg.Update(func(c *config.Config) {
		c.SetAllow(config.KeyDirectStart, direct)
		c.SetAllow(config.KeyGuests, guests)
	}); err != nil {
		t.Fatal(err)
	}
}

// waitSnap waits until the printer's snapshot satisfies cond.
func (f *dashFixture) waitSnap(name, what string, cond func(printer.Snapshot) bool) printer.Snapshot {
	f.t.Helper()
	p := f.printers[name]
	ch := p.Subscribe()
	defer p.Unsubscribe(ch)
	deadline := time.After(dashWait)
	var last printer.Snapshot
	for {
		select {
		case s := <-ch:
			if cond(s) {
				return s
			}
			last = s
		case <-deadline:
			f.t.Fatalf("%s: timed out waiting for %s; last %+v", name, what, last)
		}
	}
}

func (f *dashFixture) waitState(name string, st printer.State) printer.Snapshot {
	f.t.Helper()
	return f.waitSnap(name, string(st), func(s printer.Snapshot) bool { return s.State == st })
}

func (f *dashFixture) req(method, path string, body io.Reader, contentType string) (int, string) {
	f.t.Helper()
	req, err := http.NewRequest(method, f.srv.URL+path, body)
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("X-Test-Auth", "ok")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return do(f.t, req)
}

func (f *dashFixture) post(path string) (int, string) {
	f.t.Helper()
	return f.req("POST", path, nil, "")
}

// writeLib puts a file straight into the library.
func (f *dashFixture) writeLib(name, content string) string {
	f.t.Helper()
	if err := f.lib.Available(); err != nil {
		f.t.Fatal(err)
	}
	path := filepath.Join(f.lib.Dir(), filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return path
}

// startLongJob starts a job on name that stays printing: its first line is
// an M109 the slow sim never finishes.
func (f *dashFixture) startLongJob(name string) {
	f.t.Helper()
	var b strings.Builder
	b.WriteString("M73 P0 R42\nM109 S215\n")
	for i := range 50 {
		fmt.Fprintf(&b, "G1 X%d Y1\n", i)
	}
	path := f.writeLib("long.gcode", b.String())
	if err := f.printers[name].StartJob(path); err != nil {
		f.t.Fatal(err)
	}
	f.waitState(name, printer.StatePrinting)
}

// ---- SSE -----------------------------------------------------------------

type sseEvent struct{ name, data string }

type sseStream struct {
	t      *testing.T
	events chan sseEvent
	cancel context.CancelFunc
}

func (f *dashFixture) openEvents() *sseStream {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", f.srv.URL+"/events", nil)
	req.Header.Set("X-Test-Auth", "ok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		f.t.Fatal(err)
	}
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		cancel()
		f.t.Fatalf("events: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	st := &sseStream{t: f.t, events: make(chan sseEvent, 1024), cancel: cancel}
	go func() {
		defer resp.Body.Close()
		defer close(st.events)
		sc := bufio.NewScanner(resp.Body)
		var ev sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if ev.name != "" {
					st.events <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	f.t.Cleanup(cancel)
	return st
}

// waitCard reads events until a printer card for id satisfies cond.
func (st *sseStream) waitCard(id, what string, cond func(cardView) bool) cardView {
	st.t.Helper()
	deadline := time.After(dashWait)
	var last cardView
	for {
		select {
		case ev, ok := <-st.events:
			if !ok {
				st.t.Fatalf("stream ended waiting for %s", what)
			}
			if ev.name != "printer" {
				continue
			}
			var v cardView
			if err := json.Unmarshal([]byte(ev.data), &v); err != nil {
				st.t.Fatalf("bad printer event %q: %v", ev.data, err)
			}
			if v.ID != id {
				continue
			}
			if cond(v) {
				return v
			}
			last = v
		case <-deadline:
			st.t.Fatalf("timed out waiting for %s; last card %+v", what, last)
		}
	}
}

func (st *sseStream) waitLibrary(what string, cond func(libraryView) bool) libraryView {
	st.t.Helper()
	deadline := time.After(dashWait)
	for {
		select {
		case ev, ok := <-st.events:
			if !ok {
				st.t.Fatalf("stream ended waiting for %s", what)
			}
			if ev.name != "library" {
				continue
			}
			var v libraryView
			if err := json.Unmarshal([]byte(ev.data), &v); err != nil {
				st.t.Fatalf("bad library event %q: %v", ev.data, err)
			}
			if cond(v) {
				return v
			}
		case <-deadline:
			st.t.Fatalf("timed out waiting for library %s", what)
		}
	}
}

func cardState(st printer.State) func(cardView) bool {
	return func(v cardView) bool { return v.State == string(st) }
}

func TestSSEDeliversStateChanges(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()

	// Everything is sent on connect.
	st.waitCard("SIM01", "idle card", cardState(printer.StateIdle))
	st.waitLibrary("initial", func(libraryView) bool { return true })

	f.startLongJob("SIM01")
	v := st.waitCard("SIM01", "printing card", cardState(printer.StatePrinting))
	if v.File != "long.gcode" || !v.CanPause || !v.CanCancel || v.CanResume {
		t.Errorf("printing card = %+v", v)
	}
	st.waitCard("SIM01", "time left from M73", func(v cardView) bool { return v.TimeLeft == "42 min" })

	// Pulling the cable mid-print: connection lost, job interrupted.
	f.sims["SIM01"].Disconnect()
	v = st.waitCard("SIM01", "connection lost", cardState(printer.StateConnectionLost))
	if v.StateLabel != "Connection lost" || v.JobLabel != "Print interrupted" || !v.CanClear || v.LastError == "" {
		t.Errorf("connection lost card = %+v", v)
	}
}

func TestSSETemperatures(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	v := st.waitCard("SIM02", "temperatures", func(v cardView) bool { return v.Nozzle != dash })
	if !strings.HasSuffix(v.Nozzle, "°C") || !strings.Contains(v.Bed, "/") {
		t.Errorf("temperatures = %q, %q", v.Nozzle, v.Bed)
	}
}

func TestSSEUnsubscribesOnDisconnect(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	st.waitCard("SIM01", "first card", func(cardView) bool { return true })
	st.cancel()
	deadline := time.Now().Add(dashWait)
	for f.eventsDone.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("events handler did not return after the browser went away")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The handler unsubscribed every printer on its way out, so the
	// printers carry on with no reader and nothing blocks.
	f.startLongJob("SIM02")
}

func TestSSEEndsOnDone(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	st.waitCard("SIM01", "first card", func(cardView) bool { return true })
	close(f.done)
	deadline := time.After(dashWait)
	for {
		select {
		case _, ok := <-st.events:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("stream still open after Done")
		}
	}
}

func TestSSEPicksUpReadyFromAPI(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	st.waitCard("SIM02", "first card", func(cardView) bool { return true })
	// What PrusaSlicer's "upload and print" does; nothing announces it, so
	// the periodic refresh must find it.
	f.writeLib("benchy.gcode", "G28\n")
	f.lib.SetReady("SIM02", "benchy.gcode")
	v := st.waitCard("SIM02", "ready file", func(v cardView) bool { return v.Ready != "" })
	if v.Ready != "benchy.gcode" || v.State != string(printer.StateIdle) {
		t.Errorf("card = %+v", v)
	}
}

// ---- dashboard page --------------------------------------------------------

func TestDashboardPage(t *testing.T) {
	f := newDash(t)
	f.writeLib("benchy.gcode", "G28\n")
	f.lib.SetReady("SIM02", "benchy.gcode")
	f.startLongJob("SIM01")

	code, body := f.req("GET", "/", nil, "")
	if code != 200 {
		t.Fatalf("GET / = %d", code)
	}
	for _, want := range []string{
		`id="card-SIM01"`, `id="card-SIM02"`, `id="card-` + f.unnamed + `"`,
		`class="card state-printing"`, `class="card state-idle"`,
		`data-f="hint">Ready: benchy.gcode</div>`,
		"long.gcode",
		`/static/dashboard.js`, `id="panel"`, `id="filter"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard is missing %q", want)
		}
	}
	// Start buttons exist, and every one of them goes through the
	// bed-clear dialog (start_test.go checks the server side).
	for _, want := range []string{`id="primary-action"`, `id="start-dialog"`, `id="start-warning"`, `id="card-template"`} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard is missing %q", want)
		}
	}
	// Both storage banners are there but hidden.
	if !strings.Contains(body, `id="offline-banner" class="banner" hidden`) {
		t.Error("library offline banner should be hidden while the library is fine")
	}
	if !strings.Contains(body, `id="settings-banner" class="banner" hidden`) {
		t.Error("settings banner should be hidden while settings are saved")
	}
}

func TestDashboardLibraryOffline(t *testing.T) {
	f := newDash(t, func(root string, d *Deps) {
		d.Library = offlineShare(root)
	})
	code, body := f.req("GET", "/", nil, "")
	if code != 200 {
		t.Fatalf("GET / = %d", code)
	}
	if strings.Contains(body, `id="offline-banner" class="banner" hidden`) || !strings.Contains(body, "Library offline") {
		t.Error("library offline banner not shown")
	}
	if strings.Contains(body, "Storage missing") {
		t.Error(`an offline library must not read "Storage missing"`)
	}
	if !strings.Contains(body, `id="settings-banner" class="banner" hidden`) {
		t.Error("settings banner shown although settings are saved")
	}
	if !strings.Contains(body, `id="card-SIM01"`) {
		t.Error("printers must still show with the library offline")
	}
	code, body = f.req("GET", "/library", nil, "")
	var v libraryView
	if code != 200 || json.Unmarshal([]byte(body), &v) != nil || !v.Offline || v.SettingsMissing {
		t.Errorf("GET /library = %d %s", code, body)
	}
	code, body = f.upload("part.gcode", "G28\n")
	if code != http.StatusConflict || !strings.HasPrefix(body, "Library offline") || strings.Count(body, "\n") > 1 {
		t.Errorf("upload with the library offline = %d %q, want 409 and one line", code, body)
	}
}

// Settings live on the Pi: renaming a printer saves while the library is offline.
func TestSettingsSavedWhileLibraryOffline(t *testing.T) {
	f := newDash(t, func(root string, d *Deps) {
		d.Library = offlineShare(root)
	})
	if code, body := f.rename(f.unnamed, "P03"); code != http.StatusNoContent {
		t.Fatalf("rename = %d %s", code, body)
	}
	reloaded, err := config.Load(f.cfg.Dir())
	if err != nil || reloaded.Printers["CZPX1234"] != "P03" {
		t.Errorf("rename not saved to config.json: %v %v", reloaded.Printers, err)
	}
}

// A missing settings dir keeps settings in memory and warns, but the
// library is a separate place and keeps working.
func TestDashboardSettingsMissing(t *testing.T) {
	f := newDash(t, func(root string, d *Deps) {
		cfg, _ := config.Load(filepath.Join(root, "no-settings-dir"))
		d.Config = cfg
	})
	code, body := f.req("GET", "/", nil, "")
	if code != 200 {
		t.Fatalf("GET / = %d", code)
	}
	if strings.Contains(body, `id="settings-banner" class="banner" hidden`) || !strings.Contains(body, "kept in memory only") {
		t.Error("settings banner not shown")
	}
	if !strings.Contains(body, `id="offline-banner" class="banner" hidden`) {
		t.Error("offline banner shown although the library is fine")
	}
	if code, body := f.upload("part.gcode", "G28\n"); code != http.StatusCreated {
		t.Errorf("upload with settings missing = %d %s, want 201", code, body)
	}
}

func TestDashboardDiskWarning(t *testing.T) {
	f := newDash(t)
	f.writeLib("a.gcode", "G28\n")
	f.s.usage = func() (uint64, uint64, uint64, error) { return 91e9, 9e9, 100e9, nil }
	code, body := f.req("GET", "/library", nil, "")
	var v libraryView
	if code != 200 || json.Unmarshal([]byte(body), &v) != nil {
		t.Fatalf("GET /library = %d %s", code, body)
	}
	if !v.Warn || v.UsedPct != 91 || v.Space != "9.0 GB free of 100.0 GB" {
		t.Errorf("library = %+v", v)
	}
	_, page := f.req("GET", "/", nil, "")
	if !strings.Contains(page, "91% full") {
		t.Error("dashboard does not warn at 91% full")
	}
	f.s.usage = func() (uint64, uint64, uint64, error) { return 89e9, 11e9, 100e9, nil }
	_, body = f.req("GET", "/library", nil, "")
	json.Unmarshal([]byte(body), &v)
	if v.Warn {
		t.Error("warning below 90%")
	}
}

func TestAuthAndRouting(t *testing.T) {
	f := newDash(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, path := range []string{"/", "/events", "/library", "/settings"} {
		resp, err := client.Get(f.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
			t.Errorf("GET %s without login = %d %s, want redirect to /login", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	for _, path := range []string{"/printers/SIM01/pause", "/library/upload"} {
		resp, err := client.Post(f.srv.URL+path, "text/plain", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther {
			t.Errorf("POST %s without login = %d", path, resp.StatusCode)
		}
	}

	resp, err := client.Get(f.srv.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "auth page /login" {
		t.Errorf("/login = %q", b)
	}

	// The PrusaSlicer API uses its key, not the login.
	code, body := do(t, versionReq(t, f.srv.URL+"/printer/SIM01/api/version", testKey))
	if code != 200 || !strings.Contains(body, "OctoPrint") {
		t.Errorf("API version = %d %s", code, body)
	}

	for _, path := range []string{"/static/app.css", "/static/dashboard.js", "/static/start.js", "/static/app.js"} {
		resp, err := http.Get(f.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("GET %s = %d", path, resp.StatusCode)
		}
	}
}

func TestCrossSiteRequestRefused(t *testing.T) {
	f := newDash(t)
	f.startLongJob("SIM01")
	req, _ := http.NewRequest("POST", f.srv.URL+"/printers/SIM01/cancel", nil)
	req.Header.Set("X-Test-Auth", "ok")
	req.Header.Set("Origin", "http://evil.example")
	if code, _ := do(t, req); code != http.StatusForbidden {
		t.Errorf("cross-site cancel = %d, want 403", code)
	}
	if s := f.printers["SIM01"].Status(); s.State != printer.StatePrinting {
		t.Errorf("state after refused cancel = %s", s.State)
	}
	req, _ = http.NewRequest("POST", f.srv.URL+"/printers/SIM01/pause", nil)
	req.Header.Set("X-Test-Auth", "ok")
	req.Header.Set("Origin", f.srv.URL)
	if code, body := do(t, req); code != http.StatusNoContent {
		t.Errorf("same-origin pause = %d %s", code, body)
	}
}

// ---- controls --------------------------------------------------------------

func TestControlsPauseResumeCancel(t *testing.T) {
	f := newDash(t)
	f.startLongJob("SIM01")

	if code, body := f.post("/printers/SIM01/pause"); code != http.StatusNoContent {
		t.Fatalf("pause = %d %s", code, body)
	}
	// M601 waits behind the M109 the slow sim never finishes, so the
	// printer never confirms: the card says pausing, not paused.
	f.waitState("SIM01", printer.StatePausing)

	if code, body := f.post("/printers/SIM01/resume"); code != http.StatusNoContent {
		t.Fatalf("resume = %d %s", code, body)
	}
	f.waitState("SIM01", printer.StatePrinting)

	if code, body := f.post("/printers/SIM01/cancel"); code != http.StatusNoContent {
		t.Fatalf("cancel = %d %s", code, body)
	}
	f.waitSnap("SIM01", "job cancelled", func(s printer.Snapshot) bool { return s.Job.State == printer.JobCancelled })

	// Without a job, the job controls are refused.
	for _, a := range []string{"pause", "resume", "cancel"} {
		if code, body := f.post("/printers/SIM02/" + a); code != http.StatusConflict || !strings.Contains(body, "no print running") {
			t.Errorf("%s with no job = %d %q, want 409", a, code, body)
		}
	}
}

func TestControlsClearError(t *testing.T) {
	f := newDash(t)
	// A corrupted line makes the firmware answer with an Error: line,
	// which shows as the card's last error.
	f.sims["SIM02"].CorruptNext(1)
	path := f.writeLib("short.gcode", "G28\nG1 X1\n")
	if err := f.printers["SIM02"].StartJob(path); err != nil {
		t.Fatal(err)
	}
	f.waitSnap("SIM02", "last error", func(s printer.Snapshot) bool { return s.LastError != "" })

	if code, body := f.post("/printers/SIM02/clear-error"); code != http.StatusNoContent {
		t.Fatalf("clear-error = %d %s", code, body)
	}
	if s := f.printers["SIM02"].Status(); s.LastError != "" {
		t.Errorf("LastError after clear = %q", s.LastError)
	}
}

func TestControlsClearConnectionLost(t *testing.T) {
	f := newDash(t)
	f.startLongJob("SIM01")
	f.sims["SIM01"].Disconnect()
	f.waitState("SIM01", printer.StateConnectionLost)
	if code, body := f.post("/printers/SIM01/clear-error"); code != http.StatusNoContent {
		t.Fatalf("clear-error = %d %s", code, body)
	}
	// Only now, with the user's say-so, does it reconnect.
	f.waitState("SIM01", printer.StateIdle)
}

func TestControlsUnknown(t *testing.T) {
	f := newDash(t)
	if code, _ := f.post("/printers/P99/pause"); code != http.StatusNotFound {
		t.Errorf("unknown printer = %d", code)
	}
	if code, _ := f.post("/printers/P99/rename"); code != http.StatusNotFound {
		t.Errorf("rename unknown printer = %d", code)
	}
	if code, _ := f.post("/printers/SIM01/start"); code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		t.Errorf("start must not exist yet, got %d", code)
	}
	if code, _ := f.req("GET", "/printers/SIM01/pause", nil, ""); code != http.StatusMethodNotAllowed {
		t.Errorf("GET pause = %d, want 405", code)
	}
}

// ---- rename ----------------------------------------------------------------

func (f *dashFixture) rename(id, name string) (int, string) {
	f.t.Helper()
	form := url.Values{"name": {name}}.Encode()
	return f.req("POST", "/printers/"+url.PathEscape(id)+"/rename", strings.NewReader(form), "application/x-www-form-urlencoded")
}

func TestRenameUnnamedPrinter(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	st.waitCard(f.unnamed, "unnamed card", cardState(printer.StateIdle))
	f.lib.SetReady(f.unnamed, "x.gcode")

	if code, body := f.rename(f.unnamed, "P03"); code != http.StatusNoContent {
		t.Fatalf("rename = %d %s", code, body)
	}
	v := st.waitCard(f.unnamed, "renamed card", func(v cardView) bool { return v.Name == "P03" })
	if v.Ready != "x.gcode" {
		t.Errorf("renamed card = %+v", v)
	}
	var saved string
	f.cfg.View(func(c *config.Config) { saved = c.Printers["CZPX1234"] })
	if saved != "P03" {
		t.Errorf("config name = %q, want P03", saved)
	}
	reloaded, err := config.Load(f.cfg.Dir())
	if err != nil || reloaded.Printers["CZPX1234"] != "P03" {
		t.Errorf("rename not saved to config.json: %v %v", reloaded.Printers, err)
	}
	f.mu.Lock()
	renamed := f.renamed
	f.mu.Unlock()
	if want := f.unnamed + ":" + f.unnamed + ":P03"; len(renamed) != 1 || renamed[0] != want {
		t.Errorf("OnRename calls = %v, want [%s]", renamed, want)
	}
	_, page := f.req("GET", "/", nil, "")
	if !strings.Contains(page, ">P03</h2>") {
		t.Error("dashboard does not show the new name")
	}
	// Controls still reach it by its id.
	if code, _ := f.post("/printers/" + f.unnamed + "/pause"); code != http.StatusConflict {
		t.Errorf("pause on renamed printer = %d, want 409 (no job)", code)
	}
}

func TestRenameRejectsBadNames(t *testing.T) {
	f := newDash(t)
	for _, name := range []string{"", "  ", "P 03", "../P03", "unnamed-x", strings.Repeat("P", 25), "<b>", "-7"} {
		if code, _ := f.rename(f.unnamed, name); code != http.StatusBadRequest {
			t.Errorf("rename to %q = %d, want 400", name, code)
		}
	}
	if code, _ := f.rename(f.unnamed, "sim01"); code != http.StatusConflict {
		t.Errorf("rename to a taken name = %d, want 409", code)
	}
	f.cfg.Update(func(c *config.Config) { c.Printers["OTHER"] = "P07" })
	if code, _ := f.rename(f.unnamed, "P07"); code != http.StatusConflict {
		t.Errorf("rename to a name in config = %d, want 409", code)
	}
	if n := f.s.name(f.unnamed); n != f.unnamed {
		t.Errorf("name changed to %q by a refused rename", n)
	}
}

// ---- library panel ---------------------------------------------------------

// upload sends what the panel's script sends: FormData with one "file".
func (f *dashFixture) upload(name, content string) (int, string) {
	f.t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	w, err := mw.CreateFormFile("file", name)
	if err != nil {
		f.t.Fatal(err)
	}
	io.WriteString(w, content)
	mw.Close()
	return f.req("POST", "/library/upload", &b, mw.FormDataContentType())
}

func TestUploadThroughPanel(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	st.waitLibrary("empty", func(v libraryView) bool { return len(v.Files) == 0 })

	code, body := f.upload("Benchy_0.2mm.gcode", "G28\nG1 X10\n")
	if code != http.StatusCreated || !strings.Contains(body, "Benchy_0.2mm.gcode") {
		t.Fatalf("upload = %d %s", code, body)
	}
	got, err := os.ReadFile(filepath.Join(f.lib.Dir(), "Benchy_0.2mm.gcode"))
	if err != nil || string(got) != "G28\nG1 X10\n" {
		t.Fatalf("file on disk = %q, %v", got, err)
	}
	v := st.waitLibrary("uploaded file", func(v libraryView) bool { return len(v.Files) == 1 })
	if v.Files[0].Name != "Benchy_0.2mm.gcode" || v.Files[0].Size != "11 B" || v.Offline {
		t.Errorf("library = %+v", v)
	}
	// Uploading from the panel never selects or starts anything.
	for name, p := range f.printers {
		if s := p.Status(); s.State != printer.StateIdle {
			t.Errorf("%s is %s after an upload", name, s.State)
		}
		if _, ok := f.lib.Ready(name); ok {
			t.Errorf("%s has a ready file after a panel upload", name)
		}
	}
}

func TestUploadSeveralFiles(t *testing.T) {
	f := newDash(t)
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for _, n := range []string{"a.gcode", "b.GCODE"} {
		w, _ := mw.CreateFormFile("file", n)
		io.WriteString(w, "G28\n")
	}
	mw.Close()
	code, body := f.req("POST", "/library/upload", &b, mw.FormDataContentType())
	if code != http.StatusCreated {
		t.Fatalf("upload = %d %s", code, body)
	}
	files, _ := f.lib.List()
	if len(files) != 2 {
		t.Errorf("library has %d files, want 2", len(files))
	}
}

func TestUploadRejects(t *testing.T) {
	f := newDash(t)
	cases := []struct {
		name string
		want int
	}{
		{"model.stl", http.StatusUnsupportedMediaType},
		{"../escape.gcode", http.StatusBadRequest},
		{`..\escape.gcode`, http.StatusBadRequest},
		{".hidden.gcode", http.StatusBadRequest},
		{"", http.StatusBadRequest},
	}
	for _, c := range cases {
		if code, body := f.upload(c.name, "G28\n"); code != c.want {
			t.Errorf("upload %q = %d %s, want %d", c.name, code, body, c.want)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(f.lib.Dir()), "escape.gcode")); !errors.Is(err, os.ErrNotExist) {
		t.Error("path traversal wrote outside the library")
	}
	if code, _ := f.req("POST", "/library/upload", strings.NewReader("x"), "text/plain"); code != http.StatusBadRequest {
		t.Errorf("non-multipart upload = %d", code)
	}
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	mw.WriteField("other", "x")
	mw.Close()
	if code, _ := f.req("POST", "/library/upload", &b, mw.FormDataContentType()); code != http.StatusBadRequest {
		t.Errorf("upload without a file = %d", code)
	}
}

func TestDeleteFile(t *testing.T) {
	f := newDash(t)
	f.writeLib("old.gcode", "G28\n")
	f.lib.SetReady("SIM02", "old.gcode")
	st := f.openEvents()
	st.waitLibrary("old file", func(v libraryView) bool { return len(v.Files) == 1 })

	if code, body := f.req("DELETE", "/library/files/old.gcode", nil, ""); code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", code, body)
	}
	if _, err := os.Stat(filepath.Join(f.lib.Dir(), "old.gcode")); !errors.Is(err, os.ErrNotExist) {
		t.Error("file still on disk")
	}
	st.waitLibrary("empty", func(v libraryView) bool { return len(v.Files) == 0 })
	st.waitCard("SIM02", "ready cleared", func(v cardView) bool { return v.Ready == "" })

	if code, _ := f.req("DELETE", "/library/files/old.gcode", nil, ""); code != http.StatusNotFound {
		t.Errorf("delete missing file = %d", code)
	}
	if code, _ := f.req("DELETE", "/library/files/"+url.PathEscape("../config.json"), nil, ""); code != http.StatusBadRequest {
		t.Errorf("delete traversal = %d", code)
	}
	if _, err := os.Stat(filepath.Join(f.cfg.Dir(), config.FileName)); err != nil {
		t.Errorf("config.json gone: %v", err)
	}
}

func TestDeleteFileInUse(t *testing.T) {
	f := newDash(t)
	f.startLongJob("SIM01")
	code, body := f.req("DELETE", "/library/files/long.gcode", nil, "")
	if code != http.StatusConflict || !strings.Contains(body, "SIM01") {
		t.Errorf("delete of a printing file = %d %q, want 409", code, body)
	}
	if _, err := os.Stat(filepath.Join(f.lib.Dir(), "long.gcode")); err != nil {
		t.Errorf("file in use was deleted: %v", err)
	}
}

// ---- formatting ------------------------------------------------------------

func TestFormatting(t *testing.T) {
	for m, want := range map[int]string{0: "0 min", 59: "59 min", 60: "1 h 00 min", 125: "2 h 05 min"} {
		if got := formatMinutes(m); got != want {
			t.Errorf("formatMinutes(%d) = %q, want %q", m, got, want)
		}
	}
	for n, want := range map[uint64]string{0: "0 B", 999: "999 B", 1000: "1.0 kB", 64e9: "64.0 GB"} {
		if got := humanBytes(n); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestCardForEveryState(t *testing.T) {
	s, _ := newServer(Deps{})
	s.names["P01"] = "P01"
	for st, label := range stateLabels {
		v := s.card("P01", printer.Snapshot{State: st})
		if v.StateLabel != label || v.State != string(st) {
			t.Errorf("%s: card = %+v", st, v)
		}
		if v.CanCancel != (st == printer.StatePrinting || st == printer.StatePaused ||
			st == printer.StatePausing || st == printer.StateNeedsAttention) {
			t.Errorf("%s: CanCancel = %v", st, v.CanCancel)
		}
	}
	v := s.card("P01", printer.Snapshot{State: printer.StateIdle, Job: printer.Job{File: "a.gcode", State: printer.JobFinished, Percent: 100, MinutesLeft: 0}})
	if v.JobLabel != "Finished" || v.PercentTxt != "100.0 %" || v.TimeLeft != dash {
		t.Errorf("finished card = %+v", v)
	}
	v = s.card("P01", printer.Snapshot{State: printer.StateSDPrinting, SD: marlin.SDProgress{Done: 250, Total: 1000}})
	if v.StateLabel != "Printing from SD" || v.PercentTxt != "25.0 %" || v.CanStart {
		t.Errorf("SD print card = %+v, want labelled, 25 %%, no Start", v)
	}
}
