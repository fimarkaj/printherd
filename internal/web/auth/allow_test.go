package auth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/config"
)

func (f *fixture) mountAll() {
	f.h.(*http.ServeMux).Handle("/login/guest", f.a.Routes())
	f.h.(*http.ServeMux).Handle("/session-expired", f.a.Routes())
}

func (f *fixture) setAllow(key string, on bool) {
	f.t.Helper()
	if err := f.cfg.Update(func(c *config.Config) { c.SetAllow(key, on) }); err != nil {
		f.t.Fatal(err)
	}
}

func closed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func TestGuestsOff(t *testing.T) {
	f := newFixture(t, testPassword)
	f.mountAll()
	admin := f.login(testPassword)
	guest := sessionCookie(t, f.do("POST", "/login/guest", nil, nil, ""))
	req := httptest.NewRequest("GET", "/events", nil)
	req.AddCookie(guest)
	var watch Watch
	f.a.Require(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { watch = WatchFrom(r.Context()) })).
		ServeHTTP(httptest.NewRecorder(), req)
	changed := watch.Changed()
	if !watch.Valid() || closed(changed) {
		t.Fatal("a guest's stream is not valid while guests are allowed")
	}

	rec := f.do("POST", "/settings", url.Values{"csrf": {f.csrf(admin)}, "action": {"set_guests"}, "value": {"off"}}, admin, "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Allow guests without a password: now off.") || f.cfg.Guests() {
		t.Fatalf("switching guests off: %d, still allowed %v", rec.Code, f.cfg.Guests())
	}
	// The open stream is told at once, and every page and action is closed.
	if watch.Valid() || !closed(changed) {
		t.Error("the guest's open stream was not ended")
	}
	for _, path := range []string{"/", "/settings"} {
		if rec := f.do("GET", path, nil, guest, ""); rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login?next=") {
			t.Errorf("old guest session, GET %s = %d %q, want the login page", path, rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec := f.do("POST", "/start", nil, guest, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("old guest session, POST = %d, want 401", rec.Code)
	}
	rec = f.do("POST", "/login/guest", nil, nil, "")
	if rec.Code != http.StatusForbidden || len(rec.Result().Cookies()) != 0 {
		t.Errorf("guest login = %d with cookies %v, want 403 and none", rec.Code, rec.Result().Cookies())
	}
	for _, path := range []string{"/login", "/session-expired"} {
		body := f.do("GET", path, nil, nil, "").Body.String()
		for _, bad := range []string{"Continue as guest", "/login/guest", "No account needed"} {
			if strings.Contains(body, bad) {
				t.Errorf("GET %s still says %q", path, bad)
			}
		}
	}
	if body := f.do("GET", "/login", nil, nil, "").Body.String(); strings.Contains(body, `action="/login" hidden`) {
		t.Error("the only login form is hidden")
	}
	if rec := f.do("GET", "/", nil, admin, ""); rec.Code != 200 {
		t.Errorf("the admin was logged out too: %d", rec.Code)
	}
	f.setAllow(config.KeyGuests, true)
	for _, path := range []string{"/login", "/session-expired"} {
		if body := f.do("GET", path, nil, nil, "").Body.String(); !strings.Contains(body, "Continue as guest") {
			t.Errorf("GET %s does not offer the guest login while it is on", path)
		}
	}
}

func TestPasswordChangeEndsStreams(t *testing.T) {
	f := newFixture(t, testPassword)
	c := f.login(testPassword)
	before := f.a.changes()
	rec := f.do("POST", "/settings", url.Values{"csrf": {f.csrf(c)}, "action": {"change_password"}, "current": {testPassword},
		"password": {"new password 1"}, "confirm": {"new password 1"}}, c, "")
	if rec.Code != http.StatusSeeOther || !closed(before) {
		t.Errorf("password change = %d, streams told: %v", rec.Code, closed(before))
	}
}

func TestAllowSettingsNeedAdminAndToken(t *testing.T) {
	f := newFixture(t, testPassword)
	f.mountAll()
	f.setAllow(config.KeyDirectStart, false)
	admin := f.login(testPassword)
	guest := sessionCookie(t, f.do("POST", "/login/guest", nil, nil, ""))
	post := func(c *http.Cookie, csrf, action, value string) int {
		return f.do("POST", "/settings", url.Values{"csrf": {csrf}, "action": {action}, "value": {value}}, c, "").Code
	}
	for _, tc := range []struct {
		what string
		code int
		want int
	}{
		{"no session", post(nil, "x", "set_direct_start", "on"), http.StatusUnauthorized},
		{"guest", post(guest, f.csrf(guest), "set_direct_start", "on"), http.StatusForbidden},
		{"admin without the token", post(admin, "", "set_direct_start", "on"), http.StatusForbidden},
		{"admin with a guest's token", post(admin, f.csrf(guest), "set_direct_start", "on"), http.StatusForbidden},
		{"no value", post(admin, f.csrf(admin), "set_direct_start", ""), http.StatusBadRequest},
		{"guests, without the token", post(admin, "", "set_guests", "off"), http.StatusForbidden},
	} {
		if tc.code != tc.want {
			t.Errorf("%s = %d, want %d", tc.what, tc.code, tc.want)
		}
	}
	if f.cfg.DirectStart() || !f.cfg.Guests() {
		t.Fatal("a refused request changed a setting")
	}
	if code := post(admin, f.csrf(admin), "set_direct_start", "on"); code != 200 || !f.cfg.DirectStart() {
		t.Errorf("admin with the token = %d, on: %v", code, f.cfg.DirectStart())
	}
}

func TestSettingsSaysOnBecauseOfUpgrade(t *testing.T) {
	const note = "upgraded from a version that always worked this way"
	f := newFixture(t, testPassword)
	c := f.login(testPassword)
	page := func() string { return f.do("GET", "/settings", nil, c, "").Body.String() }
	if strings.Contains(page(), note) {
		t.Error("the note is there without an upgrade")
	}
	f.cfg.Update(func(c *config.Config) {
		c.AllowDirectStart, c.AllowGuests = true, true
		c.OnByUpgrade = []string{config.KeyDirectStart, config.KeyGuests}
	})
	body := page()
	if n := strings.Count(body, note); n != 2 {
		t.Errorf("%d notes, want one for each setting", n)
	}
	if !strings.Contains(body, "A print can start onto a part that is still lying on the bed.") {
		t.Error("the help text does not say what can go wrong")
	}
	f.do("POST", "/settings", url.Values{"csrf": {f.csrf(c)}, "action": {"set_direct_start"}, "value": {"off"}}, c, "")
	if n := strings.Count(page(), note); n != 1 {
		t.Errorf("%d notes after one change, want 1", n)
	}
}

func TestSetupCode(t *testing.T) {
	f := newFixture(t, "")
	code := f.a.SetupCode()
	if len(code) != 9 || code[4] != '-' {
		t.Fatalf("the setup code has the wrong form (%d characters)", len(code))
	}
	if New(f.cfg).SetupCode() == code {
		t.Error("the next start has the same code")
	}
	bare := strings.ReplaceAll(code, "-", "")
	leaks := func(what string, rec *httptest.ResponseRecorder) {
		t.Helper()
		all := fmt.Sprint(rec.Header()) + rec.Body.String()
		if strings.Contains(all, code) || strings.Contains(all, bare) {
			t.Errorf("%s shows the setup code", what)
		}
	}
	rec := f.do("GET", "/login", nil, nil, "")
	leaks("the setup page", rec)
	if !strings.Contains(rec.Body.String(), "journalctl -u printherd") || !strings.Contains(rec.Body.String(), `name="code"`) {
		t.Error("the setup page does not ask for the code and say where it is")
	}
	form := func(code, password string) url.Values {
		return url.Values{"code": {code}, "password": {password}, "confirm": {password}}
	}
	for i, wrong := range []string{"", "AAAA-AAAA", bare[:7], bare + "X"} {
		ip := fmt.Sprintf("192.0.2.%d", 100+i)
		rec := f.do("POST", "/login", form(wrong, testPassword), nil, ip)
		leaks("the error", rec)
		if rec.Code != http.StatusForbidden || f.a.hasPassword() || len(rec.Result().Cookies()) != 0 {
			t.Fatalf("wrong code %d = %d, password set %v", i, rec.Code, f.a.hasPassword())
		}
	}
	// A right code with an unusable password is not used up, nor repeated.
	rec = f.do("POST", "/login", form(code, "short"), nil, "")
	leaks("the page after a short password", rec)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("short password = %d", rec.Code)
	}
	// Guesses are limited, for the right code too.
	for range loginLimit {
		f.do("POST", "/login", form("AAAA-AAAA", testPassword), nil, "192.0.2.77")
	}
	if rec := f.do("POST", "/login", form(code, testPassword), nil, "192.0.2.77"); rec.Code != http.StatusTooManyRequests || f.a.hasPassword() {
		t.Errorf("after %d guesses = %d, want 429", loginLimit, rec.Code)
	}
	// Typed in lower case with a space, it works, once.
	rec = f.do("POST", "/login", form(strings.ToLower(bare[:4])+" "+bare[4:], testPassword), nil, "")
	if rec.Code != http.StatusSeeOther || !f.a.hasPassword() {
		t.Fatalf("right code = %d", rec.Code)
	}
	if f.a.SetupCode() != "" || f.a.checkSetupCode(code) || f.a.checkSetupCode("") {
		t.Error("the code still works after it was used")
	}
}

