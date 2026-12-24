package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/config"
	"github.com/fimarkaj/printherd/internal/printer"
	"github.com/fimarkaj/printherd/internal/sim"
)

// Renaming works for every printer in every state, and the name it leaves
// stays as an old name that PrusaSlicer URLs still resolve.

func (f *dashFixture) removeOld(id, name string) (int, string) {
	f.t.Helper()
	form := url.Values{"name": {name}}.Encode()
	return f.req("POST", "/printers/"+url.PathEscape(id)+"/old-names/remove", strings.NewReader(form), "application/x-www-form-urlencoded")
}

func (f *dashFixture) oldNames(id string) []string { return (&Server{s: f.s}).OldNames(id) }

func TestRenameNamedPrinterMidPrintKeepsOldName(t *testing.T) {
	f := newDash(t)
	f.startLongJob("SIM01")
	if code, body := f.rename("SIM01", "7"); code != http.StatusNoContent {
		t.Fatalf("rename mid-print = %d %s, want 204", code, body)
	}
	if n := f.s.name("SIM01"); n != "7" {
		t.Errorf("name = %q, want 7", n)
	}
	if got := f.oldNames("SIM01"); !reflect.DeepEqual(got, []string{"SIM01"}) {
		t.Errorf("old names = %v, want [SIM01]", got)
	}
	// The print is not disturbed.
	if s := f.printers["SIM01"].Status(); s.State != printer.StatePrinting {
		t.Errorf("state after rename = %s, want printing", s.State)
	}
	// Controls still reach the printer by its id, and the card shows the
	// new name.
	if code, _ := f.post("/printers/SIM01/pause"); code != http.StatusNoContent {
		t.Errorf("pause after rename = %d, want 204", code)
	}
	_, page := f.req("GET", "/", nil, "")
	if !strings.Contains(page, ">7</h2>") {
		t.Error("dashboard does not show the name 7")
	}
}

func TestRenameSavesOldNamesToConfig(t *testing.T) {
	f := newDash(t)
	// The printer with a config key: both its name and old names are saved
	// under that key. A rename twice keeps both old names.
	for _, n := range []string{"3", "A9"} {
		if code, body := f.rename(f.unnamed, n); code != http.StatusNoContent {
			t.Fatalf("rename to %s = %d %s", n, code, body)
		}
	}
	reloaded, err := config.Load(f.cfg.Dir())
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Printers["CZPX1234"]; got != "A9" {
		t.Errorf("saved name = %q, want A9", got)
	}
	if got, want := reloaded.OldNames["CZPX1234"], []string{f.unnamed, "3"}; !reflect.DeepEqual(got, want) {
		t.Errorf("saved old names = %v, want %v", got, want)
	}
	// A printer the config has no key for (a simulated one) is saved under
	// its id, so its old names survive too.
	if code, _ := f.rename("SIM01", "1"); code != http.StatusNoContent {
		t.Fatal("rename SIM01")
	}
	reloaded, _ = config.Load(f.cfg.Dir())
	if got := reloaded.OldNames["SIM01"]; !reflect.DeepEqual(got, []string{"SIM01"}) {
		t.Errorf("old names of SIM01 saved as %v", got)
	}
}

func TestRenamePlainNumbers(t *testing.T) {
	f := newDash(t)
	for _, n := range []string{"1", "7", "12", "007"} {
		if code, body := f.rename("SIM01", n); code != http.StatusNoContent {
			t.Errorf("rename to %q = %d %s, want 204", n, code, body)
		}
	}
	// The same name again changes nothing.
	if code, _ := f.rename("SIM01", "007"); code != http.StatusNoContent {
		t.Error("renaming to the current name should be a no-op")
	}
	if got := f.oldNames("SIM01"); !reflect.DeepEqual(got, []string{"SIM01", "1", "7", "12"}) {
		t.Errorf("old names = %v", got)
	}
}

