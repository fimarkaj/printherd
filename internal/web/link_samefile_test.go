package web

// A start on a linked Pi prints from that Pi's own library. The main Pi
// must notice when the file there is not the one that was chosen here.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/printer"
)

// newLinkedApart is newLinked with a library of its own on each Pi. It
// returns the linked Pi's library folder.
func newLinkedApart(t *testing.T) (*dashFixture, *satFixture, string) {
	t.Helper()
	root := t.TempDir()
	mainLib, satLib := filepath.Join(root, "main"), filepath.Join(root, "sat")
	for _, d := range []string{mainLib, satLib} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sat := newSatellite(t, satLib, true)
	f := newDash(t, linkTo(mainLib, sat.srv.URL, satKey))
	t.Cleanup(func() { close(f.s.linkStop) })
	f.openEvents().waitCard("pi2:S1", "online", cardState(printer.StateIdle))
	return f, sat, satLib
}

func putFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// other is slicedFile with one digit changed: the same size, another print.
var other = strings.Replace(slicedFile, "1", "2", 1)

func TestLinkedStartRefusesAnotherFileOfTheSameName(t *testing.T) {
	for what, theirs := range map[string]string{"same size": other, "another size": slicedFile + "\n"} {
		t.Run(what, func(t *testing.T) {
			f, sat, satLib := newLinkedApart(t)
			f.writeLib("part.gcode", slicedFile)
			putFile(t, satLib, "part.gcode", theirs)
			for _, ids := range [][]string{{"pi2:S1"}, {"SIM01", "pi2:S1"}} {
				code, body := f.form("/start/prepare", url.Values{"file": {"part.gcode"}, "printer": ids})
				if code != http.StatusConflict || !strings.Contains(body, "different file") || !strings.HasPrefix(body, "Pi 2: ") {
					t.Errorf("prepare on %v = %d %q; want it refused: Pi 2 has a different file", ids, code, body)
				}
			}
			if s := sat.printers["S1"].Status(); s.Job.State != "" {
				t.Errorf("S1 started %+v", s.Job)
			}
		})
	}
}

func TestLinkedStartNeedsTheFileThere(t *testing.T) {
	f, sat, _ := newLinkedApart(t)
	f.writeLib("part.gcode", slicedFile)
	code, body := f.form("/start/prepare", url.Values{"file": {"part.gcode"}, "printer": {"pi2:S1"}})
	if code != http.StatusNotFound || !strings.Contains(body, "not in Pi 2's own library") ||
		!strings.Contains(body, "from PrusaSlicer") || !strings.Contains(body, "same shared folder") {
		t.Errorf("prepare = %d %q; want the reason and what to do", code, body)
	}
	// A file that is only on Pi 2 is not in the list this Pi shows.
	putFile(t, sat.lib.Dir(), "theirs.gcode", slicedFile)
	if code, body := f.form("/start/prepare", url.Values{"file": {"theirs.gcode"}, "printer": {"pi2:S1"}}); code != http.StatusNotFound {
		t.Errorf("prepare of a file this Pi does not have = %d %q", code, body)
	}
}

func TestLinkedStartSameFileInBothLibraries(t *testing.T) {
	f, sat, satLib := newLinkedApart(t)
	f.writeLib("part.gcode", slicedFile)
	putFile(t, satLib, "part.gcode", slicedFile)
	q := f.prepare("part.gcode", "pi2:S1", "SIM01")
	if q.Question != "Is the bed clear on: S1, SIM01?" {
		t.Errorf("question %q", q.Question)
	}
	// Whatever happens to Pi 2's library now, the checked copy is printed.
	putFile(t, satLib, "part.gcode", other)
	if code, v := f.confirm(q.Token, nil); code != http.StatusOK || len(v.Started) != 2 {
		t.Fatalf("start = %d %+v", code, v)
	}
	waitPrinter(t, "S1", sat.printers["S1"], "finished", func(s printer.Snapshot) bool { return s.Job.State == printer.JobFinished })
	ran := strings.Join(sat.sims["S1"].Received(), "\n")
	if !strings.Contains(ran, "M73 P0 R1") || strings.Contains(ran, "M73 P0 R2") {
		t.Errorf("S1 ran %q, want the checked file", ran)
	}
}

