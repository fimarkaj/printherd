package web

// Linked Pis: a main dashboard and a satellite, each an httptest server
// with its own simulated printers, sharing one library dir the way both
// Pis mount the same PC share.

import (
	"encoding/json"
	"fmt"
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
	"github.com/fimarkaj/printherd/internal/printer"
	"github.com/fimarkaj/printherd/internal/sim"
)

const satKey = "SATELLITE-KEY-0123"

// Test timing: poll every 50 ms, offline after 400 ms without an answer.
const (
	testLinkPoll    = 50 * time.Millisecond
	testLinkOffline = 400 * time.Millisecond
)

type satFixture struct {
	t        *testing.T
	srv      *httptest.Server
	s        *server
	lib      *library.Library
	cfg      *config.Config
	printers map[string]*printer.Printer
	sims     map[string]*sim.Printer
	unnamed  string
	// down makes every request fail as a dead network would.
	down atomic.Bool
	// seen records the link API requests it got.
	mu   sync.Mutex
	seen []string
}

// newSatellite runs printers S1, S2 and one unnamed printer on a library in
// libDir, with the link API on key satKey. linkAPI false serves only the
// PrusaSlicer API, like a printherd build from before linked Pis.
func newSatellite(t *testing.T, libDir string, linkAPI bool) *satFixture {
	t.Helper()
	root := t.TempDir()
	settings, staging := filepath.Join(root, "settings"), filepath.Join(root, "staging")
	for _, d := range []string{settings, staging} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Load(settings)
	if err != nil {
		t.Fatal(err)
	}
	unnamed, _, err := cfg.PrinterName("CZPX9999")
	if err != nil {
		t.Fatal(err)
	}
	allow(t, cfg, true, false)
	sf := &satFixture{t: t, cfg: cfg, unnamed: unnamed, printers: map[string]*printer.Printer{}, sims: map[string]*sim.Printer{},
		lib: library.New(libDir, library.Staging(staging, time.Hour))}
	for _, name := range []string{"S1", "S2", unnamed} {
		sp := sim.New(simOpts)
		p := printer.New(name, sp.Open)
		t.Cleanup(p.Close)
		sf.sims[name], sf.printers[name] = sp, p
	}
	var built *server
	deps := Deps{
		Printers: sf.printers,
		Library:  sf.lib,
		Config:   cfg,
		API: NewAPI(sf.lib, func() string { return satKey }, func(n string) bool { return (&Server{s: built}).HasPrinter(n) },
			WithStart(func(name, file string) error { return (&Server{s: built}).StartUpload(name, file) })),
		Auth: fakeAuth{},
	}
	if linkAPI {
		deps.APIKey = func() string { return satKey }
	}
	s, h := newServer(deps)
	built = s
	sf.s = s
	t.Cleanup(func() { close(s.linkStop) })
	sf.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sf.down.Load() {
			panic(http.ErrAbortHandler) // the connection just drops
		}
		sf.mu.Lock()
		sf.seen = append(sf.seen, r.Method+" "+r.URL.Path+" key="+r.Header.Get("X-Api-Key"))
		sf.mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(sf.srv.Close)
	for name, p := range sf.printers {
		waitPrinter(t, name, p, "idle", func(s printer.Snapshot) bool { return s.State == printer.StateIdle })
	}
	return sf
}

func waitPrinter(t *testing.T, name string, p *printer.Printer, what string, cond func(printer.Snapshot) bool) printer.Snapshot {
	t.Helper()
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
			t.Fatalf("%s: timed out waiting for %s; last %+v", name, what, last)
		}
	}
}

// startLongJob starts a job on a satellite printer that stays printing.
func (sf *satFixture) startLongJob(name string) {
	sf.t.Helper()
	var b strings.Builder
	b.WriteString("M73 P0 R42\nM109 S215\n")
	for i := range 50 {
		fmt.Fprintf(&b, "G1 X%d Y1\n", i)
	}
	path := filepath.Join(sf.t.TempDir(), "satlong.gcode")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		sf.t.Fatal(err)
	}
	if err := sf.printers[name].StartJob(path); err != nil {
		sf.t.Fatal(err)
	}
	waitPrinter(sf.t, name, sf.printers[name], "printing", func(s printer.Snapshot) bool { return s.State == printer.StatePrinting })
}

