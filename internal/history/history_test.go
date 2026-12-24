package history

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)

func rec(i int, outcome string) Record {
	return Record{
		Printer: "A1", ID: "SIM01", File: fmt.Sprintf("f%d.gcode", i),
		Started: t0.Add(time.Duration(i) * time.Minute), Ended: t0.Add(time.Duration(i)*time.Minute + 30*time.Second),
		Outcome: outcome, Source: "browser",
	}
}

func TestEveryOutcomeIsSavedAndReloaded(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)
	for i, o := range []string{Finished, Cancelled, Failed, Interrupted} {
		s.Append(rec(i, o))
	}
	got := Open(dir).Query(Filter{})
	if len(got) != 4 || got[0].Outcome != Interrupted || got[3].Outcome != Finished {
		t.Fatalf("reloaded %+v; want 4 records, newest (interrupted) first", got)
	}
	for _, o := range []string{Finished, Cancelled, Failed, Interrupted} {
		if n := len(s.Query(Filter{Outcome: o})); n != 1 {
			t.Errorf("outcome %s: %d records, want 1", o, n)
		}
	}
	if n := len(s.Query(Filter{Limit: 2})); n != 2 {
		t.Errorf("limit 2 gave %d", n)
	}
	b, _ := os.ReadFile(filepath.Join(dir, FileName))
	if n := strings.Count(string(b), "\n"); n != 4 {
		t.Errorf("file has %d lines, want one per record (4)", n)
	}
}

func TestKeepsNewest5000(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)
	for i := range Cap + 25 {
		s.Append(rec(i, Finished))
	}
	check := func(s *Store, what string) {
		t.Helper()
		got := s.Query(Filter{})
		if len(got) != Cap {
			t.Fatalf("%s: %d records, want %d", what, len(got), Cap)
		}
		if got[0].File != fmt.Sprintf("f%d.gcode", Cap+24) || got[Cap-1].File != "f25.gcode" {
			t.Errorf("%s: kept %s .. %s, want the newest %d", what, got[Cap-1].File, got[0].File, Cap)
		}
	}
	check(s, "in memory")
	check(Open(dir), "reloaded")
	b, _ := os.ReadFile(filepath.Join(dir, FileName))
	if n := strings.Count(string(b), "\n"); n != Cap {
		t.Errorf("file has %d lines, want %d", n, Cap)
	}
	left, _ := filepath.Glob(filepath.Join(dir, "*.tmp*"))
	if len(left) != 0 {
		t.Errorf("temp files left behind: %v", left)
	}
}

func TestMissingDirOnlyWarns(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nope")
	s := Open(dir)
	s.Append(rec(1, Finished))
	s.Append(rec(2, Failed))
	if got := s.Query(Filter{}); len(got) != 2 {
		t.Errorf("%d records kept in memory, want 2", len(got))
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("the missing settings dir was created")
	}
	// No dir at all, too.
	m := Open("")
	m.Append(rec(1, Finished))
	if m.Len() != 1 {
		t.Error("memory-only store lost its record")
	}
}

// A dir that appears later gets the whole history on the next write.
func TestWriteFailureIsRetriedAsRewrite(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "later")
	s := Open(dir)
	s.Append(rec(1, Finished))
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s.Append(rec(2, Finished))
	if n := len(Open(dir).Query(Filter{})); n != 2 {
		t.Errorf("file holds %d records, want 2", n)
	}
}

func TestTornLineAndGarbageAreSkipped(t *testing.T) {
	dir := t.TempDir()
	data := string(line(rec(1, Finished))) + "not json\n" + `{"printer":"A1","outcome":"fin`
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	s := Open(dir)
	if s.Len() != 1 {
		t.Fatalf("%d records, want the 1 good one", s.Len())
	}
	// Appending after a torn line must not hide the new record.
	s.Append(rec(2, Cancelled))
	if n := len(Open(dir).Query(Filter{})); n != 2 {
		t.Errorf("after append: %d records, want 2", n)
	}
}
