package library

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newStagingLib is a library with a staging dir next to it, and a short
// cleanup delay.
func newStagingLib(t *testing.T, delay time.Duration) (*Library, string) {
	t.Helper()
	root := t.TempDir()
	dir, staging := filepath.Join(root, "share"), filepath.Join(root, "staging")
	for _, d := range []string{dir, staging} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return New(dir, Staging(staging, delay)), staging
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// waitGone waits until path no longer exists.
func waitGone(t *testing.T, path, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for exists(path) {
		if time.Now().After(deadline) {
			t.Fatalf("%s: %s still exists", what, path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestStageCopiesIntoStaging(t *testing.T) {
	l, staging := newStagingLib(t, time.Hour)
	writeFile(t, filepath.Join(l.Dir(), "cube.gcode"), "G28\nG1 X10\n")

	s, err := l.Stage("cube.gcode")
	if err != nil {
		t.Fatal(err)
	}
	if rel, err := filepath.Rel(staging, s.Path()); err != nil || !filepath.IsLocal(rel) {
		t.Errorf("staged path %s is not under %s", s.Path(), staging)
	}
	// The copy keeps the file's name: the printer shows it on the card.
	if filepath.Base(s.Path()) != "cube.gcode" {
		t.Errorf("staged copy is named %s", filepath.Base(s.Path()))
	}
	if got, err := os.ReadFile(s.Path()); err != nil || string(got) != "G28\nG1 X10\n" {
		t.Errorf("staged copy = %q, %v", got, err)
	}

	// Every Start makes a fresh copy, so an edited file is printed.
	writeFile(t, filepath.Join(l.Dir(), "cube.gcode"), "G28\nG1 X20\n")
	s2, err := l.Stage("cube.gcode")
	if err != nil {
		t.Fatal(err)
	}
	if s2.Path() == s.Path() {
		t.Fatal("second Stage reused the first copy")
	}
	if got, _ := os.ReadFile(s2.Path()); string(got) != "G28\nG1 X20\n" {
		t.Errorf("second copy = %q, want the edited file", got)
	}
	if got, _ := os.ReadFile(s.Path()); string(got) != "G28\nG1 X10\n" {
		t.Errorf("first copy changed to %q", got)
	}
}

func TestStageRefuses(t *testing.T) {
	l, staging := newStagingLib(t, time.Hour)
	if _, err := l.Stage("../x.gcode"); !errors.Is(err, ErrInvalidName) {
		t.Errorf("Stage(traversal) = %v, want ErrInvalidName", err)
	}
	if _, err := l.Stage("nope.gcode"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Stage(missing) = %v, want ErrNotFound", err)
	}
	if err := os.Mkdir(filepath.Join(l.Dir(), "dir.gcode"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Stage("dir.gcode"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Stage(directory) = %v, want ErrNotFound", err)
	}
	writeFile(t, filepath.Join(l.Dir(), "a.gcode"), "G28\n")
	if err := os.RemoveAll(l.Dir()); err != nil {
		t.Fatal(err)
	}
	writeFile(t, l.Dir(), "a file where the folder was")
	if _, err := l.Stage("a.gcode"); !errors.Is(err, ErrOffline) {
		t.Errorf("Stage with the library gone = %v, want ErrOffline", err)
	}
	if ents, _ := os.ReadDir(staging); len(ents) != 0 {
		t.Errorf("failed stages left %d entries in staging", len(ents))
	}
}

func TestStageUnmountedLibraryIsOffline(t *testing.T) {
	root := t.TempDir()
	dir, staging := filepath.Join(root, "share"), filepath.Join(root, "staging")
	os.Mkdir(dir, 0o755)
	os.Mkdir(staging, 0o755)
	writeFile(t, filepath.Join(dir, "a.gcode"), "G28\n")
	l := New(dir, Staging(staging, time.Hour), RequireMount(func(string) (bool, error) { return false, nil }))
	if _, err := l.Stage("a.gcode"); !errors.Is(err, ErrOffline) {
		t.Errorf("Stage from an unmounted library = %v, want ErrOffline", err)
	}
}

func TestStageWithoutStagingDir(t *testing.T) {
	l := newLib(t)
	writeFile(t, filepath.Join(l.Dir(), "a.gcode"), "G28\n")
	if _, err := l.Stage("a.gcode"); err == nil {
		t.Error("Stage without a staging dir succeeded")
	}
}

func TestStagedCopyRemovedDelayAfterLastJobEnds(t *testing.T) {
	const delay = 100 * time.Millisecond
	l, _ := newStagingLib(t, delay)
	writeFile(t, filepath.Join(l.Dir(), "a.gcode"), "G28\n")
	s, err := l.Stage("a.gcode")
	if err != nil {
		t.Fatal(err)
	}
	// Two printers start from the one copy.
	if err := s.Hold(); err != nil {
		t.Fatal(err)
	}
	if err := s.Hold(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * delay)
	if !exists(s.Path()) {
		t.Fatal("copy removed while two jobs hold it")
	}
	s.Release() // the first job ends
	time.Sleep(2 * delay)
	if !exists(s.Path()) {
		t.Fatal("copy removed while the second job still holds it")
	}
	s.Release() // the last job ends
	ended := time.Now()
	waitGone(t, filepath.Dir(s.Path()), "copy after the last job")
	if waited := time.Since(ended); waited < delay {
		t.Errorf("copy removed %v after the last job ended, want at least %v", waited, delay)
	}
	if err := s.Hold(); !errors.Is(err, ErrStagedGone) {
		t.Errorf("Hold after removal = %v, want ErrStagedGone", err)
	}
}

// A job that starts again within the delay keeps the copy: the earlier
// timer must not remove it.
func TestStagedCopyKeptByANewHoldWithinTheDelay(t *testing.T) {
	const delay = 100 * time.Millisecond
	l, _ := newStagingLib(t, delay)
	writeFile(t, filepath.Join(l.Dir(), "a.gcode"), "G28\n")
	s, err := l.Stage("a.gcode")
	if err != nil {
		t.Fatal(err)
	}
	s.Hold()
	s.Release()
	time.Sleep(delay / 2)
	s.Hold()
	time.Sleep(2 * delay)
	if !exists(s.Path()) {
		t.Fatal("an earlier release's timer removed a copy that is held again")
	}
	s.Release()
	waitGone(t, s.Path(), "copy after the second job")
}

// A copy no job takes (the bed-clear question was never answered) is
// removed after the delay too.
func TestUnusedStagedCopyIsRemoved(t *testing.T) {
	l, _ := newStagingLib(t, 50*time.Millisecond)
	writeFile(t, filepath.Join(l.Dir(), "a.gcode"), "G28\n")
	s, err := l.Stage("a.gcode")
	if err != nil {
		t.Fatal(err)
	}
	waitGone(t, filepath.Dir(s.Path()), "unused copy")
}

func TestClearStagingRemovesLeftovers(t *testing.T) {
	l, staging := newStagingLib(t, time.Hour)
	os.MkdirAll(filepath.Join(staging, "job-123"), 0o755)
	writeFile(t, filepath.Join(staging, "job-123", "old.gcode"), "G28\n")
	writeFile(t, filepath.Join(staging, "stray"), "x")
	writeFile(t, filepath.Join(staging, BusyFile), "1\tprinting\n")
	if err := l.ClearStaging(); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(staging)
	if err != nil {
		t.Fatalf("staging dir itself must stay: %v", err)
	}
	if len(ents) != 1 || ents[0].Name() != BusyFile {
		t.Errorf("staging after ClearStaging: %v; want only the busy file", ents)
	}
}

// Discard removes a copy no job holds at once (its bed-clear question
// expired), and leaves a held one alone.
func TestDiscard(t *testing.T) {
	l, _ := newStagingLib(t, time.Hour)
	writeFile(t, filepath.Join(l.Dir(), "a.gcode"), "G28\n")
	unused, err := l.Stage("a.gcode")
	if err != nil {
		t.Fatal(err)
	}
	unused.Discard()
	if exists(filepath.Dir(unused.Path())) {
		t.Error("Discard left an unused copy")
	}
	if err := unused.Hold(); !errors.Is(err, ErrStagedGone) {
		t.Errorf("Hold after Discard = %v, want ErrStagedGone", err)
	}

	held, err := l.Stage("a.gcode")
	if err != nil {
		t.Fatal(err)
	}
	held.Hold()
	held.Discard()
	if !exists(held.Path()) {
		t.Error("Discard removed a copy a job holds")
	}
}

// A file the disk refuses to read is not "Library offline".
func TestStageUnreadableFileIsNotOffline(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads anything")
	}
	l, _ := newStagingLib(t, time.Hour)
	p := filepath.Join(l.Dir(), "locked.gcode")
	writeFile(t, p, "G28\n")
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	_, err := l.Stage("locked.gcode")
	if err == nil || errors.Is(err, ErrOffline) {
		t.Errorf("Stage(unreadable) = %v, want an error that is not ErrOffline", err)
	}
}

func TestStageWithStagingDirMissing(t *testing.T) {
	l, staging := newStagingLib(t, time.Hour)
	writeFile(t, filepath.Join(l.Dir(), "a.gcode"), "G28\n")
	if err := os.Remove(staging); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Stage("a.gcode"); err == nil || errors.Is(err, ErrOffline) {
		t.Errorf("Stage with no staging dir = %v, want an error that is not ErrOffline", err)
	}
	if exists(staging) {
		t.Error("Stage created the staging dir")
	}
}

// prusaFile is a small file as PrusaSlicer writes it: G-code, then its
// config block ending in the end marker.
func prusaFile(gcode string) string {
	return gcode + "; prusaslicer_config = begin\n; layer_height = 0.2\n; prusaslicer_config = end\n"
}

// stagingEmpty fails unless nothing was left in the staging dir.
func stagingEmpty(t *testing.T, staging string) {
	t.Helper()
	if ents, _ := os.ReadDir(staging); len(ents) != 0 {
		t.Errorf("staging dir has %d entries after a refused Stage, want 0", len(ents))
	}
}

// Windows Explorer allocates the file's full size first and fills it in
// later, so a half-copied file ends in NUL bytes.
func TestStageRefusesZeroRun(t *testing.T) {
	l, staging := newStagingLib(t, time.Hour)
	writeFile(t, filepath.Join(l.Dir(), "half.gcode"), "G28\nG1 X10\n"+strings.Repeat("\x00", 4096))

	if _, err := l.Stage("half.gcode"); !errors.Is(err, ErrZeroFilled) {
		t.Fatalf("Stage = %v, want ErrZeroFilled", err)
	}
	stagingEmpty(t, staging)
}

// A run that straddles the copy's 32 KiB buffers is still one run.
func TestStageRefusesZeroRunAcrossBuffers(t *testing.T) {
	l, _ := newStagingLib(t, time.Hour)
	body := strings.Repeat("G1 X1\n", 32768/6) // just under 32 KiB
	body += strings.Repeat("\x00", 600) + prusaFile("G1 X2\n")
	writeFile(t, filepath.Join(l.Dir(), "hole.gcode"), body)

	if _, err := l.Stage("hole.gcode"); !errors.Is(err, ErrZeroFilled) {
		t.Fatalf("Stage = %v, want ErrZeroFilled", err)
	}
}

// A few stray NULs are not pre-allocated space: under 512 is accepted.
func TestStageAcceptsShortZeroRuns(t *testing.T) {
	l, _ := newStagingLib(t, time.Hour)
	body := "G28\n" + strings.Repeat("\x00", 511) + "\nG1 X1\n" + strings.Repeat("\x00", 511)
	writeFile(t, filepath.Join(l.Dir(), "odd.gcode"), prusaFile(body))

	if _, err := l.Stage("odd.gcode"); err != nil {
		t.Fatalf("Stage = %v, want success", err)
	}
}

// Explorer still writing: the source grows or is touched while we copy.
func TestStageRefusesSourceChangedDuringCopy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, path string)
	}{
		{"grew", func(t *testing.T, path string) {
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			f.WriteString("G1 X3\n")
			f.Close()
		}},
		{"touched", func(t *testing.T, path string) {
			later := time.Now().Add(time.Minute)
			if err := os.Chtimes(path, later, later); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, staging := newStagingLib(t, time.Hour)
			src := filepath.Join(l.Dir(), "busy.gcode")
			writeFile(t, src, prusaFile("G28\n"))
			l.afterCopy = func() { tc.change(t, src) }

			if _, err := l.Stage("busy.gcode"); !errors.Is(err, ErrStillCopying) {
				t.Fatalf("Stage = %v, want ErrStillCopying", err)
			}
			stagingEmpty(t, staging)
		})
	}
}

// PrusaSlicer ends every file with its config block. Its end marker is how
// a truncated file is spotted; files from other tools only get a warning.
func TestStageEndMarker(t *testing.T) {
	marker := prusaFile("")
	for _, tc := range []struct {
		name, content string
		missing       bool
	}{
		{"complete PrusaSlicer file", prusaFile("G28\nG1 X10\n"), false},
		{"marker in the last 64 KiB", "G28\n" + marker + strings.Repeat("; thumbnail\n", 60000/12), false},
		{"no marker", "G28\nG1 X10\n", true},
		{"marker only further back", "G28\n" + marker + strings.Repeat("; thumbnail\n", 70000/12), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, _ := newStagingLib(t, time.Hour)
			writeFile(t, filepath.Join(l.Dir(), "part.gcode"), tc.content)

			s, err := l.Stage("part.gcode")
			if err != nil {
				t.Fatalf("Stage = %v, want success", err)
			}
			if got := s.MissingEndMarker(); got != tc.missing {
				t.Errorf("MissingEndMarker = %v, want %v", got, tc.missing)
			}
			if got, _ := os.ReadFile(s.Path()); string(got) != tc.content {
				t.Error("staged copy differs from the source")
			}
		})
	}
}

func TestStageFromSubfolder(t *testing.T) {
	l, staging := newStagingLib(t, time.Hour)
	if err := os.MkdirAll(filepath.Join(l.Dir(), "alice"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(l.Dir(), "alice", "bracket.gcode"), "G28\n")

	s, err := l.Stage("alice/bracket.gcode")
	if err != nil {
		t.Fatal(err)
	}
	if rel, err := filepath.Rel(staging, s.Path()); err != nil || !filepath.IsLocal(rel) {
		t.Errorf("staged path %s is not under %s", s.Path(), staging)
	}
	if got, err := os.ReadFile(s.Path()); err != nil || string(got) != "G28\n" {
		t.Errorf("staged copy = %q, %v", got, err)
	}
	if _, err := l.Stage("alice/../alice/bracket.gcode"); !errors.Is(err, ErrInvalidName) {
		t.Errorf("Stage with .. = %v, want ErrInvalidName", err)
	}
}

// Open reads the copy for the dashboard's 3D view, while the share is gone
// too, until the copy is removed.
func TestStagedOpen(t *testing.T) {
	l, _ := newStagingLib(t, time.Hour)
	writeFile(t, filepath.Join(l.Dir(), "cube.gcode"), "G28\nG1 X10\n")
	s, err := l.Stage("cube.gcode")
	if err != nil {
		t.Fatal(err)
	}
	if s.ID() == "" || s.ID() != filepath.Base(filepath.Dir(s.Path())) {
		t.Errorf("ID = %q, want the copy's folder name", s.ID())
	}
	if err := os.RemoveAll(l.Dir()); err != nil {
		t.Fatal(err)
	}
	f, err := s.Open()
	if err != nil {
		t.Fatalf("Open with the share gone: %v", err)
	}
	b, _ := io.ReadAll(f)
	f.Close()
	if string(b) != "G28\nG1 X10\n" {
		t.Errorf("Open read %q", b)
	}
	s.Discard()
	if _, err := s.Open(); !errors.Is(err, ErrStagedGone) {
		t.Errorf("Open after Discard = %v, want ErrStagedGone", err)
	}
}

func TestLibraryOpen(t *testing.T) {
	l, _ := newStagingLib(t, time.Hour)
	if err := os.Mkdir(filepath.Join(l.Dir(), "alice"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(l.Dir(), "alice", "cube.gcode"), "G28\n")
	f, fi, err := l.Open("alice/cube.gcode")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if fi.Size() != 4 {
		t.Errorf("size = %d", fi.Size())
	}
	if _, _, err := l.Open("missing.gcode"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing = %v, want ErrNotFound", err)
	}
	if err := os.Mkdir(filepath.Join(l.Dir(), "dir.gcode"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Open("dir.gcode"); !errors.Is(err, ErrNotFound) {
		t.Errorf("folder = %v, want ErrNotFound", err)
	}
	if err := os.Symlink(filepath.Join(l.Dir(), "alice", "cube.gcode"), filepath.Join(l.Dir(), "link.gcode")); err == nil {
		if _, _, err := l.Open("link.gcode"); !errors.Is(err, ErrNotFound) {
			t.Errorf("symlink = %v, want ErrNotFound", err)
		}
	}
	if _, _, err := l.Open("../x.gcode"); !errors.Is(err, ErrInvalidName) {
		t.Errorf("../x.gcode = %v, want ErrInvalidName", err)
	}
	if err := os.RemoveAll(l.Dir()); err != nil {
		t.Fatal(err)
	}
	writeFile(t, l.Dir(), "a file where the folder was")
	if _, _, err := l.Open("alice/cube.gcode"); !errors.Is(err, ErrOffline) {
		t.Errorf("library gone = %v, want ErrOffline", err)
	}
}
