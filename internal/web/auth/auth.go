// Package auth is the dashboard's login: the first-run password setup, the
// admin login, the guest login (no password, only while an admin allows
// it), the session cookie, and the settings page.
//
// The first password can only be set with a one-time setup code that the
// program writes to its log at start (SetupCode), so being first on the
// network is not enough to own the farm.
//
// The session cookie carries only an expiry time and an HMAC-SHA256 of it
// keyed with config.SessionSecret. Nothing is stored server side, so
// rotating SessionSecret (done on every password change) invalidates every
// cookie at once.
//
// The OctoPrint-compatible upload API under /printer/{name}/api/ is not
// covered here: it authenticates with the API key instead.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/crypto/bcrypt"

	"github.com/fimarkaj/printherd/internal/config"
	"github.com/fimarkaj/printherd/internal/web/route"
	"github.com/fimarkaj/printherd/internal/web/ui"
)

const (
	// CookieName is the session cookie's name.
	CookieName = "printherd_session"
	// SessionTTL is how long a login lasts, admin or guest.
	SessionTTL = 12 * time.Hour
	// MinPasswordLen is the shortest password accepted, in characters.
	MinPasswordLen = 8
	// maxPasswordBytes is bcrypt's input limit.
	maxPasswordBytes = 72

	// Login attempts allowed per IP in loginWindow.
	loginLimit  = 5
	loginWindow = time.Minute
	// maxTrackedIPs bounds the rate limiter's memory. On a LAN this is
	// never reached; if it is, the address that has been quiet longest is
	// forgotten. Limiting all new addresses together instead would let one
	// computer with many addresses lock the admin out.
	maxTrackedIPs = 1024
	// bcryptSlots is how many passwords are checked at once, so a flood of
	// logins cannot take every CPU core from the printers; bcryptWait is
	// how long a login waits for its turn.
	bcryptSlots = 2
	bcryptWait  = 10 * time.Second

	// Cookie versions: "v1" is the admin session (the format that existed
	// before roles, so old cookies stay valid as admin), "s1" a guest.
	cookieVersion      = "v1"
	guestCookieVersion = "s1"
)

// Role is who a session belongs to.
type Role string

const (
	RoleAdmin Role = "admin"
	RoleGuest Role = "guest"
)

type roleKey struct{}

type watchKey struct{}

type csrfKey struct{}

// CSRFFrom returns the form token of the session Require let in, for a page
// outside this package to put in its forms and compare on their POST. It is
// "" without a session.
func CSRFFrom(ctx context.Context) string {
	t, _ := ctx.Value(csrfKey{}).(string)
	return t
}

// Watch follows the session behind a long request, such as a live stream.
type Watch struct {
	valid   func() bool
	changed func() <-chan struct{}
}

// WatchFrom returns the Watch that Require put on the request's context. A
// request without a session gets one that is always valid.
func WatchFrom(ctx context.Context) Watch {
	w, _ := ctx.Value(watchKey{}).(Watch)
	return w
}

// Valid reports whether the session would still be let in now.
func (w Watch) Valid() bool { return w.valid == nil || w.valid() }

// Changed returns a channel that is closed when sessions may have ended
// before their time: guests were switched off or the password changed.
// Call it before Valid, so that no change is missed.
func (w Watch) Changed() <-chan struct{} {
	if w.changed == nil {
		return nil
	}
	return w.changed()
}

// RoleFrom returns the role Require put on the request's context, or ""
// when the request did not come through a session (the key-authenticated
// APIs, tests without auth).
func RoleFrom(ctx context.Context) Role {
	r, _ := ctx.Value(roleKey{}).(Role)
	return r
}

//go:embed templates/*.html
var templateFS embed.FS

var templates = template.Must(template.Must(template.New("layout").Parse(ui.Layout)).ParseFS(templateFS, "templates/*.html"))

// Auth guards the dashboard with the shared password in a config.Config.
type Auth struct {
	cfg *config.Config

	// Version is the program's version, shown to an admin in Settings. Set
	// it before serving.
	Version string

	// Overridable in tests.
	now        func() time.Time
	bcryptCost int

	limiter *limiter
	bcrypts chan struct{} // see bcryptSlots

	mu sync.Mutex
	// setupCode is the one-time code for setting the first password; ""
	// when there is a password.
	setupCode string
	// changed is closed and replaced when sessions may have ended early.
	changed chan struct{}
}

