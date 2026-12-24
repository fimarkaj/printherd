package web

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/printer"
)

// A refresh that left the page before a rename and arrives after it must
// not start a call on the renamed printer.
func TestWizardRefreshWithAStaleNameIsRefused(t *testing.T) {
	r := newRig(t, "", 0)
	if code, _ := r.rename("4"); code != http.StatusNoContent {
		t.Fatal("rename")
	}
	resp, err := http.PostForm(r.srv.URL+"/printers/SIM01/name-me", url.Values{"name": {"SIM01"}, "fresh": {"1"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || r.calling() {
		t.Errorf("stale refresh = %d (calling %v), want 409 and no call", resp.StatusCode, r.calling())
	}
	stays(t, "silence", 100*time.Millisecond, func() bool { return len(r.ran()) == 0 })
}

// After a print started, refreshes do not bring the call back; only a new
// visit to the printer (fresh=1) does.
func TestWizardDoesNotResumeAfterAJobUntilFresh(t *testing.T) {
	r := newRig(t, "G1 X9 Y1*", 300*time.Millisecond)
	r.s.leaseFor = 10 * time.Second // the lease must not be what ends the call
	form := func(fresh string) int {
		resp, err := http.PostForm(r.srv.URL+"/printers/SIM01/name-me", url.Values{"name": {"SIM01"}, "fresh": {fresh}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := form("1"); code != http.StatusNoContent {
		t.Fatalf("first call = %d", code)
	}
	waitUntil(t, "beeping", func() bool { return r.count(beepCmd) >= 2 })
	r.startJob(30)
	waitUntil(t, "the call to end", func() bool { return !r.calling() })
	waitUntil(t, "the job to finish", func() bool { return r.p.Status().Job.State == printer.JobFinished })
	if code := form(""); code != http.StatusConflict || r.calling() {
		t.Errorf("refresh after a job = %d (calling %v), want 409 and no call", code, r.calling())
	}
	if code := form("1"); code != http.StatusNoContent || !r.calling() {
		t.Errorf("fresh call after a job = %d (calling %v), want 204 and a call", code, r.calling())
	}
	r.post("/name-me/stop")
}
