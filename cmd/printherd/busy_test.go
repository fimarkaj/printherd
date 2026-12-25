package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/library"
	"github.com/fimarkaj/printherd/internal/printer"
	"github.com/fimarkaj/printherd/internal/sim"
)

func waitBusy(t *testing.T, path, want string) {
	t.Helper()
	waitBusyFor(t, path, want, 5*time.Second)
}

func waitBusyFor(t *testing.T, path, want string, limit time.Duration) {
	t.Helper()
	deadline := time.Now().Add(limit)
	var got []byte
	var err error
	for time.Now().Before(deadline) {
		got, err = os.ReadFile(path)
		if err == nil && string(got) == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("busy file = %q (%v), want %q", got, err, want)
}

// busyFarm is one simulated printer "P01" with a busy file watching it.
func busyFarm(t *testing.T, sp *sim.Printer) (*busyFile, *printer.Printer, string) {
	t.Helper()
	dir := t.TempDir()
	b := newBusyFile(dir)
	f := newFleet()
	t.Cleanup(f.closeAll)
	// As in run: no more writing before the printers close. Without this a
	// write can race the removal of the temporary folder.
	t.Cleanup(b.stop)
	f.onAdd = b.watch
	p := f.add("P01", sp.Open)
	return b, p, filepath.Join(dir, library.BusyFile)
}

func gcodeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "part.gcode")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestBusyFileFollowsAJob(t *testing.T) {
	sp := sim.New(sim.Options{Second: 10 * time.Millisecond, HeatRate: 100})
	_, p, path := busyFarm(t, sp)
	waitState(t, p, printer.StateIdle)
	waitBusy(t, path, "")
	fi, err := os.Stat(path)
	must(t, err)
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o644 {
		t.Errorf("mode %v, want 0644", fi.Mode().Perm())
	}

	// Long enough to still be running when it is paused.
	must(t, p.StartJob(gcodeFile(t, strings.Repeat("G1 X1\n", 3000)+"M400\n")))
	waitBusy(t, path, "P01\tprinting\n")
	must(t, p.Pause())
	waitBusy(t, path, "P01\tpaused\n")
	must(t, p.Resume())
	waitState(t, p, printer.StateIdle) // finished
	waitBusy(t, path, "")
}

func TestBusyFileKeepsAJobBeingCancelled(t *testing.T) {
	sp := sim.New(sim.Options{Second: 10 * time.Millisecond, HeatRate: 1})
	_, p, path := busyFarm(t, sp)
	waitState(t, p, printer.StateIdle)
	// A heat-up of about two seconds: the cancel sequence waits behind it.
	must(t, p.StartJob(gcodeFile(t, "M109 S215\nG1 X1\n")))
	waitBusy(t, path, "P01\tprinting\n")
	must(t, p.Cancel())
	if got, _ := os.ReadFile(path); string(got) != "P01\tprinting\n" {
		t.Errorf("busy file during the cancel = %q", got)
	}
	waitState(t, p, printer.StateIdle)
	waitBusy(t, path, "")
}

func TestBusyFileRenamedPrinter(t *testing.T) {
	sp := sim.New(sim.Options{Second: 10 * time.Millisecond, HeatRate: 1})
	b, p, path := busyFarm(t, sp)
	waitState(t, p, printer.StateIdle)
	b.rename("P01", "7")
	must(t, p.StartJob(gcodeFile(t, "M109 S215\n")))
	waitBusy(t, path, "7\tprinting\n")
	b.rename("P01", "8") // mid-print
	waitBusy(t, path, "8\tprinting\n")
}

func TestBusyFileSDPrint(t *testing.T) {
	sp := sim.New(sim.Options{Second: 10 * time.Millisecond})
	sp.SetSDPrint(10, 100)
	_, p, path := busyFarm(t, sp)
	waitBusy(t, path, "P01\tsd_printing\n")

	// The print may go on without the link, and a restart would end it.
	sp.Disconnect()
	waitState(t, p, printer.StateConnectionLost)
	time.Sleep(20 * time.Millisecond)
	waitBusy(t, path, "P01\tconnection_lost\n")

	sp.SetSDPrint(0, 0)
	must(t, p.ClearError())
	waitState(t, p, printer.StateIdle)
	waitBusy(t, path, "")
}

func TestBusyFileLostLinkDuringAJobIsNotBusy(t *testing.T) {
	sp := sim.New(sim.Options{Second: 10 * time.Millisecond, HeatRate: 1})
	_, p, path := busyFarm(t, sp)
	waitState(t, p, printer.StateIdle)
	must(t, p.StartJob(gcodeFile(t, "M109 S215\n")))
	waitBusy(t, path, "P01\tprinting\n")
	sp.Disconnect()
	waitState(t, p, printer.StateConnectionLost)
	waitBusy(t, path, "")
}

