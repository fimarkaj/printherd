package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/fimarkaj/printherd/internal/config"
)

// A config.json written before roles existed loads as it is: its password
// is the admin password, no first-run screen, and an old v1 cookie is admin.
func TestLegacyConfigLogsInAsAdmin(t *testing.T) {
	dir := t.TempDir()
	hash, _ := bcrypt.GenerateFromPassword([]byte(testPassword), bcrypt.MinCost)
	secret := []byte("0123456789abcdef0123456789abcdef")
	legacy, _ := json.Marshal(map[string]any{
		"printers": map[string]string{}, "password_hash": string(hash),
		"api_key": "oldkey", "session_secret": secret,
	})
	if err := os.WriteFile(filepath.Join(dir, "config.json"), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := New(cfg)
	if !a.hasPassword() {
		t.Fatal("the stored password was not kept")
	}
	root := http.NewServeMux()
	root.Handle("/login", a.Routes())
	root.Handle("/", a.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(string(RoleFrom(r.Context()))))
	})))
	rec := httptest.NewRecorder()
	root.ServeHTTP(rec, httptest.NewRequest("GET", "/login", nil))
	if strings.Contains(rec.Body.String(), "Set a password") || !strings.Contains(rec.Body.String(), "Log in") {
		t.Errorf("a config with a password shows the first-run screen:\n%s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/login", strings.NewReader(url.Values{"password": {testPassword}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "10.0.0.1:1"
	root.ServeHTTP(rec, req)
	c := sessionCookie(t, rec)
	if !strings.HasPrefix(c.Value, "v1.") {
		t.Errorf("admin cookie %q does not use the v1 format", c.Value)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(c)
	root.ServeHTTP(rec, req)
	if rec.Body.String() != "admin" {
		t.Errorf("role after the old password login = %q", rec.Body.String())
	}
}

func TestGuestLogin(t *testing.T) {
	f := newFixture(t, testPassword)
	f.h.(*http.ServeMux).Handle("/login/guest", f.a.Routes())
	rec := f.do("POST", "/login/guest", url.Values{"next": {"/settings"}}, nil, "")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings" {
		t.Fatalf("guest login: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	c := sessionCookie(t, rec)
	if rec := f.do("GET", "/", nil, c, ""); rec.Code != 200 {
		t.Errorf("guest GET / = %d", rec.Code)
	}
	// The guest's Settings page has no form and no setup file, and the
	// guest cannot post.
	rec = f.do("GET", "/settings", nil, c, "")
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "regenerate_key") || strings.Contains(rec.Body.String(), "prusaslicer-bundle.ini") {
		t.Errorf("guest settings page: %d\n%s", rec.Code, rec.Body.String())
	}
	for _, action := range []string{"regenerate_key", "add_link", "remove_link", "change_password", "set_direct_start", "set_guests"} {
		rec := f.do("POST", "/settings", url.Values{"action": {action}, "csrf": {f.csrf(c)}}, c, "")
		if rec.Code != http.StatusForbidden {
			t.Errorf("guest POST /settings %s = %d, want 403", action, rec.Code)
		}
	}
	// A guest can still go to the admin login.
	if rec := f.do("GET", "/login", nil, c, ""); rec.Code != 200 {
		t.Errorf("guest GET /login = %d, want the login page", rec.Code)
	}
}

func TestGuestLoginNeedsAnAdminPassword(t *testing.T) {
	f := newFixture(t, "")
	f.h.(*http.ServeMux).Handle("/login/guest", f.a.Routes())
	rec := f.do("POST", "/login/guest", nil, nil, "")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("guest login on first run: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == CookieName && c.Value != "" {
			t.Error("a guest session was created before any password existed")
		}
	}
}

func TestExpiredSessionPageVsJSON(t *testing.T) {
	f := newFixture(t, testPassword)
	f.h.(*http.ServeMux).Handle("/session-expired", f.a.Routes())
	good := f.login(testPassword)
	f.clock.add(SessionTTL + time.Minute)

	rec := f.do("GET", "/", nil, good, "")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/session-expired" {
		t.Errorf("expired page request: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	for _, path := range []string{"/events", "/library", "/library/files/a.gcode"} {
		if rec := f.do("GET", path, nil, good, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("expired GET %s = %d, want 401", path, rec.Code)
		}
	}
	req := httptest.NewRequest("GET", "/something", nil)
	req.Header.Set("Accept", "application/json")
	req.AddCookie(good)
	r2 := httptest.NewRecorder()
	f.h.ServeHTTP(r2, req)
	if r2.Code != http.StatusUnauthorized {
		t.Errorf("expired JSON request = %d, want 401", r2.Code)
	}
	if rec := f.do("POST", "/printers/SIM01/pause", nil, good, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("expired POST = %d, want 401", rec.Code)
	}
	rec = f.do("GET", "/session-expired", nil, nil, "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Session expired") {
		t.Errorf("session-expired page: %d", rec.Code)
	}
}
