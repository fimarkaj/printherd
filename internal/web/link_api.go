package web

// The link API: what a main Pi uses to show and control this Pi's printers
// (see link.go for the other side). It is cookie-free like the PrusaSlicer
// API, and guarded by the same X-Api-Key, so a main Pi never logs in as a
// browser. Every route runs the dashboard's own handler, so the rules and
// error texts are the same as on this Pi's dashboard:
//
//	GET  /link/v1/printers                  this Pi's own cards as JSON;
//	                                        "reserve" query values are the
//	                                        main Pi's printer names, which a
//	                                        rename here then refuses
//	POST /link/v1/printers/{id}/{action}    a card button (linkActions)
//	POST /link/v1/start/prepare             the bed-clear question + token;
//	                                        optional "size" and "sha256" of
//	                                        the main Pi's file must match
//	                                        this Pi's copy, whose own are in
//	                                        the answer
//	POST /link/v1/start                     the token: starts what it was
//	                                        issued for, nothing else
//
// Only this Pi's own printers are served: cards of Pis linked to this one
// are never passed on, so links cannot loop.

import (
	"crypto/subtle"
	"net/http"
	"strings"
	"time"

	"github.com/fimarkaj/printherd/internal/web/route"
)

// checkKey compares an API key in constant time; an empty key never
// matches.
func checkKey(want, got string) bool {
	return want != "" && got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// linkAPI returns the handler for /link/v1/, and its routes.
func (s *server) linkAPI() (http.Handler, *route.Mux) {
	mux := route.NewMux()
	mux.HandleFunc("GET /link/v1/printers", s.linkPrinters)
	mux.HandleFunc("POST /link/v1/printers/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
		id, action := r.PathValue("id"), r.PathValue("action")
		if !linkActions[action] || strings.Contains(id, ":") {
			http.NotFound(w, r)
			return
		}
		s.serveApp(w, r, "/printers/"+id+"/"+action)
	})
	mux.HandleFunc("POST /link/v1/start/prepare", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Malformed start request.", http.StatusBadRequest)
			return
		}
		for _, id := range r.PostForm["printer"] {
			if strings.Contains(id, ":") {
				http.Error(w, "Unknown printer.", http.StatusNotFound)
				return
			}
		}
		s.serveApp(w, r, "/start/prepare")
	})
	mux.HandleFunc("GET /link/v1/history", s.historyHandler(true))
	mux.HandleFunc("POST /link/v1/start", func(w http.ResponseWriter, r *http.Request) {
		s.serveApp(w, r, "/start")
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkKey(s.apiKey(), r.Header.Get("X-Api-Key")) {
			http.Error(w, "Invalid or missing API key.", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	}), mux
}

// serveApp runs the dashboard route at path for a link request.
func (s *server) serveApp(w http.ResponseWriter, r *http.Request, path string) {
	r2 := r.Clone(r.Context())
	r2.URL.Path, r2.URL.RawPath = path, ""
	s.app.ServeHTTP(w, r2)
}

func (s *server) linkPrinters(w http.ResponseWriter, r *http.Request) {
	if reserve, ok := r.URL.Query()["reserve"]; ok {
		s.setReserved(reserve)
	}
	entries := s.list()
	v := linkPrintersReply{Printers: make([]cardView, 0, len(entries))}
	for _, e := range entries {
		v.Printers = append(v.Printers, s.card(e.id, e.p.Status()))
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, v)
}

// setReserved keeps the names a main Pi uses: a rename here refuses them.
func (s *server) setReserved(names []string) {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" {
			m[strings.ToLower(n)] = true
		}
	}
	s.mu.Lock()
	s.reserved, s.reservedAt = m, time.Now()
	s.mu.Unlock()
}
