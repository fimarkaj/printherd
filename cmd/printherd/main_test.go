package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/config"
	"github.com/fimarkaj/printherd/internal/discovery"
	"github.com/fimarkaj/printherd/internal/library"
	"github.com/fimarkaj/printherd/internal/printer"
	"github.com/fimarkaj/printherd/internal/sim"
)

func waitState(t *testing.T, p *printer.Printer, want printer.State) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p.Status().State == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s: state %s, want %s", p.Status().Name, p.Status().State, want)
}

func TestFleetNamesAndOpensDiscoveredPrinters(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *config.Config) { c.Printers["CZPX0001"] = "P01" }); err != nil {
		t.Fatal(err)
	}

	sims := map[string]*sim.Printer{
		"/dev/ttyACM0": sim.New(sim.Options{}),
		"/dev/ttyACM1": sim.New(sim.Options{}),
		"/dev/ttyACM2": sim.New(sim.Options{}),
	}
	opened := make(chan string, 10)
	openPath := func(path string) (io.ReadWriteCloser, error) {
		opened <- path
		return sims[path].Open()
	}

	f := newFleet()
	defer f.closeAll()
	f.sync(cfg, []discovery.Device{
		{Key: "CZPX0001", SerialNumber: "CZPX0001", USBPortPath: "1-1.1", DevPath: "/dev/ttyACM0"},
		{Key: "1-1.2", SerialNumber: "DUP", USBPortPath: "1-1.2", DevPath: "/dev/ttyACM1"},
		{Key: "1-1.3", SerialNumber: "DUP", USBPortPath: "1-1.3", DevPath: "/dev/ttyACM2"},
	}, openPath)

	for _, name := range []string{"P01", "unnamed-1-1.2", "unnamed-1-1.3"} {
		f.mu.Lock()
		p := f.printers[name]
		f.mu.Unlock()
		if p == nil {
			t.Fatalf("no printer %q; have %v", name, f.printers)
		}
		waitState(t, p, printer.StateIdle)
	}
	got := map[string]bool{}
	for i := 0; i < 3; i++ {
		got[<-opened] = true
	}
	if len(got) != 3 {
		t.Errorf("opened %v", got)
	}

	saved, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Printers["1-1.2"] != "unnamed-1-1.2" || saved.Printers["1-1.3"] != "unnamed-1-1.3" {
		t.Errorf("names not saved: %v", saved.Printers)
	}

	// The same printers again must not start new actors.
	f.sync(cfg, []discovery.Device{
		{Key: "CZPX0001", USBPortPath: "1-1.1", DevPath: "/dev/ttyACM0"},
	}, openPath)
	f.mu.Lock()
	n := len(f.printers)
	_, stillThere := f.devPaths["1-1.2"]
	f.mu.Unlock()
	if n != 3 {
		t.Errorf("%d actors after rescan, want 3 (unplugged printers keep theirs)", n)
	}
	if stillThere {
		t.Error("unplugged printer still has a device path")
	}
}

// simDirs returns options with the three dirs under a fresh temp dir; none
// of them exists yet, so run must create them in -sim mode.
func simDirs(t *testing.T, n int) options {
	root := t.TempDir()
	return options{
		settings: filepath.Join(root, "settings"),
		library:  filepath.Join(root, "share"),
		staging:  filepath.Join(root, "staging"),
		sim:      n,
		listen:   "127.0.0.1:0",
	}
}

func TestRunSimShutsDownCleanly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	o := simDirs(t, 3)
	done := make(chan error, 1)
	go func() { done <- run(ctx, o) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run did not return after cancel")
	}
	// -sim creates every dir so a fresh checkout works.
	for _, d := range []string{o.settings, o.library, o.staging} {
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			t.Errorf("-sim did not create %s: %v", d, err)
		}
	}
}

// syncBuffer is a bytes.Buffer that a running program may write to while a
// test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// runLogged runs the program without printers until it listens, lets use
// work with it, stops it and returns its log.
func runLogged(t *testing.T, o options, use func(base string, log *syncBuffer)) string {
	t.Helper()
	var b syncBuffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&b, nil)))
	defer slog.SetDefault(old)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs, done := make(chan net.Addr, 1), make(chan error, 1)
	o.onListen = func(a net.Addr) { addrs <- a }
	go func() { done <- run(ctx, o) }()
	select {
	case a := <-addrs:
		if use != nil {
			use("http://"+a.String(), &b)
		}
	case err := <-done:
		t.Fatalf("run ended early: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("run never listened")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("run did not return after cancel")
	}
	return b.String()
}