// New returns an Auth backed by cfg. cfg's PasswordHash, APIKey and
// SessionSecret are read and changed through cfg.View and cfg.Update.
func New(cfg *config.Config) *Auth {
	a := &Auth{cfg: cfg, now: time.Now, bcryptCost: bcrypt.DefaultCost,
		bcrypts: make(chan struct{}, bcryptSlots), changed: make(chan struct{})}
	if !a.hasPassword() {
		a.setupCode = newSetupCode()
	}
	a.limiter = &limiter{now: func() time.Time { return a.now() }, hits: map[string][]time.Time{}}
	return a
}

// Require passes requests with a valid session cookie to next, with the
// session's role on the request context (RoleFrom). Without one:
//   - JSON/SSE requests and every method but GET/HEAD get 401;
//   - a page request whose cookie is present but expired or invalid is
//     redirected (303) to /session-expired;
//   - a page request with no cookie is redirected to /login?next=<path>.
//
// Requests for /login, /login/guest, /session-expired and /logout always
// pass, as do the API-key-authenticated OctoPrint paths
// /printer/{name}/api/...; other /printer/ paths (dashboard controls) still
// need the cookie.
func (a *Auth) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if isAPIPath(p) || p == "/login" || p == "/login/guest" || p == "/logout" || p == "/session-expired" {
			next.ServeHTTP(w, r)
			return
		}
		role, state := a.session(r)
		if state == sessionOK {
			ctx := context.WithValue(r.Context(), roleKey{}, role)
			ctx = context.WithValue(ctx, csrfKey{}, a.csrfToken(r))
			ctx = context.WithValue(ctx, watchKey{}, Watch{
				valid:   func() bool { return a.LoggedIn(r) },
				changed: a.changes,
			})
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if (r.Method != http.MethodGet && r.Method != http.MethodHead) || wantsData(r) {
			http.Error(w, "login required", http.StatusUnauthorized)
			return
		}
		if state == sessionExpired && role != RoleGuest {
			http.Redirect(w, r, "/session-expired", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
	})
}

// wantsData reports whether r is a fetch for JSON, a stream or a file
// rather than a page, so it is answered 401 and never redirected to HTML.
func wantsData(r *http.Request) bool {
	p := r.URL.Path
	if p == "/events" || p == "/library" || strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/library/files/") ||
		(strings.HasPrefix(p, "/printers/") && strings.HasSuffix(p, "/gcode")) {
		return true
	}
	acc := r.Header.Get("Accept")
	return strings.Contains(acc, "json") || strings.Contains(acc, "event-stream")
}

// isAPIPath reports whether p is /printer/{name}/api or below it.
func isAPIPath(p string) bool {
	rest, ok := strings.CutPrefix(p, "/printer/")
	if !ok {
		return false
	}
	name, rest, ok := strings.Cut(rest, "/")
	if !ok || name == "" {
		return false
	}
	return rest == "api" || strings.HasPrefix(rest, "api/")
}

type sessionState int

const (
	sessionNone    sessionState = iota // no cookie
	sessionExpired                     // a cookie that is expired or no longer valid
	sessionOK
)

// session reads r's cookie. The role is only meaningful when the cookie's
// signature is good (an expired guest cookie still says guest).
func (a *Auth) session(r *http.Request) (Role, sessionState) {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return "", sessionNone
	}
	role, ok := a.parseToken(c.Value)
	if ok && (role != RoleGuest || a.cfg.Guests()) {
		return role, sessionOK
	}
	return role, sessionExpired
}

// sessionsChanged wakes every Watch.
func (a *Auth) sessionsChanged() {
	a.mu.Lock()
	close(a.changed)
	a.changed = make(chan struct{})
	a.mu.Unlock()
}

func (a *Auth) changes() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.changed
}

// LoggedIn reports whether r carries a valid, unexpired session cookie of
// any role.
func (a *Auth) LoggedIn(r *http.Request) bool {
	_, st := a.session(r)
	return st == sessionOK
}

