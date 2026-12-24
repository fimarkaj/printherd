// Package route is http.ServeMux with a memory: it records every pattern
// registered on it, so a test can compare the routes the program really
// serves with the table of who may use them.
package route

import (
	"net/http"
	"slices"
)

// Mux is an http.ServeMux that records its patterns. Register every route
// before serving, as with http.ServeMux.
type Mux struct {
	mux      *http.ServeMux
	patterns []string
}

// NewMux returns an empty Mux.
func NewMux() *Mux { return &Mux{mux: http.NewServeMux()} }

func (m *Mux) add(pattern string) {
	if !slices.Contains(m.patterns, pattern) {
		m.patterns = append(m.patterns, pattern)
	}
}

// Handle registers h for pattern.
func (m *Mux) Handle(pattern string, h http.Handler) {
	m.mux.Handle(pattern, h)
	m.add(pattern)
}

// HandleFunc registers h for pattern.
func (m *Mux) HandleFunc(pattern string, h http.HandlerFunc) { m.Handle(pattern, h) }

// Mount registers h for pattern, where h ends up in routes, usually another
// Mux behind a guard. The patterns of routes are recorded instead of
// pattern. If routes is not a Mux, pattern itself is recorded.
func (m *Mux) Mount(pattern string, h, routes http.Handler) {
	m.mux.Handle(pattern, h)
	sub, ok := routes.(*Mux)
	if !ok {
		m.add(pattern)
		return
	}
	for _, p := range sub.patterns {
		m.add(p)
	}
}

// Patterns returns every recorded pattern.
func (m *Mux) Patterns() []string { return slices.Clone(m.patterns) }

// Handler is http.ServeMux.Handler.
func (m *Mux) Handler(r *http.Request) (http.Handler, string) { return m.mux.Handler(r) }

func (m *Mux) ServeHTTP(w http.ResponseWriter, r *http.Request) { m.mux.ServeHTTP(w, r) }
