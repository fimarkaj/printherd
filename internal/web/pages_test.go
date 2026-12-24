package web

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/printer"
)

// Upload, Library and History are pages for both roles, in the shared
// layout; the admin-only parts are left out of the HTML for guests.
func TestPagesForBothRoles(t *testing.T) {
	f := newDash(t, withRealAuth)
	admin, guest := f.admin(), f.guest()
	for _, c := range []struct {
		path, want string
	}{
		{"/upload", `id="drop"`},
		{"/library/", `id="rows"`},
		{"/history", `id="outcome"`},
		{"/", `id="cards"`},
		{"/settings", "<h1>Settings</h1>"},
	} {
		for who, s := range map[string]*session{"admin": admin, "guest": guest} {
			code, body := s.do("GET", c.path, nil)
			if code != http.StatusOK || !strings.Contains(body, c.want) {
				t.Errorf("%s GET %s = %d, missing %q", who, c.path, code, c.want)
			}
			if !strings.Contains(body, `class="sidebar"`) || !strings.Contains(body, `href="/history"`) {
				t.Errorf("%s GET %s: no shared sidebar", who, c.path)
			}
		}
	}
	// Admin-only HTML is not sent to guests.
	for _, c := range []struct{ path, admin string }{
		{"/", `id="admin-tools"`},
		{"/library/", `id="admin-tools"`},
		{"/settings", `id="identify"`},
	} {
		if _, body := admin.do("GET", c.path, nil); !strings.Contains(body, c.admin) {
			t.Errorf("admin GET %s lacks %s", c.path, c.admin)
		}
		if _, body := guest.do("GET", c.path, nil); strings.Contains(body, c.admin) || strings.Contains(body, "data-delete") || strings.Contains(body, "clear-error") {
			t.Errorf("guest GET %s carries admin-only HTML (%s)", c.path, c.admin)
		}
	}
	if _, body := guest.do("GET", "/", nil); !strings.Contains(body, "Admin login") || strings.Contains(body, "Log out") {
		t.Error("guest sidebar should offer Admin login, not Log out")
	}
	if _, body := admin.do("GET", "/", nil); !strings.Contains(body, "Log out") {
		t.Error("admin sidebar has no Log out")
	}
}

func TestPrintersJSONAndRoles(t *testing.T) {
	f := newDash(t, withRealAuth)
	for name, s := range map[string]*session{"admin": f.admin(), "guest": f.guest()} {
		code, body := s.do("GET", "/api/printers", nil)
		var cards []cardView
		if code != 200 || json.Unmarshal([]byte(body), &cards) != nil || len(cards) < 2 {
			t.Fatalf("%s GET /api/printers = %d %s", name, code, body)
		}
		for _, c := range cards {
			if c.State == string(printer.StateIdle) && (!c.Free || c.Group != "free" || c.StateLabel != "Free" || c.Hint == "") {
				t.Errorf("idle card not derived: %+v", c)
			}
		}
	}
	if resp, err := http.Get(f.srv.URL + "/api/printers"); err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("/api/printers without a session: %v %v, want 401", resp, err)
	}
}

func TestNotFoundPage(t *testing.T) {
	f := newDash(t)
	code, body := f.req("GET", "/no-such-page", nil, "")
	if code != http.StatusNotFound || !strings.Contains(body, "This page isn't here") || !strings.Contains(body, "login-poster.webp") {
		t.Errorf("GET /no-such-page = %d\n%s", code, body)
	}
	if code, _ := f.req("POST", "/no-such-page", nil, ""); code != http.StatusNotFound {
		t.Errorf("POST /no-such-page = %d", code)
	}
}

func TestLoginPageSplit(t *testing.T) {
	f := newDash(t, withRealAuth)
	resp, err := http.Get(f.srv.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	page := string(b)
	for _, want := range []string{"Continue as guest", `action="/login/guest"`, "Admin login", `id="admin-form"`, "login-printer.webm"} {
		if !strings.Contains(page, want) {
			t.Errorf("login page lacks %q", want)
		}
	}
	if strings.Contains(page, "printing") && strings.Contains(page, "need someone") {
		t.Error("the login page shows status counts")
	}
}

// The login video is served with Range support and as video/webm; the mp4
// is not shipped.
func TestLoginVideoRange(t *testing.T) {
	f := newDash(t)
	req, _ := http.NewRequest("GET", f.srv.URL+"/static/video/login-printer.webm", nil)
	req.Header.Set("Range", "bytes=0-99")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || len(b) != 100 || resp.Header.Get("Content-Type") != "video/webm" {
		t.Errorf("range = %d, %d bytes, %q", resp.StatusCode, len(b), resp.Header.Get("Content-Type"))
	}
	if resp, _ := http.Get(f.srv.URL + "/static/video/login-printer.mp4"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("mp4 = %d, want 404", resp.StatusCode)
	}
	if resp, _ := http.Get(f.srv.URL + "/static/video/login-poster.webp"); resp.StatusCode != 200 {
		t.Errorf("poster = %d", resp.StatusCode)
	}
}

func TestNaturalLess(t *testing.T) {
	names := []string{"1", "2", "10", "11", "12", "A1", "A2", "A10"}
	for i := 1; i < len(names); i++ {
		if !naturalLess(names[i-1], names[i]) || naturalLess(names[i], names[i-1]) {
			t.Errorf("%q should sort before %q", names[i-1], names[i])
		}
	}
}

func TestDeriveCardGroups(t *testing.T) {
	cases := []struct {
		v     cardView
		group string
		pic   string
	}{
		{cardView{State: "idle"}, "free", "idle"},
		{cardView{State: "idle", Alert: "finished"}, "needs", "finished"},
		{cardView{State: "printing", Percent: 40}, "printing", "printing"},
		{cardView{State: "paused", Percent: 40}, "needs", "paused"},
		{cardView{State: "error", LastError: "MINTEMP"}, "needs", "attention"},
		{cardView{State: "disconnected"}, "offline", "idle"},
		{cardView{State: "offline", Pi: "Pi 2"}, "offline", "idle"},
	}
	for _, c := range cases {
		c.v.derive()
		if c.v.Group != c.group || c.v.Pic != c.pic {
			t.Errorf("%s/%s: group %q pic %q, want %q %q", c.v.State, c.v.Alert, c.v.Group, c.v.Pic, c.group, c.pic)
		}
	}
}
