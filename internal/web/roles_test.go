package web

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/fimarkaj/printherd/internal/config"
	"github.com/fimarkaj/printherd/internal/printer"
	"github.com/fimarkaj/printherd/internal/web/auth"
)

const adminPassword = "correct horse"

// withRealAuth puts the real session auth in front of the dashboard, with
// an admin password set.
func withRealAuth(root string, d *Deps) {
	hash, _ := bcrypt.GenerateFromPassword([]byte(adminPassword), bcrypt.MinCost)
	d.Config.Update(func(c *config.Config) { c.PasswordHash = string(hash) })
	d.Auth = auth.New(d.Config)
}

type session struct {
	f      *dashFixture
	cookie *http.Cookie
}

func (f *dashFixture) noRedirect() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (f *dashFixture) login(path string, form url.Values) *session {
	f.t.Helper()
	resp, err := f.noRedirect().PostForm(f.srv.URL+path, form)
	if err != nil {
		f.t.Fatal(err)
	}
	resp.Body.Close()
	for _, c := range resp.Cookies() {
		if c.Name == auth.CookieName && c.Value != "" {
			return &session{f, c}
		}
	}
	f.t.Fatalf("POST %s: no session cookie (status %d)", path, resp.StatusCode)
	return nil
}

func (f *dashFixture) admin() *session {
	return f.login("/login", url.Values{"password": {adminPassword}})
}
func (f *dashFixture) guest() *session { return f.login("/login/guest", nil) }