// role returns r's role, or "" without a valid session.
func (a *Auth) role(r *http.Request) Role {
	role, st := a.session(r)
	if st != sessionOK {
		return ""
	}
	return role
}

// Routes serves /login, /login/guest, /session-expired, /logout and /settings.
func (a *Auth) Routes() http.Handler {
	mux := route.NewMux()
	mux.HandleFunc("GET /login", a.loginPage)
	mux.HandleFunc("POST /login", a.loginSubmit)
	mux.HandleFunc("POST /login/guest", a.guestLogin)
	mux.HandleFunc("GET /session-expired", a.sessionExpired)
	// A link or an image on another site must not log anyone out: only the
	// button does (POST), and the address alone leads back to the dashboard.
	mux.HandleFunc("GET /logout", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	mux.HandleFunc("POST /logout", a.logout)
	mux.HandleFunc("GET /settings", a.settingsPage)
	mux.HandleFunc("POST /settings", a.settingsSubmit)
	return mux
}

// ---- session tokens ----

func (a *Auth) secret() []byte {
	var s []byte
	a.cfg.View(func(c *config.Config) { s = append([]byte(nil), c.SessionSecret...) })
	return s
}

func sign(secret []byte, msg string) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(msg))
	return hex.EncodeToString(m.Sum(nil))
}

// newToken returns "<version>.<unix expiry>.<hmac>"; the version says the role.
func (a *Auth) newToken(role Role) (token string, expires time.Time) {
	expires = a.now().Add(SessionTTL)
	ver := cookieVersion
	if role == RoleGuest {
		ver = guestCookieVersion
	}
	payload := ver + "." + strconv.FormatInt(expires.Unix(), 10)
	return payload + "." + sign(a.secret(), payload), expires
}

// parseToken checks a cookie value. ok means valid and unexpired. The role
// is returned whenever the signature is good (so an expired guest cookie
// is still known to be a guest's); it is "" for a bad signature.
func (a *Auth) parseToken(tok string) (role Role, ok bool) {
	i := strings.LastIndexByte(tok, '.')
	if i < 0 {
		return "", false
	}
	payload, mac := tok[:i], tok[i+1:]
	ver, exp, found := strings.Cut(payload, ".")
	if !found {
		return "", false
	}
	switch ver {
	case cookieVersion:
		role = RoleAdmin
	case guestCookieVersion:
		role = RoleGuest
	default:
		return "", false
	}
	secret := a.secret()
	if len(secret) == 0 {
		return "", false
	}
	if !hmac.Equal([]byte(mac), []byte(sign(secret, payload))) {
		return "", false
	}
	unix, err := strconv.ParseInt(exp, 10, 64)
	if err != nil {
		return role, false
	}
	return role, a.now().Before(time.Unix(unix, 0))
}

// csrfToken ties a form to the browser's current session cookie.
func (a *Auth) csrfToken(r *http.Request) string {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return ""
	}
	return sign(a.secret(), "csrf|"+c.Value)
}

func (a *Auth) checkCSRF(r *http.Request) bool {
	want := a.csrfToken(r)
	return want != "" && hmac.Equal([]byte(r.PostFormValue("csrf")), []byte(want))
}

