package library

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// zeros is an endless upload.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// noLeftovers fails if anything, a partial upload included, is in the dir.
func noLeftovers(t *testing.T, l *Library) {
	t.Helper()
	if ents, err := os.ReadDir(l.Dir()); err != nil || len(ents) != 0 {
		t.Errorf("library dir holds %v (%v), want it empty", ents, err)
	}
}

// A local library makes its own folder, parents included, and makes it
// again when someone deletes it while the program runs.
func TestLocalFolderIsCreated(t *testing.T) {
	l := New(filepath.Join(t.TempDir(), "printherd", "library"))
	if l.Shared() {
		t.Error("a library without RequireMount must be local")
	}
	if err := l.Available(); err != nil {
		t.Fatalf("Available with no folder yet = %v", err)
	}
	for _, name := range []string{"a.gcode", "b.gcode"} {
		if _, _, err := l.Save(name, strings.NewReader("G28\n")); err != nil {
			t.Fatalf("Save(%s) = %v", name, err)
		}
		files, err := l.List()
		if err != nil || len(files) != 1 || files[0].Name != name {
			t.Fatalf("List = %v, %v; want only %s", files, err, name)
		}
		if err := os.RemoveAll(l.Dir()); err != nil {
			t.Fatal(err)
		}
	}
}

// A folder that cannot be created takes the library offline, not down.
func TestLocalFolderCannotBeCreated(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	writeFile(t, file, "x")
	l := New(filepath.Join(file, "library"))
	if err := l.Available(); !errors.Is(err, ErrOffline) {
		t.Errorf("Available = %v, want ErrOffline", err)
	}
	if _, _, err := l.Save("a.gcode", strings.NewReader("G28\n")); !errors.Is(err, ErrOffline) {
		t.Errorf("Save = %v, want ErrOffline", err)
	}
}

func TestLocalFolderNotWritable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs file permissions that apply to this user")
	}
	l := newLib(t)
	if err := os.Chmod(l.Dir(), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(l.Dir(), 0o755) })
	if _, _, err := l.Save("a.gcode", strings.NewReader("G28\n")); !errors.Is(err, ErrOffline) {
		t.Errorf("Save = %v, want ErrOffline", err)
	}
	if _, err := l.List(); err != nil {
		t.Errorf("List of a read-only folder = %v, want it to work", err)
	}
}

// freeSpace fakes a disk with that many bytes free.
func freeSpace(free *uint64) Option {
	return UsageProbe(func(string) (uint64, uint64, uint64, error) { return 0, *free, 1 << 40, nil })
}

func TestSaveKeepsReserveFree(t *testing.T) {
	free := uint64(spaceReserve + 1000)
	l := New(t.TempDir(), freeSpace(&free))

	if err := l.CheckSpace(1000); err != nil {
		t.Errorf("CheckSpace(exactly what is left) = %v", err)
	}
	if err := l.CheckSpace(1001); !errors.Is(err, ErrNoSpace) {
		t.Errorf("CheckSpace(one byte too many) = %v, want ErrNoSpace", err)
	}
	if err := l.CheckSpace(-1); err != nil {
		t.Errorf("CheckSpace(unknown size) = %v", err)
	}
	if _, _, err := l.Save("big.gcode", strings.NewReader(strings.Repeat("x", 1001))); !errors.Is(err, ErrNoSpace) {
		t.Errorf("Save(too big) = %v, want ErrNoSpace", err)
	}
	noLeftovers(t, l)

	// Below the reserve nothing is written at all.
	free = spaceReserve - 1
	if _, _, err := l.Save("a.gcode", strings.NewReader("")); !errors.Is(err, ErrNoSpace) {
		t.Errorf("Save on a full disk = %v, want ErrNoSpace", err)
	}
	noLeftovers(t, l)

	free = spaceReserve + 1000
	if _, _, err := l.Save("a.gcode", strings.NewReader(strings.Repeat("x", 1000))); err != nil {
		t.Errorf("Save(fits) = %v", err)
	}
}

// Something else fills the disk while a file is being copied: the copy stops
// and the partial file goes.
func TestSaveStopsWhenDiskFillsUp(t *testing.T) {
	asked := 0
	l := New(t.TempDir(), UsageProbe(func(string) (uint64, uint64, uint64, error) {
		if asked++; asked > 3 {
			return 0, spaceReserve, 1 << 40, nil
		}
		return 0, 1 << 39, 1 << 40, nil
	}))
	_, n, err := l.Save("a.gcode", zeros{})
	if !errors.Is(err, ErrNoSpace) {
		t.Fatalf("Save = %v, want ErrNoSpace", err)
	}
	if n == 0 || n > 3*spaceStep {
		t.Errorf("%d bytes written before stopping, want some but no more than %d", n, 3*spaceStep)
	}
	noLeftovers(t, l)
}

// The reserve protects the Pi's own disk only, but a full disk is reported
// as such in both modes.
func TestSpaceOnShare(t *testing.T) {
	free := uint64(1000)
	l := New(t.TempDir(), freeSpace(&free), RequireMount(mounted))
	if _, _, err := l.Save("a.gcode", strings.NewReader("G28\n")); err != nil {
		t.Errorf("Save on a nearly full share = %v", err)
	}
	if err := l.saveErr(&os.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}); !errors.Is(err, ErrNoSpace) {
		t.Errorf("disk full = %v, want ErrNoSpace", err)
	}
}

// A platform or file system that cannot tell its free space still saves.
func TestSaveWithUnknownSpace(t *testing.T) {
	l := New(t.TempDir(), UsageProbe(func(string) (uint64, uint64, uint64, error) { return 0, 0, 0, errors.New("no") }))
	if _, _, err := l.Save("a.gcode", strings.NewReader("G28\n")); err != nil {
		t.Errorf("Save = %v", err)
	}
}

func TestClearUploads(t *testing.T) {
	l := newLib(t)
	share := New(l.Dir(), RequireMount(mounted))
	left := filepath.Join(l.Dir(), tempPrefix+"123.tmp")
	writeFile(t, left, "half a file")
	writeFile(t, filepath.Join(l.Dir(), "keep.gcode"), "G28\n")
	if err := share.ClearUploads(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(left); err != nil {
		t.Errorf("on a share another Pi's upload must stay: %v", err)
	}
	if err := l.ClearUploads(); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(l.Dir()); len(ents) != 1 || ents[0].Name() != "keep.gcode" {
		t.Errorf("after ClearUploads: %v, want only keep.gcode", ents)
	}
	if err := New(filepath.Join(l.Dir(), "none")).ClearUploads(); err != nil {
		t.Errorf("ClearUploads with no folder = %v", err)
	}
}
