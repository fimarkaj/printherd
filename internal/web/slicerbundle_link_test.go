package web

import (
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/printer"
)

// The PrusaSlicer bundle lists the linked Pi's printers too, each pointing
// at this Pi (which forwards the upload), and keeps them while that Pi is
// offline.
func TestSlicerBundleIncludesLinkedPiPrinters(t *testing.T) {
	f, sat := newLinked(t)
	st := f.openEvents()
	st.waitCard("pi2:S1", "Pi 2's S1 idle", piCard(cardState(printer.StateIdle)))

	names := func() map[string]bool {
		m := map[string]bool{}
		for _, p := range f.s.slicerPrinters() {
			if m[p.Name] {
				t.Errorf("%s listed twice", p.Name)
			}
			m[p.Name] = true
		}
		return m
	}
	got := names()
	for _, want := range []string{"SIM01", "S1", "S2"} {
		if !got[want] {
			t.Errorf("bundle printers %v: missing %s", got, want)
		}
	}
	ini := buildSlicerBundle(f.s.slicerPrinters(), "192.0.2.20", "KEY")
	if !strings.Contains(ini, "[physical_printer:Farm S1]") || !strings.Contains(ini, "print_host = http://192.0.2.20/printer/S1\n") {
		t.Errorf("bundle does not point Pi 2's S1 at this Pi:\n%s", ini)
	}

	sat.down.Store(true)
	st.waitCard("pi2:S1", "offline", func(v cardView) bool { return v.State == "offline" })
	if !names()["S1"] {
		t.Error("Pi 2's printers left the bundle while it was offline")
	}
}

// A linked Pi's card must not carry the Pi's own G-code path: the ghost
// view would load /printers/<id>/gcode from this Pi, which has no such job
// (or, worse, a different printer with that id).
func TestLinkedCardsHaveNoGcodeURL(t *testing.T) {
	f, _ := newLinked(t)
	f.openEvents().waitCard("pi2:S1", "Pi 2's S1 idle", piCard(cardState(printer.StateIdle)))
	f.s.mu.Lock()
	l := f.s.links["pi2"]
	l.cards = []cardView{{ID: "SIM01", Name: "S9", State: "printing", GcodeURL: "/printers/SIM01/gcode?c=abc", Acked: 4096}}
	cards := f.s.linkCardsLocked(l)
	f.s.mu.Unlock()
	if len(cards) != 1 || cards[0].ID != "pi2:SIM01" {
		t.Fatalf("cards = %+v", cards)
	}
	if cards[0].GcodeURL != "" || cards[0].Acked != 0 {
		t.Errorf("remote card keeps gcodeUrl %q acked %d", cards[0].GcodeURL, cards[0].Acked)
	}
	if code, _ := f.req("GET", "/printers/pi2:S1/gcode", nil, ""); code != 404 {
		t.Errorf("GET /printers/pi2:S1/gcode = %d, want 404", code)
	}
}
