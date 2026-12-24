package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/config"
	"github.com/fimarkaj/printherd/internal/history"
	"github.com/fimarkaj/printherd/internal/printer"
)

// Linked Pis from config.json are registered before the handler is handed
// back, so the first request after startup (a forwarded PrusaSlicer upload,
// history) never meets an empty list. This was TestRunLinkedPis's flake.
func TestLinkedPisRegisteredBeforeFirstRequest(t *testing.T) {
	cfg, err := config.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *config.Config) {
		c.LinkedPis = []config.LinkedPi{{Label: "Pi 2", URL: "http://127.0.0.1:1", APIKey: "k"}}
	}); err != nil {
		t.Fatal(err)
	}
	s, _ := newServer(Deps{Config: cfg, APIKey: func() string { return "x" }, linkPoll: time.Hour})
	defer close(s.linkStop)
	s.mu.Lock()
	n := len(s.linkOrder)
	s.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d linked Pis known right after newServer, want 1", n)
	}
}

func (f *dashFixture) history(query string) (int, historyReply) {
	f.t.Helper()
	code, body := f.req("GET", "/api/history"+query, nil, "")
	var v historyReply
	if code == http.StatusOK {
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			f.t.Fatalf("history body %q: %v", body, err)
		}
	}
	return code, v
}

// waitHistory polls until the history has n records for the query.
func (f *dashFixture) waitHistory(query string, n int) historyReply {
	f.t.Helper()
	var v historyReply
	for end := time.Now().Add(dashWait); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if _, v = f.history(query); len(v.Records) == n {
			return v
		}
	}
	f.t.Fatalf("history%s: %d records, want %d: %+v", query, len(v.Records), n, v.Records)
	return v
}

func hrec(id, name, outcome string, ended time.Time) history.Record {
	return history.Record{Printer: name, ID: id, File: "x.gcode", Started: ended.Add(-time.Hour), Ended: ended,
		Outcome: outcome, Source: "browser"}
}

func TestHistoryRecordsFinishedAndCancelledJobs(t *testing.T) {
	f := newDash(t)
	short := f.writeLib("short.gcode", "G1 X1 Y1\nG1 X2 Y2\n")
	if err := f.printers["SIM01"].StartJob(short, printer.JobName("short.gcode"), printer.JobSource("prusaslicer")); err != nil {
		t.Fatal(err)
	}
	v := f.waitHistory("", 1)
	r := v.Records[0]
	if r.Printer != "SIM01" || r.File != "short.gcode" || r.Outcome != "finished" || r.Source != "prusaslicer" ||
		r.Started.IsZero() || r.Ended.Before(r.Started) || r.ID != "" || r.Pi != "" {
		t.Errorf("record %+v", r)
	}
	if v.Partial || len(v.Linked) != 0 {
		t.Errorf("no linked Pis, yet partial=%v linked=%v", v.Partial, v.Linked)
	}

	f.startLongJob("SIM02")
	if code, body := f.post("/printers/SIM02/cancel"); code != http.StatusNoContent {
		t.Fatalf("cancel = %d %s", code, body)
	}
	v = f.waitHistory("?outcome=cancelled", 1)
	if r := v.Records[0]; r.Printer != "SIM02" || r.Source != "browser" {
		t.Errorf("cancelled record %+v", r)
	}
	f.waitHistory("?printer=SIM01", 1)
	f.waitHistory("?limit=1", 1)
	f.waitHistory("", 2)
}

func TestHistoryFiltersAndErrors(t *testing.T) {
	f := newDash(t)
	now := time.Now().UTC().Truncate(time.Second)
	for i, o := range []string{"finished", "cancelled", "failed", "interrupted"} {
		f.s.hist.Append(hrec("SIM01", "SIM01", o, now.Add(time.Duration(i)*time.Minute)))
	}
	f.s.hist.Append(hrec("SIM02", "SIM02", "finished", now.Add(10*time.Minute)))

	_, v := f.history("")
	if len(v.Records) != 5 || v.Records[0].Printer != "SIM02" || v.Records[4].Outcome != "finished" {
		t.Errorf("all = %+v, want 5, newest (SIM02) first", v.Records)
	}
	for _, o := range []string{"finished", "cancelled", "failed", "interrupted"} {
		if _, v := f.history("?printer=SIM01&outcome=" + o); len(v.Records) != 1 || v.Records[0].Outcome != o {
			t.Errorf("outcome %s = %+v", o, v.Records)
		}
	}
	if _, v := f.history("?printer=SIM02"); len(v.Records) != 1 {
		t.Errorf("printer SIM02 = %+v", v.Records)
	}
	if _, v := f.history("?printer=NOBODY"); len(v.Records) != 0 || v.Records == nil {
		t.Errorf("unknown printer = %+v, want an empty list", v.Records)
	}
	if _, v := f.history("?limit=2"); len(v.Records) != 2 {
		t.Errorf("limit 2 = %d records", len(v.Records))
	}
	for _, q := range []string{"?outcome=exploded", "?limit=0", "?limit=abc", "?limit=-3"} {
		if code, _ := f.history(q); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", q, code)
		}
	}
	res, err := http.Get(f.srv.URL + "/api/history")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.Request.URL.Path != "/login" {
		t.Errorf("without login ended at %s, want a redirect to /login", res.Request.URL.Path)
	}
}

