package library

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func newLib(t *testing.T) *Library {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "gcode")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return New(dir)
}

func TestValidName(t *testing.T) {
	good := []string{"a.gcode", "Benchy 0.2mm PLA.gcode", "UPPER.GCODE", "two..dots.gcode", "über.gcode"}
	for _, n := range good {
		if err := ValidName(n); err != nil {
			t.Errorf("ValidName(%q) = %v, want nil", n, err)
		}
	}
	invalid := []string{"", ".", "..", "../a.gcode", `..\a.gcode`, "/etc/a.gcode", `C:\a.gcode`, "c:a.gcode",
		"sub/a.gcode", ".hidden.gcode", ".upload-1.tmp", "a\x00.gcode", "a\n.gcode", strings.Repeat("x", 250) + ".gcode"}
	for _, n := range invalid {
		if err := ValidName(n); !errors.Is(err, ErrInvalidName) {
			t.Errorf("ValidName(%q) = %v, want ErrInvalidName", n, err)
		}
	}
	notGcode := []string{"a.stl", "a.bgcode", "a.gcode.txt", "gcode", "a.3mf"}
	for _, n := range notGcode {
		if err := ValidName(n); !errors.Is(err, ErrNotGcode) {
			t.Errorf("ValidName(%q) = %v, want ErrNotGcode", n, err)
		}
	}
}

