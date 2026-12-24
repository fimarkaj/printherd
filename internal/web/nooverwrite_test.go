package web

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An upload never replaces a file: a taken name gets " (2)", " (3)", ...
// and every answer names the file actually saved.

func TestDashboardUploadNeverOverwrites(t *testing.T) {
	f := newDash(t)
	for i, want := range []string{"cube.gcode", "cube (2).gcode", "cube (3).gcode"} {
		code, body := f.upload("cube.gcode", strings.Repeat("G28\n", i+1))
		if code != http.StatusCreated {
			t.Fatalf("upload #%d = %d %s", i, code, body)
		}
		var v struct{ Saved []string }
		if err := json.Unmarshal([]byte(body), &v); err != nil || len(v.Saved) != 1 || v.Saved[0] != want {
			t.Fatalf("upload #%d answer %s, want saved %q", i, body, want)
		}
	}
	got, _ := os.ReadFile(filepath.Join(f.lib.Dir(), "cube.gcode"))
	if string(got) != "G28\n" {
		t.Errorf("first upload replaced: %q", got)
	}
}

// apiUpload sends a PrusaSlicer upload and returns the status, the
// Location header and the saved name from the body.
func apiUpload(t *testing.T, f *apiFixture, print, filename, content string) (int, string, string) {
	t.Helper()
	req := prusaSlicerUpload(t, f.srv.URL+"/printer/P03/api/files/local", testKey, print, "", filename, []byte(content))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var v struct {
		Files struct {
			Local struct{ Name, Path string } `json:"local"`
		} `json:"files"`
	}
	json.Unmarshal(body, &v)
	if v.Files.Local.Name != v.Files.Local.Path {
		t.Errorf("name %q and path %q differ", v.Files.Local.Name, v.Files.Local.Path)
	}
	return resp.StatusCode, resp.Header.Get("Location"), v.Files.Local.Name
}

func TestAPIUploadNeverOverwrites(t *testing.T) {
	f := newAPIFixture(t, nil)
	if code, _, name := apiUpload(t, f, "false", "Benchy.gcode", "first\n"); code != http.StatusCreated || name != "Benchy.gcode" {
		t.Fatalf("first upload = %d %q", code, name)
	}
	// "Upload and print" of the same name: saved beside it, and the copy
	// is the one marked ready.
	code, loc, name := apiUpload(t, f, "true", "Benchy.gcode", "second\n")
	if code != http.StatusCreated || name != "Benchy (2).gcode" {
		t.Fatalf("second upload = %d %q, want Benchy (2).gcode", code, name)
	}
	if want := "/printer/P03/api/files/local/Benchy%20%282%29.gcode"; loc != want {
		t.Errorf("Location = %q, want %q", loc, want)
	}
	if ready, ok := f.lib.Ready("P03"); !ok || ready != "Benchy (2).gcode" {
		t.Errorf("Ready(P03) = %q, %v, want the new copy", ready, ok)
	}
	if got, _ := os.ReadFile(filepath.Join(f.lib.Dir(), "Benchy.gcode")); string(got) != "first\n" {
		t.Errorf("first upload replaced: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(f.lib.Dir(), "Benchy (2).gcode")); string(got) != "second\n" {
		t.Errorf("second upload = %q", got)
	}
}
