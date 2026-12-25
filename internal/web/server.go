package web

// The dashboard: one page with a card per printer, live updates over
// Server-Sent Events, the pause/resume/cancel/clear-error/restart controls, renaming
// of printers, and the shared file library panel.
//
// Routes (everything except /login, /logout, /static/ and /printer/ is
// behind Authenticator.Require):
//
//	GET    /                              the dashboard
//	GET    /events                        SSE: "printer" and "library" events
//	POST   /printers/{id}/pause           Pause
//	POST   /printers/{id}/resume          Resume
//	POST   /printers/{id}/cancel          Cancel (the UI confirms first)
//	POST   /printers/{id}/clear-error     ClearError
//	POST   /printers/{id}/restart         Restart (the UI confirms first)
//	POST   /printers/{id}/speed           form "change": up, down (±10%) or reset
//	POST   /printers/{id}/rename          form field "name"; any printer, any state
//	POST   /printers/{id}/old-names/remove  form field "name": forget one old name
//	POST   /printers/{id}/dismiss         clear the card's alert
//	POST   /printers/{id}/identify        M117 "I am <name>" and 3 beeps (identify.go)
//	POST   /printers/{id}/name-me         the naming wizard calls on a printer
//	POST   /printers/{id}/name-me/stop    ... and stops
//	POST   /name-me/stop                  stops every printer's call
//	GET    /settings/name-printers        the naming wizard page
//	GET    /setup                         the first-run setup page (setup.go)
//	POST   /setup/slicer                  saves model and nozzle, returns the
//	                                      PrusaSlicer bundle
//	POST   /setup/finish                  ends the first-run setup
//	POST   /start/prepare                 form "file" and one or more "printer"
//	                                      ids: returns the bed-clear question
//	                                      and a one-time confirmation token
//	POST   /start                         form "token": starts exactly the
//	                                      printers and the file the token was
//	                                      issued for
//	GET    /library                     the library panel as JSON
//	POST   /library/upload                multipart, one or more "file" parts
//	GET    /library/files/{name...}       a file's bytes, for the 3D preview
//	DELETE /library/files/{name...}       delete a file by its library path
//	GET    /settings/prusaslicer-bundle.ini  PrusaSlicer config bundle (slicerbundle.go)
//	GET    /api/history                   print history JSON (history.go)
//	GET    /printers/{id}/gcode           the running job's staged copy, for
//	                                      the card's 3D view (see gcode.go)
//	/login, /login/guest, /session-expired, /logout, /settings   Authenticator.Routes
//
// Guests (a passwordless session) are allow-listed in roles.go: every
// route not listed there answers them 403.
//	/printer/...                          the PrusaSlicer API (its own key)
//	/static/...                           embedded CSS and JS
//
// {id} is the name the printer actor was started with (the key in
// Deps.Printers). It never changes, so a rename does not move any routes;
// the card shows the display name.
//
// Starting a print always takes two requests: /start/prepare names the
// printers and the file and answers "Is the bed clear on: ...?" with a
// token, and /start with that token starts them. A token works once and
// expires, so no request starts a print unless the question was shown and
// answered (see start.go).
//
// Printers can be added while the server runs (Server.AddPrinter), as USB
// discovery finds them.

import (
	"cmp"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fimarkaj/printherd/internal/config"
	"github.com/fimarkaj/printherd/internal/history"
	"github.com/fimarkaj/printherd/internal/library"
	"github.com/fimarkaj/printherd/internal/printer"
	"github.com/fimarkaj/printherd/internal/web/auth"
	"github.com/fimarkaj/printherd/internal/web/route"
)

//go:embed templates static
var assets embed.FS

// Authenticator guards the dashboard. Require wraps a handler so that only
// a logged-in browser reaches it; Routes serves /login, /logout and
// /settings.
type Authenticator interface {
	Require(http.Handler) http.Handler
	Routes() http.Handler
}