func (s *session) do(method, path string, form url.Values) (int, string) {
	s.f.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, s.f.srv.URL+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.AddCookie(s.cookie)
	resp, err := s.f.noRedirect().Do(req)
	if err != nil {
		s.f.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

var csrfRE = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func TestRolesAdminOnlyRoutes(t *testing.T) {
	f := newDash(t, withRealAuth)
	f.writeLib("del.gcode", "G28\n")
	admin, guest := f.admin(), f.guest()
	_, page := admin.do("GET", "/settings", nil)
	m := csrfRE.FindStringSubmatch(page)
	if m == nil {
		t.Fatal("no csrf token on the admin settings page")
	}
	csrf := m[1]

	routes := []struct {
		method, path string
		form         url.Values
	}{
		{"POST", "/settings", url.Values{"action": {"regenerate_key"}, "csrf": {csrf}}},
		{"POST", "/settings", url.Values{"action": {"add_link"}, "csrf": {csrf}, "label": {"Pi 2"}, "url": {"http://192.0.2.200"}, "api_key": {"k"}}},
		{"POST", "/settings", url.Values{"action": {"remove_link"}, "csrf": {csrf}, "slug": {"nope"}}},
		{"POST", "/settings", url.Values{"action": {"change_password"}, "csrf": {csrf}, "current": {"wrong"}}},
		{"POST", "/settings", url.Values{"action": {"set_direct_start"}, "csrf": {csrf}, "value": {"on"}}},
		{"POST", "/settings", url.Values{"action": {"set_guests"}, "csrf": {csrf}, "value": {"on"}}},
		{"GET", "/settings/name-printers", nil},
		{"GET", "/settings/prusaslicer-bundle.ini", nil},
		{"POST", "/printers/SIM01/rename", url.Values{"name": {"Zed"}}},
		{"POST", "/printers/SIM01/old-names/remove", url.Values{"name": {"SIM01"}}},
		{"POST", "/printers/SIM01/identify", nil},
		{"POST", "/printers/SIM01/name-me", url.Values{"name": {"SIM01"}}},
		{"POST", "/printers/SIM01/name-me/stop", nil},
		{"POST", "/name-me/stop", nil},
		{"POST", "/printers/SIM01/clear-error", nil},
		{"POST", "/printers/SIM01/restart", nil},
		{"POST", "/printers/Pi2:SIM01/clear-error", nil}, // a linked Pi's printer
		{"POST", "/printers/Pi2:SIM01/restart", nil},
		{"POST", "/printers/Pi2:SIM01/rename", url.Values{"name": {"x"}}},
		{"DELETE", "/library/files/del.gcode", nil},
	}
	for _, rt := range routes {
		name := fmt.Sprintf("%s %s %s", rt.method, rt.path, rt.form.Get("action"))
		// The guest first, so a route the admin may change cannot hide it.
		if code, _ := guest.do(rt.method, rt.path, rt.form); code != http.StatusForbidden {
			t.Errorf("guest %s = %d, want 403", name, code)
		}
		if code, body := admin.do(rt.method, rt.path, rt.form); code == http.StatusForbidden || strings.Contains(body, "login required") {
			t.Errorf("admin %s = %d %s, want it allowed", name, code, body)
		}
	}
	if _, err := os.Stat(filepath.Join(f.lib.Dir(), "del.gcode")); err == nil {
		t.Error("del.gcode survived the admin's delete")
	}
	if f.printers["SIM01"].Status().State == "" || f.name("SIM01") != "Zed" {
		t.Errorf("the admin's rename did not happen: %q", f.name("SIM01"))
	}
}

func (f *dashFixture) name(id string) string { return f.s.name(id) }

func TestGuestDeleteDoesNotDelete(t *testing.T) {
	f := newDash(t, withRealAuth)
	f.writeLib("keep.gcode", "G28\n")
	if code, _ := f.guest().do("DELETE", "/library/files/keep.gcode", nil); code != http.StatusForbidden {
		t.Fatalf("guest delete = %d", code)
	}
	if _, err := os.Stat(filepath.Join(f.lib.Dir(), "keep.gcode")); err != nil {
		t.Errorf("file gone: %v", err)
	}
	if code, _ := f.guest().do("POST", "/printers/SIM01/rename", url.Values{"name": {"Zed"}}); code != http.StatusForbidden || f.name("SIM01") != "SIM01" {
		t.Errorf("guest rename = %d, name %q", code, f.name("SIM01"))
	}
}

func TestGuestCanPrintControl(t *testing.T) {
	f := newDash(t, withRealAuth)
	st := f.guest()
	for _, p := range []string{"/", "/library", "/settings"} {
		if code, body := st.do("GET", p, nil); code != http.StatusOK {
			t.Errorf("guest GET %s = %d %s", p, code, body)
		}
	}
	// The guest's Settings page explains, and has nothing to change or
	// download: the setup file holds the API key.
	_, page := st.do("GET", "/settings", nil)
	if !strings.Contains(page, "as a guest") || strings.Contains(page, "prusaslicer-bundle.ini") || strings.Contains(page, `method="post"`) || strings.Contains(page, "regenerate_key") ||
		strings.Contains(page, "change_password") || strings.Contains(page, "add_link") || strings.Contains(page, testKey) {
		t.Errorf("guest settings page shows admin parts:\n%s", page)
	}

	// Start through the bed-clear flow, then pause, resume, cancel.

	f.writeLib("long.gcode", longGcode())
	code, body := st.do("POST", "/start/prepare", url.Values{"file": {"long.gcode"}, "printer": {"SIM01"}})
	if code != http.StatusOK {
		t.Fatalf("guest prepare = %d %s", code, body)
	}

	tok := regexp.MustCompile(`"token":"([^"]+)"`).FindStringSubmatch(body)
	if tok == nil {
		t.Fatalf("no token in %s", body)
	}
	if code, body := st.do("POST", "/start", url.Values{"token": {tok[1]}}); code != http.StatusOK {
		t.Fatalf("guest start = %d %s", code, body)
	}
	f.waitState("SIM01", printer.StatePrinting)
	for _, step := range []struct {
		action string
		want   func(printer.Snapshot) bool
	}{
		{"pause", func(s printer.Snapshot) bool { return s.Job.State == printer.JobPaused }},
		{"resume", func(s printer.Snapshot) bool { return s.Job.State == printer.JobRunning }},
		{"cancel", func(s printer.Snapshot) bool { return s.Job.State == printer.JobCancelled }},
	} {
		if code, body := st.do("POST", "/printers/SIM01/"+step.action, nil); code != http.StatusNoContent {
			t.Fatalf("guest %s = %d %s", step.action, code, body)
		}
		f.waitSnap("SIM01", step.action, step.want)
	}
}

func longGcode() string {
	var b strings.Builder
	b.WriteString("M73 P0 R42\nM109 S215\n")
	for i := range 50 {
		fmt.Fprintf(&b, "G1 X%d Y1\n", i)
	}
	return b.String()
}

// The PrusaSlicer API is key-only: no cookie, no role, and print=true still
// starts an idle printer at once, also under an old name.
func TestPrusaSlicerUploadUnchangedWithRoles(t *testing.T) {
	f := newDash(t, withRealAuth)
	if code, body := f.admin().do("POST", "/printers/SIM01/rename", url.Values{"name": {"Room7"}}); code != http.StatusNoContent && code != http.StatusOK {
		t.Fatalf("rename = %d %s", code, body)
	}
	// Old name, no cookie, the key only.
	code, v := f.apiPrint("SIM01", "part.gcode", slicedFile)
	if code != http.StatusCreated || v["effectivePrint"] != true {
		t.Fatalf("print=true under the old name = %d %v", code, v)
	}
	f.waitSnap("SIM01", "the job to finish", func(s printer.Snapshot) bool { return s.Job.State == printer.JobFinished })
	// The new name works the same on the other printer after a rename.
	code, v = f.apiPrint("SIM02", "second.gcode", slicedFile)
	if code != http.StatusCreated || v["effectivePrint"] != true {
		t.Fatalf("print=true by key = %d %v", code, v)
	}
	// A wrong key is still refused, and a guest cookie is no credential.
	req := prusaSlicerUpload(t, f.srv.URL+"/printer/SIM02/api/files/local", "wrong", "true", "", "x.gcode", []byte(slicedFile))
	req.AddCookie(f.guest().cookie)
	if code, _ := do(t, req); code != http.StatusForbidden && code != http.StatusUnauthorized {
		t.Errorf("wrong key with a guest cookie = %d", code)
	}
}

// The read-only JSON endpoints from F2 (history) and F3 (file info) feed
// the dashboard panel, Upload, Library and History pages, which guests use.
func TestGuestCanReadHistoryAndFileInfo(t *testing.T) {
	f := newDash(t, withRealAuth)
	f.writeLib("part.gcode", "G28\n")
	st := f.guest()
	for _, path := range []string{"/api/history", "/api/files/info?name=part.gcode"} {
		if code, body := st.do("GET", path, nil); code != http.StatusOK {
			t.Errorf("guest GET %s = %d %q", path, code, body)
		}
	}
}