func TestHistoryRenamedPrinterKeepsItsRecords(t *testing.T) {
	f := newDash(t)
	now := time.Now().UTC().Truncate(time.Second)
	f.s.hist.Append(hrec("SIM01", "SIM01", "finished", now))
	if code, body := f.rename("SIM01", "7"); code != http.StatusNoContent {
		t.Fatalf("rename = %d %s", code, body)
	}
	f.s.hist.Append(hrec("SIM01", "7", "failed", now.Add(time.Minute)))
	if code, body := f.rename("SIM01", "8"); code != http.StatusNoContent {
		t.Fatalf("rename = %d %s", code, body)
	}
	for _, name := range []string{"8", "7", "SIM01"} { // current, old, oldest
		_, v := f.history("?printer=" + name)
		if len(v.Records) != 2 {
			t.Fatalf("?printer=%s = %+v, want both records", name, v.Records)
		}
		for _, r := range v.Records {
			if r.Printer != "8" {
				t.Errorf("?printer=%s: record shown as %q, want the current name 8", name, r.Printer)
			}
		}
	}
	// A record with no id (from an older file) is found by an old name too.
	f.s.hist.Append(history.Record{Printer: "7", File: "z", Ended: now, Started: now, Outcome: "finished", Source: "sd"})
	if _, v := f.history("?printer=8"); len(v.Records) != 3 {
		t.Errorf("record saved under an old name, no id: %d records, want 3", len(v.Records))
	}
}

func TestHistoryMissingSettingsDirDoesNotCrash(t *testing.T) {
	f := newDash(t, func(root string, d *Deps) {
		if err := os.RemoveAll(filepath.Join(root, "settings")); err != nil {
			t.Fatal(err)
		}
	})
	short := f.writeLib("short.gcode", "G1 X1 Y1\n")
	if err := f.printers["SIM01"].StartJob(short); err != nil {
		t.Fatal(err)
	}
	f.waitHistory("", 1)
	if _, err := os.Stat(f.cfg.Dir()); err == nil {
		t.Error("the missing settings dir was created")
	}
}

func TestHistoryMergesLinkedPi(t *testing.T) {
	f, sat := newLinked(t)
	now := time.Now().UTC().Truncate(time.Second)
	f.s.hist.Append(hrec("SIM01", "SIM01", "finished", now))
	sat.s.hist.Append(hrec("S1", "S1", "cancelled", now.Add(time.Minute)))
	sat.s.hist.Append(hrec("S2", "S2", "failed", now.Add(2*time.Minute)))

	_, v := f.history("")
	if len(v.Records) != 3 || v.Partial {
		t.Fatalf("merged = %+v partial=%v", v.Records, v.Partial)
	}
	if v.Records[0].Printer != "S2" || v.Records[0].Pi != "Pi 2" || v.Records[2].Printer != "SIM01" || v.Records[2].Pi != "" {
		t.Errorf("merged order/marks wrong: %+v", v.Records)
	}
	if len(v.Linked) != 1 || v.Linked[0] != (historyLinked{Pi: "Pi 2", OK: true}) {
		t.Errorf("linked = %+v", v.Linked)
	}
	// Filters reach the linked Pi, by name or by dashboard id.
	for _, q := range []string{"?printer=S1", "?printer=" + url.QueryEscape("pi2:S1"), "?outcome=cancelled"} {
		if _, v := f.history(q); len(v.Records) != 1 || v.Records[0].Printer != "S1" || v.Records[0].Pi != "Pi 2" {
			t.Errorf("%s = %+v", q, v.Records)
		}
	}
	if _, v := f.history("?printer=SIM01&limit=5"); len(v.Records) != 1 || v.Records[0].Pi != "" {
		t.Errorf("?printer=SIM01 = %+v, want the local record only", v.Records)
	}
	// The linked Pi serves only its own records, and only with its key.
	if code, _ := f.req("GET", "/link/v1/history", nil, ""); code != http.StatusForbidden {
		t.Errorf("link history without a key = %d, want 403", code)
	}
}