// Deps is everything the dashboard needs.
type Deps struct {
	// Printers maps each printer actor's name to the actor.
	Printers map[string]*printer.Printer
	Library  *library.Library
	Config   *config.Config
	// API is the PrusaSlicer upload API (NewAPI), served under /printer/.
	// Optional.
	API  http.Handler
	Auth Authenticator
	// OnRename, if set, is called after a printer has been renamed on the
	// dashboard: id is its key in Printers, and the config already holds
	// the new name. Optional.
	OnRename func(id, oldName, newName string)
	// Done, if set, ends every live-update stream when closed, so an HTTP
	// server shutdown is not held up by open dashboards. Optional.
	Done <-chan struct{}
	// APIKey returns this Pi's API key (the PrusaSlicer one). With it set,
	// the link API (/link/v1/, link_api.go) is served, and PrusaSlicer
	// uploads for printers on linked Pis are forwarded. Optional.
	APIKey func() string

	// Linked Pi timing; zero means the default (link.go). Tests shorten them.
	linkPoll, linkOffline, linkTimeout time.Duration
}

type entry struct {
	id string
	p  *printer.Printer
}

type server struct {
	lib      *library.Library
	cfg      *config.Config
	onRename func(id, oldName, newName string)
	done     <-chan struct{}
	// refresh is how often a live stream re-checks the library, the ready
	// files and printer names, and sends a keepalive.
	refresh time.Duration
	// usage is Library.Usage; tests replace it to fake a full disk.
	usage func() (used, free, total uint64, err error)

	// beepEvery and leaseFor time the naming wizard's call on a printer
	// (see identify.go); tests shorten them.
	beepEvery time.Duration
	leaseFor  time.Duration

	// now is time.Now; tests replace it to expire start tokens.
	now func() time.Time

	mu      sync.Mutex
	entries []entry // sorted by id
	byID    map[string]*printer.Printer
	names   map[string]string // id -> display name
	// olds are each printer's old names (id -> names, see names.go) and
	// keys its config.json key (id -> key; absent when the config has none,
	// as with simulated printers).
	olds    map[string][]string
	keys    map[string]string
	changed chan struct{} // closed and replaced by notify
	// alerts holds each card's current alert (see alerts.go).
	alerts   map[string]alert
	alertSeq int64
	// tokens are the outstanding bed-clear confirmations (see start.go).
	tokens   map[string]pendingStart
	tokenSeq int64
	// nameMeCalls are the naming wizard's calls, by printer id (see
	// identify.go).
	nmMu        sync.Mutex
	nameMeCalls map[string]*nameMeCall
	// nameMeOff marks printers whose call ended because a job started.
	nameMeOff map[string]bool

	// app is the dashboard's own routes, without login: the link API runs
	// them for a main Pi (link_api.go).
	app    http.Handler
	apiKey func() string
	// Linked Pis (link.go), guarded by mu.
	links     map[string]*linkState // by slug
	linkOrder []string              // slugs in Settings order
	// reserved are the names a main Pi uses (lower case), sent with its
	// last poll at reservedAt: a rename here refuses them.
	reserved   map[string]bool
	reservedAt time.Time

	linkPoll, linkOffline time.Duration
	linkClient            *http.Client // polls and button presses
	uploadClient          *http.Client // forwarded uploads: no overall timeout
	linkKick              chan struct{}
	linkStop              chan struct{}
	// routes is the whole route table, for the test of who may use what.
	routes *route.Mux
	// copies is the staged copy each printer's last job was started
	// from, for the 3D view (see gcode.go).
	copies map[string]jobCopy
	// hist is the print history (history.go).
	hist *history.Store
	// infos caches PrusaSlicer metadata per library file (fileinfo.go).
	infos *library.InfoCache
	// addrs lists the Pi's IPv4 addresses for the setup page; tests replace
	// it.
	addrs func() []string
}

// Server is the whole HTTP handler: dashboard, login, settings, static
// files and the PrusaSlicer API. Printers can be added while it runs.
type Server struct {
	s *server
	h http.Handler
}

