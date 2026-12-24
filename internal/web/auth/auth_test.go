package auth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/fimarkaj/printherd/internal/config"
)

const testPassword = "correct horse"

type fixture struct {
	t     *testing.T
	cfg   *config.Config
	a     *Auth
	h     http.Handler
	clock *clock
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newFixture(t *testing.T, password string) *fixture {
	t.Helper()
	cfg, err := config.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if password != "" {
		hash, _ := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
		if err := cfg.Update(func(c *config.Config) { c.PasswordHash = string(hash) }); err != nil {
			t.Fatal(err)
		}
	}
	if err := cfg.Update(func(c *config.Config) { c.SetAllow(config.KeyGuests, true) }); err != nil {
		t.Fatal(err)
	}
	a := New(cfg)
	a.bcryptCost = bcrypt.MinCost
	clk := &clock{t: time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)}
	a.now = clk.now

	// Mirror how the server mounts it: auth routes plus a protected app.
	app := http.NewServeMux()
	app.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("dashboard")) })
	app.HandleFunc("/printer/", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("printer:" + r.URL.Path)) })
	root := http.NewServeMux()
	routes := a.Routes()
	root.Handle("/login", routes)
	root.Handle("/logout", routes)
	root.Handle("/settings", routes)
	root.Handle("/", a.Require(app))
	return &fixture{t: t, cfg: cfg, a: a, h: root, clock: clk}
}

func (f *fixture) do(method, path string, form url.Values, cookie *http.Cookie, ip string) *httptest.ResponseRecorder {
	f.t.Helper()
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if ip == "" {
		ip = "192.0.2.10"
	}
	req.RemoteAddr = ip + ":51234"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == CookieName && c.Value != "" {
			return c
		}
	}
	t.Fatalf("no session cookie set; status %d body %q", rec.Code, rec.Body.String())
	return nil
}

func (f *fixture) login(password string) *http.Cookie {
	f.t.Helper()
	rec := f.do("POST", "/login", url.Values{"password": {password}}, nil, "")
	if rec.Code != http.StatusSeeOther {
		f.t.Fatalf("login: status %d, body %q", rec.Code, rec.Body.String())
	}
	return sessionCookie(f.t, rec)
}

func (f *fixture) csrf(cookie *http.Cookie) string {
	req := httptest.NewRequest("GET", "/settings", nil)
	req.AddCookie(cookie)
	return f.a.csrfToken(req)
}

func TestFirstRunSetsPassword(t *testing.T) {
	f := newFixture(t, "")

	// The dashboard redirects to login.
	rec := f.do("GET", "/", nil, nil, "")
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Fatalf("GET / without cookie: %d %q", rec.Code, rec.Header().Get("Location"))
	}

	rec = f.do("GET", "/login", nil, nil, "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Set a password") {
		t.Fatalf("first-run login page should ask to set a password: %d\n%s", rec.Code, rec.Body.String())
	}

	// Too short.
	rec = f.do("POST", "/login", url.Values{"password": {"short"}, "confirm": {"short"}}, nil, "")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "at least 8") {
		t.Fatalf("short password: %d %s", rec.Code, rec.Body.String())
	}
	// Mismatch.
	rec = f.do("POST", "/login", url.Values{"password": {"abcdefgh"}, "confirm": {"abcdefgx"}}, nil, "")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "do not match") {
		t.Fatalf("mismatch: %d %s", rec.Code, rec.Body.String())
	}

	rec = f.do("POST", "/login", url.Values{"code": {f.a.SetupCode()}, "password": {testPassword}, "confirm": {testPassword}, "next": {"/settings"}}, nil, "")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings" {
		t.Fatalf("setup: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	c := sessionCookie(t, rec)
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 12*3600 {
		t.Errorf("cookie attributes: %+v", c)
	}

	var hash string
	f.cfg.View(func(c *config.Config) { hash = c.PasswordHash })
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(testPassword)) != nil {
		t.Fatal("stored hash does not match the password")
	}
	// Saved to disk.
	data, err := os.ReadFile(filepath.Join(f.cfg.Dir(), config.FileName))
	if err != nil || !strings.Contains(string(data), hash) {
		t.Fatalf("password hash not saved: %v", err)
	}

	if rec := f.do("GET", "/", nil, c, ""); rec.Code != 200 || rec.Body.String() != "dashboard" {
		t.Fatalf("dashboard with cookie: %d %q", rec.Code, rec.Body.String())
	}

	// Setup cannot be repeated once a password exists: the form logs in instead.
	rec = f.do("POST", "/login", url.Values{"password": {"another pass"}, "confirm": {"another pass"}}, nil, "10.0.0.2")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("second setup should be a failed login, got %d", rec.Code)
	}
	if rec := f.do("GET", "/login", nil, nil, ""); strings.Contains(rec.Body.String(), "Set a password") {
		t.Fatal("login page still offers setup after a password was set")
	}
}

