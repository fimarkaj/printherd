package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/printer"
)

func (f *dashFixture) speed(id, change string) (int, string) {
	f.t.Helper()
	return f.form("/printers/"+id+"/speed", url.Values{"change": {change}})
}

func cardSpeed(want string) func(cardView) bool {
	return func(v cardView) bool { return v.CanSpeed && v.Speed == want }
}

func TestSpeedButtons(t *testing.T) {
	f := newDash(t)
	st := f.openEvents()
	f.startLongJob("SIM01")
	st.waitCard("SIM01", "speed 100", cardSpeed("Speed 100% (set from dashboard)"))

	for _, c := range []struct{ change, want string }{
		{"up", "Speed 110%"}, {"up", "Speed 120%"}, {"down", "Speed 110%"}, {"reset", "Speed 100%"}, {"down", "Speed 90%"},
	} {
		if code, body := f.speed("SIM01", c.change); code != http.StatusNoContent {
			t.Fatalf("speed %s = %d %s", c.change, code, body)
		}
		st.waitCard("SIM01", c.want, cardSpeed(c.want+" (set from dashboard)"))
	}
	if got := f.printers["SIM01"].Status().Job.Speed; got != 90 {
		t.Errorf("printer speed = %d, want 90", got)
	}

	// The printer clamps; the buttons can't run away.
	for range 20 {
		f.speed("SIM01", "up")
	}
	st.waitCard("SIM01", "speed 200", cardSpeed("Speed 200% (set from dashboard)"))
}

func TestSpeedRefused(t *testing.T) {
	f := newDash(t)
	f.waitState("SIM02", printer.StateIdle)
	code, body := f.speed("SIM02", "up")
	if code != http.StatusConflict || !strings.Contains(body, "no print running") {
		t.Errorf("speed on an idle printer = %d %q, want 409", code, body)
	}
	if code, _ := f.speed("SIM02", "faster"); code != http.StatusBadRequest {
		t.Errorf("speed with a bad change = %d, want 400", code)
	}
	if code, _ := f.speed("NOPE", "up"); code != http.StatusNotFound {
		t.Errorf("speed on an unknown printer = %d, want 404", code)
	}
}

func TestSpeedNeedsLoginAndSameOrigin(t *testing.T) {
	f := newDash(t)
	f.startLongJob("SIM01")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.PostForm(f.srv.URL+"/printers/SIM01/speed", url.Values{"change": {"up"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("speed without login = %d, want redirect to login", resp.StatusCode)
	}
	req, _ := http.NewRequest("POST", f.srv.URL+"/printers/SIM01/speed", strings.NewReader("change=up"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Test-Auth", "ok")
	req.Header.Set("Origin", "http://evil.example")
	if code, _ := do(t, req); code != http.StatusForbidden {
		t.Errorf("cross-site speed = %d, want 403", code)
	}
	if got := f.printers["SIM01"].Status().Job.Speed; got != 100 {
		t.Errorf("speed after refused requests = %d, want 100", got)
	}
}

func TestCardSpeedOnlyWhilePrinting(t *testing.T) {
	s, _ := newServer(Deps{})
	s.names["P01"] = "P01"
	job := printer.Job{File: "a.gcode", State: printer.JobRunning, Speed: 130, MinutesLeft: -1}
	for st := range stateLabels {
		v := s.card("P01", printer.Snapshot{State: st, Job: job})
		want := st == printer.StatePrinting || st == printer.StatePausing || st == printer.StatePaused
		if v.CanSpeed != want {
			t.Errorf("%s: CanSpeed = %v, want %v", st, v.CanSpeed, want)
		}
		if want && v.Speed != "Speed 130% (set from dashboard)" {
			t.Errorf("%s: Speed = %q", st, v.Speed)
		}
		if !want && v.Speed != "" {
			t.Errorf("%s: Speed = %q, want none", st, v.Speed)
		}
	}
}