func (a *Auth) setSessionCookie(w http.ResponseWriter, role Role) {
	tok, exp := a.newToken(role)
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    tok,
		Path:     "/",
		Expires:  exp,
		MaxAge:   int(SessionTTL / time.Second),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// ---- login / logout ----

type loginData struct {
	Setup bool // first run: no password yet
	// StorageMissing replaces the first-run setup when there is no
	// password and no storage to keep one: anyone on the network could
	// otherwise set a password that lasts until the next restart.
	StorageMissing bool
	// Guests offers the login without a password.
	Guests bool
	// BadCode: Error is about the setup code, not the password.
	BadCode bool
	Next    string
	Error   string
	Warning string
	MinLen  int
}

func (a *Auth) hasPassword() bool {
	var has bool
	a.cfg.View(func(c *config.Config) { has = c.PasswordHash != "" })
	return has
}

// setupBlocked reports whether the first-run setup must not be offered:
// there is no password yet and the config cannot be saved.
func (a *Auth) setupBlocked() bool {
	return !a.hasPassword() && a.cfg.StorageMissing()
}

func (a *Auth) loginPage(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.URL.Query().Get("next"))
	if a.setupBlocked() {
		a.render(w, http.StatusServiceUnavailable, "login.html", loginData{StorageMissing: true})
		return
	}
	if a.hasPassword() && a.role(r) == RoleAdmin {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	a.render(w, http.StatusOK, "login.html", a.loginData(next))
}

func (a *Auth) loginData(next string) loginData {
	has := a.hasPassword()
	return loginData{Setup: !has, Guests: has && a.cfg.Guests(), Next: next, MinLen: MinPasswordLen}
}

func (a *Auth) loginSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if a.setupBlocked() {
		a.render(w, http.StatusServiceUnavailable, "login.html", loginData{StorageMissing: true})
		return
	}
	next := safeNext(r.PostFormValue("next"))
	data := a.loginData(next)

	if !a.limiter.allow(clientIP(r)) {
		data.Error = "Too many login attempts. Wait a minute and try again."
		a.render(w, http.StatusTooManyRequests, "login.html", data)
		return
	}

	password := r.PostFormValue("password")

	if data.Setup {
		// Storage is there (setupBlocked above): the password is saved.
		if msg := checkNewPassword(password, r.PostFormValue("confirm")); msg != "" {
			data.Error = msg
			a.render(w, http.StatusBadRequest, "login.html", data)
			return
		}
		if !a.checkSetupCode(r.PostFormValue("code")) {
			// The typed code is not put back into the page.
			data.BadCode = true
			data.Error = "That is not the setup code. It changes every time printherd starts: take the newest one from the log."
			a.render(w, http.StatusForbidden, "login.html", data)
			return
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(password), a.bcryptCost)
		if err != nil {
			http.Error(w, "could not hash password", http.StatusInternalServerError)
			return
		}
		set := false
		err = a.cfg.Update(func(c *config.Config) {
			if c.PasswordHash == "" { // another browser may have won the race
				c.PasswordHash = string(hash)
				// After a password reset, logins from before it end.
				c.SessionSecret = config.NewSessionSecret()
				c.BeginSetup()
				set = true
			}
		})
		if !set {
			data = a.loginData(next)
			data.Error = "A password was already set. Log in with it."
			a.render(w, http.StatusConflict, "login.html", data)
			return
		}
		a.clearSetupCode()
		a.sessionsChanged()
		logSaveErr("new password", err)
		a.setSessionCookie(w, RoleAdmin)
		// A new install goes on to the setup page, unless the person was
		// on the way to a page of their own.
		if next == "/" && a.cfg.Setup() {
			next = "/setup"
		}
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}

	ok, busy := a.checkPassword(r.Context(), password)
	if busy {
		data.Error = busyText
		a.render(w, http.StatusServiceUnavailable, "login.html", data)
		return
	}
	if !ok {
		data.Error = "Wrong password."
		a.render(w, http.StatusUnauthorized, "login.html", data)
		return
	}
	a.setSessionCookie(w, RoleAdmin)
	http.Redirect(w, r, next, http.StatusSeeOther)
}

const busyText = "Too many logins at once. Try again in a moment."

// checkPassword compares password with the admin's. busy means it did not
// get its turn.
func (a *Auth) checkPassword(ctx context.Context, password string) (ok, busy bool) {
	t := time.NewTimer(bcryptWait)
	defer t.Stop()
	select {
	case a.bcrypts <- struct{}{}:
		defer func() { <-a.bcrypts }()
	case <-t.C:
		return false, true
	case <-ctx.Done():
		return false, true
	}
	var hash string
	a.cfg.View(func(c *config.Config) { hash = c.PasswordHash })
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil, false
}

// ---- the setup code ----

// The code uses digits and capitals that are not mistaken for one another
// (no 0 O 1 I L U): 30^8 codes, about 39 bits. Guessing is held back by the
// login limit, and every start makes a new code.
const (
	setupAlphabet = "23456789ABCDEFGHJKMNPQRSTVWXYZ"
	setupCodeLen  = 8
)

