package web

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/printer"
)

// readyNotStarted checks that an upload-and-print to an idle printer only
// left the file ready, and that nothing starts it later.
func readyNotStarted(t *testing.T, code int, v map[string]any, ready func(string) (string, bool), p *printer.Printer, name, file string) {
	t.Helper()
	if code != http.StatusCreated || v["effectivePrint"] != false || v["done"] != true {
		t.Errorf("upload and print = %d %v, want 201, done, not printing", code, v)
	}
	if got, ok := ready(name); !ok || got != file {
		t.Errorf("Ready(%s) = %q %v, want %s", name, got, ok, file)
	}
	time.Sleep(150 * time.Millisecond)
	if s := p.Status(); s.State != printer.StateIdle || s.Job.State != "" {
		t.Errorf("%s is %s with job %q: it started by itself", name, s.State, s.Job.State)
	}
}

func TestDirectStartOffOnlyMarksReady(t *testing.T) {
	f := newDash(t)
	allow(t, f.cfg, false, true)
	st := f.openEvents()
	code, v := f.apiPrint("SIM01", "part.gcode", slicedFile)
	readyNotStarted(t, code, v, f.lib.Ready, f.printers["SIM01"], "SIM01", "part.gcode")
	st.waitCard("SIM01", "the ready file on the card", func(v cardView) bool { return v.Free && v.Hint == "Ready: part.gcode" })
	if len(f.stagedCopies()) != 0 {
		t.Error("a print copy was made although nothing starts")
	}
	if err := (&Server{s: f.s}).StartUpload("SIM01", "part.gcode"); !errors.Is(err, ErrDirectStartOff) {
		t.Errorf("StartUpload = %v, want ErrDirectStartOff", err)
	}

	// Under an old name of the printer.
	if code, body := f.rename("SIM02", "Room7"); code != http.StatusNoContent {
		t.Fatalf("rename = %d %s", code, body)
	}
	code, v = f.apiPrint("SIM02", "old.gcode", slicedFile)
	readyNotStarted(t, code, v, f.lib.Ready, f.printers["SIM02"], "Room7", "old.gcode")

	// The dashboard still starts it, through its question.
	q := f.prepare("part.gcode", "SIM01")
	if code, sv := f.confirm(q.Token, nil); code != http.StatusOK || len(sv.Started) != 1 {
		t.Errorf("start from the dashboard = %d %+v", code, sv)
	}

	// Switching it on starts nothing that is waiting.
	allow(t, f.cfg, true, true)
	time.Sleep(150 * time.Millisecond)
	if s := f.printers["SIM02"].Status(); s.Job.State != "" {
		t.Error("switching direct start on started a waiting file")
	}
}

// For an upload through a main Pi, the setting of the Pi with the printer
// counts, not the main one's.
func TestDirectStartIsTheOwningPisSetting(t *testing.T) {
	f, sat := newLinked(t)
	f.openEvents().waitCard("pi2:S1", "Pi 2's S1 idle", piCard(cardState(printer.StateIdle)))
	allow(t, f.cfg, true, true)
	allow(t, sat.cfg, false, false)
	code, v := f.apiPrint("S1", "one.gcode", slicedFile)
	readyNotStarted(t, code, v, sat.lib.Ready, sat.printers["S1"], "S1", "one.gcode")

	allow(t, f.cfg, false, true)
	allow(t, sat.cfg, true, false)
	if code, v := f.apiPrint("S1", "two.gcode", slicedFile); code != http.StatusCreated || v["effectivePrint"] != true {
		t.Errorf("allowed on Pi 2, off here: %d %v, want it started", code, v)
	}
}

// Switching guests off closes a guest's open live stream at once, and
// leaves the admin's open.
func TestGuestsOffEndsTheirLiveStream(t *testing.T) {
	f := newDash(t, withRealAuth)
	admin := f.admin()
	open := func(s *session) (ended chan struct{}) {
		t.Helper()
		req, _ := http.NewRequest("GET", f.srv.URL+"/events", nil)
		req.AddCookie(s.cookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /events = %d", resp.StatusCode)
		}
		ended = make(chan struct{})
		go func() {
			defer close(ended)
			buf := make([]byte, 4096)
			for {
				if _, err := resp.Body.Read(buf); err != nil {
					return
				}
			}
		}()
		return ended
	}
	f.s.refresh = time.Hour // no help from the regular check
	guestEnded, adminEnded := open(f.guest()), open(admin)
	_, page := admin.do("GET", "/settings", nil)
	csrf := csrfRE.FindStringSubmatch(page)[1]
	if code, body := admin.do("POST", "/settings", url.Values{"csrf": {csrf}, "action": {"set_guests"}, "value": {"off"}}); code != http.StatusOK || !strings.Contains(body, "now off") {
		t.Fatalf("switching guests off = %d", code)
	}
	select {
	case <-guestEnded:
	case <-time.After(dashWait):
		t.Fatal("the guest still gets live updates")
	}
	select {
	case <-adminEnded:
		t.Error("the admin's live updates ended too")
	case <-time.After(100 * time.Millisecond):
	}
}
