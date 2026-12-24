package library

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSaveFileLimit(t *testing.T) {
	l := New(t.TempDir(), FileLimit(10))
	if _, _, err := l.Save("a.gcode", strings.NewReader("12345678901")); !errors.Is(err, ErrTooBig) {
		t.Errorf("11 bytes: %v, want ErrTooBig", err)
	}
	if ents, _ := os.ReadDir(l.Dir()); len(ents) != 0 {
		t.Errorf("a refused file left %v", ents)
	}
	if _, n, err := l.Save("a.gcode", strings.NewReader("1234567890")); err != nil || n != 10 {
		t.Errorf("10 bytes: %d, %v", n, err)
	}
}

func TestStageLimits(t *testing.T) {
	staging := t.TempDir()
	free := uint64(1 << 40)
	l := New(t.TempDir(), Staging(staging, time.Hour), FileLimit(2000),
		UsageProbe(func(string) (uint64, uint64, uint64, error) { return 0, free, 1 << 40, nil }))
	write := func(name string, n int) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(l.Dir(), name), []byte(strings.Repeat(";", n)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("big.gcode", 2001)
	write("ok.gcode", 2000)
	if _, err := l.Stage("big.gcode"); !errors.Is(err, ErrTooBig) {
		t.Errorf("too large: %v, want ErrTooBig", err)
	}
	free = stagingReserve + 1999
	if _, err := l.Stage("ok.gcode"); !errors.Is(err, ErrStagingFull) {
		t.Errorf("no room: %v, want ErrStagingFull", err)
	}
	free = stagingReserve + 2000
	// While another copy is being made, its room is taken.
	release, err := l.claimStaging(1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Stage("ok.gcode"); !errors.Is(err, ErrStagingFull) {
		t.Errorf("room claimed by another copy: %v, want ErrStagingFull", err)
	}
	release()
	if ents, _ := os.ReadDir(staging); len(ents) != 0 {
		t.Errorf("refused copies left %v", ents)
	}
	if _, err := l.Stage("ok.gcode"); err != nil {
		t.Errorf("with room again: %v", err)
	}
	if l.staging != 0 {
		t.Errorf("%d bytes still claimed", l.staging)
	}
}

// A link in the library must not lead out of it: not to be printed, shown
// or deleted.
func TestLinksAreNotFollowed(t *testing.T) {
	outside, staging := t.TempDir(), t.TempDir()
	secret := filepath.Join(outside, "secret.gcode")
	if err := os.WriteFile(secret, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	l := New(t.TempDir(), Staging(staging, time.Hour))
	if err := os.Symlink(secret, filepath.Join(l.Dir(), "link.gcode")); err != nil {
		t.Skipf("cannot make symlinks here: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(l.Dir(), "dir")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"link.gcode", "dir/secret.gcode"} {
		if _, err := l.Stage(name); !errors.Is(err, ErrNotFound) {
			t.Errorf("Stage(%s) = %v, want ErrNotFound", name, err)
		}
		if f, _, err := l.Open(name); !errors.Is(err, ErrNotFound) {
			t.Errorf("Open(%s) = %v, want ErrNotFound", name, err)
			f.Close()
		}
	}
	if err := l.Delete("dir/secret.gcode"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete through a link = %v, want ErrNotFound", err)
	}
	if _, err := os.Stat(secret); err != nil {
		t.Errorf("the file outside is gone: %v", err)
	}
}

func TestValidNewName(t *testing.T) {
	for _, bad := range []string{"con.gcode", "Aux.x.gcode", "NUL .gcode", "lpt9.gcode", "com¹.gcode", "a\u202eb.gcode", "a\u2028b.gcode", "a/b.gcode", "a\xff.gcode"} {
		if err := ValidNewName(bad); !errors.Is(err, ErrInvalidName) {
			t.Errorf("ValidNewName(%q) = %v, want ErrInvalidName", bad, err)
		}
	}
	for _, ok := range []string{"contact.gcode", "com.gcode", "com10.gcode", "$&\"<b>.gcode", "ç ü 日本.gcode"} {
		if err := ValidNewName(ok); err != nil {
			t.Errorf("ValidNewName(%q) = %v", ok, err)
		}
	}
}
