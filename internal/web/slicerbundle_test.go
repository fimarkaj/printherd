package web

import (
	"bufio"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/config"
	"github.com/fimarkaj/printherd/internal/web/auth"
)

// parseINI reads a PrusaSlicer config bundle the way its loader sees it:
// "[section]" headers and "key = value" lines.
func parseINI(t *testing.T, text string) (order []string, sections map[string]map[string]string) {
	t.Helper()
	sections = map[string]map[string]string{}
	var cur map[string]string
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "":
		case strings.HasPrefix(line, "["):
			if !strings.HasSuffix(line, "]") {
				t.Fatalf("bad section line %q", line)
			}
			name := line[1 : len(line)-1]
			if sections[name] != nil {
				t.Fatalf("duplicate section %q", name)
			}
			cur = map[string]string{}
			sections[name] = cur
			order = append(order, name)
		default:
			k, v, ok := strings.Cut(line, " = ")
			if !ok || cur == nil {
				t.Fatalf("bad line %q", line)
			}
			cur[k] = v
		}
	}
	return order, sections
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSlicerBundle(t *testing.T) {
	f := newDash(t)
	// The fixture's upload API accepts testKey; make it the settings key too.
	f.cfg.Update(func(c *config.Config) { c.APIKey = testKey })
	key := testKey

	req, err := http.NewRequest("GET", f.srv.URL+"/settings/prusaslicer-bundle.ini", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Test-Auth", "ok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Disposition"); got != `attachment; filename="printherd-bundle.ini"` {
		t.Errorf("Content-Disposition = %q", got)
	}
	order, secs := parseINI(t, readAll(t, resp))

	host := strings.TrimPrefix(f.srv.URL, "http://")
	names := []string{"SIM01", "SIM02", f.s.name(f.unnamed)} // the unnamed printer shows as unnamed-...
	if len(order) != len(names) {
		t.Fatalf("sections = %v, want one per printer", order)
	}
	for _, name := range names {
		sec := secs["physical_printer:Farm "+name]
		if sec == nil {
			t.Errorf("no section for %s in %v", name, order)
			continue
		}
		for k, v := range map[string]string{
			"host_type":        "octoprint",
			"print_host":       "http://" + host + "/printer/" + url.PathEscape(name),
			"printhost_apikey": key,
			"preset_name":      "Original Prusa i3 MK3S & MK3S+",
			"preset_names":     `"Original Prusa i3 MK3S & MK3S+"`,
		} {
			if sec[k] != v {
				t.Errorf("%s: %s = %q, want %q", name, k, sec[k], v)
			}
		}
	}

	// What the file points PrusaSlicer at works: print_host + /api/version
	// answers to that key, for every printer.
	for name, sec := range secs {
		u := sec["print_host"] + "/api/version"
		if code, body := do(t, versionReq(t, u, sec["printhost_apikey"])); code != 200 || !strings.Contains(body, "OctoPrint") {
			t.Errorf("%s: GET %s = %d %s", name, u, code, body)
		}
	}
}

func TestSlicerBundleFollowsRename(t *testing.T) {
	f := newDash(t)
	if code, body := f.rename(f.unnamed, "P03"); code != http.StatusNoContent {
		t.Fatalf("rename = %d %s", code, body)
	}
	_, body := f.req("GET", "/settings/prusaslicer-bundle.ini", nil, "")
	_, secs := parseINI(t, body)
	sec := secs["physical_printer:Farm P03"]
	if sec == nil || !strings.HasSuffix(sec["print_host"], "/printer/P03") {
		t.Errorf("renamed printer missing from bundle:\n%s", body)
	}
}

