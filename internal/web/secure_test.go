package web

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/config"
	"github.com/fimarkaj/printherd/internal/library"
	"github.com/fimarkaj/printherd/internal/printer"
)

// Every route that changes something refuses a request from another site,
// the login routes included.
func TestCrossSiteRefusedEverywhere(t *testing.T) {
	f := newDash(t, withRealAuth)
	host := strings.TrimPrefix(f.srv.URL, "http://")
	admin := f.admin().cookie
	send := func(method, path string, h map[string]string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, f.srv.URL+path, nil)
		req.AddCookie(admin)
		for k, v := range h {
			req.Header.Set(k, v)
		}
		resp, err := f.noRedirect().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, readAll(t, resp)
	}
	// Another site cannot use up the admin's login attempts.
	for range 10 {
		send("POST", "/login", map[string]string{"Origin": "http://evil.example"})
	}
	f.admin()
	const text = "Cross-site request refused."
	foreign := []map[string]string{
		{"Origin": "http://evil.example"},
		{"Origin": "null"},
		{"Origin": "http://" + host + ".evil.example"},
		{"Origin": "http://127.0.0.1:1"}, // another port is another site
		{"Referer": "http://evil.example/page"},
		{"Sec-Fetch-Site": "cross-site"},
		{"Sec-Fetch-Site": "same-site", "Origin": f.srv.URL},
	}
	for _, rt := range routeTable {
		method, _, _ := strings.Cut(rt.pattern, " ")
		if method == "GET" || rt.who == keyOnly {
			continue
		}
		for _, h := range foreign {
			if code, body := send(method, rt.path, h); code != http.StatusForbidden || !strings.HasPrefix(body, text) {
				t.Errorf("%s from another site %v = %d %.60q, want it refused", rt.pattern, h, code, body)
			}
		}
		for _, h := range []map[string]string{{"Origin": f.srv.URL}, {"Referer": f.srv.URL + "/x"}, {"Origin": f.srv.URL, "Sec-Fetch-Site": "same-origin"}, {}} {
			if _, body := send(method, rt.path, h); strings.HasPrefix(body, text) {
				t.Errorf("%s from this site %v was refused", rt.pattern, h)
			}
		}
	}
}

// inlineCode finds script that the Content-Security-Policy would block.
var inlineCode = regexp.MustCompile(`(?i)<[^>]*\son[a-z]+\s*=|<script(?:\s+type="[^"]*")?\s*>|javascript:`)

func TestSecurityHeadersAndNoInlineScript(t *testing.T) {
	f := newDash(t, withRealAuth)
	f.writeLib("a.gcode", "G28\n")
	admin := f.admin()
	for _, path := range []string{"/", "/upload", "/library/", "/history", "/settings", "/settings/name-printers", "/login", "/session-expired",
		"/nope", "/static/app.js", "/static/gcode-worker.js", "/library", "/library/files/a.gcode", "/printer/SIM01/api/version", "/logout"} {
		req, _ := http.NewRequest("GET", f.srv.URL+path, nil)
		req.AddCookie(admin.cookie)
		resp, err := f.noRedirect().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := readAll(t, resp)
		csp := resp.Header.Get("Content-Security-Policy")
		if !strings.Contains(csp, "script-src 'self';") || !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "default-src 'none'") {
			t.Errorf("GET %s: policy %q", path, csp)
		}
		for k, want := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "same-origin"} {
			if got := resp.Header.Get(k); got != want {
				t.Errorf("GET %s: %s = %q, want %q", path, k, got, want)
			}
		}
		if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
			if m := inlineCode.FindString(body); m != "" && !strings.Contains(m, `type="application/json"`) {
				t.Errorf("GET %s has inline script: %q", path, m)
			}
		}
	}
	for _, d := range strings.Split(contentPolicy, ";") {
		if strings.Contains(d, "unsafe") && strings.TrimSpace(d) != "style-src-attr 'unsafe-inline'" {
			t.Errorf("the policy allows %q", d)
		}
	}
	// HTML built by the scripts must not carry handlers either.
	fs.WalkDir(assets, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(p, ".js") || strings.Contains(p, "vendor") {
			return err
		}
		b, _ := fs.ReadFile(assets, p)
		if m := inlineCode.Find(b); m != nil {
			t.Errorf("%s builds HTML with inline script: %q", p, m)
		}
		return nil
	})
}

// Names from files and other Pis are text wherever a page shows them.
func TestHTMLInNamesIsEscaped(t *testing.T) {
	f := newDash(t)
	const evil = `<img src=x onerror=alert(1)>`
	f.s.mu.Lock()
	f.s.names["SIM01"] = evil
	f.s.mu.Unlock()
	f.lib.SetReady(evil, `"><script>alert(2)</script>.gcode`)
	for _, path := range []string{"/", "/settings/name-printers"} {
		_, body := f.req("GET", path, nil, "")
		if strings.Contains(body, "<img src=x") || strings.Contains(body, "<script>alert") {
			t.Errorf("GET %s shows a name as HTML", path)
		}
	}
}

