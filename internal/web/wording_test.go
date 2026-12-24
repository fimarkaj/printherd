package web

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/library"
)

// offlineShare is a library in share mode with nothing mounted.
func offlineShare(root string) *library.Library {
	return library.New(filepath.Join(root, "unreachable-share"), library.RequireMount(func(string) (bool, error) { return false, nil }))
}

// breakLibrary takes a running library offline: a file is now where its
// folder was, so the folder cannot be created again either.
func breakLibrary(t *testing.T, l *library.Library) {
	t.Helper()
	if err := os.RemoveAll(l.Dir()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.Dir(), []byte("not a folder"), 0o644); err != nil {
		t.Fatal(err)
	}
}

var (
	shareWords = regexp.MustCompile(`(?i)\bshared? |\bshare\b|file server|\bPC\b`)
	oldWords   = regexp.MustCompile(`(?i)file server|\bPC\b`)
)

// Everything that tells someone the library is offline names what is really
// wrong: a folder in local mode, the shared folder only in share mode.
func TestOfflineWordingInBothModes(t *testing.T) {
	for _, c := range []struct {
		name string
		opts []library.Option
		want string
		bad  *regexp.Regexp
	}{
		{"local", nil, "library folder is missing", shareWords},
		{"share", []library.Option{library.RequireMount(func(string) (bool, error) { return true, nil })}, "shared folder is not reachable", oldWords},
	} {
		t.Run(c.name, func(t *testing.T) {
			var lib *library.Library
			f := newDash(t, func(root string, d *Deps) {
				lib = library.New(filepath.Join(root, "share"), append(c.opts, library.Staging(filepath.Join(root, "staging"), 0))...)
				d.Library = lib
				d.API = NewAPI(lib, func() string { return testKey }, func(string) bool { return true })
			})
			breakLibrary(t, lib)
			check := func(what, text string) {
				t.Helper()
				if !strings.Contains(text, "Library offline") || !strings.Contains(text, c.want) {
					t.Errorf("%s: %q does not say %q", what, text, c.want)
				}
				if m := c.bad.FindString(text); m != "" {
					t.Errorf("%s: %q says %q", what, text, m)
				}
			}
			banner := regexp.MustCompile(`(?s)id="offline-banner".*?</div>`)
			for _, page := range []string{"/", "/library/", "/upload"} {
				_, body := f.req("GET", page, nil, "")
				check("banner on "+page, banner.FindString(body))
			}
			_, body := f.req("GET", "/library", nil, "")
			check("GET /library", body)
			_, body = f.upload("a.gcode", "G28\n")
			check("browser upload", body)
			_, body = f.form("/start/prepare", url.Values{"file": {"a.gcode"}, "printer": {"SIM01"}})
			check("start", body)
			_, body = f.req("GET", "/library/files/a.gcode", nil, "")
			check("preview", body)
			_, body = f.req("DELETE", "/library/files/a.gcode", nil, "")
			check("delete", body)
			code, body := do(t, prusaSlicerUpload(t, f.srv.URL+"/printer/SIM01/api/files/local", testKey, "false", "", "a.gcode", []byte("G28\n")))
			check("PrusaSlicer upload", body)
			if code != http.StatusConflict {
				t.Errorf("PrusaSlicer upload = %d, want 409", code)
			}
			check("upload that cannot be written", saveOfflineText(lib))
		})
	}
}

func TestLibraryPageSubtitle(t *testing.T) {
	f := newDash(t)
	if _, body := f.req("GET", "/library/", nil, ""); !strings.Contains(body, "G-code files stored on the Pi.") || shareWords.MatchString(body) {
		t.Error("local library page: wrong subtitle, or it mentions a share")
	}
	f = newDash(t, func(root string, d *Deps) { d.Library = offlineShare(root) })
	if _, body := f.req("GET", "/library/", nil, ""); !strings.Contains(body, "G-code files in the shared folder.") {
		t.Error("share library page does not mention the shared folder")
	}
}

// The scripts have no share wording of their own: it comes from the server.
func TestScriptsHaveNoShareWording(t *testing.T) {
	files, err := filepath.Glob("static/*.js")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if m := regexp.MustCompile(`(?i)shared folder|file server|\bPC\b`).Find(b); m != nil {
			t.Errorf("%s says %q", p, m)
		}
	}
}

// A nearly full disk refuses uploads with a 4xx (PrusaSlicer sends a 5xx
// again) and a text that says what to do, and leaves no partial file.
func TestUploadRefusedWhenDiskNearlyFull(t *testing.T) {
	const mib = 1 << 20
	var free uint64
	var lib *library.Library
	asked, dropAt := 0, 0
	f := newDash(t, func(root string, d *Deps) {
		lib = library.New(filepath.Join(root, "share"), library.UsageProbe(func(string) (uint64, uint64, uint64, error) {
			if asked++; dropAt > 0 && asked >= dropAt {
				return 0, 0, 1000 * mib, nil
			}
			return 0, free, 1000 * mib, nil
		}))
		d.Library = lib
		d.API = NewAPI(lib, func() string { return testKey }, func(string) bool { return true })
	})
	slicer := func(body string) (int, string) {
		return do(t, prusaSlicerUpload(t, f.srv.URL+"/printer/SIM01/api/files/local", testKey, "true", "", "a.gcode", []byte(body)))
	}
	refused := func(what string, code int, body string) {
		t.Helper()
		if code != http.StatusConflict || !strings.HasPrefix(body, "Not enough disk space on the Pi") || strings.Count(strings.TrimSpace(body), "\n") > 0 {
			t.Errorf("%s = %d %q, want 409 and one line about disk space", what, code, body)
		}
		if ents, err := os.ReadDir(lib.Dir()); err != nil || len(ents) != 0 {
			t.Errorf("%s left %v (%v)", what, ents, err)
		}
		if _, ok := lib.Ready("SIM01"); ok {
			t.Errorf("%s marked the file ready", what)
		}
	}
	free = 255 * mib
	code, body := slicer("G28\n")
	refused("PrusaSlicer upload, disk full", code, body)
	code, body = f.upload("a.gcode", "G28\n")
	refused("browser upload, disk full", code, body)

	// The size is known from the request: refused before anything is copied.
	free = 257 * mib
	code, body = slicer(strings.Repeat("G", 2*mib))
	refused("PrusaSlicer upload, file too big", code, body)

	// Space runs out after the first checks: refused while copying.
	free = 900 * mib
	asked, dropAt = 0, 3
	code, body = slicer("G28\n")
	refused("PrusaSlicer upload, disk fills up", code, body)
	asked = 0
	code, body = f.upload("a.gcode", "G28\n")
	refused("browser upload, disk fills up", code, body)

	dropAt = 0
	if code, body := f.upload("a.gcode", "G28\n"); code != http.StatusCreated {
		t.Errorf("upload with space again = %d %s", code, body)
	}
}
