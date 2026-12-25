package web

// The first-run setup page:
//
//	GET  /setup         the four steps to a first print
//	POST /setup/slicer  save each printer's model and nozzle, and answer
//	                    with the PrusaSlicer setup file
//	POST /setup/finish  stop offering the setup (finish or dismiss)
//
// All three are for the admin only. Which steps are done is read from what
// is true now (the printers, their names, the saved choices, the history),
// never from a stored step number. The page only reads the printers: it
// starts, pauses, cancels and resets nothing.
//
// static/setup.js fetches this page again every few seconds and replaces the
// parts marked data-live. Without it the page is complete, and a reload
// updates it.

import (
	"crypto/hmac"
	"fmt"
	"log"
	"net"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/fimarkaj/printherd/internal/config"
	"github.com/fimarkaj/printherd/internal/history"
	"github.com/fimarkaj/printherd/internal/printer"
	"github.com/fimarkaj/printherd/internal/web/auth"
)

// The steps, in order: the values of ?step= and the ids on the page.
var setupSteps = []string{"find", "name", "slicer", "print"}

// setupStep is the header of one step.
type setupStep struct {
	Key    string
	Num    int
	Title  string
	Status string // the one line a closed step shows
	Done   bool
	Open   bool
}

// setupPrinter is one of this Pi's printers on the setup page.
type setupPrinter struct {
	ID, Name string
	// Text is its state in plain words; OK: it answers.
	Text    string
	OK      bool
	Profile config.SlicerProfile
}

type setupData struct {
	pageInfo
	CSRF                      string
	Find, Name, Slicer, Print setupStep
	Printers                  []setupPrinter
	// Trouble: a printer does not answer, so the cable advice is shown.
	Trouble bool
	// Unnamed is how many printers still have an automatic name.
	Unnamed int
	// AllSame: every printer has the same choice, All.
	AllSame         bool
	All             config.SlicerProfile
	Models, Nozzles []slicerOption
	// Signature changes when the list of printers or a name does.
	Signature string
	// Linked: there are linked Pis, whose printers get the default.
	Linked    bool
	HasBundle bool
	// Host is the address the setup file will use. DotLocal and Loopback
	// say that other computers may not be able to use it.
	Host               string
	DotLocal, Loopback bool
	Addresses          []setupAddress
}

type setupAddress struct{ URL, Text string }

// printerText says in plain words how a printer is doing, and whether it
// answers.
func printerText(snap printer.Snapshot) (text string, ok bool) {
	if identifiable[snap.State] {
		switch snap.State {
		case printer.StateIdle:
			return "Connected and free", true
		default:
			return stateLabels[snap.State], true
		}
	}
	switch {
	// Also while the next try is connecting, so the line does not flicker.
	case snap.Cause == printer.CauseNoAnswer:
		return "No answer. Is the printer switched on?", false
	case snap.Cause == printer.CausePort:
		return snap.LastError, false
	case snap.State == printer.StateConnecting:
		return "Connecting. This takes a moment.", false
	case snap.State == printer.StateConnectionLost:
		return "Lost its USB connection. Open the dashboard to see what to do.", false
	case snap.State == printer.StateError:
		return "Error. Open the dashboard to see what to do.", false
	}
	return "Not connected. Check that it is switched on and the cable is in.", false
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func (s *server) setupData(r *http.Request) setupData {
	d := setupData{
		pageInfo: pageFor(r, "setup"),
		CSRF:     auth.CSRFFrom(r.Context()),
		Models:   slicerModels,
		Nozzles:  slicerNozzles,
		All:      defaultProfile,
		AllSame:  true,
		Host:     r.Host,
	}
	saved := map[string]bool{}
	if s.cfg != nil {
		s.cfg.View(func(c *config.Config) {
			for key, p := range c.SlicerProfiles {
				saved[key] = validProfile(p)
			}
		})
	}
	allSaved, silent := true, 0
	for _, e := range s.list() {
		s.mu.Lock()
		name, key := s.names[e.id], s.persistKeyLocked(e.id)
		s.mu.Unlock()
		p := setupPrinter{ID: e.id, Name: name, Profile: s.profile(e.id)}
		p.Text, p.OK = printerText(e.p.Status())
		if !p.OK {
			silent++
		}
		if config.AutoName(name) {
			d.Unnamed++
		}
		allSaved = allSaved && saved[key]
		d.Printers = append(d.Printers, p)
	}
	sort.SliceStable(d.Printers, func(i, j int) bool { return naturalLess(d.Printers[i].Name, d.Printers[j].Name) })
	for i, p := range d.Printers {
		d.Signature += p.ID + "=" + p.Name + ";"
		if i == 0 {
			d.All = p.Profile
		}
		d.AllSame = d.AllSame && p.Profile == d.All
	}
	if !d.AllSame {
		d.All = defaultProfile
	}
	n := len(d.Printers)
	d.Trouble = silent > 0

	s.mu.Lock()
	d.Linked = len(s.linkOrder) > 0
	s.mu.Unlock()
	d.HasBundle = len(s.slicerPrinters()) > 0

	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		host, port = strings.Trim(r.Host, "[]"), ""
	}
	ip := net.ParseIP(host)
	d.DotLocal = strings.HasSuffix(strings.ToLower(strings.TrimSuffix(host, ".")), ".local")
	d.Loopback = strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		port = ""
	}
	for _, a := range s.addrs() {
		if a == host {
			continue
		}
		text := a
		if port != "" && port != "80" {
			text = net.JoinHostPort(a, port)
		}
		d.Addresses = append(d.Addresses, setupAddress{URL: "http://" + text + "/setup?step=slicer#slicer", Text: "http://" + text})
	}

	d.Find = setupStep{Key: "find", Num: 1, Title: "Find your printers", Done: n > 0 && silent == 0}
	switch {
	case n == 0:
		d.Find.Status = "No printer found yet"
	case silent > 0:
		d.Find.Status = fmt.Sprintf("%s found, %d not answering", count(n, "printer", "printers"), silent)
	default:
		d.Find.Status = count(n, "printer", "printers") + " found"
	}
	d.Name = setupStep{Key: "name", Num: 2, Title: "Name them", Done: n > 0 && d.Unnamed == 0}
	switch {
	case n == 0:
		d.Name.Status = "Waiting for a printer"
	case d.Unnamed > 0:
		d.Name.Status = count(d.Unnamed, "printer still has", "printers still have") + " an automatic name"
	case n == 1:
		d.Name.Status = "The printer has a name"
	default:
		d.Name.Status = fmt.Sprintf("All %d printers have a name", n)
	}
	d.Slicer = setupStep{Key: "slicer", Num: 3, Title: "Connect PrusaSlicer", Done: n > 0 && allSaved, Status: "Model and nozzle not chosen yet"}
	if d.Slicer.Done {
		d.Slicer.Status = "Model and nozzle saved"
	}
	d.Print = setupStep{Key: "print", Num: 4, Title: "First print", Status: "No print has finished yet"}
	if len(s.hist.Query(history.Filter{Outcome: string(printer.JobFinished), Limit: 1})) > 0 {
		d.Print.Done, d.Print.Status = true, "A print has finished"
	}

	// One step is open: the one asked for, else the first that is not done.
	steps := []*setupStep{&d.Find, &d.Name, &d.Slicer, &d.Print}
	open := slices.Index(setupSteps, r.URL.Query().Get("step"))
	if open < 0 {
		open = slices.IndexFunc(steps, func(st *setupStep) bool { return !st.Done })
	}
	if open < 0 {
		open = len(steps) - 1
	}
	steps[open].Open = true
	return d
}

