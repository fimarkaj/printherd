package web

// The OctoPrint-compatible upload API, implementing exactly what
// PrusaSlicer's OctoPrint host (PrintHostOctoPrint.cpp) sends:
//
//   GET  <base>/api/version     header X-Api-Key. PrusaSlicer needs a JSON
//                               object with a string "api"; if "text" is
//                               present it must start with "OctoPrint".
//   POST <base>/api/files/local header X-Api-Key, multipart/form-data with
//                               fields, in this order:
//                                 print = "true" | "false"
//                                 path  = destination folder ("" usually)
//                                 file  = the G-code, filename=<name>,
//                                         Content-Type application/octet-stream
//
// PrusaSlicer treats any status >= 400 as failure and shows the user
// "HTTP <status>: <body>", so error bodies are one line of plain text.
// It treats 408 and >= 500 as transient and may retry the whole upload, so
// permanent failures (library offline and disk full included) use 4xx codes.
//
// Each printer has its own base URL, /printer/{name}. print=true ("upload
// and print") only marks the file ready for that printer: someone starts it
// on the dashboard, with its bed-clear question. While an admin allows
// PrusaSlicer to start prints directly (see WithStart), an idle printer
// starts at once instead, with no question.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"

	"github.com/fimarkaj/printherd/internal/library"
	"github.com/fimarkaj/printherd/internal/web/route"
)

// apiVersionText must start with "OctoPrint" or PrusaSlicer reports
// "Mismatched type of print host".
const apiVersionText = "OctoPrint 1.10.0 (printherd)"

type api struct {
	lib           *library.Library
	apiKey        func() string
	printerExists func(string) bool
	// resolve, if set (see WithResolver), turns the name in the URL, current
	// or old, into the printer's current name.
	resolve func(string) (string, bool)
	// start, if set, starts an uploaded file on a printer at once (see
	// WithStart); without it print=true only marks the file ready.
	start func(printer, file string) error
}

// APIOption configures NewAPI.
type APIOption func(*api)

// WithStart makes "upload and print" (print=true) start the file on the
// printer right away through start, typically Server.StartUpload. When
// start refuses (direct starts are off, or the printer is busy, say) the
// file is marked ready instead, and the upload still succeeds.
func WithStart(start func(printer, file string) error) APIOption {
	return func(a *api) { a.start = start }
}

// WithResolver makes the API follow renames: the name in the URL may be a
// printer's current name or an old one, and everything the upload does
// (the ready file, upload and print, the Location header) uses the current
// name. Typically Server.Resolve. It replaces the printerExists check.
func WithResolver(resolve func(name string) (current string, ok bool)) APIOption {
	return func(a *api) { a.resolve = resolve }
}

// NewAPI returns the handler for /printer/{name}/api/version and
// /printer/{name}/api/files/local. Mount it at the server root (or on the
// "/printer/" prefix without stripping it).
func NewAPI(lib *library.Library, apiKey func() string, printerExists func(string) bool, opts ...APIOption) http.Handler {
	a := &api{lib: lib, apiKey: apiKey, printerExists: printerExists}
	for _, o := range opts {
		o(a)
	}
	mux := route.NewMux()
	mux.Handle("GET /printer/{name}/api/version", a.guard(a.version))
	mux.Handle("POST /printer/{name}/api/files/local", a.guard(a.upload))
	return mux
}

// guard checks the API key, then that the printer exists.
func (a *api) guard(h func(http.ResponseWriter, *http.Request, string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkKey(a.apiKey(), r.Header.Get("X-Api-Key")) {
			// 403 is what OctoPrint returns for a bad key.
			apiError(w, http.StatusForbidden, "Invalid or missing API key. Copy it from the printherd settings page into PrusaSlicer.")
			return
		}
		name := r.PathValue("name")
		known := false
		if a.resolve != nil {
			name, known = a.resolve(name)
		} else {
			known = a.printerExists(name)
		}
		if !known {
			apiError(w, http.StatusNotFound, fmt.Sprintf("Unknown printer %q. Check the printer name in the PrusaSlicer host URL.", r.PathValue("name")))
			return
		}
		h(w, r, name)
	})
}

func (a *api) version(w http.ResponseWriter, r *http.Request, _ string) {
	writeJSON(w, http.StatusOK, map[string]string{
		"api":    "0.1",
		"server": "1.10.0",
		"text":   apiVersionText,
	})
}

