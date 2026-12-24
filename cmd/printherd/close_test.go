package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/printer"
	"github.com/fimarkaj/printherd/internal/sim"
)

// Stopping the program during prints turns the heaters of every printer
// off before the ports close.
func TestCloseAllDuringPrintsTurnsHeatersOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "part.gcode")
	src := "M104 S215\nM140 S60\n" + strings.Repeat("G1 X1 Y1 E0.05\n", 200_000)
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFleet()
	var sims []*sim.Printer
	var ps []*printer.Printer
	for i := range 3 {
		sp := sim.New(sim.Options{Forget: true})
		sims = append(sims, sp)
		ps = append(ps, f.add(fmt.Sprintf("SIM%02d", i+1), sp.Open))
	}
	wait := func(what string, ok func(i int) bool) {
		t.Helper()
		for i := range ps {
			for end := time.Now().Add(20 * time.Second); !ok(i); time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("printer %d: timed out waiting for %s", i+1, what)
				}
			}
		}
	}
	wait("idle", func(i int) bool { return ps[i].Status().State == printer.StateIdle })
	for _, p := range ps {
		if err := p.StartJob(path); err != nil {
			t.Fatal(err)
		}
	}
	wait("hot targets", func(i int) bool { st := sims[i].Status(); return st.NozzleTarget == 215 && st.BedTarget == 60 })
	f.closeAll()
	for i, sp := range sims {
		if s := ps[i].Status(); s.Job.State != printer.JobInterrupted {
			t.Errorf("printer %d: job %q, want interrupted", i+1, s.Job.State)
		}
		if st := sp.Status(); st.NozzleTarget != 0 || st.BedTarget != 0 {
			t.Errorf("printer %d: targets %v and %v after closing, want 0", i+1, st.NozzleTarget, st.BedTarget)
		}
	}
}