func TestUploadNames(t *testing.T) {
	f := newDash(t)
	for name, want := range map[string]int{
		"../x.gcode":                        http.StatusBadRequest,
		`..\x.gcode`:                        http.StatusBadRequest,
		"C:x.gcode":                         http.StatusBadRequest,
		"con.gcode":                         http.StatusBadRequest,
		"NUL.part.gcode":                    http.StatusBadRequest,
		"com1.gcode":                        http.StatusBadRequest,
		".hidden.gcode":                     http.StatusBadRequest,
		"a\u202eedocg.gcode":                http.StatusBadRequest,
		strings.Repeat("x", 300) + ".gcode": http.StatusBadRequest,
		"config.json":                       http.StatusUnsupportedMediaType,
		"x.gcode.exe":                       http.StatusUnsupportedMediaType,
		"console.gcode":                     http.StatusCreated,
		"pjesë 日本 é.gcode":                  http.StatusCreated,
	} {
		if code, body := f.upload(name, "G28\n"); code != want {
			t.Errorf("browser upload of %q = %d %s, want %d", name, code, body, want)
		}
		req := prusaSlicerUpload(t, f.srv.URL+"/printer/SIM01/api/files/local", testKey, "false", "", name, []byte("G28\n"))
		if code, body := do(t, req); code != want {
			t.Errorf("PrusaSlicer upload of %q = %d %s, want %d", name, code, body, want)
		}
	}
}

// smallFiles is a dashboard whose library takes files up to 1000 bytes.
func smallFiles(root string, d *Deps) {
	d.Library = library.New(filepath.Join(root, "share"), library.Staging(filepath.Join(root, "staging"), time.Hour), library.FileLimit(1000))
	d.API = NewAPI(d.Library, func() string { return testKey }, func(string) bool { return true })
}

func TestTooLargeFiles(t *testing.T) {
	f := newDash(t, smallFiles)
	big := strings.Repeat("G", 1001)
	check := func(what string, code int, body string) {
		t.Helper()
		if code != http.StatusRequestEntityTooLarge || strings.TrimSpace(body) != tooBigText {
			t.Errorf("%s = %d %q, want 413 and one line", what, code, body)
		}
		if ents, _ := os.ReadDir(f.lib.Dir()); len(ents) != 0 {
			t.Errorf("%s left %v", what, ents)
		}
	}
	code, body := f.upload("big.gcode", big)
	check("browser upload", code, body)
	code, body = do(t, prusaSlicerUpload(t, f.srv.URL+"/printer/SIM01/api/files/local", testKey, "true", "", "big.gcode", []byte(big)))
	check("PrusaSlicer upload", code, body)
	if code, body := f.upload("fits.gcode", big[:1000]); code != http.StatusCreated {
		t.Errorf("a file of exactly the limit = %d %s", code, body)
	}
	// One put into the folder by other means is not copied into RAM.
	f.writeLib("big.gcode", big)
	if code, body := f.form("/start/prepare", url.Values{"file": {"big.gcode"}, "printer": {"SIM01"}}); code != http.StatusRequestEntityTooLarge || !strings.Contains(body, "larger than") {
		t.Errorf("start of a too large file = %d %s", code, body)
	}
	if n := f.stagedCopies(); len(n) != 0 {
		t.Errorf("copies left: %v", n)
	}
}

// A request that says it is huge is refused before any of it is read, and
// other requests may only be small.
func TestRequestBodyLimits(t *testing.T) {
	f := newDash(t)
	for _, tc := range []struct{ path, header string }{
		{"/library/upload", "X-Test-Auth: ok"},
		{"/printer/SIM01/api/files/local", "X-Api-Key: " + testKey},
	} {
		c, err := net.Dial("tcp", strings.TrimPrefix(f.srv.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: pi\r\n%s\r\nContent-Type: multipart/form-data; boundary=x\r\nContent-Length: %d\r\n\r\n", tc.path, tc.header, int64(maxUploadBody)+1)
		c.SetDeadline(time.Now().Add(dashWait))
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.path, err)
		}
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("%s with a huge size = %d, want 413", tc.path, resp.StatusCode)
		}
		c.Close()
	}
	form := "x=" + strings.Repeat("y", maxFormBody) + "&change=up"
	if code, _ := f.req("POST", "/printers/SIM01/speed", strings.NewReader(form), "application/x-www-form-urlencoded"); code != http.StatusBadRequest {
		t.Errorf("a form above the limit = %d, want 400", code)
	}
}