func TestBadPassword(t *testing.T) {
	f := newFixture(t, testPassword)
	rec := f.do("POST", "/login", url.Values{"password": {"wrong password"}}, nil, "")
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "Wrong password") {
		t.Fatalf("bad password: %d %s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == CookieName && c.Value != "" {
			t.Fatal("bad password set a session cookie")
		}
	}
	f.login(testPassword)
}

func TestExpiredAndForgedCookies(t *testing.T) {
	f := newFixture(t, testPassword)
	good := f.login(testPassword)

	if rec := f.do("GET", "/", nil, good, ""); rec.Code != 200 {
		t.Fatalf("fresh cookie rejected: %d", rec.Code)
	}

	forged := []string{
		"",
		"garbage",
		"v1.9999999999.deadbeef",
		strings.Replace(good.Value, "v1.", "v2.", 1),
		good.Value[:len(good.Value)-1] + flip(good.Value[len(good.Value)-1]),
	}
	// Extend the expiry but keep the old signature.
	parts := strings.Split(good.Value, ".")
	forged = append(forged, parts[0]+".9999999999."+parts[2])
	// Correct format, signed with another secret.
	other := New(f.cfg)
	other.cfg = mustOtherConfig(t)
	tok, _ := other.newToken(RoleAdmin)
	forged = append(forged, tok)

	for _, v := range forged {
		rec := f.do("GET", "/", nil, &http.Cookie{Name: CookieName, Value: v}, "")
		if rec.Code != http.StatusSeeOther {
			t.Errorf("forged cookie %q accepted: %d", v, rec.Code)
		}
	}

	f.clock.add(SessionTTL - time.Minute)
	if rec := f.do("GET", "/", nil, good, ""); rec.Code != 200 {
		t.Fatalf("cookie rejected before 12 hours: %d", rec.Code)
	}
	f.clock.add(2 * time.Minute)
	rec := f.do("GET", "/", nil, good, "")
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/session-expired") {
		t.Fatalf("expired cookie accepted: %d", rec.Code)
	}
	if rec := f.do("GET", "/settings", nil, good, ""); rec.Code != http.StatusSeeOther {
		t.Fatalf("settings with expired cookie: %d", rec.Code)
	}
}

func flip(b byte) string {
	if b == '0' {
		return "1"
	}
	return "0"
}

