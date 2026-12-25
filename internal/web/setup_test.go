package web

import (
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/config"
	"github.com/fimarkaj/printherd/internal/printer"
	"github.com/fimarkaj/printherd/internal/sim"
	"github.com/fimarkaj/printherd/internal/web/auth"
)

// setupPost sends the form of a session, with the token from the setup page.
func (s *session) setupPost(path string, form url.Values) (int, string) {
	s.f.t.Helper()
	_, page := s.do("GET", "/setup", nil)
	m := csrfRE.FindStringSubmatch(page)
	if m == nil {
		s.f.t.Fatalf("no form token on /setup:\n%s", page)
	}
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf", m[1])
	return s.do("POST", path, form)
}

// stepOf is one step's part of the setup page.
func stepOf(t *testing.T, page, key string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)<details class="setup-step[^>]*id="` + key + `".*?</details>`).FindString(page)
	if m == "" {
		t.Fatalf("no step %q on the page", key)
	}
	return m
}

// openStep is the id of the one step the page shows open.
func openStep(t *testing.T, page string) string {
	t.Helper()
	m := regexp.MustCompile(`<details class="setup-step[^"]*" id="(\w+)" open>`).FindAllStringSubmatch(page, -1)
	if len(m) != 1 {
		t.Fatalf("%d steps are open, want 1", len(m))
	}
	return m[0][1]
}

func isDone(t *testing.T, page, key string) bool {
	t.Helper()
	return strings.HasPrefix(stepOf(t, page, key), `<details class="setup-step done"`)
}

const connectWarning = "Only connect a printer that is not printing. It is expected to restart when the Pi connects to it."

// noPrinters leaves the dashboard without the fixture's printers.
func noPrinters(_ string, d *Deps) { d.Printers = nil }

func (f *dashFixture) addSim(name string, opts sim.Options) *printer.Printer {
	f.t.Helper()
	p := printer.New(name, sim.New(opts).Open)
	f.t.Cleanup(p.Close)
	f.printers[name] = p
	f.s.addPrinter(name, p)
	return p
}

func (f *dashFixture) setupPage(query string) string {
	f.t.Helper()
	code, page := f.req("GET", "/setup"+query, nil, "")
	if code != http.StatusOK {
		f.t.Fatalf("GET /setup%s = %d %s", query, code, page)
	}
	return page
}