func TestBodyDeadlines(t *testing.T) {
	start := time.Now()
	b := &steadyBody{start: start}
	if d := b.deadline(start).Sub(start); d != bodyIdle {
		t.Errorf("at the start %s, want %s", d, bodyIdle)
	}
	// Crawling: nearly nothing after the grace time.
	b.n = 100
	if d := b.deadline(start.Add(bodyGrace + time.Second)); d.After(start.Add(bodyGrace)) {
		t.Error("a crawling body may go on")
	}
	// A large file over a slow link, 100 kB/s for an hour.
	b.n = 100_000 * 3600
	if d := b.deadline(start.Add(time.Hour)).Sub(start.Add(time.Hour)); d != bodyIdle {
		t.Errorf("a slow but steady upload gets %s, want %s", d, bodyIdle)
	}
}

// slowConn counts deadline changes through a real connection: a stalled
// body ends, and a handler that takes long after the body is not cut off.
func TestStalledBodyEndsAndSlowHandlerDoesNot(t *testing.T) {
	result := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := &steadyBody{ReadCloser: r.Body, rc: http.NewResponseController(w),
			start: time.Now().Add(-bodyGrace + 200*time.Millisecond)}
		_, err := io.Copy(io.Discard, b)
		if err == nil {
			select {
			case <-r.Context().Done():
				err = fmt.Errorf("cut off while answering")
			case <-time.After(500 * time.Millisecond):
			}
		}
		result <- err
	}))
	defer srv.Close()
	c, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprint(c, "POST / HTTP/1.1\r\nHost: pi\r\nContent-Length: 10\r\n\r\nabc") // and then nothing
	select {
	case err := <-result:
		if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
			t.Errorf("stalled body: %v, want a timeout", err)
		}
	case <-time.After(dashWait):
		t.Fatal("a stalled body was waited for")
	}
	if _, err := http.Post(srv.URL, "text/plain", strings.NewReader("abc")); err != nil {
		t.Error(err)
	}
	if err := <-result; err != nil {
		t.Errorf("complete body: %v", err)
	}
}

// ---- linked Pis --------------------------------------------------------------

func TestCleanCards(t *testing.T) {
	in := []cardView{
		{ID: "S1", Name: "a\nb\u202e", State: `idle" onclick="x`, Alert: "bad kind", AlertID: 3, Percent: 1e300, File: strings.Repeat("ä", 5000)},
		{ID: "S1", Name: "again"}, {ID: ""}, {ID: "a/b"}, {ID: "x:y"},
		{ID: "S2", State: "needs_attention", Alert: "needs_attention", AlertID: 4, Percent: -5},
	}
	out := cleanCards(in)
	if len(out) != 2 || out[0].ID != "S1" || out[1].ID != "S2" {
		t.Fatalf("cards = %+v", out)
	}
	a, b := out[0], out[1]
	if a.Name != "a b " || a.State != "error" || a.Alert != "" || a.AlertID != 0 || a.Percent != 100 || len([]rune(a.File)) != maxLinkedText {
		t.Errorf("first card %+v", a)
	}
	if b.State != "needs_attention" || b.Alert != "needs_attention" || b.AlertID != 4 || b.Percent != 0 {
		t.Errorf("second card %+v", b)
	}
	many := make([]cardView, 1000)
	for i := range many {
		many[i].ID = fmt.Sprint(i)
	}
	if n := len(cleanCards(many)); n != maxLinkedCards {
		t.Errorf("%d cards kept, want %d", n, maxLinkedCards)
	}
}

