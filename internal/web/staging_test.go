package web

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/library"
	"github.com/fimarkaj/printherd/internal/printer"
)

// stagedCopies lists the staged copies: one folder per Start.
func (f *dashFixture) stagedCopies() []string {
	f.t.Helper()
	ents, err := os.ReadDir(f.staging)
	if err != nil {
		f.t.Fatal(err)
	}
	var dirs []string
	for _, e := range ents {
		dirs = append(dirs, e.Name())
	}
	return dirs
}

// waitNoCopies waits until the staging dir is empty.
func (f *dashFixture) waitNoCopies(what string) {
	f.t.Helper()
	deadline := time.Now().Add(dashWait)
	for len(f.stagedCopies()) > 0 {
		if time.Now().After(deadline) {
			f.t.Fatalf("%s: staged copies %v still there", what, f.stagedCopies())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// shortDelay makes staged copies go 200 ms after their last job ends.
func shortDelay(root string, d *Deps) {
	d.Library = library.New(filepath.Join(root, "share"), library.Staging(filepath.Join(root, "staging"), 200*time.Millisecond))
}

// simCommands is what a sim ran after its handshake.
func (f *dashFixture) simCommands(name string) []string {
	var cmds []string
	for _, l := range f.sims[name].Received() {
		switch l {
		case "M110 N0", "M155 S2", "M27", "M105":
			continue
		}
		cmds = append(cmds, l)
	}
	return cmds
}

// Prepare copies the file; the printer prints that copy, even if the file
// on the share changes before the answer.
func TestStartPrintsTheCopyStagedAtPrepare(t *testing.T) {
	f := newDash(t)
	f.writeLib("part.gcode", "G28\nG1 X1\n")
	q := f.prepare("part.gcode", "SIM01")
	if n := len(f.stagedCopies()); n != 1 {
		t.Fatalf("%d staged copies after prepare, want 1", n)
	}
	f.writeLib("part.gcode", "G28\nG1 X999\n")
	if code, v := f.confirm(q.Token, nil); code != http.StatusOK || len(v.Started) != 1 {
		t.Fatalf("start = %d %+v", code, v)
	}
	s := f.waitSnap("SIM01", "job finished", func(s printer.Snapshot) bool { return s.Job.State == printer.JobFinished })
	if s.Job.File != "part.gcode" {
		t.Errorf("card shows %q, want the file's own name", s.Job.File)
	}
	if got := f.simCommands("SIM01"); !reflect.DeepEqual(got, []string{"M220 S100", "G28", "G1 X1"}) {
		t.Errorf("printer ran %q, want the file as it was at prepare", got)
	}
}

func TestMultiStartSharesOneCopy(t *testing.T) {
	f := newDash(t)
	q := f.prepare(f.longJob(), "SIM01", "SIM02")
	if code, v := f.confirm(q.Token, nil); code != http.StatusOK || len(v.Started) != 2 {
		t.Fatalf("start = %d %+v", code, v)
	}
	f.waitState("SIM01", printer.StatePrinting)
	f.waitState("SIM02", printer.StatePrinting)
	if copies := f.stagedCopies(); len(copies) != 1 {
		t.Errorf("staged copies %v, want one shared by both printers", copies)
	}
}

func TestStagedCopyRemovedAfterLastJobEnds(t *testing.T) {
	f := newDash(t, shortDelay)
	q := f.prepare(f.longJob(), "SIM01", "SIM02")
	if code, v := f.confirm(q.Token, nil); code != http.StatusOK || len(v.Started) != 2 {
		t.Fatalf("start = %d %+v", code, v)
	}
	f.waitState("SIM01", printer.StatePrinting)
	f.waitState("SIM02", printer.StatePrinting)
	if code, body := f.post("/printers/SIM01/cancel"); code >= 300 {
		t.Fatalf("cancel SIM01 = %d %s", code, body)
	}
	f.waitSnap("SIM01", "cancelled", func(s printer.Snapshot) bool { return s.Job.State == printer.JobCancelled })
	time.Sleep(500 * time.Millisecond)
	if n := len(f.stagedCopies()); n != 1 {
		t.Fatal("copy removed while SIM02 still prints from it")
	}
	if code, body := f.post("/printers/SIM02/cancel"); code >= 300 {
		t.Fatalf("cancel SIM02 = %d %s", code, body)
	}
	f.waitSnap("SIM02", "cancelled", func(s printer.Snapshot) bool { return s.Job.State == printer.JobCancelled })
	f.waitNoCopies("after the last job ended")
}

// Fault test: the PC's share goes away mid-print. The print streams from
// the staged copy, so it finishes normally.
func TestShareGoneMidPrintJobFinishes(t *testing.T) {
	f := newDash(t)
	var b strings.Builder
	for i := range 200 {
		b.WriteString("G1 X" + string(rune('0'+i%10)) + " Y1\n")
	}
	f.writeLib("part.gcode", b.String())
	q := f.prepare("part.gcode", "SIM01")
	// Hold the first line so the job is still running when the share goes.
	f.sims["SIM01"].Busy(400*time.Millisecond, "")
	if code, v := f.confirm(q.Token, nil); code != http.StatusOK || len(v.Started) != 1 {
		t.Fatalf("start = %d %+v", code, v)
	}
	f.waitState("SIM01", printer.StatePrinting)
	breakLibrary(t, f.lib)
	s := f.waitSnap("SIM01", "job finished", func(s printer.Snapshot) bool { return s.Job.State != printer.JobRunning })
	if s.Job.State != printer.JobFinished || s.Job.Bytes != s.Job.Size || s.LastError != "" {
		t.Errorf("job after the share went away: %+v, LastError %q; want finished", s.Job, s.LastError)
	}
	if code, body := f.form("/start/prepare", url.Values{"file": {"part.gcode"}, "printer": {"SIM02"}}); code != http.StatusConflict {
		t.Errorf("prepare with the share gone = %d %s, want 409", code, body)
	}
}

// A bed-clear question nobody answers frees its copy when it expires, not
// an hour later: repeated Start clicks on a big file must not fill RAM.
func TestUnansweredQuestionDiscardsItsCopy(t *testing.T) {
	f := newDash(t)
	f.shortJob()
	q := f.prepare("short.gcode", "SIM01")
	f.s.expireStart(q.Token)
	f.waitNoCopies("after the question expired")
	if code, _ := f.form("/start", url.Values{"token": {q.Token}}); code != http.StatusForbidden {
		t.Errorf("expired token = %d, want 403", code)
	}
}

func TestEvictedQuestionDiscardsItsCopy(t *testing.T) {
	f := newDash(t)
	f.shortJob()
	for range maxStartTokens + 3 {
		f.prepare("short.gcode", "SIM01")
	}
	if n := len(f.stagedCopies()); n != maxStartTokens {
		t.Errorf("%d staged copies for %d outstanding questions", n, maxStartTokens)
	}
}

// A confirm that starts nothing frees the copy too.
func TestStartThatStartsNothingDiscardsItsCopy(t *testing.T) {
	f := newDash(t)
	q := f.prepare(f.longJob(), "SIM01")
	f.startLongJob("SIM01") // busy before the answer
	if code, v := f.confirm(q.Token, nil); code != http.StatusConflict || len(v.Started) != 0 {
		t.Fatalf("start on a busy printer = %d %+v", code, v)
	}
	// Only the busy printer's own job remains, which is not staged.
	f.waitNoCopies("after a start that started nothing")
}

// A file Explorer is still writing ends in NUL bytes: prepare refuses it,
// no question is asked and no printer starts.
func TestPrepareRefusesHalfCopiedFile(t *testing.T) {
	f := newDash(t)
	f.writeLib("half.gcode", "G28\nG1 X10\n"+strings.Repeat("\x00", 2048))

	code, body := f.form("/start/prepare", url.Values{"file": {"half.gcode"}, "printer": {"SIM01"}})
	if code != http.StatusConflict || !strings.Contains(body, "still being copied or damaged") {
		t.Fatalf("prepare = %d %q, want 409 still being copied or damaged", code, body)
	}
	if n := len(f.stagedCopies()); n != 0 {
		t.Errorf("%d staged copies left after a refused prepare", n)
	}
	f.assertNoJob("SIM01")
}

// A file without PrusaSlicer's end marker gets a warning in the bed-clear
// question, and "Yes" still starts it.
func TestPrepareWarnsWithoutEndMarker(t *testing.T) {
	f := newDash(t)
	f.writeLib("other.gcode", "G28\nG1 X10\n")

	q := f.prepare("other.gcode", "SIM01")
	if !strings.Contains(q.Warning, "doesn't look like a complete PrusaSlicer file") {
		t.Errorf("warning = %q, want the incomplete PrusaSlicer file warning", q.Warning)
	}
	if code, v := f.confirm(q.Token, nil); code != http.StatusOK || len(v.Started) != 1 {
		t.Fatalf("start = %d %+v", code, v)
	}
	f.waitSnap("SIM01", "job finished", func(s printer.Snapshot) bool { return s.Job.State == printer.JobFinished })
}

// A complete PrusaSlicer file is asked about with no warning.
func TestPrepareCompletePrusaSlicerFileHasNoWarning(t *testing.T) {
	f := newDash(t)
	f.writeLib("part.gcode", "G28\nG1 X10\n; prusaslicer_config = begin\n; prusaslicer_config = end\n")

	if q := f.prepare("part.gcode", "SIM01"); q.Warning != "" {
		t.Errorf("warning = %q, want none", q.Warning)
	}
}

// The server switched off behind a cifs mount: the mount point still stats
// and lists from the kernel's cache, and only the share's server answers
// "host is down". Start used to answer 500 with "open ...: host is down"
// under a stale file list (seen on a real Pi). The dashboard
// must show "library offline" and refuse Start with 409.
func TestShareHostDownShowsOffline(t *testing.T) {
	var hostDown atomic.Bool
	probe := func(string) error {
		if hostDown.Load() {
			return &fs.PathError{Op: "statfs", Path: "share", Err: syscall.EHOSTDOWN}
		}
		return nil
	}
	f := newDash(t, func(root string, d *Deps) {
		d.Library = library.New(filepath.Join(root, "share"), library.Staging(filepath.Join(root, "staging"), time.Hour), library.ShareProbe(probe))
	})
	lib := f.s.lib
	if err := os.WriteFile(filepath.Join(lib.Dir(), "part.gcode"), []byte("G28\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hostDown.Store(true)
	lib.Probe()

	code, body := f.form("/start/prepare", url.Values{"file": {"part.gcode"}, "printer": {"SIM01"}})
	if code != http.StatusConflict || !strings.HasPrefix(body, "Library offline") {
		t.Errorf("prepare with the share's host down = %d %q, want 409 library offline", code, body)
	}
	code, body = f.req("GET", "/library", nil, "")
	var v libraryView
	if code != 200 || json.Unmarshal([]byte(body), &v) != nil || !v.Offline || len(v.Files) != 0 {
		t.Errorf("GET /library with the share's host down = %d %s, want offline and no stale files", code, body)
	}

	hostDown.Store(false)
	lib.Probe()
	code, body = f.req("GET", "/library", nil, "")
	v = libraryView{}
	if code != 200 || json.Unmarshal([]byte(body), &v) != nil || v.Offline || len(v.Files) != 1 {
		t.Errorf("GET /library after the share is back = %d %s", code, body)
	}
}
