package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/printer"
)

// Files are addressed by their path inside the library everywhere: the
// picker, start, the card, and delete.

func TestLibraryListsSubfolders(t *testing.T) {
	f := newDash(t)
	f.writeLib("top.gcode", "G28\n")
	f.writeLib("alice/bracket.gcode", "G28\n")
	f.writeLib("alice/old/v1.gcode", "G28\n")
	f.writeLib(".trash/gone.gcode", "G28\n")

	code, body := f.req("GET", "/library", nil, "")
	if code != http.StatusOK {
		t.Fatalf("GET /library = %d %s", code, body)
	}
	var v libraryView
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, fv := range v.Files {
		got[fv.Name] = true
	}
	for _, want := range []string{"top.gcode", "alice/bracket.gcode", "alice/old/v1.gcode"} {
		if !got[want] {
			t.Errorf("library is missing %s: %v", want, got)
		}
	}
	if len(got) != 3 {
		t.Errorf("library = %v, want exactly 3 files (hidden folder skipped)", got)
	}
}

func TestStartFileInSubfolder(t *testing.T) {
	f := newDash(t)
	f.writeLib("alice/short.gcode", "M73 P0 R1\nG28\nG1 X10 Y10\nM73 P100 R0\n")

	q := f.prepare("alice/short.gcode", "SIM01")
	if q.File != "alice/short.gcode" {
		t.Errorf("prepare file = %q", q.File)
	}
	if code, v := f.confirm(q.Token, nil); code != http.StatusOK || len(v.Started) != 1 {
		t.Fatalf("confirm = %d %+v", code, v)
	}
	// The card names the file by its library path, not the staged copy's
	// base name.
	f.waitSnap("SIM01", "job file", func(s printer.Snapshot) bool { return s.Job.File == "alice/short.gcode" })
}

func TestStartRejectsBadPaths(t *testing.T) {
	f := newDash(t)
	f.writeLib("alice/a.gcode", "G28\n")
	for _, bad := range []string{"../alice/a.gcode", "alice/../alice/a.gcode", "/alice/a.gcode", ".x/a.gcode", `alice\a.gcode`} {
		code, body := f.form("/start/prepare", url.Values{"file": {bad}, "printer": {"SIM01"}})
		if code != http.StatusBadRequest {
			t.Errorf("prepare %q = %d %s, want 400", bad, code, body)
		}
	}
	f.assertNoJob("SIM01")
}

func TestDeleteFileInSubfolder(t *testing.T) {
	f := newDash(t)
	f.writeLib("alice/bracket.gcode", "G28\n")
	f.writeLib("bob/bracket.gcode", "G28\n")

	// The dashboard escapes each segment; an all-escaped path works too.
	if code, body := f.req("DELETE", "/library/files/alice/bracket.gcode", nil, ""); code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", code, body)
	}
	if code, body := f.req("DELETE", "/library/files/"+url.PathEscape("bob/bracket.gcode"), nil, ""); code != http.StatusNoContent {
		t.Fatalf("delete escaped = %d %s", code, body)
	}
	for _, rel := range []string{"alice/bracket.gcode", "bob/bracket.gcode"} {
		if _, err := os.Stat(filepath.Join(f.lib.Dir(), filepath.FromSlash(rel))); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still on disk: %v", rel, err)
		}
	}
	for _, bad := range []string{url.PathEscape("alice/../x.gcode"), url.PathEscape(".trash/x.gcode"), "alice%5Cx.gcode"} {
		if code, _ := f.req("DELETE", "/library/files/"+bad, nil, ""); code != http.StatusBadRequest {
			t.Errorf("delete %s = %d, want 400", bad, code)
		}
	}
}

func TestDeleteFileInSubfolderInUse(t *testing.T) {
	f := newDash(t)
	var b strings.Builder
	b.WriteString("M73 P0 R42\nM109 S215\n")
	for i := range 50 {
		fmt.Fprintf(&b, "G1 X%d Y1\n", i)
	}
	f.writeLib("alice/long.gcode", b.String())
	q := f.prepare("alice/long.gcode", "SIM01")
	if code, v := f.confirm(q.Token, nil); code != http.StatusOK || len(v.Started) != 1 {
		t.Fatalf("confirm = %d %+v", code, v)
	}
	f.waitState("SIM01", printer.StatePrinting)

	code, body := f.req("DELETE", "/library/files/alice/long.gcode", nil, "")
	if code != http.StatusConflict || !strings.Contains(body, "SIM01") {
		t.Errorf("delete of a printing file = %d %q, want 409", code, body)
	}
}
