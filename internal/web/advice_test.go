package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/printer"
)

// The advice on an error card fits its cause, and claims nothing when the
// cause is not known.
func TestErrorAdvice(t *testing.T) {
	card := func(c printer.Cause) cardView {
		v := cardView{State: "error", LastError: "text", Cause: string(c)}
		v.derive()
		return v
	}
	for _, c := range []struct {
		cause  printer.Cause
		say    string
		clear  bool
		safety bool
	}{
		{printer.CauseSafety, "for safety", true, true},
		{printer.CauseNoAnswer, "Switch the printer on", false, false},
		{printer.CauseRestarted, "reset button", true, false},
		{printer.CauseSilent, "no more answers", true, false},
		{printer.CauseRejected, "USB cable", true, false},
		{printer.CauseFile, "could not read", true, false},
		{"", "USB cable", true, false},
		{"something new", "USB cable", true, false},
	} {
		v := card(c.cause)
		text := v.Why + "\n" + v.Steps
		if !strings.Contains(text, c.say) || v.ClearStep != c.clear || strings.Contains(text, "for safety") != c.safety {
			t.Errorf("cause %q: %q, clear step %v", c.cause, text, v.ClearStep)
		}
	}
	if v := card(""); v.Why != "" {
		t.Errorf("unknown cause explained as %q", v.Why)
	}
	// Whatever a linked Pi sent in these fields is replaced.
	v := cardView{State: "idle", Why: "x", Steps: "y", ClearStep: true}
	if v.derive(); v.Why != "" || v.Steps != "" || v.ClearStep {
		t.Errorf("a card without an error has advice: %+v", v)
	}
}

func TestDisconnectedCardSaysWhy(t *testing.T) {
	v := cardView{State: "disconnected", LastError: "The port is in use.", Cause: string(printer.CausePort)}
	if v.derive(); v.Note != "The port is in use." {
		t.Errorf("note %q, want the port's problem", v.Note)
	}
	v = cardView{State: "disconnected", LastError: "open: printer not plugged in"}
	if v.derive(); v.Note != "Switched off or unplugged." {
		t.Errorf("note %q", v.Note)
	}
}

func TestDashboardWithoutPrinters(t *testing.T) {
	_, h := newServer(Deps{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "No printers found. Connect a printer to the Pi with a USB cable") || !strings.Contains(rec.Body.String(), "Only connect a printer that is not printing") {
		t.Errorf("dashboard = %d, without the text for no printers", rec.Code)
	}
}
