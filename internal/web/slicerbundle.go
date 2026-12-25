package web

// The PrusaSlicer setup download: GET /settings/prusaslicer-bundle.ini, a
// PrusaSlicer config bundle with one physical printer per farm printer, so
// a computer imports every printer (host, API key, printer profile) in one
// step with File > Import > Import Config Bundle.
//
// Format, checked against the PrusaSlicer source (tag version_2.8.1,
// src/libslic3r/PresetBundle.cpp and Preset.cpp):
//
//   - PresetBundle::load_configbundle takes every section whose name starts
//     with "physical_printer:" as a physical printer; the name is what
//     follows that prefix. Every "key = value" line is passed to
//     set_deserialize on a config built from PhysicalPrinter's defaults.
//     A printer whose name already exists is skipped ("already been loaded
//     from another Config Bundle"), so re-importing is harmless.
//   - export_configbundle writes the same section, one line per key of
//     PhysicalPrinter::printer_options(): preset_name, preset_names,
//     printer_technology, host_type, print_host, printhost_apikey,
//     printhost_cafile, printhost_port, printhost_authorization_type,
//     printhost_user, printhost_password, printhost_ssl_ignore_revoke.
//   - Loading reads the printer profile from preset_names (a ConfigOptionStrings,
//     serialised as quoted, semicolon-separated names: "A";"B"). The
//     singular preset_name is only written for older PrusaSlicer versions
//     and is not read back, so both are written here.
//   - host_type = octoprint, print_host = the address (the host, with or
//     without a scheme), printhost_apikey = the key sent as X-Api-Key.
//
// The printer profile is chosen by name from the model and nozzle saved on
// the setup page (setup.go). The names are those of Prusa's vendor profile
// PrusaResearch 2.5.20, where the MK3S profiles were renamed to "MK3S &
// MK3S+"; the 0.4 mm nozzle has no suffix. A printer without a saved choice,
// and every printer on a linked Pi, gets the MK3S/MK3S+ 0.4 mm profile.
//
// Not verified with a real PrusaSlicer yet.
//
// The key is in the file, and opens more than a guest may do (the link
// API), so the route is for the admin only. Linked-Pi printers join the list by extending
// slicerPrinters; the file is built from nothing else.

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/fimarkaj/printherd/internal/config"
)

// slicerOption is one choice the setup page offers.
type slicerOption struct{ Value, Label string }

// The models and nozzles there are profiles for. Nothing else is accepted.
var (
	slicerModels  = []slicerOption{{"mk3", "MK3"}, {"mk3s", "MK3S or MK3S+"}}
	slicerNozzles = []slicerOption{{"0.25", "0.25 mm"}, {"0.4", "0.4 mm"}, {"0.6", "0.6 mm"}, {"0.8", "0.8 mm"}}
)

var defaultProfile = config.SlicerProfile{Model: "mk3s", Nozzle: "0.4"}

func validProfile(p config.SlicerProfile) bool {
	has := func(list []slicerOption, v string) bool {
		return slices.ContainsFunc(list, func(o slicerOption) bool { return o.Value == v })
	}
	return has(slicerModels, p.Model) && has(slicerNozzles, p.Nozzle)
}

// slicerPreset is the name of the PrusaSlicer printer preset for p. It must
// match an installed preset exactly. An unknown or missing choice is the
// default.
func slicerPreset(p config.SlicerProfile) string {
	if !validProfile(p) {
		p = defaultProfile
	}
	name := "Original Prusa i3 MK3S & MK3S+"
	if p.Model == "mk3" {
		name = "Original Prusa i3 MK3"
	}
	if p.Nozzle != "0.4" {
		name += " " + p.Nozzle + " nozzle"
	}
	return name
}

// profile is the saved choice of this Pi's printer id, or the default.
func (s *server) profile(id string) config.SlicerProfile {
	if s.cfg == nil {
		return defaultProfile
	}
	s.mu.Lock()
	key := s.persistKeyLocked(id)
	s.mu.Unlock()
	p := defaultProfile
	s.cfg.View(func(c *config.Config) {
		if saved, ok := c.SlicerProfiles[key]; ok && validProfile(saved) {
			p = saved
		}
	})
	return p
}

// slicerPrinter is one printer in the PrusaSlicer bundle.
type slicerPrinter struct {
	// Name is the printer's name as it appears in /printer/<name>, and in
	// the physical printer's name.
	Name string
	// Profile is the model and nozzle; the zero value is the default.
	Profile config.SlicerProfile
}

// slicerPrinters is the one list the PrusaSlicer bundle is built from: every
// printer PrusaSlicer may upload to through this server, by the name its
// /printer/<name> URL uses, in name order: this Pi's printers and the last
// known printers of every linked Pi.
func (s *server) slicerPrinters() []slicerPrinter {
	var ps []slicerPrinter
	seen := map[string]bool{}
	for _, e := range s.list() {
		n := s.name(e.id)
		seen[strings.ToLower(n)] = true
		ps = append(ps, slicerPrinter{Name: n, Profile: s.profile(e.id)})
	}
	// Printers on linked Pis (link.go) are reached through this Pi too:
	// PrusaSlicer uploads to /printer/<name> here and this Pi forwards them.
	// Their last known cards count even while that Pi is offline, because
	// the bundle is a one-time setup. A name used on both Pis is listed
	// once (it is refused for uploads until one is renamed).
	s.mu.Lock()
	for _, slug := range s.linkOrder {
		if l := s.links[slug]; l != nil {
			for _, c := range l.cards {
				if k := strings.ToLower(c.Name); c.Name != "" && !seen[k] {
					seen[k] = true
					ps = append(ps, slicerPrinter{Name: c.Name})
				}
			}
		}
	}
	s.mu.Unlock()
	sort.Slice(ps, func(i, j int) bool { return ps[i].Name < ps[j].Name })
	return ps
}

// slicerBundle serves the config bundle. Its address is the one the browser
// used to reach this page (r.Host), so it works whatever the Pi's address.
func (s *server) slicerBundle(w http.ResponseWriter, r *http.Request) {
	var key string
	if s.cfg != nil {
		s.cfg.View(func(c *config.Config) { key = c.APIKey })
	}
	if key == "" {
		http.Error(w, "No API key yet. Open Settings first.", http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="printherd-bundle.ini"`)
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, buildSlicerBundle(s.slicerPrinters(), r.Host, key))
}

// buildSlicerBundle renders the bundle for printers reached at host (with
// its port, if not 80) using apiKey.
func buildSlicerBundle(printers []slicerPrinter, host, apiKey string) string {
	var b strings.Builder
	for i, p := range printers {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "[physical_printer:Farm %s]\n", iniSafe(p.Name, true))
		b.WriteString("host_type = octoprint\n")
		fmt.Fprintf(&b, "print_host = http://%s/printer/%s\n", iniSafe(host, false), url.PathEscape(p.Name))
		fmt.Fprintf(&b, "printhost_apikey = %s\n", iniSafe(apiKey, false))
		preset := slicerPreset(p.Profile)
		fmt.Fprintf(&b, "preset_name = %s\n", preset)
		fmt.Fprintf(&b, "preset_names = \"%s\"\n", preset)
		b.WriteString("printer_technology = FFF\n")
	}
	return b.String()
}

// iniSafe makes s one line that cannot break the .ini syntax: control
// characters become spaces and, in a section name, "]" becomes "-".
func iniSafe(s string, section bool) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r < 0x20 || r == 0x7f:
			return ' '
		case section && r == ']':
			return '-'
		}
		return r
	}, s)
}