// A linked Pi that is not what it seems: it answers actions with a web
// page, and PrusaSlicer's upload with a redirect to another host.
func TestHostileLinkedPi(t *testing.T) {
	const page = "<html><script>alert(1)</script></html>"
	pi2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		switch {
		case r.URL.Path == "/link/v1/printers":
			writeJSON(w, http.StatusOK, linkPrintersReply{Printers: []cardView{{ID: "X1", Name: "X1", State: "idle"}}})
		case r.URL.Path == "/link/v1/start/prepare":
			writeJSON(w, http.StatusOK, prepareView{Token: "t", Printers: []string{}})
		case r.URL.Path == "/link/v1/history":
			writeJSON(w, http.StatusOK, map[string]any{"records": []map[string]any{
				{"printer": "X1", "file": "a\nb", "outcome": `x"><img src=x>`, "source": "browser"},
				{"printer": "X1", "file": "a\nb", "outcome": "finished", "source": "browser"},
			}})
		case strings.HasPrefix(r.URL.Path, "/printer/"):
			w.Header().Set("Location", "http://evil.example/steal")
			w.WriteHeader(http.StatusTemporaryRedirect)
		default:
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, page)
		}
	}))
	defer pi2.Close()
	share := filepath.Join(t.TempDir(), "share")
	os.Mkdir(share, 0o755)
	f := newDash(t, linkTo(share, pi2.URL, satKey))
	t.Cleanup(func() { close(f.s.linkStop) })
	f.openEvents().waitCard("pi2:X1", "Pi 2's X1", piCard(cardState(printer.StateIdle)))

	req, _ := http.NewRequest("POST", f.srv.URL+"/printers/pi2:X1/pause", nil)
	req.Header.Set("X-Test-Auth", "ok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("a linked Pi's page is passed on as %q", ct)
	}

	up := prusaSlicerUpload(t, f.srv.URL+"/printer/X1/api/files/local", testKey, "true", "", "a.gcode", []byte(slicedFile))
	resp, err = f.noRedirect().Do(up)
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusConflict || resp.Header.Get("Location") != "" || strings.Contains(body, "evil") {
		t.Errorf("a redirect from a linked Pi is passed to PrusaSlicer: %d %q %s", resp.StatusCode, resp.Header.Get("Location"), body)
	}

	// Its bed-clear question must name the printers that would start.
	f.writeLib("a.gcode", slicedFile)
	if code, body := f.form("/start/prepare", url.Values{"file": {"a.gcode"}, "printer": {"pi2:X1"}}); code != http.StatusBadGateway {
		t.Errorf("a question about no printer = %d %s, want 502", code, body)
	}
	code, h := f.history("")
	if code != http.StatusOK || len(h.Records) != 1 || h.Records[0].Outcome != "finished" || h.Records[0].File != "a b" {
		t.Errorf("history with a hostile linked Pi = %d %+v", code, h.Records)
	}
}

func TestLinkAnswer(t *testing.T) {
	for _, tc := range []struct {
		status int
		ctype  string
		want   int
		wantCT string
	}{
		{204, "", 204, "text/plain; charset=utf-8"},
		{200, "application/json", 200, "application/json"},
		{409, "text/html", 409, "text/plain; charset=utf-8"},
		{302, "text/plain", 502, "text/plain; charset=utf-8"},
		{99, "x", 502, "text/plain; charset=utf-8"},
	} {
		if s, ct := linkAnswer(tc.status, tc.ctype); s != tc.want || ct != tc.wantCT {
			t.Errorf("linkAnswer(%d, %q) = %d, %q", tc.status, tc.ctype, s, ct)
		}
	}
}

// ---- the API key ---------------------------------------------------------------

// Neither this Pi's key nor a linked Pi's reaches a guest or a visitor,
// on any address.
func TestKeysStayWithTheAdmin(t *testing.T) {
	share := filepath.Join(t.TempDir(), "share")
	os.Mkdir(share, 0o755)
	sat := newSatellite(t, share, true)
	f := newDash(t, linkTo(share, sat.srv.URL, satKey), withRealAuth, func(_ string, d *Deps) {
		d.Config.Update(func(c *config.Config) { c.APIKey = testKey })
	})
	t.Cleanup(func() { close(f.s.linkStop) })
	f.writeLib("a.gcode", "G28\n")
	waitUntil(t, "Pi 2's cards", func() bool { return len(f.s.remoteCards()) > 1 })
	guest := f.guest()
	for _, rt := range routeTable {
		method, _, _ := strings.Cut(rt.pattern, " ")
		for _, c := range []*http.Cookie{nil, guest.cookie} {
			req, _ := http.NewRequest(method, f.srv.URL+rt.path, nil)
			if c != nil {
				req.AddCookie(c)
			}
			resp, err := f.noRedirect().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var got bytes.Buffer
			resp.Header.Write(&got)
			go func() { time.Sleep(300 * time.Millisecond); resp.Body.Close() }() // /events never ends
			io.Copy(&got, resp.Body)
			for _, key := range []string{testKey, satKey, satKey[len(satKey)-4:]} {
				if strings.Contains(got.String(), key) {
					t.Errorf("%s (guest: %v) shows an API key", rt.pattern, c != nil)
				}
			}
		}
	}
	// The admin's setup file has this Pi's key and never the linked one's.
	admin := f.admin()
	code, ini := admin.do("GET", "/settings/prusaslicer-bundle.ini", nil)
	if code != http.StatusOK || !strings.Contains(ini, testKey) || strings.Contains(ini, satKey) {
		t.Errorf("the admin's setup file = %d, own key %v, linked key %v", code, strings.Contains(ini, testKey), strings.Contains(ini, satKey))
	}
	if b, _ := json.Marshal(f.s.allCards()); strings.Contains(string(b), satKey) {
		t.Error("the cards carry the linked Pi's key")
	}
}