func mustOtherConfig(t *testing.T) *config.Config {
	c, err := config.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPasswordChangeInvalidatesOldCookies(t *testing.T) {
	f := newFixture(t, testPassword)
	browserA := f.login(testPassword)
	browserB := f.login(testPassword)

	// Settings shows the API key.
	var key string
	f.cfg.View(func(c *config.Config) { key = c.APIKey })
	rec := f.do("GET", "/settings", nil, browserA, "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), key) {
		t.Fatalf("settings page should show the API key: %d", rec.Code)
	}

	// Without the CSRF token, nothing changes.
	rec = f.do("POST", "/settings", url.Values{"action": {"change_password"}, "current": {testPassword},
		"password": {"new password 1"}, "confirm": {"new password 1"}}, browserA, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("change without csrf: %d", rec.Code)
	}

	// Wrong current password.
	rec = f.do("POST", "/settings", url.Values{"csrf": {f.csrf(browserA)}, "action": {"change_password"}, "current": {"nope nope"},
		"password": {"new password 1"}, "confirm": {"new password 1"}}, browserA, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("change with wrong current password: %d", rec.Code)
	}

	rec = f.do("POST", "/settings", url.Values{"csrf": {f.csrf(browserA)}, "action": {"change_password"}, "current": {testPassword},
		"password": {"new password 1"}, "confirm": {"new password 1"}}, browserA, "")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("change password: %d %s", rec.Code, rec.Body.String())
	}
	browserA2 := sessionCookie(t, rec)

	for name, c := range map[string]*http.Cookie{"A old": browserA, "B": browserB} {
		if rec := f.do("GET", "/", nil, c, ""); rec.Code != http.StatusSeeOther {
			t.Errorf("browser %s still logged in after password change: %d", name, rec.Code)
		}
	}
	if rec := f.do("GET", "/", nil, browserA2, ""); rec.Code != 200 {
		t.Errorf("the browser that changed the password should get a fresh cookie: %d", rec.Code)
	}

	if rec := f.do("POST", "/login", url.Values{"password": {testPassword}}, nil, "10.0.0.3"); rec.Code != http.StatusUnauthorized {
		t.Errorf("old password still works: %d", rec.Code)
	}
	f.clock.add(loginWindow) // the attempts above used up this IP's limit
	f.login("new password 1")
}

func TestRegenerateAPIKey(t *testing.T) {
	f := newFixture(t, testPassword)
	c := f.login(testPassword)
	var before, after string
	f.cfg.View(func(c *config.Config) { before = c.APIKey })
	rec := f.do("POST", "/settings", url.Values{"csrf": {f.csrf(c)}, "action": {"regenerate_key"}}, c, "")
	f.cfg.View(func(c *config.Config) { after = c.APIKey })
	if rec.Code != 200 || after == before || len(after) != 32 || !strings.Contains(rec.Body.String(), after) {
		t.Fatalf("regenerate: %d, before %q after %q", rec.Code, before, after)
	}
	// The session survives a key change.
	if rec := f.do("GET", "/", nil, c, ""); rec.Code != 200 {
		t.Fatalf("session lost after key change: %d", rec.Code)
	}
}

func TestLoginRateLimit(t *testing.T) {
	f := newFixture(t, testPassword)
	const ip = "192.0.2.50"
	for i := 0; i < 5; i++ {
		if rec := f.do("POST", "/login", url.Values{"password": {"bad bad bad"}}, nil, ip); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i+1, rec.Code)
		}
	}
	// The sixth attempt is refused, even with the right password.
	rec := f.do("POST", "/login", url.Values{"password": {testPassword}}, nil, ip)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("6th attempt: %d", rec.Code)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == CookieName && c.Value != "" {
			t.Fatal("rate-limited login set a cookie")
		}
	}
	// Other IPs are unaffected.
	if rec := f.do("POST", "/login", url.Values{"password": {testPassword}}, nil, "192.0.2.51"); rec.Code != http.StatusSeeOther {
		t.Fatalf("other IP: %d", rec.Code)
	}
	// After a minute the IP may try again.
	f.clock.add(61 * time.Second)
	if rec := f.do("POST", "/login", url.Values{"password": {testPassword}}, nil, ip); rec.Code != http.StatusSeeOther {
		t.Fatalf("after window: %d", rec.Code)
	}
}