func (sf *satFixture) requests() []string {
	sf.mu.Lock()
	defer sf.mu.Unlock()
	return append([]string(nil), sf.seen...)
}

// linkTo is a newDash option: this Pi's API key is testKey, its library
// is libDir (the shared one), and Pi 2 at url with key is linked.
func linkTo(libDir, url, key string) func(root string, d *Deps) {
	return func(root string, d *Deps) {
		d.APIKey = func() string { return testKey }
		d.Library = library.New(libDir, library.Staging(filepath.Join(root, "staging"), time.Hour))
		d.linkPoll, d.linkOffline, d.linkTimeout = testLinkPoll, testLinkOffline, 300*time.Millisecond
		if err := d.Config.Update(func(c *config.Config) {
			c.LinkedPis = append(c.LinkedPis, config.LinkedPi{Label: "Pi 2", URL: url, APIKey: key})
		}); err != nil {
			panic(err)
		}
	}
}

// newLinked is a main dashboard (SIM01, SIM02, unnamed) linked to a
// satellite (S1, S2, unnamed) as "Pi 2".
func newLinked(t *testing.T) (*dashFixture, *satFixture) {
	t.Helper()
	share := filepath.Join(t.TempDir(), "share")
	if err := os.Mkdir(share, 0o755); err != nil {
		t.Fatal(err)
	}
	sat := newSatellite(t, share, true)
	f := newDash(t, linkTo(share, sat.srv.URL, satKey))
	t.Cleanup(func() { close(f.s.linkStop) })
	return f, sat
}

func piCard(f func(cardView) bool) func(cardView) bool {
	return func(v cardView) bool { return v.Pi == "Pi 2" && f(v) }
}

func TestLinkedPiCardsAppear(t *testing.T) {
	f, _ := newLinked(t)
	st := f.openEvents()
	v := st.waitCard("pi2:S1", "Pi 2's S1 idle", piCard(cardState(printer.StateIdle)))
	if v.Name != "S1" || !v.CanStart || !v.CanRestart {
		t.Errorf("remote card %+v: want name S1 with Start and Restart", v)
	}
	st.waitCard("SIM01", "the local card", func(v cardView) bool { return v.Pi == "" && v.State == "idle" })

	code, body := f.req("GET", "/", nil, "")
	if code != http.StatusOK || !strings.Contains(body, `id="card-pi2:S2"`) || !strings.Contains(body, ">Pi 2</span>") {
		t.Errorf("dashboard = %d; want Pi 2's cards with the Pi tag", code)
	}
}

func TestLinkedPiControlsForwarded(t *testing.T) {
	f, sat := newLinked(t)
	st := f.openEvents()
	sat.startLongJob("S1")
	st.waitCard("pi2:S1", "printing with Pause", func(v cardView) bool { return v.State == "printing" && v.CanPause })

	if code, body := f.req("POST", "/printers/"+url.PathEscape("pi2:S1")+"/speed", strings.NewReader("change=up"), "application/x-www-form-urlencoded"); code != http.StatusNoContent {
		t.Fatalf("forwarded speed = %d %s", code, body)
	}
	if sp := sat.printers["S1"].Status().Job.Speed; sp != 110 {
		t.Errorf("satellite speed %d, want 110", sp)
	}
	if code, body := f.post("/printers/pi2:S1/pause"); code != http.StatusNoContent {
		t.Fatalf("forwarded pause = %d %s", code, body)
	}
	waitPrinter(t, "S1", sat.printers["S1"], "pausing", func(s printer.Snapshot) bool {
		return s.State == printer.StatePausing || s.State == printer.StatePaused
	})
	// The satellite's own refusal comes back as is.
	if code, body := f.post("/printers/pi2:S2/pause"); code != http.StatusConflict || !strings.Contains(body, "S2 has no print running") {
		t.Errorf("pause of an idle remote = %d %q", code, body)
	}
	if code, body := f.post("/printers/pi2:S1/cancel"); code != http.StatusNoContent {
		t.Fatalf("forwarded cancel = %d %s", code, body)
	}
	waitPrinter(t, "S1", sat.printers["S1"], "cancelled", func(s printer.Snapshot) bool { return s.Job.State == printer.JobCancelled })
	if code, _ := f.post("/printers/pi2:S1/explode"); code != http.StatusNotFound {
		t.Errorf("unknown action = %d, want 404", code)
	}
	if code, _ := f.post("/printers/pi2:NOPE/pause"); code != http.StatusNotFound {
		t.Errorf("unknown remote printer = %d, want 404", code)
	}
	for _, r := range sat.requests() {
		if strings.Contains(r, "/link/v1/") && !strings.HasSuffix(r, "key="+satKey) {
			t.Errorf("request without Pi 2's key: %s", r)
		}
	}
}