func newSetupCode() string {
	var code []byte
	for len(code) < setupCodeLen {
		var b [1]byte
		rand.Read(b[:]) // never fails; panics if the OS has no randomness
		if n := len(setupAlphabet); int(b[0]) < 256/n*n {
			code = append(code, setupAlphabet[int(b[0])%n])
		}
	}
	return string(code)
}

// SetupCode returns the one-time code that setting the first password asks
// for, as "XXXX-XXXX", for the program's log. It is "" when a password
// exists, or when none could be saved.
func (a *Auth) SetupCode() string {
	if a.hasPassword() || a.setupBlocked() {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.setupCode == "" {
		return ""
	}
	return a.setupCode[:setupCodeLen/2] + "-" + a.setupCode[setupCodeLen/2:]
}

// checkSetupCode compares a typed code in constant time. Case, spaces and
// dashes do not matter.
func (a *Auth) checkSetupCode(typed string) bool {
	typed = strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, strings.ToUpper(typed))
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.setupCode != "" && subtle.ConstantTimeCompare([]byte(typed), []byte(a.setupCode)) == 1
}

func (a *Auth) clearSetupCode() {
	a.mu.Lock()
	a.setupCode = ""
	a.mu.Unlock()
}

// guestLogin starts a guest session: no password. It is refused until
// the admin password exists, so the first-run setup cannot be skipped, and
// while an admin has not allowed guests.
func (a *Auth) guestLogin(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if !a.hasPassword() {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if !a.cfg.Guests() {
		data := a.loginData(safeNext(r.PostFormValue("next")))
		data.Error = "Using the farm without a password is switched off. Log in with the admin password."
		a.render(w, http.StatusForbidden, "login.html", data)
		return
	}
	a.setSessionCookie(w, RoleGuest)
	http.Redirect(w, r, safeNext(r.PostFormValue("next")), http.StatusSeeOther)
}

// sessionExpired is a plain placeholder page; the UI restyles it.
func (a *Auth) sessionExpired(w http.ResponseWriter, r *http.Request) {
	a.render(w, http.StatusOK, "session-expired.html", a.loginData("/"))
}

func (a *Auth) logout(w http.ResponseWriter, r *http.Request) {
	clearSessionCookie(w)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// ---- settings ----

type settingsData struct {
	// Page marks the sidebar entry (always "settings").
	Page string
	// Role is "admin" or "guest"; IsAdmin is the same as a bool. A
	// guest's page carries no API key, links or forms.
	Role    Role
	IsAdmin bool
	APIKey  string
	Version string
	CSRF    string
	Message string
	Error   string
	Warning string
	MinLen  int
	// DirectStart and Guests are the two settings about who may print and
	// how. The ...ByUpgrade ones say that a setting is on only because it
	// always was before it existed.
	DirectStart, DirectStartByUpgrade bool
	Guests, GuestsByUpgrade           bool
	// Links are the linked Pis. Their keys are never shown again, only the
	// last four characters.
	Links []linkRow
	// LinkForm keeps what was typed when adding a linked Pi failed (never
	// the key).
	LinkForm config.LinkedPi
}

type linkRow struct {
	Label, URL, Slug, KeyHint string
}

func (a *Auth) settingsData(r *http.Request) settingsData {
	role := a.role(r)
	d := settingsData{Page: "settings", Role: role, IsAdmin: role == RoleAdmin, CSRF: a.csrfToken(r), MinLen: MinPasswordLen}
	if !d.IsAdmin {
		return d
	}
	d.Version = a.Version
	a.cfg.View(func(c *config.Config) {
		d.APIKey = c.APIKey
		d.DirectStart, d.Guests = c.AllowDirectStart, c.AllowGuests
		d.DirectStartByUpgrade = d.DirectStart && slices.Contains(c.OnByUpgrade, config.KeyDirectStart)
		d.GuestsByUpgrade = d.Guests && slices.Contains(c.OnByUpgrade, config.KeyGuests)
		for _, l := range c.LinkedPis {
			hint := l.APIKey
			if len(hint) > 4 {
				hint = hint[len(hint)-4:]
			}
			d.Links = append(d.Links, linkRow{Label: l.Label, URL: l.URL, Slug: l.Slug(), KeyHint: "…" + hint})
		}
	})
	if a.cfg.StorageMissing() {
		d.Warning = "Settings storage missing: changes are kept in memory only and are lost on restart."
	}
	return d
}

func (a *Auth) settingsPage(w http.ResponseWriter, r *http.Request) {
	switch role, st := a.session(r); {
	case st == sessionExpired && role != RoleGuest:
		http.Redirect(w, r, "/session-expired", http.StatusSeeOther)
		return
	case st != sessionOK:
		http.Redirect(w, r, "/login?next=%2Fsettings", http.StatusSeeOther)
		return
	}
	d := a.settingsData(r)
	if r.URL.Query().Get("changed") == "1" {
		d.Message = "Password changed. Every other browser has been logged out."
	}
	a.render(w, http.StatusOK, "settings.html", d)
}

func (a *Auth) settingsSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	switch a.role(r) {
	case RoleAdmin:
	case RoleGuest:
		http.Error(w, "Admin only.", http.StatusForbidden)
		return
	default:
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	if !a.checkCSRF(r) {
		http.Error(w, "invalid form token, reload the page", http.StatusForbidden)
		return
	}

	switch r.PostFormValue("action") {
	case "regenerate_key":
		key := config.NewAPIKey()
		err := a.cfg.Update(func(c *config.Config) { c.APIKey = key })
		logSaveErr("new API key", err)
		d := a.settingsData(r)
		d.Message = "New API key generated. Update it in PrusaSlicer for every printer."
		a.render(w, http.StatusOK, "settings.html", d)

	case "set_direct_start", "set_guests":
		var on bool
		switch r.PostFormValue("value") {
		case "on":
			on = true
		case "off":
		default:
			http.Error(w, `value must be "on" or "off"`, http.StatusBadRequest)
			return
		}
		key, what := config.KeyDirectStart, "Allow PrusaSlicer to start prints directly"
		if r.PostFormValue("action") == "set_guests" {
			key, what = config.KeyGuests, "Allow guests without a password"
		}
		err := a.cfg.Update(func(c *config.Config) { c.SetAllow(key, on) })
		logSaveErr("setting "+key, err)
		state := "off"
		if on {
			state = "on"
		}
		log.Printf("auth: %s is now %s", key, state)
		if key == config.KeyGuests {
			// Guests who are logged in lose their live updates now too.
			a.sessionsChanged()
		}
		d := a.settingsData(r)
		d.Message = what + ": now " + state + "."
		a.render(w, http.StatusOK, "settings.html", d)

	case "add_link":
		in := config.LinkedPi{Label: r.PostFormValue("label"), URL: r.PostFormValue("url"), APIKey: r.PostFormValue("api_key")}
		var problem error
		var added config.LinkedPi
		err := a.cfg.Update(func(c *config.Config) {
			if added, problem = config.CheckLinkedPi(in, c.LinkedPis); problem == nil && added.APIKey == c.APIKey {
				problem = errors.New("That is this Pi's own API key. Copy the key from the other Pi's settings page.")
			}
			if problem == nil {
				c.LinkedPis = append(c.LinkedPis, added)
			}
		})
		d := a.settingsData(r)
		if problem != nil {
			d.Error = problem.Error()
			d.LinkForm = config.LinkedPi{Label: in.Label, URL: in.URL}
			a.render(w, http.StatusBadRequest, "settings.html", d)
			return
		}
		logSaveErr("linked Pi", err)
		log.Printf("auth: linked Pi %s added at %s", added.Label, added.URL)
		d.Message = added.Label + " saved. Look at the dashboard: within a few seconds it shows the printers of " + added.Label + ", or says what is wrong."
		a.render(w, http.StatusOK, "settings.html", d)

	case "remove_link":
		slug := r.PostFormValue("slug")
		var removed string
		err := a.cfg.Update(func(c *config.Config) {
			for i, l := range c.LinkedPis {
				if l.Slug() == slug {
					removed = l.Label
					c.LinkedPis = append(c.LinkedPis[:i:i], c.LinkedPis[i+1:]...)
					break
				}
			}
		})
		d := a.settingsData(r)
		if removed == "" {
			d.Error = "That linked Pi is not set up any more."
			a.render(w, http.StatusNotFound, "settings.html", d)
			return
		}
		logSaveErr("linked Pi removal", err)
		log.Printf("auth: linked Pi %s removed", removed)
		d.Message = removed + " unlinked. Its printers keep working on its own dashboard."
		a.render(w, http.StatusOK, "settings.html", d)

	case "change_password":
		if !a.limiter.allow(clientIP(r)) {
			d := a.settingsData(r)
			d.Error = "Too many attempts. Wait a minute and try again."
			a.render(w, http.StatusTooManyRequests, "settings.html", d)
			return
		}
		ok, busy := a.checkPassword(r.Context(), r.PostFormValue("current"))
		if busy {
			d := a.settingsData(r)
			d.Error = busyText
			a.render(w, http.StatusServiceUnavailable, "settings.html", d)
			return
		}
		if !ok {
			d := a.settingsData(r)
			d.Error = "Current password is wrong."
			a.render(w, http.StatusUnauthorized, "settings.html", d)
			return
		}
		password := r.PostFormValue("password")
		if msg := checkNewPassword(password, r.PostFormValue("confirm")); msg != "" {
			d := a.settingsData(r)
			d.Error = msg
			a.render(w, http.StatusBadRequest, "settings.html", d)
			return
		}
		newHash, err := bcrypt.GenerateFromPassword([]byte(password), a.bcryptCost)
		if err != nil {
			http.Error(w, "could not hash password", http.StatusInternalServerError)
			return
		}
		secret := config.NewSessionSecret()
		err = a.cfg.Update(func(c *config.Config) {
			c.PasswordHash = string(newHash)
			c.SessionSecret = secret
		})
		logSaveErr("password change", err)
		// Every other browser is now logged out; keep this one logged in.
		a.sessionsChanged()
		a.setSessionCookie(w, RoleAdmin)
		http.Redirect(w, r, "/settings?changed=1", http.StatusSeeOther)

	default:
		http.Error(w, "unknown action", http.StatusBadRequest)
	}
}

func logSaveErr(what string, err error) {
	if err != nil && !errors.Is(err, config.ErrStorageMissing) {
		log.Printf("auth: saving %s: %v", what, err)
	}
}

// ---- helpers ----

func checkNewPassword(password, confirm string) string {
	switch {
	case len([]rune(password)) < MinPasswordLen:
		return "The password must be at least " + strconv.Itoa(MinPasswordLen) + " characters."
	case len(password) > maxPasswordBytes:
		return "The password must be at most " + strconv.Itoa(maxPasswordBytes) + " bytes."
	case password != confirm:
		return "The two passwords do not match."
	}
	return ""
}

// safeNext keeps redirects on this site: only a local absolute path is
// accepted, never "//host" or "/\host".
func safeNext(next string) string {
	if next == "" || next[0] != '/' || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") ||
		strings.ContainsFunc(next, unicode.IsControl) || next == "/login" || strings.HasPrefix(next, "/login?") {
		return "/"
	}
	return next
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (a *Auth) render(w http.ResponseWriter, status int, name string, data any) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := templates.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("auth: render %s: %v", name, err)
	}
}

// ---- rate limiter ----

// limiter allows loginLimit attempts per key in a sliding loginWindow.
type limiter struct {
	now  func() time.Time
	mu   sync.Mutex
	hits map[string][]time.Time
}

func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cutoff := now.Add(-loginWindow)

	// Drop stale entries so the map cannot grow without bound.
	for k, ts := range l.hits {
		if len(ts) == 0 || !ts[len(ts)-1].After(cutoff) {
			delete(l.hits, k)
		}
	}
	if _, ok := l.hits[key]; !ok && len(l.hits) >= maxTrackedIPs {
		oldest := ""
		for k, ts := range l.hits {
			if oldest == "" || ts[len(ts)-1].Before(l.hits[oldest][len(l.hits[oldest])-1]) {
				oldest = k
			}
		}
		delete(l.hits, oldest)
	}

	ts := l.hits[key]
	kept := ts[:0]
	for _, t := range ts {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= loginLimit {
		l.hits[key] = kept
		return false
	}
	l.hits[key] = append(kept, now)
	return true
}