// New returns the whole HTTP handler: dashboard, login, settings, static
// files and the PrusaSlicer API.
func New(deps Deps) *Server {
	s, h := newServer(deps)
	return &Server{s: s, h: h}
}

func (srv *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { srv.h.ServeHTTP(w, r) }

// AddPrinter puts a printer on the dashboard; id is the name its actor was
// started with. Adding an id twice does nothing.
func (srv *Server) AddPrinter(id string, p *printer.Printer) { srv.s.addPrinter(id, p) }

func newServer(deps Deps) (*server, http.Handler) {
	s := &server{
		lib:          deps.Library,
		cfg:          deps.Config,
		onRename:     deps.OnRename,
		done:         deps.Done,
		byID:         map[string]*printer.Printer{},
		names:        map[string]string{},
		olds:         map[string][]string{},
		keys:         map[string]string{},
		changed:      make(chan struct{}),
		refresh:      5 * time.Second,
		beepEvery:    defaultBeepEvery,
		leaseFor:     defaultLeaseFor,
		nameMeCalls:  map[string]*nameMeCall{},
		nameMeOff:    map[string]bool{},
		now:          time.Now,
		alerts:       map[string]alert{},
		tokens:       map[string]pendingStart{},
		copies:       map[string]jobCopy{},
		infos:        library.NewInfoCache(512),
		addrs:        hostIPv4s,
		apiKey:       deps.APIKey,
		links:        map[string]*linkState{},
		linkPoll:     cmp.Or(deps.linkPoll, defaultLinkPoll),
		linkOffline:  cmp.Or(deps.linkOffline, defaultLinkOffline),
		linkClient:   newLinkClient(cmp.Or(deps.linkTimeout, defaultLinkTimeout)),
		uploadClient: newLinkClient(0),
		linkKick:     make(chan struct{}, 1),
		linkStop:     make(chan struct{}),
	}
	if s.lib != nil {
		s.usage = s.lib.Usage
	}
	if s.done == nil {
		s.done = make(chan struct{})
	}
	histDir := ""
	if s.cfg != nil {
		histDir = s.cfg.Dir()
	}
	s.hist = history.Open(histDir)
	for id, p := range deps.Printers {
		s.addPrinter(id, p)
	}

	auth := deps.Auth
	if auth == nil {
		auth = openAuth{}
	}
	app := route.NewMux()
	app.HandleFunc("GET /{$}", s.dashboard)
	app.HandleFunc("GET /setup", s.setupPage)
	app.HandleFunc("POST /setup/slicer", s.setupSlicer)
	app.HandleFunc("POST /setup/finish", s.setupFinish)
	app.HandleFunc("GET /events", s.events)
	app.HandleFunc("POST /printers/{id}/pause", s.control)
	app.HandleFunc("POST /printers/{id}/resume", s.control)
	app.HandleFunc("POST /printers/{id}/cancel", s.control)
	app.HandleFunc("POST /printers/{id}/clear-error", s.control)
	app.HandleFunc("POST /printers/{id}/restart", s.control)
	app.HandleFunc("POST /printers/{id}/speed", s.control)
	app.HandleFunc("POST /printers/{id}/rename", s.rename)
	app.HandleFunc("POST /printers/{id}/old-names/remove", s.removeOldName)
	app.HandleFunc("POST /printers/{id}/dismiss", s.dismiss)
	app.HandleFunc("POST /printers/{id}/identify", s.identify)
	app.HandleFunc("POST /printers/{id}/name-me", s.nameMe)
	app.HandleFunc("POST /printers/{id}/name-me/stop", s.nameMeStop)
	app.HandleFunc("POST /name-me/stop", s.nameMeStop)
	app.HandleFunc("POST /start/prepare", s.prepareStart)
	app.HandleFunc("POST /start", s.confirmStart)
	app.HandleFunc("GET /library", s.libraryJSON)
	app.HandleFunc("POST /library/upload", s.upload)
	app.HandleFunc("DELETE /library/files/{name...}", s.deleteFile)
	app.HandleFunc("GET /library/files/{name...}", s.libraryFile)
	app.HandleFunc("GET /printers/{id}/gcode", s.jobGcode)
	app.HandleFunc("GET /api/history", s.historyHandler(false))
	app.HandleFunc("GET /api/files/info", s.fileInfo)
	app.HandleFunc("GET /api/printers", s.printersJSON)
	app.HandleFunc("GET /upload", s.simplePage("upload", "upload.html"))
	app.HandleFunc("GET /library/{$}", s.simplePage("library", "library.html"))
	app.HandleFunc("GET /history", s.simplePage("history", "history.html"))
	s.app = app

	// Every route, with who may use it, is in the table in routes_test.go,
	// which fails when one is missing.
	mux := route.NewMux()
	s.routes = mux
	routes := auth.Routes()
	mux.Mount("/login", routes, routes)
	mux.Mount("/logout", routes, routes)
	mux.Mount("/login/guest", routes, routes)
	mux.Mount("/session-expired", routes, routes)
	mux.Handle("GET /settings/name-printers", auth.Require(roleGate(http.HandlerFunc(s.nameWizard))))
	// The PrusaSlicer bundle contains the API key, which can do more than a
	// guest may: admin only.
	mux.Handle("GET /settings/prusaslicer-bundle.ini", auth.Require(roleGate(http.HandlerFunc(s.slicerBundle))))
	mux.Mount("/settings", auth.Require(routes), routes)
	mux.Mount("/settings/", auth.Require(routes), routes)
	static, _ := fs.Sub(assets, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	// Vendored libraries have their version in the path and never change
	// under it: no need to fetch 700 kB of three.js on every page load.
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		b, _ := fs.ReadFile(static, "logo.svg")
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Write(b)
	})
	mux.Handle("GET /static/video/", videoHandler(static))
	mux.Handle("GET /static/vendor/", http.StripPrefix("/static/", immutable(http.FileServerFS(static))))
	if deps.API != nil || s.apiKey != nil {
		mux.Mount("/printer/", s.forwardPrinterAPI(deps.API), deps.API)
	}
	if s.apiKey != nil {
		link, linkRoutes := s.linkAPI()
		mux.Mount("/link/v1/", link, linkRoutes)
	}
	mux.Mount("/", auth.Require(withNotFound(app, roleGate(s.remoteControls(app)))), app)
	if s.cfg != nil {
		// Register the linked Pis before the handler is returned, so no
		// request can arrive before they are known (forwarded PrusaSlicer
		// uploads and history look them up).
		s.syncLinks()
		go s.runLinks()
	}
	return s, secure(mux)
}