func TestBuildSlicerBundleKeepsSyntax(t *testing.T) {
	out := buildSlicerBundle([]slicerPrinter{{Name: "a]b\n[x]"}, {Name: "7"}}, "pi:8080", "k\r\ney")
	order, secs := parseINI(t, out)
	if len(order) != 2 || order[1] != "physical_printer:Farm 7" {
		t.Fatalf("sections = %q\n%s", order, out)
	}
	if got := secs[order[1]]["print_host"]; got != "http://pi:8080/printer/7" {
		t.Errorf("print_host = %q", got)
	}
	if out := buildSlicerBundle(nil, "h", "k"); out != "" {
		t.Errorf("no printers should give an empty bundle, got %q", out)
	}
}

// With the real login, the bundle (which holds the API key) is refused
// without a session and served with one, and no page that works without a
// login shows the key.
func TestSlicerBundleNeedsRealLogin(t *testing.T) {
	var login *auth.Auth
	f := newDash(t, func(_ string, d *Deps) { login = auth.New(d.Config); d.Auth = login })
	var key string
	f.cfg.View(func(c *config.Config) { key = c.APIKey })
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string, cookie *http.Cookie) (int, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", f.srv.URL+path, nil)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, readAll(t, resp)
	}

	code, body := get("/settings/prusaslicer-bundle.ini", nil)
	if code != http.StatusSeeOther || strings.Contains(body, key) {
		t.Fatalf("without login: %d, key leaked: %v", code, strings.Contains(body, key))
	}

	// First run: setting the password logs in.
	resp, err := client.PostForm(f.srv.URL+"/login", url.Values{"code": {login.SetupCode()}, "password": {"correct horse"}, "confirm": {"correct horse"}})
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	if len(resp.Cookies()) == 0 {
		t.Fatalf("login gave no cookie: %d", resp.StatusCode)
	}
	cookie := resp.Cookies()[0]

	code, body = get("/settings/prusaslicer-bundle.ini", cookie)
	if code != 200 || !strings.Contains(body, "printhost_apikey = "+key) {
		t.Fatalf("with login: %d\n%s", code, body)
	}
	if code, body = get("/settings", cookie); code != 200 || !strings.Contains(body, "/settings/prusaslicer-bundle.ini") || !strings.Contains(body, "Import Config Bundle") {
		t.Errorf("settings page has no PrusaSlicer setup box: %d\n%s", code, body)
	}
	if _, body = get("/", cookie); strings.Contains(body, key) {
		t.Error("the dashboard page contains the API key")
	}
}

func TestSlicerPresetForEveryModelAndNozzle(t *testing.T) {
	// The names in Prusa's vendor profile PrusaResearch 2.5.20.
	for _, tc := range []struct{ model, nozzle, want string }{
		{"mk3", "0.25", "Original Prusa i3 MK3 0.25 nozzle"},
		{"mk3", "0.4", "Original Prusa i3 MK3"},
		{"mk3", "0.6", "Original Prusa i3 MK3 0.6 nozzle"},
		{"mk3", "0.8", "Original Prusa i3 MK3 0.8 nozzle"},
		{"mk3s", "0.25", "Original Prusa i3 MK3S & MK3S+ 0.25 nozzle"},
		{"mk3s", "0.4", "Original Prusa i3 MK3S & MK3S+"},
		{"mk3s", "0.6", "Original Prusa i3 MK3S & MK3S+ 0.6 nozzle"},
		{"mk3s", "0.8", "Original Prusa i3 MK3S & MK3S+ 0.8 nozzle"},
		{"", "", "Original Prusa i3 MK3S & MK3S+"},
		{"mk4", "0.4", "Original Prusa i3 MK3S & MK3S+"},
		{"mk3", "1.0", "Original Prusa i3 MK3S & MK3S+"},
	} {
		p := config.SlicerProfile{Model: tc.model, Nozzle: tc.nozzle}
		ini := buildSlicerBundle([]slicerPrinter{{Name: "1", Profile: p}}, "pi", "K")
		if !strings.Contains(ini, "preset_name = "+tc.want+"\n") || !strings.Contains(ini, `preset_names = "`+tc.want+`"`+"\n") {
			t.Errorf("%q %q:\n%s\nwant %s", tc.model, tc.nozzle, ini, tc.want)
		}
	}
}
