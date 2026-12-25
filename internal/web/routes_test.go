package web

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/config"
)

// access is who may use a route: n = without a login, s = guest,
// a = admin, k = the API key without a login.
type access string

const (
	everyone  access = "nsak"
	loggedIn  access = "sa"
	adminOnly access = "a"
	keyOnly   access = "k"
)

// routeTable is every route of the program. The test below fails when a
// registered route is not in it. path is a request that matches pattern,
// chosen so that it changes nothing the other rows need.
var routeTable = []struct {
	pattern, path string
	who           access
}{
	// Login. These work without a session by nature.
	{"GET /login", "/login", everyone},
	{"POST /login", "/login", everyone},
	{"POST /login/guest", "/login/guest", everyone}, // refused while guests are off
	{"GET /session-expired", "/session-expired", everyone},
	{"GET /logout", "/logout", everyone},
	{"POST /logout", "/logout", everyone},

	{"GET /settings", "/settings", loggedIn}, // a guest's has nothing to change
	{"POST /settings", "/settings", adminOnly},
	{"GET /settings/name-printers", "/settings/name-printers", adminOnly},
	{"GET /settings/prusaslicer-bundle.ini", "/settings/prusaslicer-bundle.ini", adminOnly}, // holds the API key

	// Files built into the program.
	{"GET /static/", "/static/app.css", everyone},
	{"GET /static/video/", "/static/video/login-poster.webp", everyone},
	{"GET /static/vendor/", "/static/vendor/README.md", everyone},
	{"GET /favicon.ico", "/favicon.ico", everyone},

	// Pages and their data.
	{"GET /{$}", "/", loggedIn},
	{"GET /setup", "/setup", adminOnly},
	// Without the form token these answer 403 and change nothing.
	{"POST /setup/slicer", "/setup/slicer", adminOnly},
	{"POST /setup/finish", "/setup/finish", adminOnly},
	{"GET /upload", "/upload", loggedIn},
	{"GET /library/{$}", "/library/", loggedIn},
	{"GET /history", "/history", loggedIn},
	{"GET /events", "/events", loggedIn},
	{"GET /library", "/library", loggedIn},
	{"GET /library/files/{name...}", "/library/files/none.gcode", loggedIn},
	{"GET /printers/{id}/gcode", "/printers/none/gcode", loggedIn},
	{"GET /api/history", "/api/history", loggedIn},
	{"GET /api/files/info", "/api/files/info?name=none.gcode", loggedIn},
	{"GET /api/printers", "/api/printers", loggedIn},

	// Printing.
	{"POST /library/upload", "/library/upload", loggedIn},
	{"POST /start/prepare", "/start/prepare", loggedIn},
	{"POST /start", "/start", loggedIn},
	{"POST /printers/{id}/pause", "/printers/none/pause", loggedIn},
	{"POST /printers/{id}/resume", "/printers/none/resume", loggedIn},
	{"POST /printers/{id}/cancel", "/printers/none/cancel", loggedIn},
	{"POST /printers/{id}/speed", "/printers/none/speed", loggedIn},
	{"POST /printers/{id}/dismiss", "/printers/none/dismiss", loggedIn},

	// Running the farm.
	{"POST /printers/{id}/clear-error", "/printers/none/clear-error", adminOnly},
	{"POST /printers/{id}/restart", "/printers/none/restart", adminOnly},
	{"POST /printers/{id}/rename", "/printers/none/rename", adminOnly},
	{"POST /printers/{id}/old-names/remove", "/printers/none/old-names/remove", adminOnly},
	{"POST /printers/{id}/identify", "/printers/none/identify", adminOnly},
	{"POST /printers/{id}/name-me", "/printers/none/name-me", adminOnly},
	{"POST /printers/{id}/name-me/stop", "/printers/none/name-me/stop", adminOnly},
	{"POST /name-me/stop", "/name-me/stop", adminOnly},
	{"DELETE /library/files/{name...}", "/library/files/none.gcode", adminOnly},

	// PrusaSlicer.
	{"GET /printer/{name}/api/version", "/printer/SIM01/api/version", keyOnly},
	{"POST /printer/{name}/api/files/local", "/printer/SIM01/api/files/local", keyOnly},

	// A main Pi.
	{"GET /link/v1/printers", "/link/v1/printers", keyOnly},
	{"GET /link/v1/history", "/link/v1/history", keyOnly},
	{"POST /link/v1/printers/{id}/{action}", "/link/v1/printers/none/restart", keyOnly},
	{"POST /link/v1/start/prepare", "/link/v1/start/prepare", keyOnly},
	{"POST /link/v1/start", "/link/v1/start", keyOnly},
}

