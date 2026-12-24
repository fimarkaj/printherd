package auth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/config"
)

func TestLinkedPisInSettings(t *testing.T) {
	f := newFixture(t, testPassword)
	c := f.login(testPassword)
	add := func(label, u, key string) *httptest.ResponseRecorder {
		return f.do("POST", "/settings", url.Values{"csrf": {f.csrf(c)}, "action": {"add_link"},
			"label": {label}, "url": {u}, "api_key": {key}}, c, "")
	}
	rec := add("Pi 2", "http://192.0.2.200", "SECRETKEY9876")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Pi 2 saved") {
		t.Fatalf("add: %d %s", rec.Code, rec.Body.String())
	}
	var links []config.LinkedPi
	f.cfg.View(func(c *config.Config) { links = append(links, c.LinkedPis...) })
	if len(links) != 1 || links[0] != (config.LinkedPi{Label: "Pi 2", URL: "http://192.0.2.200", APIKey: "SECRETKEY9876"}) {
		t.Fatalf("saved %+v", links)
	}
	// The key is never shown again, only its end.
	page := f.do("GET", "/settings", nil, c, "").Body.String()
	if strings.Contains(page, "SECRETKEY9876") || !strings.Contains(page, "…9876") || !strings.Contains(page, "http://192.0.2.200") {
		t.Errorf("settings page leaks or misses the link: %s", page)
	}
	if rec := add("Pi 3", "not a url", "K"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "address") {
		t.Errorf("bad address: %d", rec.Code)
	}
	// This Pi's own key means that it would be linked to itself.
	var own string
	f.cfg.View(func(c *config.Config) { own = c.APIKey })
	if rec := add("Pi 3", "http://192.0.2.201", own); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "own API key") {
		t.Errorf("own key: %d", rec.Code)
	}
	f.cfg.View(func(c *config.Config) { links = c.LinkedPis })
	if len(links) != 1 {
		t.Errorf("%d linked Pis after refused links, want 1", len(links))
	}
	// Without the form token nothing changes.
	rec = f.do("POST", "/settings", url.Values{"action": {"remove_link"}, "slug": {"pi2"}}, c, "")
	if rec.Code != http.StatusForbidden {
		t.Errorf("remove without csrf: %d", rec.Code)
	}
	rec = f.do("POST", "/settings", url.Values{"csrf": {f.csrf(c)}, "action": {"remove_link"}, "slug": {"pi2"}}, c, "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Pi 2 unlinked") {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body.String())
	}
	f.cfg.View(func(c *config.Config) { links = c.LinkedPis })
	if len(links) != 0 {
		t.Errorf("still linked: %+v", links)
	}
}
