package web

// G-code for the dashboard's 3D view. The server only serves bytes; the
// browser parses and draws them (static/gcode-view.js and its worker).
//
//	GET /printers/{id}/gcode        the staged copy the printer's current job
//	                                streams from. It works while the library is
//	                                offline. 404 when the printer has no
//	                                running or paused job started from the
//	                                dashboard or PrusaSlicer, or its copy is
//	                                gone.
//	GET /library/files/{name...}    a library file, for the full preview
//
// Both honour Range requests (http.ServeContent), so a browser can fetch a
// big file in parts. The card's "printer" event carries gcodeUrl, the
// first route with the copy's ID as a cache key, and acked, the bytes the
// printer has acknowledged: the 3D view draws the file up to there solid
// and the rest as a ghost outline.

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"path"

	"github.com/fimarkaj/printherd/internal/library"
	"github.com/fimarkaj/printherd/internal/printer"
)

// jobCopy is the staged copy a printer's last job was started from.
type jobCopy struct {
	file   string // the job's library path, as in Job.File
	staged *library.Staged
}

// setJobCopy records that the job just started on id streams from staged.
func (s *server) setJobCopy(id, file string, staged *library.Staged) {
	s.mu.Lock()
	s.copies[id] = jobCopy{file: file, staged: staged}
	s.mu.Unlock()
}

// liveCopy returns the staged copy of the job snap shows, if that job is
// running or paused and was started with a staged copy. A job started any
// other way (or an SD print) has none.
func (s *server) liveCopy(id string, snap printer.Snapshot) (jobCopy, bool) {
	if snap.Job.State != printer.JobRunning && snap.Job.State != printer.JobPaused {
		return jobCopy{}, false
	}
	s.mu.Lock()
	c, ok := s.copies[id]
	s.mu.Unlock()
	if !ok || c.file != snap.Job.File {
		return jobCopy{}, false
	}
	return c, true
}

// gcodeURL is the card's link to its job's G-code, or "".
func (s *server) gcodeURL(id string, snap printer.Snapshot) string {
	c, ok := s.liveCopy(id, snap)
	if !ok {
		return ""
	}
	return "/printers/" + url.PathEscape(id) + "/gcode?c=" + url.QueryEscape(c.staged.ID())
}

// jobGcode serves the staged copy of a printer's running or paused job.
func (s *server) jobGcode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	p := s.printer(id)
	if p == nil {
		http.Error(w, "Unknown printer.", http.StatusNotFound)
		return
	}
	c, ok := s.liveCopy(id, p.Status())
	if !ok {
		http.Error(w, s.name(id)+" has no print running from the dashboard.", http.StatusNotFound)
		return
	}
	f, err := c.staged.Open()
	if errors.Is(err, library.ErrStagedGone) {
		http.Error(w, "The print's copy is gone.", http.StatusNotFound)
		return
	}
	if err != nil {
		log.Printf("web: gcode for %s: %v", s.name(id), err)
		http.Error(w, "Cannot read the print's copy.", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		http.Error(w, "Cannot read the print's copy.", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	// The copy never changes, and its ID is in the URL.
	h.Set("Cache-Control", "private, max-age=86400")
	h.Set("ETag", `"`+c.staged.ID()+`"`)
	http.ServeContent(w, r, path.Base(c.file), fi.ModTime(), f)
}

// libraryFile serves a library file for the 3D preview.
func (s *server) libraryFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.lib == nil {
		http.Error(w, offlineText(s.lib), http.StatusConflict)
		return
	}
	if err := library.ValidPath(name); err != nil {
		http.Error(w, "Invalid file name.", http.StatusBadRequest)
		return
	}
	f, fi, err := s.lib.Open(name)
	switch {
	case errors.Is(err, library.ErrNotFound):
		http.Error(w, name+" is not in the library.", http.StatusNotFound)
		return
	case errors.Is(err, library.ErrOffline):
		http.Error(w, offlineText(s.lib), http.StatusConflict)
		return
	case err != nil:
		http.Error(w, "Cannot read "+name+": "+oneLine(err.Error()), http.StatusInternalServerError)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	// The file can be replaced in the library folder: revalidate by modified time.
	h.Set("Cache-Control", "private, no-cache")
	http.ServeContent(w, r, path.Base(name), fi.ModTime(), f)
}
