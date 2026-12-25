package web

// Printer names: renaming at any time, old names, and the one resolver
// that turns a name from a PrusaSlicer URL into a printer.
//
// A printer has one current name and any number of old names, the names it
// had before a rename. Old names keep working wherever a name is looked up
// (the PrusaSlicer API, "upload and print"), so renaming a printer that
// slicer profiles already point at breaks nothing, until someone removes
// the old name. Names are unique across every current and old name,
// ignoring case. The names are kept in config.json (Printers and OldNames,
// both keyed by the printer's USB key); the server also holds them by
// printer id, the name the actor was started with.

import (
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"

	"github.com/fimarkaj/printherd/internal/config"
)

// validName is what a printer may be renamed to: 1-24 letters, digits, - or
// _. Plain numbers such as "7" are the intended names.
var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,23}$`)

// nameProblem says why name is not a usable new name, or is "".
func nameProblem(name string) string {
	if !validName.MatchString(name) || strings.HasPrefix(strings.ToLower(name), "unnamed-") {
		return "Use 1-24 letters, digits, - or _, such as 7 or P03."
	}
	return ""
}

// seedNamesLocked loads printer id's config key and old names when it is
// added. Its name is id, the name it was started with. s.mu is held.
func (s *server) seedNamesLocked(id string) {
	if s.cfg == nil {
		return
	}
	s.cfg.View(func(c *config.Config) {
		key := ""
		for k, n := range c.Printers {
			if n == id {
				key = k
				break
			}
		}
		s.keys[id] = key
		var olds []string
		for _, o := range c.OldNames[s.persistKeyLocked(id)] {
			if !strings.EqualFold(o, id) && !hasName(olds, o) {
				olds = append(olds, o)
			}
		}
		if len(olds) > 0 {
			s.olds[id] = olds
		}
	})
}

// persistKeyLocked is the key printer id's names are saved under in
// config.json: its USB key, or its id when the config has none (simulated
// printers and -port). s.mu is held.
func (s *server) persistKeyLocked(id string) string {
	if k := s.keys[id]; k != "" {
		return k
	}
	return id
}

func hasName(list []string, name string) bool {
	for _, n := range list {
		if strings.EqualFold(n, name) {
			return true
		}
	}
	return false
}

// resolve is the one place that turns a name into a printer: id is the
// printer's id, current its current name. name may be the current name or
// any old name of that printer (matched exactly, as the PrusaSlicer URL
// is). ok is false for an unknown name.
func (s *server) resolve(name string) (id, current string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resolveLocked(name)
}

func (s *server) resolveLocked(name string) (id, current string, ok bool) {
	for id, n := range s.names {
		if n == name {
			return id, n, true
		}
	}
	for id, olds := range s.olds {
		for _, o := range olds {
			if o == name {
				return id, s.names[id], true
			}
		}
	}
	return "", "", false
}

// HasPrinter reports whether name is a printer's current name or one of its
// old names. The PrusaSlicer API uses it to check /printer/{name}.
func (srv *Server) HasPrinter(name string) bool {
	_, _, ok := srv.s.resolve(name)
	return ok
}

// Resolve returns the current name of the printer that name, current or
// old, belongs to.
func (srv *Server) Resolve(name string) (current string, ok bool) {
	_, current, ok = srv.s.resolve(name)
	return current, ok
}

// OldNames returns a printer's old names; id is its id.
func (srv *Server) OldNames(id string) []string {
	s := srv.s
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.olds[id]...)
}

// clashLocked says why newName cannot go to printer id (taking it from
// another printer's current or old name), or is "". It looks at the
// printers on the dashboard and at config.json, which also knows printers
// that are unplugged. s.mu is held.
func (s *server) clashLocked(id, newName string) string {
	for other, n := range s.names {
		if other != id && strings.EqualFold(n, newName) {
			return newName + " is already used by another printer."
		}
	}
	for other, olds := range s.olds {
		if other == id {
			continue
		}
		for _, o := range olds {
			if strings.EqualFold(o, newName) {
				return fmt.Sprintf("%s is still an old name of %s; remove it in Settings first.", o, s.names[other])
			}
		}
	}
	if s.cfg == nil {
		return ""
	}
	own := s.persistKeyLocked(id)
	msg := ""
	s.cfg.View(func(c *config.Config) {
		for key, n := range c.Printers {
			if key != own && strings.EqualFold(n, newName) {
				msg = newName + " is already used by another printer."
				return
			}
		}
		for key, olds := range c.OldNames {
			if key == own {
				continue
			}
			for _, o := range olds {
				if strings.EqualFold(o, newName) {
					msg = fmt.Sprintf("%s is still an old name of %s; remove it in Settings first.", o, c.Printers[key])
					return
				}
			}
		}
	})
	return msg
}

// saveNames writes printer id's name and old names to config.json under
// key (see persistKeyLocked). A printer with no entry in Printers only has
// its old names saved.
func (s *server) saveNames(key, name string, olds []string) error {
	if s.cfg == nil {
		return nil
	}
	return s.cfg.Update(func(c *config.Config) {
		if _, ok := c.Printers[key]; ok {
			c.Printers[key] = name
		}
		if len(olds) == 0 {
			delete(c.OldNames, key)
			return
		}
		if c.OldNames == nil {
			c.OldNames = map[string][]string{}
		}
		c.OldNames[key] = append([]string(nil), olds...)
	})
}

// rename gives a printer a new name at any time, in any state, mid-print
// included. Its old name stays as an old name.
func (s *server) rename(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.printer(id) == nil {
		http.Error(w, "Unknown printer.", http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	newName := strings.TrimSpace(r.FormValue("name"))
	if msg := nameProblem(newName); msg != "" {
		http.Error(w, msg, http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	old := s.names[id]
	if newName == old {
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if msg := s.clashLocked(id, newName); msg != "" {
		s.mu.Unlock()
		http.Error(w, msg, http.StatusConflict)
		return
	}
	// Names are unique across linked Pis too: a printer there, or a name
	// the main Pi reserved on this one (link.go).
	if where := s.usedElsewhereLocked(newName, ""); where != "" {
		s.mu.Unlock()
		http.Error(w, newName+" is already used by a printer on "+where+".", http.StatusConflict)
		return
	}
	// Going back to one of its own old names drops it from the old names;
	// the name it leaves becomes an old name, unless the two differ only
	// by case.
	var olds []string
	for _, o := range s.olds[id] {
		if !strings.EqualFold(o, newName) {
			olds = append(olds, o)
		}
	}
	if !strings.EqualFold(old, newName) && !hasName(olds, old) {
		olds = append(olds, old)
	}
	key := s.persistKeyLocked(id)
	s.names[id] = newName
	if len(olds) > 0 {
		s.olds[id] = olds
	} else {
		delete(s.olds, id)
	}
	// The pre-selected file moves under the same lock as the name, so no
	// card shows the new name without it.
	if s.lib != nil {
		if f, ok := s.lib.Ready(old); ok {
			s.lib.ClearReady(old)
			s.lib.SetReady(newName, f)
		}
	}
	s.mu.Unlock()

	saveErr := s.saveNames(key, newName, olds)
	if saveErr != nil {
		log.Printf("web: rename %s to %s: kept in memory only: %v", old, newName, saveErr)
	} else {
		log.Printf("web: renamed %s to %s", old, newName)
	}
	s.stopNameMe(id)
	if s.onRename != nil {
		s.onRename(id, old, newName)
	}
	s.notify()
	w.WriteHeader(http.StatusNoContent)
}

// removeOldName forgets one old name of a printer. The name then stops
// working in PrusaSlicer URLs and can be taken by any printer.
func (s *server) removeOldName(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.printer(id) == nil {
		http.Error(w, "Unknown printer.", http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	name := strings.TrimSpace(r.FormValue("name"))

	s.mu.Lock()
	var olds []string
	found := false
	for _, o := range s.olds[id] {
		if strings.EqualFold(o, name) {
			found = true
		} else {
			olds = append(olds, o)
		}
	}
	cur := s.names[id]
	if !found {
		s.mu.Unlock()
		http.Error(w, fmt.Sprintf("%s is not an old name of %s.", name, cur), http.StatusNotFound)
		return
	}
	if len(olds) > 0 {
		s.olds[id] = olds
	} else {
		delete(s.olds, id)
	}
	key := s.persistKeyLocked(id)
	s.mu.Unlock()

	if err := s.saveNames(key, cur, olds); err != nil {
		log.Printf("web: remove old name %s of %s: kept in memory only: %v", name, cur, err)
	} else {
		log.Printf("web: removed old name %s of %s", name, cur)
	}
	s.notify()
	w.WriteHeader(http.StatusNoContent)
}
