package library

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFingerprint(t *testing.T) {
	root := t.TempDir()
	dir, staging := filepath.Join(root, "lib"), filepath.Join(root, "staging")
	for _, d := range []string{dir, staging} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	l := New(dir, Staging(staging, time.Hour))
	content := strings.Repeat("G1 X1 Y2\n", 20000)
	path := filepath.Join(dir, "a.gcode")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	want := Fingerprint{Size: int64(len(content)), SHA256: hex.EncodeToString(sum[:])}
	if got, err := l.Fingerprint("a.gcode"); err != nil || got != want {
		t.Errorf("library file = %+v, %v; want %+v", got, err, want)
	}

	st, err := l.Stage("a.gcode")
	if err != nil {
		t.Fatal(err)
	}
	// The copy's fingerprint is the copy's, not the library file's.
	if err := os.WriteFile(path, []byte("G28\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Fingerprint(); err != nil || got != want {
		t.Errorf("staged copy = %+v, %v; want %+v", got, err, want)
	}
	st.Discard()
	if _, err := st.Fingerprint(); !errors.Is(err, ErrStagedGone) {
		t.Errorf("a removed copy: %v, want ErrStagedGone", err)
	}

	if _, err := l.Fingerprint("none.gcode"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing file: %v, want ErrNotFound", err)
	}
	l.maxFile = 3
	if _, err := l.Fingerprint("a.gcode"); !errors.Is(err, ErrTooBig) {
		t.Errorf("large file: %v, want ErrTooBig", err)
	}
}