func TestSaveListDelete(t *testing.T) {
	l := newLib(t)
	_, n, err := l.Save("cube.gcode", strings.NewReader("G28\nG1 X10\n"))
	if err != nil || n != 11 {
		t.Fatalf("Save = %d, %v", n, err)
	}
	// A second upload with the same name never replaces the first.
	if saved, _, err := l.Save("cube.gcode", strings.NewReader("G28\n")); err != nil || saved != "cube (2).gcode" {
		t.Fatalf("second Save = %q, %v, want cube (2).gcode", saved, err)
	}
	if _, _, err := l.Save("b.gcode", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	// Junk in the directory is not listed.
	os.WriteFile(filepath.Join(l.Dir(), "notes.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(l.Dir(), ".upload-123.tmp"), []byte("x"), 0o644)
	os.Mkdir(filepath.Join(l.Dir(), "dir.gcode"), 0o755)

	files, err := l.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 {
		t.Fatalf("List = %+v, want 3 files", files)
	}
	sizes := map[string]int64{}
	for _, f := range files {
		sizes[f.Name] = f.Size
	}
	if sizes["cube.gcode"] != 11 || sizes["cube (2).gcode"] != 4 || sizes["b.gcode"] != 1 {
		t.Fatalf("sizes = %v", sizes)
	}

	p, err := l.Path("cube.gcode")
	if err != nil || p != filepath.Join(l.Dir(), "cube.gcode") {
		t.Fatalf("Path = %q, %v", p, err)
	}
	if got, _ := os.ReadFile(p); string(got) != "G28\nG1 X10\n" {
		t.Fatalf("content = %q", got)
	}

	if err := l.Delete("cube.gcode"); err != nil {
		t.Fatal(err)
	}
	if err := l.Delete("cube.gcode"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second Delete = %v, want ErrNotFound", err)
	}
	if err := l.Delete("../b.gcode"); !errors.Is(err, ErrInvalidName) {
		t.Fatalf("Delete traversal = %v", err)
	}
}

func TestSaveRejectsBadNamesWithoutWriting(t *testing.T) {
	l := newLib(t)
	for _, n := range []string{"../escape.gcode", "a.stl", "sub/x.gcode"} {
		if _, _, err := l.Save(n, strings.NewReader("x")); err == nil {
			t.Errorf("Save(%q) succeeded", n)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(l.Dir()), "escape.gcode")); !os.IsNotExist(err) {
		t.Fatal("file escaped the library directory")
	}
	entries, _ := os.ReadDir(l.Dir())
	if len(entries) != 0 {
		t.Fatalf("dir not empty: %v", entries)
	}
}

type failingReader struct{ n int }

func (f *failingReader) Read(p []byte) (int, error) {
	if f.n <= 0 {
		return 0, errors.New("connection reset")
	}
	f.n--
	for i := range p {
		p[i] = 'G'
	}
	return len(p), nil
}

func TestSaveFailureLeavesNoTempAndKeepsOldFile(t *testing.T) {
	l := newLib(t)
	if _, _, err := l.Save("a.gcode", strings.NewReader("old")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Save("a.gcode", &failingReader{n: 3}); err == nil {
		t.Fatal("Save with failing reader succeeded")
	}
	entries, _ := os.ReadDir(l.Dir())
	if len(entries) != 1 || entries[0].Name() != "a.gcode" {
		t.Fatalf("entries = %v, want only a.gcode", entries)
	}
	if got, _ := os.ReadFile(filepath.Join(l.Dir(), "a.gcode")); string(got) != "old" {
		t.Fatalf("old file clobbered: %q", got)
	}
}

// A large upload must stream: it goes through a pipe the writer fills in
// small chunks, which only completes if Save reads incrementally.
func TestSaveStreamsLargeFile(t *testing.T) {
	l := newLib(t)
	pr, pw := io.Pipe()
	const chunk, chunks = 64 << 10, 160 // 10 MiB
	go func() {
		buf := []byte(strings.Repeat("G1 X1 Y1\n", chunk/9+1)[:chunk])
		for i := 0; i < chunks; i++ {
			if _, err := pw.Write(buf); err != nil {
				return
			}
		}
		pw.Close()
	}()
	_, n, err := l.Save("big.gcode", pr)
	if err != nil || n != chunk*chunks {
		t.Fatalf("Save = %d, %v", n, err)
	}
}

// mounted is a RequireMount check for a share that is there.
func mounted(string) (bool, error) { return true, nil }

func TestShareOffline(t *testing.T) {
	l := New(filepath.Join(t.TempDir(), "share"), RequireMount(mounted))
	if err := l.Available(); !errors.Is(err, ErrOffline) {
		t.Fatalf("Available = %v", err)
	}
	if _, _, err := l.Save("a.gcode", strings.NewReader("x")); !errors.Is(err, ErrOffline) {
		t.Fatalf("Save = %v", err)
	}
	if _, err := l.List(); !errors.Is(err, ErrOffline) {
		t.Fatalf("List = %v", err)
	}
	if err := l.Delete("a.gcode"); !errors.Is(err, ErrOffline) {
		t.Fatalf("Delete = %v", err)
	}
	if _, _, _, err := l.Usage(); !errors.Is(err, ErrOffline) {
		t.Fatalf("Usage = %v", err)
	}
	// Ready state is in memory and keeps working.
	l.SetReady("P01", "a.gcode")
	if f, ok := l.Ready("P01"); !ok || f != "a.gcode" {
		t.Fatal("Ready lost while the library is offline")
	}
}

func TestShareMissingDirIsNeverCreated(t *testing.T) {
	share := filepath.Join(t.TempDir(), "share")
	l := New(share, RequireMount(mounted))
	if _, _, err := l.Save("a.gcode", strings.NewReader("x")); !errors.Is(err, ErrOffline) {
		t.Fatalf("Save = %v", err)
	}
	if _, err := os.Stat(share); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("library dir was created: %v", err)
	}
}

func TestShareOfflineAtRuntime(t *testing.T) {
	l := New(t.TempDir(), RequireMount(mounted))
	if _, _, err := l.Save("a.gcode", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(l.Dir()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Save("b.gcode", strings.NewReader("x")); !errors.Is(err, ErrOffline) {
		t.Fatalf("Save after removal = %v", err)
	}
	if _, err := l.List(); !errors.Is(err, ErrOffline) {
		t.Fatalf("List after removal = %v", err)
	}
}

func TestDirIsAFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "gcode")
	os.WriteFile(f, []byte("x"), 0o644)
	if err := New(f).Available(); !errors.Is(err, ErrOffline) {
		t.Fatalf("Available = %v", err)
	}
}

// An unmounted share is an ordinary, empty directory on the Pi's own disk.
// The library must treat it as offline and never write into it.
func TestUnmountedLibraryIsOffline(t *testing.T) {
	dir := t.TempDir()
	mounted := false
	l := New(dir, RequireMount(func(d string) (bool, error) {
		if d != dir {
			t.Errorf("mount check on %q, want %q", d, dir)
		}
		return mounted, nil
	}))
	if err := l.Available(); !errors.Is(err, ErrOffline) {
		t.Fatalf("Available = %v, want offline", err)
	}
	if _, _, err := l.Save("a.gcode", strings.NewReader("x")); !errors.Is(err, ErrOffline) {
		t.Fatalf("Save = %v, want offline", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("something was written into the unmounted dir: %v", entries)
	}

	// The share comes back: the same library works without a restart.
	mounted = true
	if _, _, err := l.Save("a.gcode", strings.NewReader("x")); err != nil {
		t.Fatalf("Save once mounted = %v", err)
	}
}

func TestMountCheckThatCannotTellTrustsTheDir(t *testing.T) {
	l := New(t.TempDir(), RequireMount(func(string) (bool, error) { return false, errors.New("no") }))
	if err := l.Available(); err != nil {
		t.Fatalf("Available = %v", err)
	}
}

func TestUsage(t *testing.T) {
	l := newLib(t)
	used, free, total, err := l.Usage()
	if err != nil {
		t.Fatal(err)
	}
	if total == 0 || free > total || used > total {
		t.Fatalf("Usage = used %d free %d total %d", used, free, total)
	}
}

func TestReady(t *testing.T) {
	l := newLib(t)
	if _, ok := l.Ready("P01"); ok {
		t.Fatal("ready before SetReady")
	}
	l.Save("a.gcode", strings.NewReader("x"))
	l.Save("b.gcode", strings.NewReader("x"))
	l.SetReady("P01", "a.gcode")
	l.SetReady("P02", "a.gcode")
	l.SetReady("P03", "b.gcode")
	if f, ok := l.Ready("P01"); !ok || f != "a.gcode" {
		t.Fatalf("Ready = %q %v", f, ok)
	}
	l.ClearReady("P01")
	if _, ok := l.Ready("P01"); ok {
		t.Fatal("ClearReady did not clear")
	}
	// Deleting a file un-readies every printer that had it.
	l.Delete("a.gcode")
	if _, ok := l.Ready("P02"); ok {
		t.Fatal("deleted file still ready on P02")
	}
	if f, _ := l.Ready("P03"); f != "b.gcode" {
		t.Fatal("unrelated ready file cleared")
	}
}

func TestReadyConcurrent(t *testing.T) {
	l := newLib(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				l.SetReady("P01", "a.gcode")
				l.Ready("P01")
				l.ClearReady("P01")
			}
		}()
	}
	wg.Wait()
}

func TestValidPath(t *testing.T) {
	good := []string{"a.gcode", "alice/bracket.gcode", "a/b/c.gcode", "Project X/Benchy 0.2mm.gcode", "two..dots/x.gcode"}
	for _, p := range good {
		if err := ValidPath(p); err != nil {
			t.Errorf("ValidPath(%q) = %v, want nil", p, err)
		}
	}
	invalid := []string{"", "/a.gcode", "../a.gcode", "a/../b.gcode", "a/./b.gcode", "a//b.gcode", "a/",
		".hidden/a.gcode", "a/.hidden.gcode", "a/.upload-1.tmp", `a\b.gcode`, "C:/a.gcode", "a\x00/b.gcode",
		strings.Repeat("x", 256) + "/a.gcode", strings.Repeat("abcdefgh/", 120) + "a.gcode"}
	for _, p := range invalid {
		if err := ValidPath(p); !errors.Is(err, ErrInvalidName) {
			t.Errorf("ValidPath(%q) = %v, want ErrInvalidName", p, err)
		}
	}
	for _, p := range []string{"a/b.stl", "a.gcode/b", "dir/a.bgcode"} {
		if err := ValidPath(p); !errors.Is(err, ErrNotGcode) {
			t.Errorf("ValidPath(%q) = %v, want ErrNotGcode", p, err)
		}
	}
}

// writeAt creates the library file rel (slash-separated) with mtime at.
func writeAt(t *testing.T, l *Library, rel string, at time.Time) {
	t.Helper()
	p := filepath.Join(l.Dir(), filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("G28\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestListWalksSubfolders(t *testing.T) {
	l := newLib(t)
	base := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	writeAt(t, l, "top.gcode", base)
	writeAt(t, l, "alice/bracket.gcode", base.Add(2*time.Hour))
	writeAt(t, l, "alice/old/v1.gcode", base.Add(-time.Hour))
	writeAt(t, l, "bob/clip.gcode", base.Add(time.Hour))
	// Skipped: hidden folders and files, temp uploads, other extensions.
	writeAt(t, l, ".trash/gone.gcode", base.Add(3*time.Hour))
	writeAt(t, l, "alice/.secret.gcode", base.Add(3*time.Hour))
	writeAt(t, l, "bob/.upload-9.tmp", base.Add(3*time.Hour))
	writeAt(t, l, "bob/model.3mf", base.Add(3*time.Hour))
	// A symlinked folder is not followed: it could loop or leave the share.
	if err := os.Symlink(filepath.Join(l.Dir(), "alice"), filepath.Join(l.Dir(), "link")); err != nil {
		t.Fatal(err)
	}

	files, err := l.List()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name)
	}
	want := []string{"alice/bracket.gcode", "bob/clip.gcode", "top.gcode", "alice/old/v1.gcode"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("List = %v, want %v (newest first, slash paths)", names, want)
	}
	for _, f := range files {
		if p, err := l.Path(f.Name); err != nil {
			t.Errorf("Path(%q) = %v", f.Name, err)
		} else if _, err := os.Stat(p); err != nil {
			t.Errorf("listed %q but %s: %v", f.Name, p, err)
		}
	}
}

func TestDeleteInSubfolder(t *testing.T) {
	l := newLib(t)
	writeAt(t, l, "alice/bracket.gcode", time.Now())
	writeAt(t, l, "bob/bracket.gcode", time.Now())
	l.SetReady("P01", "alice/bracket.gcode")
	if err := l.Delete("alice/bracket.gcode"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(l.Dir(), "alice", "bracket.gcode")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("file still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(l.Dir(), "bob", "bracket.gcode")); err != nil {
		t.Errorf("same name in another folder was touched: %v", err)
	}
	if _, ok := l.Ready("P01"); ok {
		t.Error("ready slot for the deleted file was kept")
	}
	if err := l.Delete("alice/bracket.gcode"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete = %v, want ErrNotFound", err)
	}
	for _, bad := range []string{"../outside.gcode", "alice/../bob/bracket.gcode", "/etc/x.gcode"} {
		if err := l.Delete(bad); !errors.Is(err, ErrInvalidName) {
			t.Errorf("Delete(%q) = %v, want ErrInvalidName", bad, err)
		}
	}
}

func TestSaveNeverOverwrites(t *testing.T) {
	l := newLib(t)
	// Someone saved this one from Windows Explorer.
	writeAt(t, l, "bracket.gcode", time.Now())
	for i, want := range []string{"bracket (2).gcode", "bracket (3).gcode", "bracket (4).gcode"} {
		saved, _, err := l.Save("bracket.gcode", strings.NewReader(fmt.Sprintf("upload %d\n", i)))
		if err != nil || saved != want {
			t.Fatalf("Save #%d = %q, %v, want %q", i, saved, err, want)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(l.Dir(), "bracket.gcode")); string(got) != "G28\n" {
		t.Errorf("original replaced: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(l.Dir(), "bracket (3).gcode")); string(got) != "upload 1\n" {
		t.Errorf("bracket (3).gcode = %q", got)
	}
	// The suffix goes before the extension, which keeps its case.
	if saved, _, err := l.Save("CUBE.GCODE", strings.NewReader("x")); err != nil || saved != "CUBE.GCODE" {
		t.Fatalf("first CUBE.GCODE = %q, %v", saved, err)
	}
	if saved, _, _ := l.Save("CUBE.GCODE", strings.NewReader("x")); saved != "CUBE (2).GCODE" {
		t.Errorf("second CUBE.GCODE saved as %q", saved)
	}
	// A name already ending in " (2)" is numbered from there, not doubled.
	if saved, _, _ := l.Save("bracket (2).gcode", strings.NewReader("x")); saved != "bracket (2) (2).gcode" {
		t.Errorf("re-upload of bracket (2).gcode saved as %q", saved)
	}
	entries, _ := os.ReadDir(l.Dir())
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), tempPrefix) {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

func TestSaveConcurrentSameName(t *testing.T) {
	l := newLib(t)
	const n = 8
	names := make(chan string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			saved, _, err := l.Save("same.gcode", strings.NewReader(fmt.Sprint(i)))
			if err != nil {
				t.Error(err)
			}
			names <- saved
		}()
	}
	wg.Wait()
	close(names)
	seen := map[string]bool{}
	for s := range names {
		if seen[s] {
			t.Errorf("two uploads saved as %q", s)
		}
		seen[s] = true
	}
	if files, _ := l.List(); len(files) != n {
		t.Errorf("library has %d files, want %d", len(files), n)
	}
}

// A cifs share may not support hard links; Save then checks for a free
// name and renames.
func TestSaveNeverOverwritesWithoutHardLinks(t *testing.T) {
	l := newLib(t)
	l.link = func(string, string) error { return &os.LinkError{Op: "link", Err: errors.ErrUnsupported} }
	writeAt(t, l, "bracket.gcode", time.Now())
	for _, want := range []string{"bracket (2).gcode", "bracket (3).gcode"} {
		if saved, _, err := l.Save("bracket.gcode", strings.NewReader("new\n")); err != nil || saved != want {
			t.Fatalf("Save = %q, %v, want %q", saved, err, want)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(l.Dir(), "bracket.gcode")); string(got) != "G28\n" {
		t.Errorf("original replaced: %q", got)
	}
	entries, _ := os.ReadDir(l.Dir())
	if len(entries) != 3 {
		t.Errorf("entries = %v, want the original and two copies, no temp files", entries)
	}
}
