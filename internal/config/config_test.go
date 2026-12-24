package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestFirstLoadGeneratesAndPersistsSecrets(t *testing.T) {
	dir := t.TempDir()
	c, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.StorageMissing() {
		t.Fatal("StorageMissing = true for a writable dir")
	}
	if len(c.APIKey) != 32 {
		t.Errorf("APIKey %q: want 32 chars", c.APIKey)
	}
	if len(c.SessionSecret) != 32 {
		t.Errorf("SessionSecret: %d bytes, want 32", len(c.SessionSecret))
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Fatalf("first load did not save config.json: %v", err)
	}

	again, err := Load(dir)
	if err != nil {
		t.Fatalf("second Load: %v", err)
	}
	if again.APIKey != c.APIKey || !bytes.Equal(again.SessionSecret, c.SessionSecret) {
		t.Error("second Load generated new secrets instead of reading the saved ones")
	}
}

func TestSaveLoadRoundTripIsAtomic(t *testing.T) {
	dir := t.TempDir()
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		err := c.Update(func(c *Config) {
			c.Printers["CZPX1234"] = "P01"
			c.Printers["1-1.3"] = "P02"
			c.PasswordHash = "$2a$10$abcdefghijklmnopqrstuv"
		})
		if err != nil {
			t.Fatalf("Update %d: %v", i, err)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != FileName {
			t.Errorf("leftover file after save: %s", e.Name())
		}
	}

	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(raw) {
		t.Fatalf("config.json is not valid JSON:\n%s", raw)
	}

	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Printers["CZPX1234"] != "P01" || got.Printers["1-1.3"] != "P02" {
		t.Errorf("Printers = %v", got.Printers)
	}
	if got.PasswordHash != c.PasswordHash || got.APIKey != c.APIKey || !bytes.Equal(got.SessionSecret, c.SessionSecret) {
		t.Error("reloaded config differs from saved one")
	}
}

func TestConcurrentUpdatesAndSaves(t *testing.T) {
	c, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if _, _, err := c.PrinterName(strings.Repeat("k", i+1) + string(rune('a'+j))); err != nil {
					t.Error(err)
				}
				c.View(func(c *Config) { _ = c.APIKey })
			}
		}()
	}
	wg.Wait()
	got, err := Load(c.Dir())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Printers) != 80 {
		t.Errorf("saved %d printers, want 80", len(got.Printers))
	}
}

func TestMissingDataDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "not-mounted")
	c, err := Load(dir)
	if err == nil {
		t.Error("Load of a missing dir returned no error to log")
	}
	if c == nil {
		t.Fatal("Load returned a nil config")
	}
	if !c.StorageMissing() {
		t.Error("StorageMissing = false for a missing dir")
	}
	if c.APIKey == "" || len(c.SessionSecret) == 0 {
		t.Error("in-memory config has no API key or session secret")
	}
	if c.Printers == nil {
		t.Error("Printers map is nil")
	}

	name, created, err := c.PrinterName("CZPX9999")
	if name != "unnamed-CZPX99" || !created {
		t.Errorf("PrinterName = %q, %v", name, created)
	}
	if !errors.Is(err, ErrStorageMissing) {
		t.Errorf("PrinterName save error = %v, want ErrStorageMissing", err)
	}
	if err := c.Update(func(c *Config) { c.PasswordHash = "x" }); !errors.Is(err, ErrStorageMissing) {
		t.Errorf("Update error = %v, want ErrStorageMissing", err)
	}
	if c.PasswordHash != "x" {
		t.Error("in-memory change was lost")
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Load or Save created the missing dir (stat err %v)", err)
	}
}

func TestDataDirIsAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err == nil || !c.StorageMissing() {
		t.Errorf("Load(file): err=%v StorageMissing=%v", err, c.StorageMissing())
	}
}

func TestCorruptConfigMovedAside(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(dir)
	if err == nil {
		t.Error("corrupt config returned no error to log")
	}
	if c.StorageMissing() {
		t.Error("StorageMissing = true for a writable dir with a corrupt file")
	}
	if c.APIKey == "" {
		t.Error("no fresh API key")
	}
	bad, err := os.ReadFile(filepath.Join(dir, FileName+".bad"))
	if err != nil || string(bad) != "{not json" {
		t.Errorf("corrupt file not kept aside: %q, %v", bad, err)
	}
}

func TestPrinterNameUnnamedAndUnique(t *testing.T) {
	dir := t.TempDir()
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	n1, created, err := c.PrinterName("CZPX1234X")
	if err != nil || !created || n1 != "unnamed-CZPX12" {
		t.Fatalf("first = %q %v %v", n1, created, err)
	}
	n1b, created, _ := c.PrinterName("CZPX1234X")
	if n1b != n1 || created {
		t.Errorf("repeat = %q %v", n1b, created)
	}
	n2, _, _ := c.PrinterName("CZPX1299Y")
	if n2 != "unnamed-CZPX12-2" {
		t.Errorf("clash = %q, want unnamed-CZPX12-2", n2)
	}
	short, _, _ := c.PrinterName("1-1.3")
	if short != "unnamed-1-1.3" {
		t.Errorf("short key = %q", short)
	}

	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Printers["CZPX1234X"] != n1 || got.Printers["CZPX1299Y"] != n2 {
		t.Errorf("names not saved: %v", got.Printers)
	}
}