// refused reports whether the answer means "not you", as opposed to
// anything the route itself says.
func refused(resp *http.Response, body string) bool {
	loc := resp.Header.Get("Location")
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return strings.HasPrefix(body, "login required")
	case http.StatusForbidden:
		return strings.HasPrefix(body, "Admin only.") || strings.HasPrefix(body, "Invalid or missing API key")
	case http.StatusSeeOther:
		return strings.HasPrefix(loc, "/login?next=") || loc == "/session-expired"
	}
	return false
}

func TestEveryRouteAndItsRoles(t *testing.T) {
	f := newDash(t, withRealAuth, func(_ string, d *Deps) {
		d.APIKey = func() string { return testKey }
		d.Config.Update(func(c *config.Config) { c.APIKey = testKey })
	})
	registered := f.s.routes.Patterns()
	inTable := map[string]bool{}
	all := http.NewServeMux()
	for _, rt := range routeTable {
		if inTable[rt.pattern] {
			t.Errorf("%s is in the table twice", rt.pattern)
			continue
		}
		inTable[rt.pattern] = true
		all.Handle(rt.pattern, http.NotFoundHandler())
		if !slices.Contains(registered, rt.pattern) {
			t.Errorf("%s is in the table but not registered", rt.pattern)
		}
	}
	for _, p := range registered {
		if !inTable[p] {
			t.Errorf("%s is registered but not in routeTable: add it, with who may use it", p)
		}
	}

	cookies := map[string]*http.Cookie{"s": f.guest().cookie, "a": f.admin().cookie}
	names := map[string]string{"n": "no login", "s": "guest", "a": "admin", "k": "API key"}
	for _, rt := range routeTable {
		method, _, _ := strings.Cut(rt.pattern, " ")
		probe, _ := http.NewRequest(method, "http://pi"+rt.path, nil)
		if _, got := all.Handler(probe); got != rt.pattern {
			t.Errorf("%s: the test request %s reaches %q", rt.pattern, rt.path, got)
		}
		for _, who := range []string{"n", "s", "a", "k"} {
			req, _ := http.NewRequest(method, f.srv.URL+rt.path, nil)
			if c := cookies[who]; c != nil {
				req.AddCookie(c)
			}
			if who == "k" {
				req.Header.Set("X-Api-Key", testKey)
			}
			resp, err := f.noRedirect().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 200)) // /events never ends
			resp.Body.Close()
			want := strings.Contains(string(rt.who), who)
			if got := !refused(resp, string(body)); got != want {
				t.Errorf("%s as %s: allowed %v, want %v (%d %.80q)", rt.pattern, names[who], got, want, resp.StatusCode, body)
			}
			if resp.StatusCode >= 500 || resp.StatusCode == http.StatusMethodNotAllowed {
				t.Errorf("%s as %s = %d", rt.pattern, names[who], resp.StatusCode)
			}
		}
	}
}

// A route on a plain http.ServeMux would not be seen by the test above.
func TestAllRoutesAreRecorded(t *testing.T) {
	for _, dir := range []string{".", "auth"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			b, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(b), "http.NewServeMux(") {
				t.Errorf("%s uses http.NewServeMux: use route.NewMux, which records the routes", name)
			}
		}
	}
}

// An address nobody registered tells a visitor without a login nothing.
func TestUnknownRouteNeedsLogin(t *testing.T) {
	f := newDash(t, withRealAuth)
	resp, err := f.noRedirect().Get(f.srv.URL + "/settings/secret")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("unknown address without login = %d", resp.StatusCode)
	}
}