func TestAPIPathsBypassCookie(t *testing.T) {
	f := newFixture(t, testPassword)
	for _, p := range []string{"/printer/P01/api/version", "/printer/P01/api/files/local", "/printer/P01/api"} {
		for _, m := range []string{"GET", "POST"} {
			rec := f.do(m, p, nil, nil, "")
			if rec.Code != 200 || rec.Body.String() != "printer:"+p {
				t.Errorf("%s %s without cookie: %d %q", m, p, rec.Code, rec.Body.String())
			}
		}
	}
	// Other /printer/ paths are dashboard controls and need the cookie.
	for _, p := range []string{"/printer/P01/pause", "/printer/P01", "/printer/P01/apix", "/printer/api"} {
		rec := f.do("POST", p, nil, nil, "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("POST %s without cookie: %d", p, rec.Code)
		}
	}
}

func TestIsAPIPath(t *testing.T) {
	for p, want := range map[string]bool{
		"/printer/P01/api":             true,
		"/printer/P01/api/version":     true,
		"/printer/P01/api/files/local": true,
		"/printer//api/version":        false,
		"/printer/api":                 false,
		"/printer/P01/apix":            false,
		"/printer/P01/pause":           false,
		"/api/version":                 false,
		"/printerx/P01/api/version":    false,
	} {
		if got := isAPIPath(p); got != want {
			t.Errorf("isAPIPath(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestLogout(t *testing.T) {
	f := newFixture(t, testPassword)
	c := f.login(testPassword)
	rec := f.do("POST", "/logout", nil, c, "")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("logout: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	found := false
	for _, k := range rec.Result().Cookies() {
		if k.Name == CookieName && k.MaxAge < 0 {
			found = true
		}
	}
	if !found {
		t.Fatal("logout did not clear the cookie")
	}
}

func TestSafeNext(t *testing.T) {
	cases := map[string]string{
		"":                  "/",
		"/":                 "/",
		"/settings":         "/settings",
		"/?a=b":             "/?a=b",
		"//evil.example":    "/",
		"/\\evil.example":   "/",
		"https://evil.test": "/",
		"/login":            "/",
		"/\t/evil.example":  "/",
		"/x\r\nSet-Cookie:": "/",
	}
	for in, want := range cases {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
	f := newFixture(t, testPassword)
	rec := f.do("POST", "/login", url.Values{"password": {testPassword}, "next": {"//evil.example/"}}, nil, "")
	if rec.Header().Get("Location") != "/" {
		t.Fatalf("open redirect: %q", rec.Header().Get("Location"))
	}
}

// With storage missing and no password, the first-run setup is never
// offered: a password set then would live only in memory, so anyone on
// the network could claim the dashboard. The page says the settings
// folder is missing instead, and a setup POST is refused.
func TestStorageMissingBlocksFirstRunSetup(t *testing.T) {
	cfg := mustMissing(t)
	if !cfg.StorageMissing() {
		t.Fatal("expected storage missing")
	}
	a := New(cfg)
	a.bcryptCost = bcrypt.MinCost
	h := a.Routes()

	for _, path := range []string{"/login", "/login?next=%2F"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		body := rec.Body.String()
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, "Settings storage missing: check the settings folder.") {
			t.Errorf("GET %s = %d, want 503 with the storage message", path, rec.Code)
		}
		if strings.Contains(body, "<form") || strings.Contains(body, "Set a password") || strings.Contains(body, "first run") {
			t.Errorf("GET %s offers the first-run setup with storage missing", path)
		}
	}

	req := httptest.NewRequest("POST", "/login", strings.NewReader(url.Values{"password": {testPassword}, "confirm": {testPassword}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "Settings storage missing: check the settings folder.") {
		t.Fatalf("setup POST with storage missing = %d, want 503 with the storage message", rec.Code)
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Error("setup POST with storage missing set a session cookie")
	}
	var hash string
	cfg.View(func(c *config.Config) { hash = c.PasswordHash })
	if hash != "" {
		t.Error("a password was set with storage missing")
	}

	// The dashboard behind Require sends the browser to that page.
	rec = httptest.NewRecorder()
	a.Require(http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Errorf("GET / = %d %q, want a redirect to /login", rec.Code, rec.Header().Get("Location"))
	}
}

func mustMissing(t *testing.T) *config.Config {
	c, _ := config.Load(filepath.Join(t.TempDir(), "absent"))
	return c
}
