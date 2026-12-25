package web

import (
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/marlin"
	"github.com/fimarkaj/printherd/internal/printer"
)

// After a link lost during an SD print, which may still be running, nothing
// on the card suggests reopening the port: no Restart, and nothing left over
// from an earlier job.
func TestCardConnectionLostDuringSDPrint(t *testing.T) {
	s, _ := newServer(Deps{})
	s.names["P01"] = "A2"
	snap := printer.Snapshot{State: printer.StateConnectionLost, SDHeld: true,
		Job: printer.Job{File: "old.gcode", State: printer.JobInterrupted, Percent: 40}}
	s.raise("P01", alertConnectionLost, snap)
	v := s.card("P01", snap)
	if !v.SDHeld || v.CanRestart || v.HasJob {
		t.Errorf("SDHeld %v, CanRestart %v, HasJob %v", v.SDHeld, v.CanRestart, v.HasJob)
	}
	const want = "A2 lost its USB connection during a print from its SD card. It may still be printing."
	if v.AlertText != want || v.Note != want {
		t.Errorf("alert %q, note %q, want %q", v.AlertText, v.Note, want)
	}
	if strings.Contains(v.File+v.AlertText, "old.gcode") {
		t.Errorf("the card names an earlier job: %q", v.File)
	}
}

// A card in error whose printer prints from its SD card keeps the error,
// offers no Restart and says to wait.
func TestCardErrorDuringSDPrint(t *testing.T) {
	s, _ := newServer(Deps{})
	s.names["P01"] = "A2"
	v := s.card("P01", printer.Snapshot{State: printer.StateError, LastError: "printer restarted during print",
		Cause: printer.CauseRestarted, SD: marlin.SDProgress{Done: 1, Total: 10}})
	if v.Note != "printer restarted during print" || v.CanRestart {
		t.Errorf("note %q, CanRestart %v", v.Note, v.CanRestart)
	}
	if !strings.Contains(v.Why, "printing from its own SD card") || strings.Contains(v.Steps, "Take the part off") {
		t.Errorf("why %q, steps %q", v.Why, v.Steps)
	}
}

// The scripts are not run by any test; this only checks that they hold what
// they must.
func TestScriptsHandleSDHeldAndNewToken(t *testing.T) {
	for file, wants := range map[string][]string{
		"static/dashboard.js": {"v.sdHeld", "Do not press Clear error or Restart while it is printing"},
		"static/setup.js":     {`$$('input[name="csrf"]')) i.value = token.value`},
	} {
		js, err := assets.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range wants {
			if !strings.Contains(string(js), w) {
				t.Errorf("%s does not hold %q", file, w)
			}
		}
	}
}