func TestRenameClashRules(t *testing.T) {
	f := newDash(t)
	// Another printer's current name, any case.
	for _, n := range []string{"SIM02", "sim02"} {
		code, body := f.rename("SIM01", n)
		if code != http.StatusConflict || !strings.Contains(body, "is already used by another printer") {
			t.Errorf("rename to %q = %d %q, want 409 already used", n, code, body)
		}
	}
	// Another printer's old name.
	if code, _ := f.rename("SIM02", "5"); code != http.StatusNoContent {
		t.Fatal("rename SIM02")
	}
	for _, n := range []string{"SIM02", "sim02"} {
		code, body := f.rename("SIM01", n)
		if want := "SIM02 is still an old name of 5; remove it in Settings first."; code != http.StatusConflict || body != want+"\n" {
			t.Errorf("rename to %q = %d %q, want 409 %q", n, code, body, want)
		}
	}
	// A name in config.json for a printer that is not on the dashboard
	// (unplugged), current or old.
	f.cfg.Update(func(c *config.Config) {
		c.Printers["GONE"] = "8"
		c.OldNames = map[string][]string{"GONE": {"A8"}}
	})
	if code, _ := f.rename("SIM01", "8"); code != http.StatusConflict {
		t.Errorf("rename to an unplugged printer's name = %d, want 409", code)
	}
	if code, body := f.rename("SIM01", "a8"); code != http.StatusConflict || !strings.Contains(body, "A8 is still an old name of 8") {
		t.Errorf("rename to an unplugged printer's old name = %d %q, want 409", code, body)
	}
	if n := f.s.name("SIM01"); n != "SIM01" {
		t.Errorf("a refused rename changed the name to %q", n)
	}
	// Bad names are 400, unknown printers 404.
	if code, _ := f.rename("SIM01", "unnamed-abc"); code != http.StatusBadRequest {
		t.Errorf("rename to unnamed-abc = %d, want 400", code)
	}
	if code, _ := f.rename("NOPE", "9"); code != http.StatusNotFound {
		t.Errorf("rename of an unknown printer = %d, want 404", code)
	}
}

func TestRenameBackToOwnOldName(t *testing.T) {
	f := newDash(t)
	f.rename("SIM01", "4")
	if code, body := f.rename("SIM01", "sim01"); code != http.StatusNoContent {
		t.Fatalf("rename back = %d %s, want 204", code, body)
	}
	if got := f.oldNames("SIM01"); !reflect.DeepEqual(got, []string{"4"}) {
		t.Errorf("old names after going back = %v, want [4]", got)
	}
	if n := f.s.name("SIM01"); n != "sim01" {
		t.Errorf("name = %q, want sim01 as typed", n)
	}
	srv := &Server{s: f.s}
	for _, n := range []string{"sim01", "4"} {
		if cur, ok := srv.Resolve(n); !ok || cur != "sim01" {
			t.Errorf("Resolve(%q) = %q, %v; want sim01", n, cur, ok)
		}
	}
	if srv.HasPrinter("SIM01") {
		t.Error("the old spelling SIM01 should not resolve: it is neither a name nor an old name now")
	}
}

func TestRemoveOldName(t *testing.T) {
	f := newDash(t)
	f.rename(f.unnamed, "6")
	f.rename(f.unnamed, "9")
	if code, body := f.removeOld(f.unnamed, "6"); code != http.StatusNoContent {
		t.Fatalf("remove = %d %s", code, body)
	}
	if got := f.oldNames(f.unnamed); !reflect.DeepEqual(got, []string{f.unnamed}) {
		t.Errorf("old names = %v", got)
	}
	reloaded, _ := config.Load(f.cfg.Dir())
	if got := reloaded.OldNames["CZPX1234"]; !reflect.DeepEqual(got, []string{f.unnamed}) {
		t.Errorf("saved old names = %v", got)
	}
	// 6 is free now: another printer may take it.
	if code, body := f.rename("SIM01", "6"); code != http.StatusNoContent {
		t.Errorf("rename to a removed old name = %d %s, want 204", code, body)
	}
	if code, _ := f.removeOld(f.unnamed, "6"); code != http.StatusNotFound {
		t.Errorf("removing an old name twice = %d, want 404", code)
	}
	// Removing the last one drops the key from config.json.
	f.removeOld(f.unnamed, f.unnamed)
	reloaded, _ = config.Load(f.cfg.Dir())
	if _, ok := reloaded.OldNames["CZPX1234"]; ok {
		t.Errorf("empty old names still saved: %v", reloaded.OldNames)
	}
	if code, _ := f.removeOld("NOPE", "x"); code != http.StatusNotFound {
		t.Errorf("remove on an unknown printer = %d, want 404", code)
	}
}