// Forwarded actions still need the dashboard login and same origin on
// the main Pi.
func TestLinkedPiControlsNeedLogin(t *testing.T) {
	f, sat := newLinked(t)
	sat.startLongJob("S1")
	f.openEvents().waitCard("pi2:S1", "printing", cardState(printer.StatePrinting))
	res, err := http.Post(f.srv.URL+"/printers/pi2:S1/cancel", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode == http.StatusNoContent {
		t.Fatal("cancel without login was forwarded")
	}
	if s := sat.printers["S1"].Status(); s.State != printer.StatePrinting {
		t.Errorf("satellite S1 is %s", s.State)
	}
}

func TestLinkedPiOfflineAndRecovery(t *testing.T) {
	f, sat := newLinked(t)
	st := f.openEvents()
	st.waitCard("pi2:S1", "online", cardState(printer.StateIdle))
	f.startLongJob("SIM01") // a local print running through it all

	sat.down.Store(true)
	went := time.Now()
	v := st.waitCard("pi2:S1", "offline", func(v cardView) bool { return v.State == "offline" })
	if took := time.Since(went); took > testLinkOffline+10*testLinkPoll {
		t.Errorf("offline after %s", took)
	}
	if v.StateLabel != "Pi 2 offline" || v.CanStart || v.CanRestart || v.CanPause || v.CanIdentify {
		t.Errorf("offline card %+v: want label Pi 2 offline and no buttons", v)
	}
	if code, body := f.post("/printers/pi2:S1/restart"); code != http.StatusServiceUnavailable || !strings.Contains(body, "Pi 2 offline") {
		t.Errorf("action while offline = %d %q", code, body)
	}
	req := prusaSlicerUpload(t, f.srv.URL+"/printer/S1/api/files/local", testKey, "true", "", "x.gcode", []byte(slicedFile))
	if code, body := do(t, req); code != http.StatusConflict || !strings.Contains(body, "Pi 2 offline") {
		t.Errorf("upload while offline = %d %q", code, body)
	}
	f.writeLib("go.gcode", slicedFile)
	code, body := f.req("POST", "/start/prepare", strings.NewReader("file=go.gcode&printer=pi2:S2"), "application/x-www-form-urlencoded")
	if code != http.StatusConflict || !strings.Contains(body, "pi 2 offline") {
		t.Errorf("start while offline = %d %q", code, body)
	}

	// Local printers are untouched: still printing, and their buttons work.
	if s := f.printers["SIM01"].Status(); s.State != printer.StatePrinting {
		t.Fatalf("local SIM01 is %s while Pi 2 is offline", s.State)
	}
	if code, body := f.post("/printers/SIM01/pause"); code != http.StatusNoContent {
		t.Errorf("local pause while Pi 2 offline = %d %s", code, body)
	}

	sat.down.Store(false)
	st.waitCard("pi2:S1", "back online", func(v cardView) bool { return v.State == "idle" && v.CanStart && v.StateLabel == "Free" })
	if code, body := f.post("/printers/pi2:S1/restart"); code != http.StatusNoContent {
		t.Errorf("action after recovery = %d %s", code, body)
	}
}

func TestLinkedPiServerGoneShowsOffline(t *testing.T) {
	f, sat := newLinked(t)
	st := f.openEvents()
	st.waitCard("pi2:S2", "online", cardState(printer.StateIdle))
	sat.srv.Close() // connection refused from now on
	st.waitCard("pi2:S2", "offline", func(v cardView) bool { return v.StateLabel == "Pi 2 offline" })
}

// A linked Pi that has never answered still gets one card saying so.
func TestLinkedPiNeverReachable(t *testing.T) {
	share := filepath.Join(t.TempDir(), "share")
	os.Mkdir(share, 0o755)
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	f := newDash(t, linkTo(share, deadURL, satKey))
	t.Cleanup(func() { close(f.s.linkStop) })
	f.openEvents().waitCard("pi2:", "the placeholder card", func(v cardView) bool {
		return v.Name == "Pi 2" && v.StateLabel == "Pi 2 offline" && !v.CanStart
	})
}

func TestLinkedPiUploadAndPrint(t *testing.T) {
	f, sat := newLinked(t)
	st := f.openEvents()
	st.waitCard("pi2:S1", "online", cardState(printer.StateIdle))

	req := prusaSlicerUpload(t, f.srv.URL+"/printer/S1/api/files/local", testKey, "true", "", "remote.gcode", []byte(slicedFile))
	code, body := do(t, req)
	if code != http.StatusCreated || !strings.Contains(body, `"effectivePrint":true`) {
		t.Fatalf("upload and print through the main Pi = %d %s", code, body)
	}
	s := waitPrinter(t, "S1", sat.printers["S1"], "the job to finish", func(s printer.Snapshot) bool { return s.Job.State == printer.JobFinished })
	if s.Job.File != "remote.gcode" {
		t.Errorf("satellite job file %q", s.Job.File)
	}
	if f.printers["SIM01"].Status().Job.State != "" {
		t.Error("a local printer started")
	}

	// Busy: the satellite marks it ready, and the main Pi's card shows it.
	sat.startLongJob("S2")
	req = prusaSlicerUpload(t, f.srv.URL+"/printer/S2/api/files/local", testKey, "true", "", "next.gcode", []byte(slicedFile))
	if code, body := do(t, req); code != http.StatusCreated || !strings.Contains(body, `"effectivePrint":false`) {
		t.Fatalf("upload and print to a busy remote = %d %s", code, body)
	}
	st.waitCard("pi2:S2", "ready to start", func(v cardView) bool { return v.Ready == "next.gcode" })

	// The version check PrusaSlicer runs first is answered too.
	if code, body := do(t, versionReq(t, f.srv.URL+"/printer/S2/api/version", testKey)); code != http.StatusOK || !strings.Contains(body, "OctoPrint") {
		t.Errorf("version through the main Pi = %d %s", code, body)
	}
}

func TestLinkedPiUploadNeedsMainKey(t *testing.T) {
	f, sat := newLinked(t)
	f.openEvents().waitCard("pi2:S1", "online", cardState(printer.StateIdle))
	before := len(sat.requests())
	req := prusaSlicerUpload(t, f.srv.URL+"/printer/S1/api/files/local", satKey, "true", "", "x.gcode", []byte(slicedFile))
	if code, _ := do(t, req); code != http.StatusForbidden {
		t.Errorf("upload with the wrong key = %d, want 403", code)
	}
	for _, r := range sat.requests()[before:] {
		if strings.Contains(r, "/printer/") {
			t.Errorf("forwarded despite the wrong key: %s", r)
		}
	}
}

// Start from the main dashboard on one local and one remote printer: one
// question naming both, and the satellite's own token is spent.
func TestLinkedPiMixedStart(t *testing.T) {
	f, sat := newLinked(t)
	f.openEvents().waitCard("pi2:S2", "online", cardState(printer.StateIdle))
	f.writeLib("both.gcode", slicedFile)

	code, body := f.req("POST", "/start/prepare", strings.NewReader("file=both.gcode&printer=SIM01&printer=pi2:S2"), "application/x-www-form-urlencoded")
	if code != http.StatusOK {
		t.Fatalf("prepare = %d %s", code, body)
	}
	var pv prepareView
	json.Unmarshal([]byte(body), &pv)
	if pv.Question != "Is the bed clear on: S2, SIM01?" {
		t.Errorf("question %q", pv.Question)
	}
	sat.s.mu.Lock()
	open := len(sat.s.tokens)
	sat.s.mu.Unlock()
	if open != 1 {
		t.Fatalf("satellite has %d questions open, want 1", open)
	}
	// Nothing starts before Yes.
	if s := sat.printers["S2"].Status(); s.Job.State != "" {
		t.Fatalf("S2 started before the answer: %+v", s.Job)
	}
	code, body = f.req("POST", "/start", strings.NewReader("token="+pv.Token), "application/x-www-form-urlencoded")
	if code != http.StatusOK || !strings.Contains(body, `"S2"`) || !strings.Contains(body, `"SIM01"`) {
		t.Fatalf("start = %d %s", code, body)
	}
	waitPrinter(t, "S2", sat.printers["S2"], "the job", func(s printer.Snapshot) bool { return s.Job.File == "both.gcode" })
	f.waitSnap("SIM01", "the job", func(s printer.Snapshot) bool { return s.Job.File == "both.gcode" })
	sat.s.mu.Lock()
	open = len(sat.s.tokens)
	sat.s.mu.Unlock()
	if open != 0 {
		t.Errorf("satellite still has %d open questions", open)
	}
	// The same token never works twice.
	if code, _ := f.req("POST", "/start", strings.NewReader("token="+pv.Token), "application/x-www-form-urlencoded"); code != http.StatusForbidden {
		t.Errorf("second use of the token = %d", code)
	}
}

func TestLinkedPiStartRefusedWhenBusy(t *testing.T) {
	f, sat := newLinked(t)
	sat.startLongJob("S1")
	f.openEvents().waitCard("pi2:S1", "printing", cardState(printer.StatePrinting))
	f.writeLib("b.gcode", slicedFile)
	code, body := f.req("POST", "/start/prepare", strings.NewReader("file=b.gcode&printer=pi2:S1"), "application/x-www-form-urlencoded")
	if code != http.StatusConflict || !strings.Contains(body, "S1 (printing)") {
		t.Errorf("prepare on a printing remote = %d %q", code, body)
	}
}

func TestLinkedPiRenameClash(t *testing.T) {
	f, sat := newLinked(t)
	st := f.openEvents()
	remoteUnnamed := "pi2:" + sat.unnamed
	st.waitCard(remoteUnnamed, "online", cardState(printer.StateIdle))

	// Main: a name used on Pi 2 is refused.
	if code, body := f.rename(f.unnamed, "S1"); code != http.StatusConflict || !strings.Contains(body, "Pi 2") {
		t.Errorf("main rename to Pi 2's S1 = %d %q", code, body)
	}
	// From the main, renaming Pi 2's printer to a local name is refused.
	if code, body := f.rename(remoteUnnamed, "SIM02"); code != http.StatusConflict || !strings.Contains(body, "this Pi") {
		t.Errorf("forwarded rename to SIM02 = %d %q", code, body)
	}
	// On Pi 2's own dashboard: the main Pi's names arrive with its polls.
	req, _ := http.NewRequest("POST", sat.srv.URL+"/printers/"+sat.unnamed+"/rename", strings.NewReader("name=SIM01"))
	req.Header.Set("X-Test-Auth", "ok")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if code, body := do(t, req); code != http.StatusConflict || !strings.Contains(body, "another Pi") {
		t.Errorf("satellite rename to the main's SIM01 = %d %q", code, body)
	}
	// A free name goes through, forwarded.
	if code, body := f.rename(remoteUnnamed, "P07"); code != http.StatusNoContent {
		t.Fatalf("forwarded rename to P07 = %d %s", code, body)
	}
	if n := sat.s.name(sat.unnamed); n != "P07" {
		t.Errorf("satellite name %q, want P07", n)
	}
	st.waitCard(remoteUnnamed, "renamed", func(v cardView) bool { return v.Name == "P07" })
	if code, _ := f.rename(f.unnamed, "p07"); code != http.StatusConflict {
		t.Errorf("main rename to Pi 2's new name = %d", code)
	}
}

// If the same name shows up on both Pis anyway, both cards warn and
// PrusaSlicer uploads to that name are refused rather than guessed.
func TestLinkedPiNameClashSafetyNet(t *testing.T) {
	f, sat := newLinked(t)
	st := f.openEvents()
	st.waitCard("pi2:S1", "online", cardState(printer.StateIdle))
	// Pi 2 renames before it hears from the main Pi (as after its restart).
	sat.s.mu.Lock()
	sat.s.names[sat.unnamed] = "SIM01"
	sat.s.mu.Unlock()
	st.waitCard("pi2:"+sat.unnamed, "clash warning", func(v cardView) bool { return strings.Contains(v.Clash, "this Pi") })
	st.waitCard("SIM01", "clash warning", func(v cardView) bool { return strings.Contains(v.Clash, "Pi 2") })
	req := prusaSlicerUpload(t, f.srv.URL+"/printer/SIM01/api/files/local", testKey, "false", "", "x.gcode", []byte(slicedFile))
	if code, body := do(t, req); code != http.StatusConflict || !strings.Contains(body, "Two printers are called SIM01") {
		t.Errorf("upload to a clashing name = %d %q", code, body)
	}
}

func TestLinkedPiWrongKey(t *testing.T) {
	share := filepath.Join(t.TempDir(), "share")
	os.Mkdir(share, 0o755)
	sat := newSatellite(t, share, true)
	f := newDash(t, linkTo(share, sat.srv.URL, "NOT-THE-KEY"))
	t.Cleanup(func() { close(f.s.linkStop) })
	f.openEvents().waitCard("pi2:", "key rejected", func(v cardView) bool { return v.StateLabel == "Pi 2: API key rejected" })
	if s := sat.printers["S1"].Status(); s.State != printer.StateIdle {
		t.Errorf("S1 %s", s.State)
	}
}

// Pi 2 on a build without the link API (as today): its card says so, and
// PrusaSlicer uploads to its printers are still forwarded.
func TestLinkedPiOlderBuild(t *testing.T) {
	share := filepath.Join(t.TempDir(), "share")
	os.Mkdir(share, 0o755)
	sat := newSatellite(t, share, false)
	f := newDash(t, linkTo(share, sat.srv.URL, satKey))
	t.Cleanup(func() { close(f.s.linkStop) })
	f.openEvents().waitCard("pi2:", "older build", func(v cardView) bool { return v.StateLabel == "Pi 2 runs an older printherd" })
	if code, body := f.post("/printers/pi2:S1/pause"); code != http.StatusServiceUnavailable || !strings.Contains(body, "older printherd") {
		t.Errorf("action on an older build = %d %q", code, body)
	}
	req := prusaSlicerUpload(t, f.srv.URL+"/printer/S1/api/files/local", testKey, "true", "", "old.gcode", []byte(slicedFile))
	if code, body := do(t, req); code != http.StatusCreated || !strings.Contains(body, `"effectivePrint":true`) {
		t.Fatalf("upload and print to an older-build Pi = %d %s", code, body)
	}
	waitPrinter(t, "S1", sat.printers["S1"], "the job", func(s printer.Snapshot) bool { return s.Job.File == "old.gcode" })
	// A name nobody has is still the usual 404.
	req = prusaSlicerUpload(t, f.srv.URL+"/printer/NOPE/api/files/local", testKey, "false", "", "n.gcode", []byte(slicedFile))
	if code, _ := do(t, req); code != http.StatusNotFound {
		t.Errorf("unknown printer = %d", code)
	}
}

func TestLinkAPINeedsKey(t *testing.T) {
	share := filepath.Join(t.TempDir(), "share")
	os.Mkdir(share, 0o755)
	sat := newSatellite(t, share, true)
	sat.startLongJob("S1")
	for _, key := range []string{"", "wrong"} {
		for _, r := range []struct{ method, path string }{
			{"GET", "/link/v1/printers"},
			{"POST", "/link/v1/printers/S1/cancel"},
			{"POST", "/link/v1/start/prepare"},
			{"POST", "/link/v1/start"},
		} {
			req, _ := http.NewRequest(r.method, sat.srv.URL+r.path, nil)
			if key != "" {
				req.Header.Set("X-Api-Key", key)
			}
			if code, _ := do(t, req); code != http.StatusForbidden {
				t.Errorf("%s %s with key %q = %d, want 403", r.method, r.path, key, code)
			}
		}
	}
	if s := sat.printers["S1"].Status(); s.State != printer.StatePrinting {
		t.Errorf("S1 is %s", s.State)
	}
	// With the key: its own cards.
	req, _ := http.NewRequest("GET", sat.srv.URL+"/link/v1/printers", nil)
	req.Header.Set("X-Api-Key", satKey)
	code, body := do(t, req)
	if code != http.StatusOK || !strings.Contains(body, `"id":"S1"`) {
		t.Errorf("link printers = %d %s", code, body)
	}
}

// The Identify button's hook: an "identify" on a linked Pi's card is
// forwarded to its /link/v1/printers/{id}/identify with its key.
func TestLinkedPiIdentifyForwarded(t *testing.T) {
	share := filepath.Join(t.TempDir(), "share")
	os.Mkdir(share, 0o755)
	var got atomic.Value
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/link/v1/printers":
			writeJSON(w, http.StatusOK, linkPrintersReply{Printers: []cardView{{ID: "X1", Name: "7", State: "idle", StateLabel: "Idle"}}})
		case r.Method == "POST" && r.URL.Path == "/link/v1/printers/X1/identify":
			got.Store(r.Header.Get("X-Api-Key"))
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()
	f := newDash(t, linkTo(share, fake.URL, satKey))
	t.Cleanup(func() { close(f.s.linkStop) })
	f.openEvents().waitCard("pi2:X1", "online", cardState(printer.StateIdle))
	if code, body := f.post("/printers/pi2:X1/identify"); code != http.StatusNoContent {
		t.Fatalf("identify = %d %s", code, body)
	}
	if k, _ := got.Load().(string); k != satKey {
		t.Errorf("identify reached Pi 2 with key %q", k)
	}
}

// Linked Pis' alert numbers are renumbered, so the page never confuses
// them with this Pi's.
func TestLinkedPiAlertsRenumbered(t *testing.T) {
	f, sat := newLinked(t)
	st := f.openEvents()
	st.waitCard("pi2:S1", "online", cardState(printer.StateIdle))
	sat.s.raise("S1", alertFinished, printer.Snapshot{Job: printer.Job{File: "a.gcode"}})
	f.s.raise("SIM01", alertFinished, printer.Snapshot{Job: printer.Job{File: "b.gcode"}})
	remote := st.waitCard("pi2:S1", "alert", hasAlert(alertFinished))
	local := st.waitCard("SIM01", "alert", hasAlert(alertFinished))
	if remote.AlertID == 0 || remote.AlertID == local.AlertID {
		t.Errorf("alert ids remote %d, local %d", remote.AlertID, local.AlertID)
	}
	if code, body := f.post("/printers/pi2:S1/dismiss"); code != http.StatusNoContent {
		t.Fatalf("dismiss = %d %s", code, body)
	}
	st.waitCard("pi2:S1", "alert gone", func(v cardView) bool { return v.Alert == "" })
}

// Removing the link in Settings takes effect without a restart.
func TestLinkedPiRemovedFromSettings(t *testing.T) {
	f, _ := newLinked(t)
	f.openEvents().waitCard("pi2:S1", "online", cardState(printer.StateIdle))
	f.cfg.Update(func(c *config.Config) { c.LinkedPis = nil })
	deadline := time.Now().Add(dashWait)
	for len(f.s.remoteCards()) > 0 {
		if time.Now().After(deadline) {
			t.Fatal("Pi 2's cards stayed after the link was removed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code, _ := f.post("/printers/pi2:S1/pause"); code != http.StatusNotFound {
		t.Errorf("action after unlinking = %d, want 404", code)
	}
}

// The default timing shows a dead Pi as offline within the 10 s asked for.
func TestLinkDefaultTimingUnder10s(t *testing.T) {
	if worst := defaultLinkOffline + defaultLinkPoll; worst >= 10*time.Second {
		t.Errorf("worst case %s", worst)
	}
	if defaultLinkTimeout > defaultLinkPoll+time.Second {
		t.Errorf("a poll may hang %s", defaultLinkTimeout)
	}
}

func TestLinkRedirectNotFollowed(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "" {
			leaked.Store(true)
		}
	}))
	defer other.Close()
	redir := httptest.NewServer(http.RedirectHandler(other.URL+"/link/v1/printers", http.StatusFound))
	defer redir.Close()
	share := filepath.Join(t.TempDir(), "share")
	os.Mkdir(share, 0o755)
	f := newDash(t, linkTo(share, redir.URL, satKey))
	t.Cleanup(func() { close(f.s.linkStop) })
	time.Sleep(10 * testLinkPoll)
	if leaked.Load() {
		t.Error("the API key followed a redirect to another host")
	}
}