// firstRun sets the first password with the setup code and returns where the
// browser is sent, and the session.
func firstRun(f *dashFixture, login *auth.Auth, next string) (string, *session) {
	f.t.Helper()
	resp, err := f.noRedirect().PostForm(f.srv.URL+"/login", url.Values{
		"code": {login.SetupCode()}, "password": {adminPassword}, "confirm": {adminPassword}, "next": {next}})
	if err != nil {
		f.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || len(resp.Cookies()) == 0 {
		f.t.Fatalf("first password = %d", resp.StatusCode)
	}
	return resp.Header.Get("Location"), &session{f, resp.Cookies()[0]}
}

func newFirstRun(t *testing.T, opt ...func(string, *Deps)) (*dashFixture, *auth.Auth) {
	var login *auth.Auth
	f := newDash(t, append(opt, func(_ string, d *Deps) { login = auth.New(d.Config); d.Auth = login })...)
	return f, login
}

func TestSetupAfterTheFirstPassword(t *testing.T) {
	f, login := newFirstRun(t)
	to, admin := firstRun(f, login, "/")
	if to != "/setup" || !f.cfg.Setup() {
		t.Fatalf("first password leads to %q (pending %v), want /setup", to, f.cfg.Setup())
	}
	code, page := admin.do("GET", "/setup", nil)
	if code != 200 || !strings.Contains(page, "Set up your print farm") {
		t.Fatalf("GET /setup = %d", code)
	}
	// A later login goes where it always did, setup finished or not.
	resp, err := f.noRedirect().PostForm(f.srv.URL+"/login", url.Values{"password": {adminPassword}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Location"); got != "/" {
		t.Errorf("a later login leads to %q, want /", got)
	}
}

// Someone on the way to a page of their own gets that page.
func TestSetupKeepsAnAskedForPage(t *testing.T) {
	f, login := newFirstRun(t)
	if to, _ := firstRun(f, login, "/upload"); to != "/upload" || !f.cfg.Setup() {
		t.Errorf("first password with next=/upload leads to %q (pending %v)", to, f.cfg.Setup())
	}
}

// An install that already has a password is never offered the setup.
func TestUpgradedInstallSeesNoSetup(t *testing.T) {
	f := newDash(t, withRealAuth)
	admin := f.admin()
	_, page := admin.do("GET", "/", nil)
	if f.cfg.Setup() || strings.Contains(page, "Finish setting up") {
		t.Error("an upgraded install is offered the setup")
	}
	// The page is still there for someone who opens it from Settings.
	if code, _ := admin.do("GET", "/setup", nil); code != 200 {
		t.Errorf("GET /setup = %d", code)
	}
	if _, settings := admin.do("GET", "/settings", nil); !strings.Contains(settings, `href="/setup"`) {
		t.Error("Settings has no link to the setup page")
	}
}

// A password set again after a reset.
func TestSetupAfterAPasswordReset(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(*config.Config)
		want    string
	}{
		"named printers":      {func(c *config.Config) { c.Printers["CZPX1234"] = "7" }, "/"},
		"setup was finished":  {func(c *config.Config) { off := false; c.SetupPending = &off }, "/"},
		"setup still pending": {func(c *config.Config) { on := true; c.SetupPending = &on }, "/setup"},
		"nothing named yet":   {func(*config.Config) {}, "/setup"},
	} {
		t.Run(name, func(t *testing.T) {
			f, login := newFirstRun(t, func(_ string, d *Deps) { d.Config.Update(tc.prepare) })
			if to, _ := firstRun(f, login, "/"); to != tc.want {
				t.Errorf("leads to %q, want %q", to, tc.want)
			}
		})
	}
}

func TestSetupRoles(t *testing.T) {
	f := newDash(t, withRealAuth)
	on := true
	f.cfg.Update(func(c *config.Config) { c.SetupPending = &on })

	resp, err := f.noRedirect().Get(f.srv.URL + "/setup")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login?next=") {
		t.Errorf("logged out: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	guest := f.guest()
	for method, path := range map[string]string{"GET": "/setup", "POST": "/setup/finish"} {
		if code, body := guest.do(method, path, url.Values{}); code != http.StatusForbidden || !strings.HasPrefix(body, "Admin only.") {
			t.Errorf("guest %s %s = %d %s", method, path, code, body)
		}
	}
	if code, _ := guest.do("POST", "/setup/slicer", url.Values{}); code != http.StatusForbidden {
		t.Errorf("guest POST /setup/slicer = %d", code)
	}
	if _, page := guest.do("GET", "/", nil); strings.Contains(page, "Finish setting up") {
		t.Error("a guest sees the setup bar")
	}
	if !f.cfg.Setup() {
		t.Error("a refused request ended the setup")
	}
}

func TestSetupPostsNeedTheTokenAndTheSameSite(t *testing.T) {
	f := newDash(t, withRealAuth)
	on := true
	f.cfg.Update(func(c *config.Config) { c.SetupPending = &on })
	admin := f.admin()
	for _, path := range []string{"/setup/finish", "/setup/slicer"} {
		for _, token := range []string{"", "wrong"} {
			code, body := admin.do("POST", path, url.Values{"csrf": {token}, "all": {"1"}, "model": {"mk3"}, "nozzle": {"0.4"}})
			if code != http.StatusForbidden || !strings.Contains(body, "form token") {
				t.Errorf("POST %s with token %q = %d %s", path, token, code, body)
			}
		}
		req, _ := http.NewRequest("POST", f.srv.URL+path, nil)
		req.Header.Set("Origin", "http://other.example")
		req.AddCookie(admin.cookie)
		if code, body := do(t, req); code != http.StatusForbidden || !strings.Contains(body, "Cross-site") {
			t.Errorf("cross-site POST %s = %d %s", path, code, body)
		}
	}
	var saved int
	f.cfg.View(func(c *config.Config) { saved = len(c.SlicerProfiles) })
	if !f.cfg.Setup() || saved != 0 {
		t.Errorf("a refused POST changed something: pending %v, %d choices", f.cfg.Setup(), saved)
	}
}

// The setup page is offered after the first password only. No text may
// say that it opens by itself after an update.
func TestSetupTextsPromiseNothingAfterAnUpdate(t *testing.T) {
	f, login := newFirstRun(t)
	_, admin := firstRun(f, login, "/")
	promise := regexp.MustCompile(`(?i)after (an|each|every) (update|upgrade)|opens? (by itself|automatically)`)
	for _, path := range []string{"/", "/settings", "/setup"} {
		_, page := admin.do("GET", path, nil)
		if m := promise.FindString(page); m != "" {
			t.Errorf("%s says %q", path, m)
		}
	}
}

// Finish and the bar's dismiss button are the same request.
func TestSetupFinishAndTheDashboardBar(t *testing.T) {
	f, login := newFirstRun(t)
	_, admin := firstRun(f, login, "/")
	_, page := admin.do("GET", "/", nil)
	if !strings.Contains(page, "Finish setting up") || !strings.Contains(page, `action="/setup/finish"`) {
		t.Fatal("the dashboard has no setup bar")
	}
	// The token in the bar's form is the one that works.
	m := csrfRE.FindStringSubmatch(page)
	if m == nil {
		t.Fatal("no token in the bar")
	}
	code, body := admin.do("POST", "/setup/finish", url.Values{"csrf": {m[1]}})
	if code != http.StatusSeeOther {
		t.Fatalf("finish = %d %s", code, body)
	}
	if f.cfg.Setup() {
		t.Error("still pending after finish")
	}
	if _, page := admin.do("GET", "/", nil); strings.Contains(page, "Finish setting up") {
		t.Error("the bar is still there")
	}
}

func TestSetupWithNoPrinters(t *testing.T) {
	f := newDash(t, noPrinters)
	page := f.setupPage("")
	find := stepOf(t, page, "find")
	for _, want := range []string{"No printer found yet", "switched on", "USB data cable", "only charge", "blocks the 5 V line", "gets its power from the cable", "MK3, MK3S and MK3S+", "Skip this step"} {
		if !strings.Contains(find, want) {
			t.Errorf("find step does not say %q", want)
		}
	}
	if w, plug := strings.Index(find, connectWarning), strings.Index(find, "Plug one into the Pi"); w < 0 || plug < w {
		t.Errorf("the warning (%d) does not come before the plug-in instruction (%d)", w, plug)
	}
	if !strings.Contains(stepOf(t, page, "slicer"), "A printer added later needs a new download and import.") {
		t.Error("nothing about printers added later")
	}
	if openStep(t, page) != "find" || isDone(t, page, "find") || isDone(t, page, "name") || isDone(t, page, "slicer") {
		t.Error("with no printers the first step is the one to do, and none is done")
	}
	slicer := stepOf(t, page, "slicer")
	if !regexp.MustCompile(`id="slicer-form"[^>]* hidden`).MatchString(slicer) {
		t.Error("offers a setup file with no printer in it")
	}
	// Every step can be reached.
	for _, key := range setupSteps {
		if got := openStep(t, f.setupPage("?step="+key)); got != key {
			t.Errorf("?step=%s opens %s", key, got)
		}
	}
	if got := openStep(t, f.setupPage("?step=<script>")); got != "find" {
		t.Errorf("an unknown step opens %s", got)
	}
}

func TestSetupWithOnePrinter(t *testing.T) {
	f := newDash(t, noPrinters)
	f.addSim("unnamed-AB12", simOpts)
	f.waitState("unnamed-AB12", printer.StateIdle)
	page := f.setupPage("")
	if !isDone(t, page, "find") || openStep(t, page) != "name" {
		t.Error("one connected printer: finding is done and naming is next")
	}
	if !strings.Contains(stepOf(t, page, "find"), "Connected and free") || !strings.Contains(page, "1 printer still has an automatic name") {
		t.Error("the printer or its missing name is not shown")
	}
	if !strings.Contains(page, `href="/settings/name-printers?from=setup"`) {
		t.Error("no link to the naming page")
	}
	if !regexp.MustCompile(`class="same"[^>]* hidden disabled`).MatchString(page) {
		t.Error("one printer needs no choice for all")
	}
}

func TestSetupWithFivePrinters(t *testing.T) {
	f := newDash(t) // SIM01, SIM02 and an unnamed one
	for _, n := range []string{"SIM03", "SIM04"} {
		f.addSim(n, simOpts)
		f.waitState(n, printer.StateIdle)
	}
	page := f.setupPage("")
	if !strings.Contains(page, "5 printers found") || !strings.Contains(page, "1 printer still has an automatic name") {
		t.Errorf("wrong counts:\n%s", page)
	}
	find := stepOf(t, page, "find")
	if w, list := strings.Index(find, connectWarning), strings.Index(find, `<ul class="found">`); w < 0 || list < w {
		t.Error("the warning is not shown with the list of printers")
	}
	if n := strings.Count(find, `<li class="ok">`); n != 5 {
		t.Errorf("%d printers listed, want 5", n)
	}
	if n := strings.Count(page, `<select name="model:`); n != 5 {
		t.Errorf("%d model lists, want 5", n)
	}
	if regexp.MustCompile(`class="same"[^>]* hidden`).MatchString(page) || !strings.Contains(page, `id="same-all" checked`) {
		t.Error("the choice for all is not offered")
	}
}

// A switched-off MK3 shows up on USB and sends nothing.
func TestSetupSwitchedOffPrinter(t *testing.T) {
	f := newDash(t, noPrinters)
	// What the printer actor reports once no "start" came.
	text, ok := printerText(printer.Snapshot{State: printer.StateError, Cause: printer.CauseNoAnswer})
	if ok || text != "No answer. Is the printer switched on?" {
		t.Errorf("error state: %q %v", text, ok)
	}
	if text, ok = printerText(printer.Snapshot{State: printer.StateConnecting, Cause: printer.CauseNoAnswer}); ok || !strings.HasPrefix(text, "No answer") {
		t.Errorf("while trying again: %q %v", text, ok)
	}
	// A printer that stays in "connecting" is not counted as found and fine.
	f.addSim("P1", sim.Options{Second: time.Hour, BootDelay: time.Hour})
	page := f.setupPage("")
	if isDone(t, page, "find") || !strings.Contains(page, "1 not answering") || !strings.Contains(page, "USB data cable") {
		t.Errorf("a silent printer counts as done:\n%s", stepOf(t, page, "find"))
	}
}

// What the script fetches again changes when a printer appears.
func TestSetupPrinterAppearsWhileThePageIsOpen(t *testing.T) {
	f := newDash(t, noPrinters)
	sig := regexp.MustCompile(`data-sig="([^"]*)"`)
	before := f.setupPage("")
	if m := sig.FindStringSubmatch(before); m == nil || m[1] != "" || !strings.Contains(before, `data-announce="No printer found yet"`) {
		t.Fatal("unexpected empty page")
	}
	f.addSim("P1", simOpts)
	f.waitState("P1", printer.StateIdle)
	after := f.setupPage("")
	if !strings.Contains(after, `data-announce="1 printer found"`) || !isDone(t, after, "find") {
		t.Error("the new printer is not on the page")
	}
	if m := sig.FindStringSubmatch(after); m == nil || m[1] != "P1=P1;" {
		t.Errorf("signature = %v", m)
	}
}

// The steps come from what is true: the same after a reload or elsewhere.
func TestSetupReloadInTheMiddle(t *testing.T) {
	f := newDash(t)
	if code, _ := f.rename(f.unnamed, "3"); code != http.StatusNoContent {
		t.Fatal("rename")
	}
	page := f.setupPage("")
	if !isDone(t, page, "find") || !isDone(t, page, "name") || isDone(t, page, "slicer") || openStep(t, page) != "slicer" {
		t.Errorf("after naming, PrusaSlicer is next; open: %s", openStep(t, page))
	}
	code, body := f.form("/setup/slicer", url.Values{"all": {"1"}, "model": {"mk3"}, "nozzle": {"0.6"}})
	if code != 200 || !strings.Contains(body, "physical_printer:") {
		t.Fatalf("download = %d %s", code, body)
	}
	page = f.setupPage("")
	if !isDone(t, page, "slicer") || openStep(t, page) != "print" || isDone(t, page, "print") {
		t.Errorf("after the download the first print is next; open: %s", openStep(t, page))
	}
	if page != f.setupPage("") {
		t.Error("a reload shows something else")
	}
}

func TestSetupSlicerChoices(t *testing.T) {
	f := newDash(t)
	f.cfg.Update(func(c *config.Config) { c.APIKey = testKey })
	presets := func(ini string) map[string]string {
		_, secs := parseINI(t, ini)
		out := map[string]string{}
		for name, sec := range secs {
			if sec["preset_names"] != `"`+sec["preset_name"]+`"` {
				t.Errorf("%s: preset_names %q and preset_name %q differ", name, sec["preset_names"], sec["preset_name"])
			}
			out[strings.TrimPrefix(name, "physical_printer:Farm ")] = sec["preset_name"]
		}
		return out
	}
	// One choice each. The unnamed printer is left as it is.
	code, body := f.form("/setup/slicer", url.Values{
		"model:SIM01": {"mk3"}, "nozzle:SIM01": {"0.8"},
		"model:SIM02": {"mk3s"}, "nozzle:SIM02": {"0.25"},
	})
	if code != 200 {
		t.Fatalf("download = %d %s", code, body)
	}
	want := map[string]string{
		"SIM01": "Original Prusa i3 MK3 0.8 nozzle", "SIM02": "Original Prusa i3 MK3S & MK3S+ 0.25 nozzle",
		f.unnamed: "Original Prusa i3 MK3S & MK3S+",
	}
	for name, p := range presets(body) {
		if want[name] != p {
			t.Errorf("%s: %q, want %q", name, p, want[name])
		}
	}
	// A later download from Settings uses it too, also after a rename.
	if code, _ := f.rename("SIM01", "9"); code != http.StatusNoContent {
		t.Fatal("rename")
	}
	_, body = f.req("GET", "/settings/prusaslicer-bundle.ini", nil, "")
	if got := presets(body); got["9"] != want["SIM01"] || got["SIM02"] != want["SIM02"] {
		t.Errorf("Settings download = %v", got)
	}
	page := f.setupPage("?step=slicer")
	if !regexp.MustCompile(`(?s)name="model:SIM01"><option value="mk3" selected`).MatchString(page) || strings.Contains(page, `id="same-all" checked`) {
		t.Error("the page does not show the saved, differing choices")
	}

	// Refused choices save nothing.
	for _, form := range []url.Values{
		{"all": {"1"}, "model": {"mk4"}, "nozzle": {"0.4"}},
		{"all": {"1"}, "model": {"mk3"}, "nozzle": {"0.5"}},
		{"all": {"1"}},
		{"model:SIM01": {"mk3s"}, "nozzle:SIM01": {"0.4"}, "model:SIM02": {"mk3"}, "nozzle:SIM02": {"x\n[y]"}},
		{"model:SIM01": {"mk3s"}},
	} {
		if code, body := f.form("/setup/slicer", form); code != http.StatusBadRequest {
			t.Errorf("%v = %d %s", form, code, body)
		}
	}
	_, body = f.req("GET", "/settings/prusaslicer-bundle.ini", nil, "")
	if got := presets(body); got["9"] != want["SIM01"] || got["SIM02"] != want["SIM02"] {
		t.Errorf("a refused form changed the choices: %v", got)
	}
}

// The page shows where the file will point, and never the API key.
func TestSetupAddressAndNoKey(t *testing.T) {
	f := newDash(t)
	f.cfg.Update(func(c *config.Config) { c.APIKey = testKey })
	f.s.addrs = func() []string { return []string{"192.0.2.20"} }
	get := func(host string) string {
		req, _ := http.NewRequest("GET", f.srv.URL+"/setup", nil)
		req.Header.Set("X-Test-Auth", "ok")
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	page := get("printherd.local:8080")
	for _, want := range []string{"<code>http://printherd.local:8080</code>", "do not work on every Windows computer", "You are using a <code>.local</code> name now.",
		`<a href="http://192.0.2.20:8080/setup?step=slicer#slicer">http://192.0.2.20:8080</a>`, "delete the file", "Import Config Bundle"} {
		if !strings.Contains(strings.ToLower(page), strings.ToLower(want)) {
			t.Errorf("page does not have %q", want)
		}
	}
	if strings.Contains(page, testKey) {
		t.Error("the setup page shows the API key")
	}
	if page = get("192.0.2.20"); strings.Contains(page, `class="links"`) {
		t.Error("links to the address already in use")
	}
	if page = get("localhost:8080"); !strings.Contains(page, "only works on this computer") {
		t.Error("no warning about localhost")
	}
}

func TestSetupLinkedPisUseTheDefault(t *testing.T) {
	f, _ := newLinked(t)
	page := f.setupPage("?step=slicer")
	if !strings.Contains(page, "Printers on linked Pis are set up as MK3S or MK3S+") {
		t.Error("no word about linked Pis")
	}
}

func TestNamingPageLeadsBackToSetup(t *testing.T) {
	f := newDash(t)
	_, page := f.req("GET", "/settings/name-printers?from=setup", nil, "")
	if !strings.Contains(page, `href="/setup?step=name"`) || !strings.Contains(page, ">Back to setup</a>") {
		t.Error("opened from setup, the naming page does not lead back")
	}
	for _, q := range []string{"", "?from=http://other.example/", "?from=/history"} {
		_, page = f.req("GET", "/settings/name-printers"+q, nil, "")
		if strings.Contains(page, "/setup") || strings.Contains(page, "other.example") || !strings.Contains(page, "Back to the dashboard") {
			t.Errorf("naming page%s leads somewhere else", q)
		}
	}
}

// The first print counts once one has finished.
func TestSetupFirstPrintDoneFromHistory(t *testing.T) {
	f := newDash(t)
	if isDone(t, f.setupPage(""), "print") {
		t.Fatal("done without a print")
	}
	f.s.recordJob("SIM01", printer.JobRecord{File: "a.gcode", State: printer.JobFailed, Started: time.Now(), Ended: time.Now()})
	if isDone(t, f.setupPage(""), "print") {
		t.Error("a failed print counts")
	}
	f.s.recordJob("SIM01", printer.JobRecord{File: "a.gcode", State: printer.JobFinished, Started: time.Now(), Ended: time.Now()})
	if !isDone(t, f.setupPage(""), "print") {
		t.Error("a finished print does not count")
	}
}
