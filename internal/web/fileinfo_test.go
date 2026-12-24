package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/library"
)

func (f *dashFixture) info(name string) (int, map[string]any) {
	f.t.Helper()
	code, body := f.req("GET", "/api/files/info?name="+url.QueryEscape(name), nil, "")
	m := map[string]any{}
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		f.t.Fatalf("GET info %q = %d, not JSON: %q", name, code, body)
	}
	return code, m
}

func TestFileInfoPrusaSlicerFile(t *testing.T) {
	f := newDash(t)
	// An invented file with the comments of PrusaSlicer 2.9.6.
	b, err := os.ReadFile(filepath.Join("..", "library", "testdata", "prusaslicer.gcode"))
	if err != nil {
		t.Fatal(err)
	}
	f.writeLib("sub/cube.gcode", string(b))
	code, m := f.info("sub/cube.gcode")
	if code != 200 {
		t.Fatalf("code = %d, %v", code, m)
	}
	if m["name"] != "sub/cube.gcode" || m["size"] != float64(len(b)) || m["slicer"] != "PrusaSlicer 2.9.6" ||
		m["printTime"] != "3h 30m 50s" || m["printTimeSeconds"] != float64(12650) || m["filamentG"] != 50.97 ||
		m["layerHeight"] != 0.2 || m["filamentType"] != "PLA" || m["printerModel"] != "MK3" || m["maxLayerZ"] != 12.8 {
		t.Errorf("unexpected info: %v", m)
	}
	if _, ok := m["layers"]; ok {
		t.Error("layers must be omitted when the file does not say")
	}
	if _, ok := m["modified"]; !ok {
		t.Error("modified missing")
	}
}

func TestFileInfoNotPrusaSlicer(t *testing.T) {
	f := newDash(t)
	f.writeLib("plain.gcode", "G28\nG1 X1 Y1 E1\n")
	code, m := f.info("plain.gcode")
	if code != 200 || len(m) != 3 { // name, size, modified only
		t.Errorf("code = %d, %v", code, m)
	}
}

func TestFileInfoErrors(t *testing.T) {
	f := newDash(t)
	f.writeLib("ok.gcode", "G28\n")
	// A file outside the library that a traversal would reach.
	secret := filepath.Join(filepath.Dir(f.lib.Dir()), "secret.gcode")
	if err := os.WriteFile(secret, []byte("; layer_height = 9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "../secret.gcode", "sub/../../secret.gcode", "/etc/passwd", "..\\secret.gcode",
		secret, "notes.txt", ".hidden.gcode", strings.Repeat("a", 300) + ".gcode"} {
		code, m := f.info(name)
		if code != http.StatusBadRequest || m["error"] != "invalid file name" {
			t.Errorf("name %q: %d %v, want 400 invalid file name", name, code, m)
		}
	}
	if code, m := f.info("missing.gcode"); code != http.StatusNotFound || m["error"] != "file not found" {
		t.Errorf("missing: %d %v", code, m)
	}
	// A symlink out of the library counts as no file.
	if err := os.Symlink(secret, filepath.Join(f.lib.Dir(), "link.gcode")); err == nil {
		if code, _ := f.info("link.gcode"); code != http.StatusNotFound {
			t.Errorf("symlink: %d, want 404", code)
		}
	}
}

func TestFileInfoNeedsLogin(t *testing.T) {
	f := newDash(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(f.srv.URL + "/api/files/info?name=a.gcode")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("without login = %d, want redirect", resp.StatusCode)
	}
}

func TestFileInfoLibraryOffline(t *testing.T) {
	f := newDash(t, func(root string, d *Deps) {
		d.Library = offlineShare(root)
	})
	code, m := f.info("a.gcode")
	if code != http.StatusServiceUnavailable || m["error"] != "library offline" {
		t.Errorf("offline: %d %v, want 503 library offline", code, m)
	}
	// Unmounted share: the directory exists but is not a mount point.
	g := newDash(t, func(root string, d *Deps) {
		d.Library = library.New(filepath.Join(root, "share"), library.RequireMount(func(string) (bool, error) { return false, nil }))
	})
	if code, m := g.info("a.gcode"); code != http.StatusServiceUnavailable || m["error"] != "library offline" {
		t.Errorf("unmounted: %d %v", code, m)
	}
}
