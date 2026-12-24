package web

// GET /api/files/info?name=<library path>: PrusaSlicer's metadata for one
// library file (print time, filament, settings), read from the head and
// tail of the file only.

import (
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/fimarkaj/printherd/internal/library"
)

// fileInfoView is the response: the file's identity plus its metadata.
type fileInfoView struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
	library.Info
}

func (s *server) fileInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	fail := func(code int, msg string) { writeJSON(w, code, map[string]string{"error": msg}) }
	name := r.URL.Query().Get("name")
	if s.lib == nil {
		fail(http.StatusServiceUnavailable, libraryOffline)
		return
	}
	if err := library.ValidPath(name); err != nil {
		fail(http.StatusBadRequest, "invalid file name")
		return
	}
	f, fi, err := s.lib.Open(name)
	switch {
	case errors.Is(err, library.ErrNotFound):
		fail(http.StatusNotFound, "file not found")
		return
	case errors.Is(err, library.ErrOffline):
		fail(http.StatusServiceUnavailable, libraryOffline)
		return
	case err != nil:
		log.Printf("web: file info %s: %v", name, err)
		fail(http.StatusInternalServerError, "cannot read file")
		return
	}
	defer f.Close()
	info := s.infos.Get(name, fi.Size(), fi.ModTime(), f)
	writeJSON(w, http.StatusOK, fileInfoView{
		Name: name, Size: fi.Size(), Modified: fi.ModTime().UTC().Format(time.RFC3339), Info: info,
	})
}