func (s *server) setupPage(w http.ResponseWriter, r *http.Request) {
	renderPage(w, http.StatusOK, "setup.html", s.setupData(r))
}

// formTokenOK checks the form token of a setup POST. A request without a
// session (no login in front, as in tests) has none to check.
func formTokenOK(r *http.Request) bool {
	if auth.RoleFrom(r.Context()) == "" {
		return true
	}
	want := auth.CSRFFrom(r.Context())
	return want != "" && hmac.Equal([]byte(r.PostFormValue("csrf")), []byte(want))
}

const badToken = "invalid form token, reload the page"

// setupSlicer saves the model and nozzle of this Pi's printers and answers
// with the setup file. Form: "all"=1 with "model" and "nozzle" for every
// printer, or else "model:<id>" and "nozzle:<id>" for each.
func (s *server) setupSlicer(w http.ResponseWriter, r *http.Request) {
	if !formTokenOK(r) {
		http.Error(w, badToken, http.StatusForbidden)
		return
	}
	all := r.PostFormValue("all") == "1"
	common := config.SlicerProfile{Model: r.PostFormValue("model"), Nozzle: r.PostFormValue("nozzle")}
	const refused = "Choose a model and a nozzle from the lists."
	if all && !validProfile(common) {
		http.Error(w, refused, http.StatusBadRequest)
		return
	}
	choices := map[string]config.SlicerProfile{}
	for _, e := range s.list() {
		p := common
		if !all {
			p = config.SlicerProfile{Model: r.PostFormValue("model:" + e.id), Nozzle: r.PostFormValue("nozzle:" + e.id)}
			if p == (config.SlicerProfile{}) {
				continue // appeared after the page was loaded
			}
			if !validProfile(p) {
				http.Error(w, refused, http.StatusBadRequest)
				return
			}
		}
		s.mu.Lock()
		choices[s.persistKeyLocked(e.id)] = p
		s.mu.Unlock()
	}
	if s.cfg != nil && len(choices) > 0 {
		err := s.cfg.Update(func(c *config.Config) {
			if c.SlicerProfiles == nil {
				c.SlicerProfiles = map[string]config.SlicerProfile{}
			}
			for k, p := range choices {
				c.SlicerProfiles[k] = p
			}
		})
		if err != nil {
			log.Printf("web: PrusaSlicer choices: kept in memory only: %v", err)
		}
	}
	s.slicerBundle(w, r)
}

// setupFinish is both "Finish" and dismissing the reminder.
func (s *server) setupFinish(w http.ResponseWriter, r *http.Request) {
	if !formTokenOK(r) {
		http.Error(w, badToken, http.StatusForbidden)
		return
	}
	if s.cfg != nil {
		if err := s.cfg.Update((*config.Config).EndSetup); err != nil {
			log.Printf("web: end of setup: kept in memory only: %v", err)
		}
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// hostIPv4s are the IPv4 addresses other computers may reach this one at:
// those of the interfaces that are up, without loopback and link-local.
func hostIPv4s() []string {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsGlobalUnicast() {
				out = append(out, n.IP.String())
			}
		}
	}
	return out
}