// The log has a setup code while there is no password. The code sets the
// password once, and after that no start writes one.
func TestRunSetupCode(t *testing.T) {
	o := simDirs(t, 0)
	for _, d := range []string{o.settings, o.staging} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	o.port = "nowhere"
	codeRE := regexp.MustCompile(`setup_code=([2-9A-Z]{4}-[2-9A-Z]{4})`)
	first := codeRE.FindStringSubmatch(runLogged(t, o, nil))
	if first == nil {
		t.Fatal("no setup code in the log")
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	runLogged(t, o, func(base string, log *syncBuffer) {
		m := codeRE.FindStringSubmatch(log.String())
		if m == nil || m[1] == first[1] {
			t.Error("the second start has no code, or the old one")
			return
		}
		set := func(code string) int {
			resp, err := client.PostForm(base+"/login", url.Values{"code": {code}, "password": {"correct horse"}, "confirm": {"correct horse"}})
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			return resp.StatusCode
		}
		if c := set(first[1]); c != http.StatusForbidden {
			t.Errorf("the code of the last start = %d, want 403", c)
		}
		if c := set(m[1]); c != http.StatusSeeOther {
			t.Errorf("the code of this start = %d, want 303", c)
		}
	})
	if codeRE.MatchString(runLogged(t, o, nil)) {
		t.Error("a start with a password writes a setup code")
	}
	cfg, _ := config.Load(o.settings)
	if cfg.DirectStart() || cfg.Guests() {
		t.Error("a new install allows direct starts or guests")
	}
}

// An upgraded install keeps working as before, and the log says so once.
func TestRunLogsUpgradeOnce(t *testing.T) {
	o := simDirs(t, 1)
	if err := os.MkdirAll(o.settings, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(o.settings, config.FileName), []byte(`{"password_hash":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	const line = "allow_direct_start, allow_students"
	if n := strings.Count(runLogged(t, o, nil), line); n != 1 {
		t.Errorf("first start: %d lines about the upgrade, want 1", n)
	}
	if n := strings.Count(runLogged(t, o, nil), line); n != 0 {
		t.Errorf("second start: %d lines about the upgrade, want none", n)
	}
	cfg, _ := config.Load(o.settings)
	if !cfg.DirectStart() || !cfg.Guests() {
		t.Error("the upgrade switched a setting off")
	}
}

func TestParseFlags(t *testing.T) {
	o, err := parseFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	if o.settings != "/var/lib/printherd" || o.library != "/var/lib/printherd/library" || o.libraryShare || o.staging != "/run/printherd" {
		t.Errorf("defaults = settings %q, library %q, staging %q", o.settings, o.library, o.staging)
	}
	o, err = parseFlags([]string{"-settings-dir", "s", "-library-dir", "l", "-staging-dir", "r", "-library-share", "-sim", "2"})
	if err != nil {
		t.Fatal(err)
	}
	if o.settings != "s" || o.library != "l" || o.staging != "r" || !o.libraryShare || o.sim != 2 {
		t.Errorf("parsed %+v", o)
	}
	if o.simPrefix != "SIM" {
		t.Errorf("sim prefix %q, want SIM", o.simPrefix)
	}
	o, err = parseFlags([]string{"-sim", "4", "-sim-prefix", "B"})
	if err != nil || o.simPrefix != "B" {
		t.Errorf("-sim-prefix: %+v %v", o, err)
	}
	// A share needs to be told where it is mounted.
	for _, args := range [][]string{{"-library-share"}, {"-library-share", "-library-dir", ""}} {
		if _, err := parseFlags(args); err == nil || !strings.Contains(err.Error(), "-library-dir") {
			t.Errorf("%q: err = %v, want one that asks for -library-dir", args, err)
		}
	}
	if _, err := parseFlags([]string{"-allow-unmounted-library"}); err == nil {
		t.Error("-allow-unmounted-library accepted, want an error: local mode replaced it")
	}
	// The single data dir is gone; a stale unit file must fail loudly.
	if _, err := parseFlags([]string{"-data", "/mnt/printherd"}); err == nil {
		t.Error("-data accepted, want an error")
	}
}

// logTo sends the default logger to a buffer for the rest of the test.
func logTo(t *testing.T) *bytes.Buffer {
	var b bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&b, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &b
}

func TestLibraryModes(t *testing.T) {
	notMounted := func(string) (bool, error) { return false, nil }
	isMounted := func(string) (bool, error) { return true, nil }
	cantTell := func(string) (bool, error) { return false, errors.New("no") }
	for _, c := range []struct {
		name    string
		sim     int
		share   bool
		check   func(string) (bool, error)
		offline bool
		logs    string
	}{
		{"local", 0, false, notMounted, false, "library is a local folder"},
		{"local on a mount point", 0, false, isMounted, false, "-library-share is not set"},
		{"share mounted", 0, true, isMounted, false, "library is a network share"},
		{"share, cannot tell", 0, true, cantTell, false, "library is a network share"},
		{"share not mounted", 0, true, notMounted, true, "not a mount point"},
		{"sim, share not mounted", 2, true, notMounted, true, "not a mount point"},
	} {
		logs := logTo(t)
		lib := newLibrary(options{library: t.TempDir(), sim: c.sim, libraryShare: c.share}, c.check)
		if lib.Shared() != c.share {
			t.Errorf("%s: Shared = %v", c.name, lib.Shared())
		}
		if err := lib.Available(); c.offline != errors.Is(err, library.ErrOffline) {
			t.Errorf("%s: Available = %v, want offline %v", c.name, err, c.offline)
		}
		if !strings.Contains(logs.String(), c.logs) {
			t.Errorf("%s: log %q does not say %q", c.name, logs, c.logs)
		}
		if c.name == "local" && strings.Contains(logs.String(), "level=WARN") {
			t.Errorf("a plain local folder logs a warning: %s", logs)
		}
	}
}

// A service line for a share that lost its -library-share must not go
// unnoticed: the share's mount point would silently fill the Pi's disk.
func TestLocalLibraryUnderMntWarns(t *testing.T) {
	for dir, want := range map[string]bool{
		"/mnt/printherd-library":     true,
		"/media/usb/gcode":           true,
		"/var/lib/printherd/library": false,
		"/mntx/library":              false,
	} {
		logs := logTo(t)
		newLibrary(options{library: dir}, func(string) (bool, error) { return false, nil })
		if got := strings.Contains(logs.String(), "level=WARN"); got != want {
			t.Errorf("%s: warned %v, want %v: %s", dir, got, want, logs)
		}
	}
}

func TestLibraryStagesIntoStagingDir(t *testing.T) {
	root := t.TempDir()
	o := options{library: filepath.Join(root, "share"), staging: filepath.Join(root, "staging")}
	for _, d := range []string{o.library, o.staging} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(o.library, "a.gcode"), []byte("G28\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lib := newLibrary(o, func(string) (bool, error) { return true, nil })
	s, err := lib.Stage("a.gcode")
	if err != nil {
		t.Fatal(err)
	}
	if rel, err := filepath.Rel(o.staging, s.Path()); err != nil || !filepath.IsLocal(rel) {
		t.Errorf("staged at %s, want under -staging-dir %s", s.Path(), o.staging)
	}
}

// Copies left in the staging dir by a previous run are removed at startup.
func TestRunEmptiesStagingDir(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := simDirs(t, 1)
	leftover := filepath.Join(o.staging, "job-1", "old.gcode")
	if err := os.MkdirAll(filepath.Dir(leftover), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(leftover, []byte("G28\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	listening := make(chan struct{})
	o.onListen = func(net.Addr) { close(listening) }
	done := make(chan error, 1)
	go func() { done <- run(ctx, o) }()
	select {
	case <-listening:
	case err := <-done:
		t.Fatalf("run ended early: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("run never listened")
	}
	// Nothing but the busy file, which is written after the clean-up.
	if ents, err := os.ReadDir(o.staging); err != nil || len(ents) != 1 || ents[0].Name() != library.BusyFile {
		t.Errorf("staging dir after startup: %v, %v; want only the busy file", ents, err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// With the share unmounted, nothing lands on the Pi's own disk, and
// settings (on the Pi) still load and save.
func TestUnmountedLibraryLeavesSettingsWorking(t *testing.T) {
	root := t.TempDir()
	o := options{settings: filepath.Join(root, "settings"), library: filepath.Join(root, "share"), libraryShare: true}
	for _, d := range []string{o.settings, o.library} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	lib := newLibrary(o, func(string) (bool, error) { return false, nil })
	if _, _, err := lib.Save("a.gcode", strings.NewReader("G28\n")); !errors.Is(err, library.ErrOffline) {
		t.Errorf("Save into an unmounted library = %v, want offline", err)
	}
	if entries, _ := os.ReadDir(o.library); len(entries) != 0 {
		t.Errorf("something was written into the unmounted library dir: %v", entries)
	}
	cfg, err := config.Load(o.settings)
	if err != nil || cfg.StorageMissing() {
		t.Fatalf("settings: %v, missing %v", err, cfg.StorageMissing())
	}
	if err := cfg.Update(func(c *config.Config) { c.Printers["CZPX0001"] = "A1" }); err != nil {
		t.Errorf("settings not saved while the library is offline: %v", err)
	}
}

// TestRunServesDashboardAndAPI runs the whole program with simulated
// printers and checks the wiring: login page, auth on the dashboard, the
// PrusaSlicer API with the configured key, and a start without a token.
func TestRunServesDashboardAndAPI(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs := make(chan net.Addr, 1)
	done := make(chan error, 1)
	o := simDirs(t, 2)
	o.onListen = func(a net.Addr) { addrs <- a }
	go func() { done <- run(ctx, o) }()
	var base string
	select {
	case a := <-addrs:
		base = "http://" + a.String()
	case err := <-done:
		t.Fatalf("run ended early: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("run never listened")
	}
	cfg, err := config.Load(o.settings)
	if err != nil {
		t.Fatal(err)
	}
	var key string
	cfg.View(func(c *config.Config) { key = c.APIKey })

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path, apiKey string) (int, string, http.Header) {
		t.Helper()
		req, _ := http.NewRequest("GET", base+path, nil)
		if apiKey != "" {
			req.Header.Set("X-Api-Key", apiKey)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}

	if code, body, _ := get("/login", ""); code != 200 || !strings.Contains(body, "<form") {
		t.Errorf("GET /login = %d", code)
	}
	if code, _, h := get("/", ""); code != http.StatusSeeOther || !strings.HasPrefix(h.Get("Location"), "/login") {
		t.Errorf("GET / without login = %d %s", code, h.Get("Location"))
	}
	if code, body, _ := get("/printer/SIM01/api/version", key); code != 200 || !strings.Contains(body, "OctoPrint") {
		t.Errorf("API version = %d %s", code, body)
	}
	if code, _, _ := get("/printer/SIM01/api/version", "wrong"); code != http.StatusForbidden {
		t.Errorf("API version with a wrong key = %d", code)
	}
	if code, _, _ := get("/printer/P99/api/version", key); code != http.StatusNotFound {
		t.Errorf("API version for an unknown printer = %d", code)
	}
	resp, err := client.Post(base+"/start", "application/x-www-form-urlencoded", strings.NewReader("token=x"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("POST /start without login = %d, want 401", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run did not return after cancel")
	}
}

// Two printherds linked through config.json: the main one answers
// PrusaSlicer for the other's printer with its own key, forwarding with the
// other's key.
func TestRunLinkedPis(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := func(o options) (string, chan error) {
		addrs := make(chan net.Addr, 1)
		done := make(chan error, 1)
		o.onListen = func(a net.Addr) { addrs <- a }
		go func() { done <- run(ctx, o) }()
		select {
		case a := <-addrs:
			return "http://" + a.String(), done
		case err := <-done:
			t.Fatalf("run ended early: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("run never listened")
		}
		return "", nil
	}
	key := func(dir string) string {
		cfg, err := config.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		var k string
		cfg.View(func(c *config.Config) { k = c.APIKey })
		return k
	}

	so := simDirs(t, 1)
	so.simPrefix = "B"
	satURL, satDone := start(so)

	mo := simDirs(t, 1)
	if err := os.MkdirAll(mo.settings, 0o755); err != nil {
		t.Fatal(err)
	}
	linked := `{"linked_pis":[{"label":"Pi 2","url":"` + satURL + `","api_key":"` + key(so.settings) + `"}]}`
	if err := os.WriteFile(filepath.Join(mo.settings, config.FileName), []byte(linked), 0o600); err != nil {
		t.Fatal(err)
	}
	mainURL, mainDone := start(mo)
	mainKey := key(mo.settings)

	get := func(path, k string) int {
		t.Helper()
		req, _ := http.NewRequest("GET", mainURL+path, nil)
		req.Header.Set("X-Api-Key", k)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := get("/printer/B01/api/version", mainKey); code != http.StatusOK {
		t.Errorf("Pi 2's B01 through the main Pi = %d, want 200", code)
	}
	if code := get("/printer/B01/api/version", "wrong"); code != http.StatusForbidden {
		t.Errorf("with a wrong key = %d, want 403", code)
	}
	if code := get("/printer/SIM01/api/version", mainKey); code != http.StatusOK {
		t.Errorf("the main Pi's own SIM01 = %d", code)
	}

	cancel()
	for _, d := range []chan error{mainDone, satDone} {
		select {
		case err := <-d:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("run did not return after cancel")
		}
	}
}

// brokenListener fails every Accept, as a listener whose socket died does.
type brokenListener struct{ net.Listener }

func (brokenListener) Accept() (net.Conn, error) { return nil, errors.New("listener broke") }

// A web server that stops with an error must make run return that error,
// so main exits non-zero and systemd restarts the service. With real
// printers, discovery is running and must not keep run from returning.
func TestRunExitsWhenServerFails(t *testing.T) {
	done := make(chan error, 1)
	go func() {
		done <- run(context.Background(), options{
			settings:     t.TempDir(),
			library:      t.TempDir(),
			staging:      t.TempDir(),
			listen:       "127.0.0.1:0",
			wrapListener: func(l net.Listener) net.Listener { return brokenListener{l} },
		})
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "listener broke") {
			t.Fatalf("run = %v, want the server's error", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run did not return after the web server failed")
	}
}

func TestRunRejectsSimWithPort(t *testing.T) {
	err := run(context.Background(), options{settings: t.TempDir(), library: t.TempDir(), staging: t.TempDir(),
		listen: "127.0.0.1:0", sim: 1, port: "COM5"})
	if err == nil {
		t.Fatal("run accepted -sim with -port")
	}
}

// -port runs exactly one printer, P01, on that port, and never scans USB.
func TestStartPrintersFixedPort(t *testing.T) {
	cfg, _ := config.Load(t.TempDir())
	sp := sim.New(sim.Options{})
	opened := make(chan string, 4)
	openPath := func(path string) (io.ReadWriteCloser, error) {
		opened <- path
		return sp.Open()
	}
	scan := func() ([]discovery.Device, error) {
		t.Error("discovery scanned USB with -port set")
		return nil, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := newFleet()
	defer f.closeAll()
	startPrinters(ctx, options{port: "COM5"}, f, cfg, scan, openPath)

	f.mu.Lock()
	p, n := f.printers["P01"], len(f.printers)
	f.mu.Unlock()
	if p == nil || n != 1 {
		t.Fatalf("printers %v, want only P01", f.printers)
	}
	waitState(t, p, printer.StateIdle)
	// Discovery scans as soon as it starts, so by now it would have.
	if got := <-opened; got != "COM5" {
		t.Errorf("opened %q, want COM5", got)
	}
}

// With simulated printers and the settings dir unusable, the program runs
// and the login page says settings storage is missing instead of offering
// the first-run password setup.
func TestRunStorageMissingNoFirstRunSetup(t *testing.T) {
	// A file where the settings dir should be: it cannot be created or used.
	settings := filepath.Join(t.TempDir(), "settings")
	if err := os.WriteFile(settings, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs := make(chan net.Addr, 1)
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, options{settings: settings, library: t.TempDir(), staging: t.TempDir(), sim: 2,
			listen: "127.0.0.1:0", onListen: func(a net.Addr) { addrs <- a }})
	}()
	var base string
	select {
	case a := <-addrs:
		base = "http://" + a.String()
	case err := <-done:
		t.Fatalf("run ended early: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("run never listened")
	}
	for _, path := range []string{"/login", "/"} {
		resp, err := http.Get(base + path) // follows the redirect from /
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		body := string(b)
		if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "Settings storage missing: check the settings folder.") {
			t.Errorf("GET %s = %d, want 503 saying storage is missing", path, resp.StatusCode)
		}
		if strings.Contains(body, "<form") {
			t.Errorf("GET %s shows a form with storage missing", path)
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run did not return after cancel")
	}
}
