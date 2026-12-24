package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// old_names is optional: a config.json without it loads, and saves back
// without inventing the field.
func TestOldNamesOptional(t *testing.T) {
	dir := t.TempDir()
	orig := `{"printers":{"A":"A1","B":"A2"},"password_hash":"h","api_key":"K","session_secret":"c2VjcmV0"}`
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.OldNames) != 0 {
		t.Errorf("OldNames = %v, want none", c.OldNames)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "old_names") {
		t.Errorf("saved config invented old_names: %s", b)
	}
}

func TestOldNamesRoundTrip(t *testing.T) {
	dir := t.TempDir()
	c, _ := Load(dir)
	c.Update(func(c *Config) {
		c.Printers["A"] = "7"
		c.OldNames = map[string][]string{"A": {"A1", "unnamed-a"}}
	})
	again, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.OldNames["A"]; !reflect.DeepEqual(got, []string{"A1", "unnamed-a"}) {
		t.Errorf("old names = %v", got)
	}
}

// A new printer's automatic name never collides with an old name.
func TestPrinterNameAvoidsOldNames(t *testing.T) {
	c, _ := Load(t.TempDir())
	c.Update(func(c *Config) { c.OldNames = map[string][]string{"X": {"unnamed-ABCDEF"}} })
	name, created, err := c.PrinterName("abcdef123")
	if err != nil || !created {
		t.Fatalf("PrinterName = %q, %v, %v", name, created, err)
	}
	if name != "unnamed-abcdef-2" {
		t.Errorf("name = %q, want unnamed-abcdef-2 (the plain one is an old name, ignoring case)", name)
	}
}
