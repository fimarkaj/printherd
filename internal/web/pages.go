package web

// The pages around the dashboard, all in the shared layout (internal/web/ui):
//
//	GET /upload     drop a file, see it in 3D, send it to a free printer
//	GET /library/   the library as a table, each file opens the same preview
//	GET /history    every print on every printer (GET /api/history)
//	GET /api/printers  the printer cards as JSON, what the "send to a
//	                   printer" dialog lists (the dashboard gets them over
//	                   /events)
//	GET /static/video/{name}  the login video, with Range requests
//	anything else   the 404 page
//
// The pages carry no data of their own: the script of each fetches the
// JSON endpoints that exist already (/library, /api/files/info,
// /api/history, /api/printers).

import (
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/fimarkaj/printherd/internal/web/auth"
	"github.com/fimarkaj/printherd/internal/web/route"
	"github.com/fimarkaj/printherd/internal/web/ui"
)

var pageTmpl = template.Must(template.Must(template.New("layout").Parse(ui.Layout)).ParseFS(assets, "templates/*.html"))

// pageInfo is what every page template gets: the nav entry to mark and the
// session's role.
type pageInfo struct {
	Page    string
	Role    auth.Role
	IsAdmin bool
}

func pageFor(r *http.Request, page string) pageInfo {
	role := auth.RoleFrom(r.Context())
	if role == "" {
		role = auth.RoleAdmin // no session (tests, the link API): not restricted
	}
	return pageInfo{Page: page, Role: role, IsAdmin: role == auth.RoleAdmin}
}

func renderPage(w http.ResponseWriter, status int, name string, data any) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := pageTmpl.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("web: render %s: %v", name, err)
	}
}

// simplePage serves a page whose script fetches everything it shows.
func (s *server) simplePage(page, tmpl string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		renderPage(w, http.StatusOK, tmpl, struct {
			pageInfo
			Library libraryView
		}{pageFor(r, page), s.libraryView()})
	}
}

// notFound is the 404 page. A request that is not a page gets plain text.
func notFound(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(w, r)
		return
	}
	renderPage(w, http.StatusNotFound, "404.html", pageFor(r, ""))
}

// withNotFound answers a path no route knows with the 404 page. A known
// path with the wrong method keeps the mux's own 405.
func withNotFound(app *route.Mux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h, pattern := app.Handler(r); pattern == "" {
			probe := &statusProbe{header: http.Header{}}
			h.ServeHTTP(probe, r)
			if probe.status == http.StatusNotFound {
				notFound(w, r)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// statusProbe records a response's status and drops the rest.
type statusProbe struct {
	header http.Header
	status int
}

func (p *statusProbe) Header() http.Header         { return p.header }
func (p *statusProbe) Write(b []byte) (int, error) { return len(b), nil }
func (p *statusProbe) WriteHeader(code int)        { p.status = code }

// allCards is every printer's card, this Pi's and the linked Pis', by name.
func (s *server) allCards() []cardView {
	entries := s.list()
	cards := make([]cardView, 0, len(entries))
	for _, e := range entries {
		cards = append(cards, s.card(e.id, e.p.Status()))
	}
	cards = append(cards, s.remoteCards()...)
	sort.SliceStable(cards, func(i, j int) bool { return naturalLess(cards[i].Name, cards[j].Name) })
	return cards
}

// naturalLess orders names with numbers as people read them: 2 before 10.
func naturalLess(a, b string) bool {
	for a != "" && b != "" {
		da, db := numRun(a), numRun(b)
		if da > 0 && db > 0 {
			na, nb := strings.TrimLeft(a[:da], "0"), strings.TrimLeft(b[:db], "0")
			if len(na) != len(nb) {
				return len(na) < len(nb)
			}
			if na != nb {
				return na < nb
			}
			a, b = a[da:], b[db:]
			continue
		}
		if a[0] != b[0] {
			return a[0] < b[0]
		}
		a, b = a[1:], b[1:]
	}
	return len(a) < len(b)
}

// numRun is the length of the run of 0-9 at the start of s.
func numRun(s string) int {
	n := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return n
}

func (s *server) printersJSON(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.allCards())
}

// videoHandler serves the embedded login video with http.ServeContent, so
// browsers can seek and fetch it in ranges.
func videoHandler(static fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := path.Base(r.URL.Path)
		if name != "login-printer.webm" && name != "login-poster.webp" {
			http.NotFound(w, r)
			return
		}
		f, err := static.Open("video/" + name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		rs, ok := f.(interface {
			Read([]byte) (int, error)
			Seek(int64, int) (int64, error)
		})
		if !ok {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(name, ".webm") {
			w.Header().Set("Content-Type", "video/webm")
		} else {
			w.Header().Set("Content-Type", "image/webp")
		}
		w.Header().Set("Cache-Control", "public, max-age=86400")
		http.ServeContent(w, r, name, time.Time{}, rs)
	})
}