func TestHistoryLinkedPiOfflineIsSkipped(t *testing.T) {
	f, sat := newLinked(t)
	now := time.Now().UTC().Truncate(time.Second)
	f.s.hist.Append(hrec("SIM01", "SIM01", "finished", now))
	sat.s.hist.Append(hrec("S1", "S1", "cancelled", now))

	st := f.openEvents()
	st.waitCard("pi2:S1", "online", cardState(printer.StateIdle))
	// Just dropped: the first request still tries it and fails.
	sat.down.Store(true)
	code, v := f.history("")
	if code != http.StatusOK || len(v.Records) != 1 || v.Records[0].Printer != "SIM01" {
		t.Fatalf("with Pi 2 down: %d %+v, want 200 and the local record", code, v.Records)
	}
	if !v.Partial || len(v.Linked) != 1 || v.Linked[0].OK || v.Linked[0].Problem == "" || v.Linked[0].Pi != "Pi 2" {
		t.Errorf("flags = partial %v linked %+v", v.Partial, v.Linked)
	}

	// Long enough: the main Pi has marked it offline and does not ask.
	st.waitCard("pi2:S1", "offline", func(v cardView) bool { return v.State == "offline" })
	_, v = f.history("")
	if !v.Partial || v.Linked[0].Problem != "offline" || len(v.Records) != 1 {
		t.Errorf("offline: %+v", v)
	}

	sat.down.Store(false)
	for end := time.Now().Add(dashWait); ; time.Sleep(20 * time.Millisecond) {
		if _, v = f.history(""); !v.Partial {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("Pi 2 still skipped after coming back: %+v", v)
		}
	}
	if len(v.Records) != 2 {
		t.Errorf("after recovery %d records, want 2", len(v.Records))
	}
}

// A linked Pi on a build without the history route is skipped as an old
// build, not an error.
func TestHistoryLinkedPiOldBuild(t *testing.T) {
	share := filepath.Join(t.TempDir(), "share")
	if err := os.Mkdir(share, 0o755); err != nil {
		t.Fatal(err)
	}
	sat := newSatellite(t, share, false) // no link API at all: 404
	f := newDash(t, linkTo(share, sat.srv.URL, satKey))
	t.Cleanup(func() { close(f.s.linkStop) })
	_, v := f.history("")
	if !v.Partial || len(v.Linked) != 1 || v.Linked[0].Problem == "" {
		t.Errorf("old build: %+v", v)
	}
}

// A printer's id is the name it had when the program started, so after a
// rename and a restart older records carry an id that is now an old name.
func TestHistoryAfterRenameAndRestart(t *testing.T) {
	f := newDash(t)
	now := time.Now().UTC().Truncate(time.Second)
	f.s.mu.Lock()
	f.s.olds["SIM01"] = []string{"unnamed-CZPX00"}
	f.s.mu.Unlock()
	f.s.hist.Append(hrec("unnamed-CZPX00", "unnamed-CZPX00", "finished", now))
	// Printed after the rename, before the restart.
	f.s.hist.Append(hrec("unnamed-CZPX00", "SIM01", "failed", now.Add(time.Minute)))
	f.s.hist.Append(hrec("SIM01", "SIM01", "cancelled", now.Add(2*time.Minute)))
	// Another printer's: it is found by its id, whatever it was called.
	f.s.hist.Append(hrec("SIM02", "SIM01", "finished", now.Add(3*time.Minute)))
	for _, name := range []string{"SIM01", "unnamed-CZPX00"} {
		_, v := f.history("?printer=" + name)
		if len(v.Records) != 3 {
			t.Fatalf("printer=%s: %d records, want 3: %+v", name, len(v.Records), v.Records)
		}
		for _, r := range v.Records {
			if r.Printer != "SIM01" {
				t.Errorf("printer=%s: a record is shown as %q, want the present name", name, r.Printer)
			}
		}
	}
	if _, v := f.history("?printer=SIM02"); len(v.Records) != 1 {
		t.Errorf("SIM02 has %d records, want 1", len(v.Records))
	}
}