// immutable marks responses as cacheable for a year.
func immutable(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		h.ServeHTTP(w, r)
	})
}

// openAuth lets everyone in. It is used only when Deps.Auth is nil.
type openAuth struct{}

func (openAuth) Require(h http.Handler) http.Handler { return h }
func (openAuth) Routes() http.Handler                { return http.NotFoundHandler() }

// addPrinter registers a printer and starts its alert watcher.
func (s *server) addPrinter(id string, p *printer.Printer) {
	s.mu.Lock()
	if s.byID[id] != nil {
		s.mu.Unlock()
		return
	}
	s.byID[id] = p
	s.names[id] = id
	s.seedNamesLocked(id)
	s.entries = append(s.entries, entry{id: id, p: p})
	sort.Slice(s.entries, func(i, j int) bool { return s.entries[i].id < s.entries[j].id })
	s.mu.Unlock()
	p.SetJobEndHook(func(jr printer.JobRecord) { s.recordJob(id, jr) })
	go s.watch(id, p)
	s.notify()
}

// list returns the printers, sorted by id.
func (s *server) list() []entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]entry(nil), s.entries...)
}

func (s *server) printer(id string) *printer.Printer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byID[id]
}

// notify wakes every live stream to re-send whatever changed.
func (s *server) notify() {
	s.mu.Lock()
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
}