// A file sent from PrusaSlicer to a linked printer is in that Pi's library
// only, or this Pi has another file of that name. Starting it from the
// printer's card means the linked Pi's file.
func TestLinkedStartFromTheCard(t *testing.T) {
	f, sat, satLib := newLinkedApart(t)
	f.writeLib("part.gcode", slicedFile)
	putFile(t, satLib, "part.gcode", other)
	putFile(t, satLib, "only.gcode", slicedFile)
	card := func(file string) (int, string) {
		return f.form("/start/prepare", url.Values{"file": {file}, "printer": {"pi2:S1"}, "from": {"card"}})
	}
	// Not on the card: "from" does not get around the check.
	if code, body := card("part.gcode"); code != http.StatusConflict {
		t.Errorf("a file that is not on the card = %d %q", code, body)
	}
	for _, file := range []string{"part.gcode", "only.gcode"} {
		sat.lib.SetReady("S1", file)
		sat.s.notify()
		f.openEvents().waitCard("pi2:S1", "ready", func(v cardView) bool { return v.Ready == file })
		if code, body := card(file); code != http.StatusOK || !strings.Contains(body, "Is the bed clear on: S1?") {
			t.Errorf("starting the ready file %s = %d %q", file, code, body)
		}
	}
}

// An older linked Pi ignores the fingerprint and would print whatever it
// has under that name.
func TestLinkedStartOlderLinkedPi(t *testing.T) {
	share := filepath.Join(t.TempDir(), "share")
	os.Mkdir(share, 0o755)
	sat := newSatellite(t, share, true)
	target, _ := url.Parse(sat.srv.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/link/v1/start/prepare" {
			r.ParseForm()
			r.PostForm.Del("size")
			r.PostForm.Del("sha256")
			body := r.PostForm.Encode()
			r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(old.Close)
	f := newDash(t, linkTo(share, old.URL, satKey))
	t.Cleanup(func() { close(f.s.linkStop) })
	f.openEvents().waitCard("pi2:S1", "online", cardState(printer.StateIdle))
	f.writeLib("part.gcode", slicedFile)
	code, body := f.form("/start/prepare", url.Values{"file": {"part.gcode"}, "printer": {"pi2:S1"}})
	if code != http.StatusConflict || !strings.Contains(body, "Update printherd on Pi 2") {
		t.Errorf("prepare = %d %q; want: update the other Pi", code, body)
	}
}

// An older main Pi sends no fingerprint, and gets the answer it knows.
func TestLinkedStartOlderMainPi(t *testing.T) {
	_, sat, satLib := newLinkedApart(t)
	putFile(t, satLib, "part.gcode", slicedFile)
	ask := func(form url.Values) (int, string) {
		req, _ := http.NewRequest("POST", sat.srv.URL+"/link/v1/start/prepare", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Api-Key", satKey)
		return do(t, req)
	}
	form := url.Values{"file": {"part.gcode"}, "printer": {"S1"}}
	code, body := ask(form)
	var v map[string]any
	json.Unmarshal([]byte(body), &v)
	if code != http.StatusOK || v["token"] == "" || v["sha256"] != nil || v["size"] != nil {
		t.Errorf("without a fingerprint = %d %s", code, body)
	}
	// With one, the answer carries the copy's own.
	fp, err := sat.lib.Fingerprint("part.gcode")
	if err != nil {
		t.Fatal(err)
	}
	form.Set("sha256", fp.SHA256)
	if code, body := ask(form); code != http.StatusOK || !strings.Contains(body, fp.SHA256) {
		t.Errorf("with a fingerprint = %d %s", code, body)
	}
}
