package library

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fakeShare is a share probe that can be switched between reachable and
// "host is down", the way a cifs mount answers when its server is off.
type fakeShare struct {
	mu   sync.Mutex
	gone bool
}

func (f *fakeShare) set(gone bool) { f.mu.Lock(); f.gone = gone; f.mu.Unlock() }

func (f *fakeShare) probe(string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gone {
		return &fs.PathError{Op: "statfs", Path: "/mnt/share", Err: syscall.EHOSTDOWN}
	}
	return nil
}

// A cifs share whose server is off still stats and lists from the kernel's
// cache; only opening a file fails with "host is down". That must make
// the whole library offline (Start answered with "Library offline",
// not a server error) until the share answers a probe again.
func TestHostDownOnOpenMakesLibraryOffline(t *testing.T) {
	l, _ := newStagingLib(t, time.Hour)
	share := &fakeShare{}
	l.probe = share.probe
	writeFile(t, filepath.Join(l.Dir(), "cube.gcode"), "G28\n")

	err := l.readErr("cube.gcode", &fs.PathError{Op: "open", Path: "cube.gcode", Err: syscall.EHOSTDOWN})
	if !errors.Is(err, ErrOffline) {
		t.Fatalf("readErr(host is down) = %v, want ErrOffline", err)
	}
	if err := l.Available(); !errors.Is(err, ErrOffline) {
		t.Errorf("Available after host is down = %v, want ErrOffline", err)
	}
	if _, err := l.List(); !errors.Is(err, ErrOffline) {
		t.Errorf("List after host is down = %v, want ErrOffline (no stale file list)", err)
	}
	if _, err := l.Stage("cube.gcode"); !errors.Is(err, ErrOffline) {
		t.Errorf("Stage after host is down = %v, want ErrOffline", err)
	}
	if _, _, err := l.Save("new.gcode", strings.NewReader("G28\n")); !errors.Is(err, ErrOffline) {
		t.Errorf("Save after host is down = %v, want ErrOffline", err)
	}
	if _, _, _, err := l.Usage(); !errors.Is(err, ErrOffline) {
		t.Errorf("Usage after host is down = %v, want ErrOffline", err)
	}

	// Still down: the probe keeps it offline.
	share.set(true)
	l.Probe()
	if err := l.Available(); !errors.Is(err, ErrOffline) {
		t.Errorf("Available after a failed probe = %v, want ErrOffline", err)
	}
	// The server is back.
	share.set(false)
	l.Probe()
	if err := l.Available(); err != nil {
		t.Fatalf("Available after the share answers again = %v", err)
	}
	s, err := l.Stage("cube.gcode")
	if err != nil {
		t.Fatalf("Stage after the share is back: %v", err)
	}
	s.Discard()
}

// The probe finds a dead share on its own, before anyone tries a Start.
func TestProbeMarksDeadShareOffline(t *testing.T) {
	l, _ := newStagingLib(t, time.Hour)
	share := &fakeShare{gone: true}
	l.probe = share.probe
	if err := l.Available(); err != nil {
		t.Fatalf("Available before any probe = %v", err)
	}
	l.Probe()
	if err := l.Available(); !errors.Is(err, ErrOffline) {
		t.Errorf("Available after the probe met host is down = %v, want ErrOffline", err)
	}
}

// Errors that are not about the network keep their meaning: a file the
// share refuses to open is that file's problem, not an offline server.
func TestNonNetworkReadErrorIsNotOffline(t *testing.T) {
	l, _ := newStagingLib(t, time.Hour)
	err := l.readErr("cube.gcode", &fs.PathError{Op: "open", Path: "cube.gcode", Err: syscall.EACCES})
	if errors.Is(err, ErrOffline) {
		t.Errorf("readErr(permission denied) = %v, want a plain error", err)
	}
	if err := l.Available(); err != nil {
		t.Errorf("Available after a permission error = %v", err)
	}
}
