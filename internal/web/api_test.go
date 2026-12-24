package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fimarkaj/printherd/internal/library"
)

const testKey = "0123456789ABCDEF0123456789ABCDEF"

type apiFixture struct {
	srv  *httptest.Server
	lib  *library.Library
	root string // parent of the library dir
}

func newAPIFixture(t *testing.T, libDir func(root string) string) *apiFixture {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "gcode")
	if libDir != nil {
		dir = libDir(root)
	} else if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lib := library.New(dir)
	printers := map[string]bool{"P01": true, "P03": true}
	h := NewAPI(lib, func() string { return testKey }, func(n string) bool { return printers[n] })
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &apiFixture{srv: srv, lib: lib, root: root}
}

// prusaSlicerUpload builds the request PrusaSlicer's OctoPrint host sends:
// libcurl multipart with "print", "path", then "file" (filename only,
// Content-Type application/octet-stream), plus the X-Api-Key header.
func prusaSlicerUpload(t *testing.T, url, key, print, path, filename string, body []byte) *http.Request {
	t.Helper()
	const boundary = "------------------------a1b2c3d4e5f60718"
	var b bytes.Buffer
	fmt.Fprintf(&b, "--%s\r\nContent-Disposition: form-data; name=\"print\"\r\n\r\n%s\r\n", boundary, print)
	fmt.Fprintf(&b, "--%s\r\nContent-Disposition: form-data; name=\"path\"\r\n\r\n%s\r\n", boundary, path)
	fmt.Fprintf(&b, "--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\nContent-Type: application/octet-stream\r\n\r\n", boundary, filename)
	b.Write(body)
	fmt.Fprintf(&b, "\r\n--%s--\r\n", boundary)
	req, err := http.NewRequest("POST", url, &b)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	req.Header.Set("User-Agent", "PrusaSlicer/2.9.0 (Windows)")
	req.Header.Set("Expect", "100-continue")
	if key != "" {
		req.Header.Set("X-Api-Key", key)
	}
	return req
}

func do(t *testing.T, req *http.Request) (int, string) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func versionReq(t *testing.T, url, key string) *http.Request {
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("User-Agent", "PrusaSlicer/2.9.0 (Windows)")
	if key != "" {
		req.Header.Set("X-Api-Key", key)
	}
	return req
}

func TestAPIVersion(t *testing.T) {
	f := newAPIFixture(t, nil)
	code, body := do(t, versionReq(t, f.srv.URL+"/printer/P03/api/version", testKey))
	if code != 200 {
		t.Fatalf("status %d: %s", code, body)
	}
	// PrusaSlicer's checks: "api" must be a string; "text", if present,
	// must start with "OctoPrint".
	var v map[string]any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("not JSON: %v: %s", err, body)
	}
	if _, ok := v["api"].(string); !ok {
		t.Fatalf("api not a string: %s", body)
	}
	if text, _ := v["text"].(string); !strings.HasPrefix(text, "OctoPrint") {
		t.Fatalf("text %q does not start with OctoPrint", text)
	}
}

func TestAPIKeyRequired(t *testing.T) {
	f := newAPIFixture(t, nil)
	for _, key := range []string{"", "wrong", testKey + "x", strings.ToLower(testKey)} {
		code, body := do(t, versionReq(t, f.srv.URL+"/printer/P03/api/version", key))
		if code != http.StatusForbidden {
			t.Errorf("version key %q: status %d, want 403", key, code)
		}
		if !strings.Contains(body, "API key") {
			t.Errorf("version key %q: body %q should explain the key", key, body)
		}
		code, _ = do(t, prusaSlicerUpload(t, f.srv.URL+"/printer/P03/api/files/local", key, "false", "", "a.gcode", []byte("G28\n")))
		if code != http.StatusForbidden {
			t.Errorf("upload key %q: status %d, want 403", key, code)
		}
	}
	if files, _ := f.lib.List(); len(files) != 0 {
		t.Fatalf("unauthenticated upload saved files: %v", files)
	}
}

func TestAPIEmptyConfiguredKeyRejectsAll(t *testing.T) {
	dir := t.TempDir()
	h := NewAPI(library.New(dir), func() string { return "" }, func(string) bool { return true })
	srv := httptest.NewServer(h)
	defer srv.Close()
	code, _ := do(t, versionReq(t, srv.URL+"/printer/P01/api/version", ""))
	if code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", code)
	}
}

func TestAPIUnknownPrinter(t *testing.T) {
	f := newAPIFixture(t, nil)
	code, body := do(t, versionReq(t, f.srv.URL+"/printer/P99/api/version", testKey))
	if code != http.StatusNotFound || !strings.Contains(body, "P99") {
		t.Fatalf("version: %d %q", code, body)
	}
	code, _ = do(t, prusaSlicerUpload(t, f.srv.URL+"/printer/P99/api/files/local", testKey, "true", "", "a.gcode", []byte("G28\n")))
	if code != http.StatusNotFound {
		t.Fatalf("upload: %d", code)
	}
	if _, ok := f.lib.Ready("P99"); ok {
		t.Fatal("unknown printer got a ready file")
	}
	code, _ = do(t, versionReq(t, f.srv.URL+"/printer/P03/api/nope", testKey))
	if code != http.StatusNotFound {
		t.Fatalf("unknown endpoint: %d", code)
	}
}

