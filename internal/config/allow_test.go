package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func loadText(t *testing.T, text string) (dir string, c *Config) {
	t.Helper()
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _ = Load(dir)
	return dir, c
}

func wantAllow(t *testing.T, what string, c *Config, direct, guests bool, upgraded, onByUpgrade int) {
	t.Helper()
	if c.DirectStart() != direct || c.Guests() != guests {
		t.Errorf("%s: direct start %v, guests %v; want %v, %v", what, c.DirectStart(), c.Guests(), direct, guests)
	}
	if len(c.Upgraded()) != upgraded || len(c.OnByUpgrade) != onByUpgrade {
		t.Errorf("%s: Upgraded %v, OnByUpgrade %v; want %d and %d entries", what, c.Upgraded(), c.OnByUpgrade, upgraded, onByUpgrade)
	}
}

func TestAllowSettingsOffOnNewInstall(t *testing.T) {
	dir := t.TempDir()
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	wantAllow(t, "new install", c, false, false, 0, 0)
	// The first start saved them: the second start is no upgrade.
	c, _ = Load(dir)
	wantAllow(t, "second start", c, false, false, 0, 0)
}

func TestAllowSettingsOnAfterUpgrade(t *testing.T) {
	dir, c := loadText(t, `{"printers":{"CZPX0000X000XK00001":"1"},"password_hash":"x","api_key":"K","session_secret":"c2VjcmV0"}`)
	wantAllow(t, "upgrade", c, true, true, 2, 2)
	// Reported once ever, but Settings can still say why they are on.
	c, _ = Load(dir)
	wantAllow(t, "start after the upgrade", c, true, true, 0, 2)
	// An admin's choice is not "because of the upgrade" any more.
	if err := c.Update(func(c *Config) { c.SetAllow(KeyGuests, false) }); err != nil {
		t.Fatal(err)
	}
	c, _ = Load(dir)
	wantAllow(t, "after a change", c, true, false, 0, 1)
	if !slices.Equal(c.OnByUpgrade, []string{KeyDirectStart}) {
		t.Errorf("OnByUpgrade = %v", c.OnByUpgrade)
	}
	if c.PasswordHash != "x" || c.APIKey != "K" || c.Printers["CZPX0000X000XK00001"] != "1" {
		t.Error("the upgrade changed other settings")
	}
}

func TestAllowSettingsFromFile(t *testing.T) {
	_, c := loadText(t, `{"api_key":"K","session_secret":"c2VjcmV0","allow_direct_start":false,"allow_students":true}`)
	wantAllow(t, "both given", c, false, true, 0, 0)
	_, c = loadText(t, `{"api_key":"K","session_secret":"c2VjcmV0","allow_direct_start":false}`)
	wantAllow(t, "one given", c, false, true, 1, 1)
	_, c = loadText(t, `{"Allow_Direct_Start":false,"allow_students":null}`)
	wantAllow(t, "odd spelling and null", c, false, false, 0, 0)
}

func TestAllowSettingsOffWhenConfigIsUnusable(t *testing.T) {
	// Cut short after the settings and a linked Pi: nothing of it may stay.
	for _, text := range []string{"{not json", "", `{"allow_direct_start":true,"allow_students":true,"linked_pis":[{"label":"Pi 2","api_key":"K"}],"printers":5}`} {
		dir, c := loadText(t, text)
		wantAllow(t, "corrupt "+text, c, false, false, 0, 0)
		if len(c.LinkedPis) != 0 {
			t.Errorf("corrupt %q kept linked Pis", text)
		}
		c, _ = Load(dir)
		wantAllow(t, "start after corrupt "+text, c, false, false, 0, 0)
	}
	c, _ := Load(filepath.Join(t.TempDir(), "missing"))
	wantAllow(t, "missing dir", c, false, false, 0, 0)
}
