// Package history keeps the print history: one JSON line per job that
// ended, in history.jsonl in the settings directory, newest Cap records.
//
// The records are also held in memory, so a missing or unwritable settings
// directory only logs a warning and the history lives until restart, the
// same rule as the config. It records no person names.
package history

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// FileName is the history file's name inside the settings directory.
const FileName = "history.jsonl"

// Cap is how many records are kept.
const Cap = 5000

// Outcomes.
const (
	Finished    = "finished"
	Cancelled   = "cancelled"
	Failed      = "failed"
	Interrupted = "interrupted"
)

// ValidOutcome reports whether o is one of the four outcomes.
func ValidOutcome(o string) bool {
	switch o {
	case Finished, Cancelled, Failed, Interrupted:
		return true
	}
	return false
}

// Record is one ended job.
type Record struct {
	// Pi labels a record that came from a linked Pi; never stored.
	Pi      string    `json:"pi,omitempty"`
	Printer string    `json:"printer"`
	File    string    `json:"file"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended"`
	Outcome string    `json:"outcome"`
	Source  string    `json:"source"`
	Layers  int       `json:"layers,omitempty"`
	// ID is the printer's stable id, so a renamed printer's records are
	// still found. Stored, not sent.
	ID string `json:"id,omitempty"`
}

// Store is the history. It is safe for concurrent use.
type Store struct {
	path string // "" keeps the history in memory only

	mu    sync.Mutex
	recs  []Record // oldest first
	dirty bool     // the file is behind recs: rewrite it on the next write
}

// Open loads dir's history.jsonl. An empty dir, a missing dir or an
// unreadable file gives a working store and a warning in the log. Lines that
// do not parse (a torn last line) are skipped.
func Open(dir string) *Store {
	s := &Store{}
	if dir == "" {
		log.Printf("history: no settings directory: the print history is kept in memory only")
		return s
	}
	s.path = filepath.Join(dir, FileName)
	f, err := os.Open(s.path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("history: read %s: %v (starting empty)", s.path, err)
		}
		if _, serr := os.Stat(dir); serr != nil {
			log.Printf("history: settings directory %s is missing: the print history is kept in memory only", dir)
		}
		return s
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var r Record
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.Outcome != "" {
			s.recs = append(s.recs, r)
		} else {
			// A torn or garbage line: the next write rewrites the file
			// cleanly instead of appending after it.
			s.dirty = true
		}
	}
	if len(s.recs) > Cap {
		s.recs = append([]Record(nil), s.recs[len(s.recs)-Cap:]...)
		s.dirty = true
	}
	return s
}

// Append adds r and writes it to the file. A write that fails is logged and
// retried (as a whole rewrite) with the next record; it never panics.
func (s *Store) Append(r Record) {
	r.Pi = ""
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recs = append(s.recs, r)
	trimmed := false
	if len(s.recs) > Cap {
		s.recs = append([]Record(nil), s.recs[len(s.recs)-Cap:]...)
		trimmed = true
	}
	if s.path == "" {
		return
	}
	var err error
	if trimmed || s.dirty {
		err = s.rewriteLocked()
	} else {
		err = s.appendLocked(r)
	}
	if err != nil {
		s.dirty = true
		log.Printf("history: cannot write %s: %v (kept in memory)", s.path, err)
		return
	}
	s.dirty = false
}

func line(r Record) []byte {
	b, _ := json.Marshal(r)
	return append(b, '\n')
}

func (s *Store) appendLocked(r Record) error {
	f, err := os.OpenFile(s.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(line(r)); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// rewriteLocked writes every record to a temp file and renames it over the
// history file.
func (s *Store) rewriteLocked() error {
	var buf bytes.Buffer
	for _, r := range s.recs {
		buf.Write(line(r))
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), FileName+".tmp*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, err = tmp.Write(buf.Bytes())
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(name, 0o600)
	}
	if err == nil {
		err = os.Rename(name, s.path)
	}
	if err != nil {
		os.Remove(name)
	}
	return err
}

// Filter selects records. Zero values match everything.
type Filter struct {
	// Match, if set, says whether a record belongs to the printer asked
	// for.
	Match   func(Record) bool
	Outcome string
	Limit   int // 0 means all
}

// Query returns the matching records, newest first by Ended.
func (s *Store) Query(f Filter) []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Record{}
	for i := len(s.recs) - 1; i >= 0; i-- {
		r := s.recs[i]
		if f.Outcome != "" && r.Outcome != f.Outcome {
			continue
		}
		if f.Match != nil && !f.Match(r) {
			continue
		}
		out = append(out, r)
	}
	// Appends come in job-end order, but order by Ended anyway (stable, so
	// ties keep newest-appended first).
	sortNewest(out)
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out
}

// Len is the number of records held.
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.recs)
}