func TestAPIUpload(t *testing.T) {
	f := newAPIFixture(t, nil)
	gcode := []byte("; generated by PrusaSlicer\nM73 P0 R12\nG28 W\nG1 X10 Y10\n")
	code, body := do(t, prusaSlicerUpload(t, f.srv.URL+"/printer/P03/api/files/local", testKey, "false", "", "Benchy_0.2mm_PLA_MK3S_1h2m.gcode", gcode))
	if code != http.StatusCreated {
		t.Fatalf("status %d: %s", code, body)
	}
	var resp struct {
		Done  bool `json:"done"`
		Files struct {
			Local struct{ Name string } `json:"local"`
		} `json:"files"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil || !resp.Done || resp.Files.Local.Name != "Benchy_0.2mm_PLA_MK3S_1h2m.gcode" {
		t.Fatalf("response %s (%v)", body, err)
	}
	p, _ := f.lib.Path("Benchy_0.2mm_PLA_MK3S_1h2m.gcode")
	got, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, gcode) {
		t.Fatalf("saved %q, %v", got, err)
	}
	if _, ok := f.lib.Ready("P03"); ok {
		t.Fatal("print=false must not pre-select the file")
	}
}

// print=true must never start a print. The API has no handle on any
// printer at all; all it may do is mark the file ready for the dashboard's
// bed-clear confirmation.
func TestAPIUploadAndPrintOnlyMarksReady(t *testing.T) {
	f := newAPIFixture(t, nil)
	code, body := do(t, prusaSlicerUpload(t, f.srv.URL+"/printer/P03/api/files/local", testKey, "true", "", "cube.gcode", []byte("G28\n")))
	if code != http.StatusCreated {
		t.Fatalf("status %d: %s", code, body)
	}
	if file, ok := f.lib.Ready("P03"); !ok || file != "cube.gcode" {
		t.Fatalf("Ready(P03) = %q, %v", file, ok)
	}
	if _, ok := f.lib.Ready("P01"); ok {
		t.Fatal("other printer got the ready file")
	}
	var resp map[string]any
	json.Unmarshal([]byte(body), &resp)
	if resp["effectivePrint"] != false {
		t.Fatalf("effectivePrint = %v, want false", resp["effectivePrint"])
	}
}

func TestAPIPathTraversal(t *testing.T) {
	f := newAPIFixture(t, nil)
	url := f.srv.URL + "/printer/P03/api/files/local"
	names := []string{"../escape.gcode", "../../escape.gcode", `..\escape.gcode`, "/tmp/escape.gcode", "sub/escape.gcode", ".hidden.gcode", ".."}
	for _, n := range names {
		code, body := do(t, prusaSlicerUpload(t, url, testKey, "true", "", n, []byte("G28\n")))
		if code != http.StatusBadRequest {
			t.Errorf("filename %q: status %d %q, want 400", n, code, body)
		}
	}
	// A path field that climbs out is refused too, even with a good name.
	for _, p := range []string{"..", "../..", `..\..`, "a/../../b"} {
		code, _ := do(t, prusaSlicerUpload(t, url, testKey, "false", p, "ok.gcode", []byte("G28\n")))
		if code != http.StatusBadRequest {
			t.Errorf("path %q: status %d, want 400", p, code)
		}
	}
	if _, err := os.Stat(filepath.Join(f.root, "escape.gcode")); !os.IsNotExist(err) {
		t.Fatal("file escaped the library")
	}
	if files, _ := f.lib.List(); len(files) != 0 {
		t.Fatalf("traversal uploads saved: %v", files)
	}
	if _, ok := f.lib.Ready("P03"); ok {
		t.Fatal("rejected upload marked ready")
	}
}

// A harmless folder in "path" (PrusaSlicer's upload dialog allows one) is
// ignored: the library is flat.
func TestAPIUploadFolderIsFlattened(t *testing.T) {
	f := newAPIFixture(t, nil)
	code, body := do(t, prusaSlicerUpload(t, f.srv.URL+"/printer/P01/api/files/local", testKey, "false", "jobs/today", "a.gcode", []byte("G28\n")))
	if code != http.StatusCreated {
		t.Fatalf("status %d: %s", code, body)
	}
	if _, err := os.Stat(filepath.Join(f.lib.Dir(), "a.gcode")); err != nil {
		t.Fatal(err)
	}
}

func TestAPINonGcode(t *testing.T) {
	f := newAPIFixture(t, nil)
	for _, n := range []string{"model.stl", "plate.3mf", "print.bgcode", "a.gcode.zip"} {
		code, body := do(t, prusaSlicerUpload(t, f.srv.URL+"/printer/P03/api/files/local", testKey, "true", "", n, []byte("x")))
		if code != http.StatusUnsupportedMediaType || !strings.Contains(body, ".gcode") {
			t.Errorf("%s: %d %q, want 415 mentioning .gcode", n, code, body)
		}
	}
	if files, _ := f.lib.List(); len(files) != 0 {
		t.Fatalf("non-gcode saved: %v", files)
	}
}

func TestAPILibraryOffline(t *testing.T) {
	f := newAPIFixture(t, nil)
	breakLibrary(t, f.lib)
	code, body := do(t, prusaSlicerUpload(t, f.srv.URL+"/printer/P03/api/files/local", testKey, "true", "", "a.gcode", []byte("G28\n")))
	// 4xx, not 5xx: PrusaSlicer retries 5xx as transient, and shows the
	// body of a 4xx to the user as "HTTP 409: <body>".
	if code != http.StatusConflict {
		t.Fatalf("status %d, want 409", code)
	}
	if !strings.HasPrefix(body, "Library offline") || strings.Contains(body, "\n") {
		t.Fatalf("body %q should be one line starting with Library offline", body)
	}
	if _, ok := f.lib.Ready("P03"); ok {
		t.Fatal("refused upload marked ready")
	}
	// Status still works: the version check doesn't need the library.
	if code, _ := do(t, versionReq(t, f.srv.URL+"/printer/P03/api/version", testKey)); code != 200 {
		t.Fatalf("version with the library offline: %d", code)
	}
}

func TestAPILibraryGoesOfflineAfterStart(t *testing.T) {
	f := newAPIFixture(t, nil)
	breakLibrary(t, f.lib)
	code, body := do(t, prusaSlicerUpload(t, f.srv.URL+"/printer/P03/api/files/local", testKey, "false", "", "a.gcode", []byte("G28\n")))
	if code != http.StatusConflict || !strings.HasPrefix(body, "Library offline") {
		t.Fatalf("%d %q", code, body)
	}
}

func TestAPIMalformedUploads(t *testing.T) {
	f := newAPIFixture(t, nil)
	url := f.srv.URL + "/printer/P03/api/files/local"

	// Not multipart.
	req, _ := http.NewRequest("POST", url, strings.NewReader("G28"))
	req.Header.Set("X-Api-Key", testKey)
	req.Header.Set("Content-Type", "application/octet-stream")
	if code, _ := do(t, req); code != http.StatusBadRequest {
		t.Errorf("non-multipart: %d", code)
	}

	// Multipart with no file part.
	const boundary = "xyz"
	body := "--xyz\r\nContent-Disposition: form-data; name=\"print\"\r\n\r\ntrue\r\n--xyz--\r\n"
	req, _ = http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("X-Api-Key", testKey)
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	if code, b := do(t, req); code != http.StatusBadRequest || !strings.Contains(b, "No file") {
		t.Errorf("no file: %d %q", code, b)
	}
	if _, ok := f.lib.Ready("P03"); ok {
		t.Fatal("upload without file marked ready")
	}

	// Truncated body: the temp file must not survive.
	body = "--xyz\r\nContent-Disposition: form-data; name=\"file\"; filename=\"t.gcode\"\r\n\r\nG28\nG1 X"
	req, _ = http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("X-Api-Key", testKey)
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	if code, _ := do(t, req); code < 400 {
		t.Errorf("truncated: %d", code)
	}
	entries, _ := os.ReadDir(f.lib.Dir())
	if len(entries) != 0 {
		t.Fatalf("truncated upload left %v", entries)
	}
}

func TestAPIWrongMethod(t *testing.T) {
	f := newAPIFixture(t, nil)
	req := versionReq(t, f.srv.URL+"/printer/P03/api/files/local", testKey)
	if code, _ := do(t, req); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET files/local: %d, want 405", code)
	}
}

// A large upload goes through a pipe so the client streams it; the server
// must stream it to disk too.
func TestAPILargeStreamedUpload(t *testing.T) {
	f := newAPIFixture(t, nil)
	const size = 8 << 20
	payload := bytes.Repeat([]byte("G1 X1 Y1 E0.1\n"), size/14)
	req := prusaSlicerUpload(t, f.srv.URL+"/printer/P01/api/files/local", testKey, "false", "", "big.gcode", payload)
	orig := req.Body
	pr, pw := io.Pipe()
	go func() {
		io.CopyBuffer(pw, orig, make([]byte, 32<<10))
		pw.Close()
	}()
	req.GetBody = nil
	req.Body = pr
	req.ContentLength = -1
	if code, body := do(t, req); code != http.StatusCreated {
		t.Fatalf("%d %s", code, body)
	}
	files, _ := f.lib.List()
	if len(files) != 1 || files[0].Size != int64(len(payload)) {
		t.Fatalf("files = %+v, want one of %d bytes", files, len(payload))
	}
}