func TestOldNameRoutesNeedLoginAndSameOrigin(t *testing.T) {
	f := newDash(t)
	f.rename("SIM01", "2")
	req, _ := http.NewRequest("POST", f.srv.URL+"/printers/SIM01/old-names/remove", strings.NewReader("name=SIM01"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("without login = %d, want 303 to /login", resp.StatusCode)
	}
	req, _ = http.NewRequest("POST", f.srv.URL+"/printers/SIM01/old-names/remove", strings.NewReader("name=SIM01"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Test-Auth", "ok")
	req.Header.Set("Origin", "http://evil.example")
	if code, _ := do(t, req); code != http.StatusForbidden {
		t.Errorf("cross-site remove = %d, want 403", code)
	}
	if got := f.oldNames("SIM01"); !reflect.DeepEqual(got, []string{"SIM01"}) {
		t.Errorf("old names changed by refused requests: %v", got)
	}
}

// What PrusaSlicer profiles already use keeps working after a rename.
func TestPrusaSlicerOldNameAfterRename(t *testing.T) {
	f := newDash(t)
	f.waitState("SIM01", printer.StateIdle)
	if code, body := f.rename("SIM01", "9"); code != http.StatusNoContent {
		t.Fatalf("rename = %d %s", code, body)
	}

	// Upload to the old name: accepted, and the file is ready on the new name.
	req := prusaSlicerUpload(t, f.srv.URL+"/printer/SIM01/api/files/local", testKey, "true", "", "cut.gcode", []byte("G28\n"))
	if code, body := do(t, req); code != http.StatusCreated {
		t.Fatalf("upload to the old name = %d %s, want 201", code, body)
	}
	if ready, ok := f.lib.Ready("9"); !ok || ready != "cut.gcode" {
		t.Errorf("Ready(9) = %q, %v; want cut.gcode", ready, ok)
	}
	if ready, ok := f.lib.Ready("SIM01"); ok {
		t.Errorf("Ready(SIM01) = %q: the file was keyed by the old name", ready)
	}
	// The version check PrusaSlicer's Test button sends.
	if code, _ := do(t, versionReq(t, f.srv.URL+"/printer/SIM01/api/version", testKey)); code != http.StatusOK {
		t.Errorf("version through the old name = %d, want 200", code)
	}

	// Upload and print through the old name starts the (idle) printer.
	code, v := f.apiPrint("SIM01", "part.gcode", slicedFile)
	if code != http.StatusCreated || v["effectivePrint"] != true {
		t.Fatalf("upload and print through the old name = %d %v, want 201 and started", code, v)
	}
	s := f.waitSnap("SIM01", "the job to finish", func(s printer.Snapshot) bool { return s.Job.State == printer.JobFinished })
	if s.Job.File != "part.gcode" {
		t.Errorf("job file %q", s.Job.File)
	}
	if _, ok := f.lib.Ready("9"); ok {
		t.Error("a started file was left ready on the new name (and cut.gcode with it)")
	}
	// The new name works too.
	if code, _ := f.apiPrint("9", "again.gcode", slicedFile); code != http.StatusCreated {
		t.Errorf("upload to the new name = %d, want 201", code)
	}

	// Once the old name is removed it is unknown, as for any unknown name.
	if code, body := f.removeOld("SIM01", "SIM01"); code != http.StatusNoContent {
		t.Fatalf("remove = %d %s", code, body)
	}
	req = prusaSlicerUpload(t, f.srv.URL+"/printer/SIM01/api/files/local", testKey, "false", "", "x.gcode", []byte("G28\n"))
	if code, _ := do(t, req); code != http.StatusNotFound {
		t.Errorf("upload to a removed old name = %d, want 404", code)
	}
	if code, _ := do(t, versionReq(t, f.srv.URL+"/printer/SIM01/api/version", testKey)); code != http.StatusNotFound {
		t.Errorf("version through a removed old name = %d, want 404", code)
	}
}

// Old names are loaded from config.json when a printer is added, so they
// survive a restart; the name the printer was started with is the current
// one.
func TestOldNamesLoadedAtStart(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Update(func(c *config.Config) {
		c.Printers["KEY1"] = "7"
		c.OldNames = map[string][]string{"KEY1": {"A1", "unnamed-key1", "7"}}
	})
	sp := sim.New(simOpts)
	p := printer.New("7", sp.Open)
	t.Cleanup(p.Close)
	srv := New(Deps{Printers: map[string]*printer.Printer{"7": p}, Config: cfg})
	if got := srv.OldNames("7"); !reflect.DeepEqual(got, []string{"A1", "unnamed-key1"}) {
		t.Errorf("old names = %v, want [A1 unnamed-key1] (not the current name)", got)
	}
	if cur, ok := srv.Resolve("A1"); !ok || cur != "7" {
		t.Errorf("Resolve(A1) = %q, %v; want 7", cur, ok)
	}
	if srv.HasPrinter("A2") {
		t.Error("HasPrinter(A2) for a name nobody had")
	}
}

// A config from before old_names: loading and saving it changes nothing but
// the order of the fields, and adds the settings that are new since.
func TestConfigWithoutOldNamesRoundTrips(t *testing.T) {
	dir := t.TempDir()
	orig := `{
  "printers": {"CZPX0001": "A1", "CZPX0002": "A2", "CZPX0003": "A3"},
  "password_hash": "$2a$10$abcdefghijklmnopqrstuuABCDEFGHIJKLMNOPQRSTUVWXYZ0123",
  "api_key": "0123456789ABCDEF0123456789ABCDEF",
  "session_secret": "c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0MTI="
}`
	path := filepath.Join(dir, config.FileName)
	if err := os.WriteFile(path, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	f := newDashWith(t, cfg, "CZPX0001", "A1")
	if code, body := f.rename("A1", "1"); code != http.StatusNoContent {
		t.Fatalf("rename = %d %s", code, body)
	}
	b, _ := os.ReadFile(path)
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	json.Unmarshal([]byte(orig), &want)
	want["printers"].(map[string]any)["CZPX0001"] = "1"
	want["allow_direct_start"], want["allow_students"] = true, true
	want["on_by_upgrade"] = []any{"allow_direct_start", "allow_students"}
	want["old_names"] = map[string]any{"CZPX0001": []any{"A1"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("config.json after the rename:\n got %v\nwant %v", got, want)
	}
}

// newDashWith is a dashboard with one simulated printer, started under
// name and found in cfg under key.
func newDashWith(t *testing.T, cfg *config.Config, key, name string) *dashFixture {
	t.Helper()
	sp := sim.New(simOpts)
	p := printer.New(name, sp.Open)
	t.Cleanup(p.Close)
	s, h := newServer(Deps{Printers: map[string]*printer.Printer{name: p}, Config: cfg})
	f := &dashFixture{t: t, s: s, cfg: cfg, sims: map[string]*sim.Printer{name: sp}, printers: map[string]*printer.Printer{name: p}}
	f.srv = httptest.NewServer(h)
	t.Cleanup(f.srv.Close)
	f.waitState(name, printer.StateIdle)
	return f
}