func (a *api) upload(w http.ResponseWriter, r *http.Request, printer string) {
	// Check the library before reading the body so an offline library or a
	// full disk fails fast.
	if err := a.lib.Available(); err != nil {
		apiError(w, http.StatusConflict, offlineText(a.lib)+" Upload refused.")
		return
	}
	if r.ContentLength > maxUploadBody {
		apiError(w, http.StatusRequestEntityTooLarge, tooBigText)
		return
	}
	if err := a.lib.CheckSpace(r.ContentLength); err != nil {
		log.Printf("api: upload for %s refused: %v", printer, err)
		apiError(w, http.StatusConflict, noSpaceText(a.lib))
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		apiError(w, http.StatusBadRequest, "Expected a multipart/form-data upload.")
		return
	}

	var (
		printFlag bool
		saved     string
		savedErr  error
		gotFile   bool
	)
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if tooBig(err) {
			apiError(w, http.StatusRequestEntityTooLarge, tooBigText)
			return
		}
		if err != nil {
			apiError(w, http.StatusBadRequest, "Malformed multipart upload.")
			return
		}
		switch part.FormName() {
		case "print":
			v, err := readField(part)
			if err != nil {
				apiError(w, http.StatusBadRequest, "Malformed print field.")
				return
			}
			printFlag = strings.EqualFold(strings.TrimSpace(v), "true")
		case "path":
			v, err := readField(part)
			if err != nil {
				apiError(w, http.StatusBadRequest, "Malformed path field.")
				return
			}
			// The library is flat: a folder is ignored, but an attempt to
			// climb out of it is refused.
			if hasDotDot(v) {
				apiError(w, http.StatusBadRequest, "Invalid upload path.")
				return
			}
		case "file":
			if gotFile {
				apiError(w, http.StatusBadRequest, "Only one file per upload.")
				return
			}
			gotFile = true
			name := rawFileName(part)
			if err := library.ValidNewName(name); err != nil {
				if errors.Is(err, library.ErrNotGcode) {
					apiError(w, http.StatusUnsupportedMediaType, fmt.Sprintf("%q is not a .gcode file. printherd only accepts .gcode.", name))
				} else {
					apiError(w, http.StatusBadRequest, fmt.Sprintf("Invalid file name %q.", name))
				}
				return
			}
			// Streamed straight to disk, never held in memory.
			// Never overwrites: a taken name is saved as "name (2).gcode".
			if s, _, err := a.lib.Save(name, part); err != nil {
				savedErr = err
			} else {
				saved = s
			}
		}
		part.Close()
		if savedErr != nil {
			break
		}
	}

	switch {
	case savedErr != nil && errors.Is(savedErr, library.ErrOffline):
		log.Printf("api: upload for %s refused: %v", printer, savedErr)
		apiError(w, http.StatusConflict, saveOfflineText(a.lib))
		return
	case errors.Is(savedErr, library.ErrNoSpace):
		log.Printf("api: upload for %s refused: %v", printer, savedErr)
		apiError(w, http.StatusConflict, noSpaceText(a.lib))
		return
	case tooBig(savedErr):
		log.Printf("api: upload for %s refused: %v", printer, savedErr)
		apiError(w, http.StatusRequestEntityTooLarge, tooBigText)
		return
	case savedErr != nil:
		log.Printf("api: upload for %s failed: %v", printer, savedErr)
		apiError(w, http.StatusBadRequest, "Upload failed: "+oneLine(savedErr.Error()))
		return
	case !gotFile:
		apiError(w, http.StatusBadRequest, "No file included in the upload.")
		return
	}

	started := false
	if printFlag && a.start != nil {
		// Upload and print: start now if the printer can. Anything that
		// stops it (busy, an incomplete file) leaves the file ready to
		// start from the dashboard instead.
		if err := a.start(printer, saved); err != nil {
			log.Printf("api: %s uploaded for %s with print=true, ready to start on the dashboard: %v", saved, printer, err)
		} else {
			started = true
			log.Printf("api: %s uploaded for %s with print=true: started", saved, printer)
		}
	}
	if printFlag && !started {
		a.lib.SetReady(printer, saved)
		if a.start == nil {
			log.Printf("api: %s uploaded for %s with print=true: marked ready, not started", saved, printer)
		}
	} else if !printFlag {
		log.Printf("api: %s uploaded for %s", saved, printer)
	}

	w.Header().Set("Location", "/printer/"+url.PathEscape(printer)+"/api/files/local/"+url.PathEscape(saved))
	writeJSON(w, http.StatusCreated, map[string]any{
		"done":            true,
		"effectivePrint":  started,
		"effectiveSelect": printFlag,
		"files": map[string]any{
			"local": map[string]any{
				"name":   saved,
				"path":   saved,
				"origin": "local",
			},
		},
	})
}

// rawFileName returns the filename parameter exactly as sent. Go's
// Part.FileName applies filepath.Base, which would silently turn
// "../../x.gcode" into "x.gcode"; we want to see and refuse such names.
func rawFileName(p *multipart.Part) string {
	_, params, err := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
	if err != nil {
		return ""
	}
	return params["filename"]
}

// readField reads a small form field, refusing anything oversized.
func readField(p *multipart.Part) (string, error) {
	const max = 4096
	b, err := io.ReadAll(io.LimitReader(p, max+1))
	if err != nil {
		return "", err
	}
	if len(b) > max {
		return "", errors.New("field too large")
	}
	return string(b), nil
}

// hasDotDot reports whether a slash- or backslash-separated path has a
// ".." element.
func hasDotDot(p string) bool {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return true
		}
	}
	return false
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func apiError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	io.WriteString(w, msg)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
