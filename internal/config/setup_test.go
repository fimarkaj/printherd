package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readFile(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The setup fields are optional: a config.json without them loads and saves
// back without them, and one with them keeps them.
func TestSetupFieldsLoadAndSave(t *testing.T) {
	dir := t.TempDir()
	old := `{"printers":{"KEY1":"1"},"password_hash":"x","api_key":"K","session_secret":"c2VjcmV0","allow_direct_start":false,"allow_students":false}`
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Setup() || c.SetupPending != nil || c.SlicerProfiles != nil {
		t.Fatalf("an old config has setup fields: %v %v", c.SetupPending, c.SlicerProfiles)
	}
	if err := c.Update((*Config).EndSetup); err != nil {
		t.Fatal(err)
	}
	if s := readFile(t, dir); strings.Contains(s, "setup_pending") || strings.Contains(s, "slicer_profiles") {
		t.Errorf("saving an old config added the new fields:\n%s", s)
	}

	for _, want := range []bool{true, false} {
		if err := c.Update(func(c *Config) {
			c.SetupPending = &want
			c.SlicerProfiles = map[string]SlicerProfile{"KEY1": {Model: "mk3", Nozzle: "0.6"}}
		}); err != nil {
			t.Fatal(err)
		}
		got, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got.Setup() != want || got.SetupPending == nil || got.SlicerProfiles["KEY1"] != (SlicerProfile{"mk3", "0.6"}) {
			t.Errorf("loaded %v %v, want pending %v and the choice", got.SetupPending, got.SlicerProfiles, want)
		}
	}
	if s := readFile(t, dir); !strings.Contains(s, `"setup_pending": false`) {
		t.Errorf("a finished setup is not recorded:\n%s", s)
	}
}

func TestBeginSetupOnlyOnAFarmNotInUse(t *testing.T) {
	off := false
	for name, tc := range map[string]struct {
		c    *Config
		want bool
	}{
		"new, no printer":       {&Config{}, true},
		"new, automatic names":  {&Config{Printers: map[string]string{"a": "unnamed-CZPX12", "b": "Unnamed-CZPX12-2"}}, true},
		"a named printer":       {&Config{Printers: map[string]string{"a": "unnamed-CZPX12", "b": "7"}}, false},
		"an old name":           {&Config{OldNames: map[string][]string{"SIM01": {"SIM01"}}}, false},
		"a saved slicer choice": {&Config{SlicerProfiles: map[string]SlicerProfile{"a": {"mk3", "0.4"}}}, false},
		"a linked Pi":           {&Config{LinkedPis: []LinkedPi{{Label: "Pi 2"}}}, false},
		"set up before":         {&Config{SetupPending: &off}, false},
	} {
		tc.c.BeginSetup()
		if got := tc.c.Setup(); got != tc.want {
			t.Errorf("%s: pending = %v, want %v", name, got, tc.want)
		}
	}
}