func (s *server) changes() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

func (s *server) name(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.names[id]
}

func (s *server) dashboard(w http.ResponseWriter, r *http.Request) {
	cards := s.allCards()
	data := struct {
		pageInfo
		Cards   []cardView
		Library libraryView
		// Blank is the empty card the page clones for a printer that
		// appears after it loaded.
		Blank cardView
		// SetupBar offers an admin to finish the first-run setup.
		SetupBar bool
		CSRF     string
	}{pageFor(r, "dashboard"), cards, s.libraryView(), blankCard(), s.cfg != nil && s.cfg.Setup(), auth.CSRFFrom(r.Context())}
	renderPage(w, http.StatusOK, "dashboard.html", data)
}

// control runs pause, resume, cancel, clear-error, restart and speed.
func (s *server) control(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	p := s.printer(id)
	if p == nil {
		http.Error(w, "Unknown printer.", http.StatusNotFound)
		return
	}
	action := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	var err error
	switch action {
	case "pause":
		err = p.Pause()
	case "resume":
		err = p.Resume()
	case "cancel":
		err = p.Cancel()
	case "clear-error":
		err = p.ClearError()
	case "restart":
		err = p.Restart()
	case "speed":
		pct, ok := speedChange(r.FormValue("change"), p.Status().Job.Speed)
		if !ok {
			http.Error(w, `Speed change must be "up", "down" or "reset".`, http.StatusBadRequest)
			return
		}
		if err = p.SetSpeed(pct); err == nil {
			// The printer has clamped it and updated its status.
			action = fmt.Sprintf("speed %d%%", p.Status().Job.Speed)
		}
	default:
		http.NotFound(w, r)
		return
	}
	name := s.name(id)
	switch {
	case errors.Is(err, printer.ErrNoJob) && cancelling(p.Status()):
		http.Error(w, name+" is already cancelling. It must finish its current command first, such as a heat-up, and the heaters can stay on until then. To stop it now, use the printer's power switch.", http.StatusConflict)
	case errors.Is(err, printer.ErrNoJob):
		http.Error(w, name+" has no print running.", http.StatusConflict)
	case errors.Is(err, printer.ErrNotIdle):
		http.Error(w, name+" is busy.", http.StatusConflict)
	case errors.Is(err, printer.ErrNeedsAttention):
		http.Error(w, name+" is waiting for someone at the printer. Deal with it there, or cancel.", http.StatusConflict)
	case errors.Is(err, printer.ErrPrinting):
		http.Error(w, name+" is printing. Cancel the print first.", http.StatusConflict)
	case errors.Is(err, printer.ErrSDPrinting):
		http.Error(w, name+" is printing from its SD card. Stop it at the printer first.", http.StatusConflict)
	case errors.Is(err, printer.ErrClosed):
		http.Error(w, name+" is shutting down.", http.StatusServiceUnavailable)
	case err != nil:
		http.Error(w, oneLine(err.Error()), http.StatusInternalServerError)
	default:
		log.Printf("web: %s on %s", action, name)
		if action == "clear-error" || action == "restart" {
			// Clearing the error or restarting acknowledges the alert
			// that came with it.
			s.clearAlert(id)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// speedStep is how much one speed button changes the speed, in percent.
const speedStep = 10

// speedChange turns a speed button ("up", "down" or "reset") into the
// percentage to ask for, from the speed printherd last set. The printer
// clamps it.
func speedChange(change string, cur int) (int, bool) {
	if cur <= 0 {
		cur = 100
	}
	switch change {
	case "up":
		return cur + speedStep, true
	case "down":
		return cur - speedStep, true
	case "reset":
		return 100, true
	}
	return 0, false
}

func (s *server) libraryJSON(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.libraryView())
}

// upload takes one or more files dropped on the library panel and streams
// each straight to the library. It never starts or selects a print.
func (s *server) upload(w http.ResponseWriter, r *http.Request) {
	if s.lib == nil || s.lib.Available() != nil {
		http.Error(w, offlineText(s.lib)+" Upload refused.", http.StatusConflict)
		return
	}
	if r.ContentLength > maxUploadBody {
		http.Error(w, tooBigText, http.StatusRequestEntityTooLarge)
		return
	}
	if err := s.lib.CheckSpace(r.ContentLength); err != nil {
		log.Printf("web: upload refused: %v", err)
		http.Error(w, noSpaceText(s.lib), http.StatusConflict)
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "Expected a multipart/form-data upload.", http.StatusBadRequest)
		return
	}
	var saved []string
	defer func() {
		if len(saved) > 0 {
			s.notify()
		}
	}()
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			if tooBig(err) {
				http.Error(w, tooBigText, http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "Malformed upload.", http.StatusBadRequest)
			return
		}
		if part.FormName() != "file" {
			part.Close()
			continue
		}
		name := rawFileName(part)
		if err := library.ValidNewName(name); err != nil {
			part.Close()
			if errors.Is(err, library.ErrNotGcode) {
				http.Error(w, fmt.Sprintf("%q is not a .gcode file. Slice the model in PrusaSlicer and export normal G-code, not binary (.bgcode).", name), http.StatusUnsupportedMediaType)
			} else {
				http.Error(w, fmt.Sprintf("Invalid file name %q.", name), http.StatusBadRequest)
			}
			return
		}
		// Never overwrites: a taken name is saved as "name (2).gcode".
		got, _, err := s.lib.Save(name, part)
		part.Close()
		switch {
		case errors.Is(err, library.ErrOffline):
			http.Error(w, saveOfflineText(s.lib), http.StatusConflict)
			return
		case errors.Is(err, library.ErrNoSpace):
			log.Printf("web: upload %s refused: %v", name, err)
			http.Error(w, noSpaceText(s.lib), http.StatusConflict)
			return
		case tooBig(err):
			log.Printf("web: upload %s refused: %v", name, err)
			http.Error(w, tooBigText, http.StatusRequestEntityTooLarge)
			return
		case err != nil:
			log.Printf("web: upload %s: %v", name, err)
			http.Error(w, "Upload failed: "+oneLine(err.Error()), http.StatusBadRequest)
			return
		}
		if got != name {
			log.Printf("web: uploaded %s as %s (the name was taken)", name, got)
		} else {
			log.Printf("web: uploaded %s", got)
		}
		saved = append(saved, got)
	}
	if len(saved) == 0 {
		http.Error(w, "No file included in the upload.", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"saved": saved})
}

func (s *server) deleteFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.lib == nil {
		http.Error(w, offlineText(s.lib), http.StatusConflict)
		return
	}
	if err := library.ValidPath(name); err != nil {
		http.Error(w, fmt.Sprintf("Invalid file name %q.", name), http.StatusBadRequest)
		return
	}
	for _, e := range s.list() {
		if j := e.p.Status().Job; j.File == name && (j.State == printer.JobRunning || j.State == printer.JobPaused) {
			http.Error(w, fmt.Sprintf("%s is printing on %s. Cancel that print first.", name, s.name(e.id)), http.StatusConflict)
			return
		}
	}
	err := s.lib.Delete(name)
	switch {
	case errors.Is(err, library.ErrNotFound):
		http.Error(w, fmt.Sprintf("%s is not in the library.", name), http.StatusNotFound)
	case errors.Is(err, library.ErrOffline):
		http.Error(w, offlineText(s.lib), http.StatusConflict)
	case err != nil:
		http.Error(w, "Delete failed: "+oneLine(err.Error()), http.StatusInternalServerError)
	default:
		log.Printf("web: deleted %s", name)
		s.notify()
		w.WriteHeader(http.StatusNoContent)
	}
}