// The way back from a lost password is an empty password_hash and a restart:
// the setup code is needed again, and old logins end with the new password.
func TestPasswordResetEndsOldSessions(t *testing.T) {
	f := newFixture(t, testPassword)
	old := f.login(testPassword)
	f.cfg.Update(func(c *config.Config) { c.PasswordHash = "" })
	a := New(f.cfg) // the restart
	a.bcryptCost, a.now = f.a.bcryptCost, f.clock.now
	req := httptest.NewRequest("POST", "/login", strings.NewReader(url.Values{"code": {a.SetupCode()},
		"password": {"new password 1"}, "confirm": {"new password 1"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	a.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("setup after a reset = %d", rec.Code)
	}
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(old)
	if a.LoggedIn(req) {
		t.Error("a login from before the reset still works")
	}
}

func TestNoSetupCodeWithPasswordOrWithoutStorage(t *testing.T) {
	if c := newFixture(t, testPassword).a; c.SetupCode() != "" || c.checkSetupCode("") {
		t.Error("an install with a password has a setup code")
	}
	if New(mustMissing(t)).SetupCode() != "" {
		t.Error("there is a setup code although no password can be saved")
	}
}

// One computer with very many addresses must not lock the admin out.
func TestLoginLimitCannotLockOutOthers(t *testing.T) {
	f := newFixture(t, testPassword)
	for i := range maxTrackedIPs + 50 {
		for range loginLimit {
			f.a.limiter.allow(fmt.Sprintf("2001:db8::%x", i))
		}
	}
	if n := len(f.a.limiter.hits); n > maxTrackedIPs {
		t.Errorf("%d addresses tracked, want at most %d", n, maxTrackedIPs)
	}
	f.login(testPassword)
}

func TestGetLogoutKeepsTheSession(t *testing.T) {
	f := newFixture(t, testPassword)
	c := f.login(testPassword)
	rec := f.do("GET", "/logout", nil, c, "")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" || len(rec.Result().Cookies()) != 0 {
		t.Errorf("GET /logout = %d %q, cookies %v", rec.Code, rec.Header().Get("Location"), rec.Result().Cookies())
	}
}

func TestSettingsShowsVersionToAdmin(t *testing.T) {
	f := newFixture(t, testPassword)
	f.mountAll()
	f.a.Version = "v1.2.3-test"
	const want = "printherd version v1.2.3-test"
	if body := f.do("GET", "/settings", nil, f.login(testPassword), "").Body.String(); !strings.Contains(body, want) {
		t.Error("an admin's settings page does not show the version")
	}
	f.setAllow(config.KeyGuests, true)
	guest := sessionCookie(t, f.do("POST", "/login/guest", nil, nil, ""))
	if body := f.do("GET", "/settings", nil, guest, "").Body.String(); !strings.Contains(body, "as a guest") || strings.Contains(body, want) {
		t.Error("a guest's settings page is missing or shows the version")
	}
}

// The first-run page says where the setup code is without sending anyone
// through the whole log.
func TestFirstRunPageNamesTheCodeCommand(t *testing.T) {
	f := newFixture(t, "")
	body := f.do("GET", "/login", nil, nil, "").Body.String()
	for _, want := range []string{"The installer shows the setup code at the end.", "journalctl -u printherd -o cat | grep setup_code | tail -n 1", "The code changes at every start."} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not say %q", want)
		}
	}
}