func TestBusyFileUnwritableFolder(t *testing.T) {
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	// A folder that does not exist: unwritable for root too.
	dir := filepath.Join(t.TempDir(), "gone")
	b := newBusyFile(dir)
	t.Cleanup(b.stop)
	sp := sim.New(sim.Options{Second: 10 * time.Millisecond, HeatRate: 100})
	f := newFleet()
	f.onAdd = b.watch
	p := f.add("P01", sp.Open)
	waitState(t, p, printer.StateIdle)
	must(t, p.StartJob(gcodeFile(t, "G1 X1\n")))
	waitState(t, p, printer.StateIdle)
	f.closeAll()
	if n := strings.Count(log.String(), "cannot write the busy file"); n != 1 {
		t.Errorf("%d warnings, want 1:\n%s", n, log.String())
	}

	// It is written once the folder is there.
	must(t, os.Mkdir(dir, 0o755))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.keep(ctx, 5*time.Millisecond)
	path := filepath.Join(dir, library.BusyFile)
	waitBusy(t, path, "")
	must(t, os.Remove(path))
	waitBusy(t, path, "")
}

// An old file must not survive a failed write: it could say that nothing is
// busy. Here the busy path is an empty folder, which a file cannot be renamed
// over and which can be removed.
func TestBusyFileRemovedWhenItCannotBeReplaced(t *testing.T) {
	dir := t.TempDir()
	b := newBusyFile(dir)
	path := filepath.Join(dir, library.BusyFile)
	must(t, os.Remove(path))
	must(t, os.Mkdir(path, 0o755)) // rename onto a directory fails
	b.set("P01", printer.Snapshot{State: printer.StatePrinting})
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("stat after a failed write: %v, want not exist", err)
	}
	left, err := os.ReadDir(dir)
	must(t, err)
	if len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// run writes the file at start, after emptying the staging dir.
func TestRunWritesBusyFile(t *testing.T) {
	o := simDirs(t, 2)
	must(t, os.MkdirAll(o.staging, 0o755))
	path := filepath.Join(o.staging, library.BusyFile)
	must(t, os.WriteFile(path, []byte("old\tprinting\n"), 0o644))
	ctx, cancel := context.WithCancel(context.Background())
	listening := make(chan net.Addr, 1)
	o.onListen = func(a net.Addr) { listening <- a }
	done := make(chan error, 1)
	go func() { done <- run(ctx, o) }()
	select {
	case <-listening:
	case err := <-done:
		t.Fatal(fmt.Errorf("run ended: %w", err))
	}
	waitBusy(t, path, "")
	cancel()
	must(t, <-done)
}

// A print from the SD card started while the card shows an error is listed,
// so the installer refuses. The printer asks for it every 5 s.
func TestBusyFileSDPrintWhileInError(t *testing.T) {
	sp := sim.New(sim.Options{Second: 10 * time.Millisecond, HeatRate: 1})
	_, p, path := busyFarm(t, sp)
	waitState(t, p, printer.StateIdle)
	must(t, p.StartJob(gcodeFile(t, "M109 S215\n")))
	waitBusy(t, path, "P01\tprinting\n")
	sp.Restart() // the reset button, during the job
	waitState(t, p, printer.StateError)
	waitBusy(t, path, "")

	sp.SetSDPrint(10, 100)
	waitBusyFor(t, path, "P01\tsd_printing\n", 15*time.Second)
	if st := p.Status().State; st != printer.StateError {
		t.Errorf("state %s, want the error to stay", st)
	}
	if err := p.Restart(); !errors.Is(err, printer.ErrSDPrinting) {
		t.Errorf("Restart = %v, want ErrSDPrinting", err)
	}
	must(t, p.ClearError())
	waitBusy(t, path, "P01\tsd_printing\n")
	sp.SetSDPrint(0, 0)
	waitBusyFor(t, path, "", 15*time.Second)
}

// A second printherd with the same folder writes its own, empty list.
func TestBusyFileWrittenBackWhenChanged(t *testing.T) {
	dir := t.TempDir()
	b := newBusyFile(dir)
	t.Cleanup(b.stop)
	b.set("P01", printer.Snapshot{State: printer.StatePrinting})
	path := filepath.Join(dir, library.BusyFile)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.keep(ctx, 5*time.Millisecond)
	const want = "P01\tprinting\n"
	waitBusy(t, path, want)

	newBusyFile(dir).stop() // the second instance
	waitBusy(t, path, want)
	// Same size, other content.
	must(t, os.WriteFile(path, []byte(strings.Repeat("x", len(want))), 0o644))
	waitBusy(t, path, want)
	if runtime.GOOS != "windows" {
		elsewhere := filepath.Join(t.TempDir(), "f")
		must(t, os.WriteFile(elsewhere, []byte(want), 0o644))
		must(t, os.Remove(path))
		must(t, os.Symlink(elsewhere, path))
		deadline := time.Now().Add(5 * time.Second)
		for {
			if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the link is still there")
			}
			time.Sleep(5 * time.Millisecond)
		}
		waitBusy(t, path, want)
	}
}
