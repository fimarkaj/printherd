package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fimarkaj/printherd/internal/library"
	"github.com/fimarkaj/printherd/internal/printer"
)

// busyRetry is how often the busy file is compared with what it should hold,
// and written again if it differs, has gone or could not be written.
const busyRetry = 5 * time.Second

// busyFile keeps <staging-dir>/busy up to date: one line, "name<TAB>state",
// for each printer on this Pi whose restart would end a print. An empty file
// means that no printer is busy. The installer refuses to restart the service
// while it has lines.
//
// The file is rewritten only when the list changes or the file differs from it.
// Nothing here can block a printer: a subscription holds only the latest
// snapshot and drops the rest.
type busyFile struct {
	path string

	mu sync.Mutex
	// names are the current names of renamed printers, by id.
	names map[string]string
	// states holds the busy printers only, by id.
	states map[string]printer.State
	// written is the content on disk; ok is false when it is not known.
	written string
	ok      bool
	warned  bool
	stopped bool
}

// newBusyFile writes an empty busy file in dir.
func newBusyFile(dir string) *busyFile {
	b := &busyFile{
		path:   filepath.Join(dir, library.BusyFile),
		names:  map[string]string{},
		states: map[string]printer.State{},
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.writeLocked()
	return b
}

// busyState reports whether restarting would end a print on a printer with
// this snapshot, and the state to write for it.
func busyState(s printer.Snapshot) (printer.State, bool) {
	switch s.State {
	case printer.StatePrinting, printer.StatePausing, printer.StatePaused,
		// A job being cancelled keeps one of these states until the
		// printer has acknowledged the whole cancel sequence.
		printer.StateNeedsAttention, printer.StateSDPrinting:
		return s.State, true
	}
	switch {
	case s.SD.Total > 0:
		// An SD print on a printer that shows an error, or that is still
		// connecting.
		return printer.StateSDPrinting, true
	case s.SDHeld:
		return s.State, true
	}
	return s.State, false
}

// watch follows the printer called id until it is closed.
func (b *busyFile) watch(id string, p *printer.Printer) {
	ch := p.Subscribe()
	go func() {
		for s := range ch {
			b.set(id, s)
		}
	}()
}

func (b *busyFile) set(id string, s printer.Snapshot) {
	st, busy := busyState(s)
	b.mu.Lock()
	defer b.mu.Unlock()
	if busy {
		b.states[id] = st
	} else {
		delete(b.states, id)
	}
	b.writeLocked()
}

// rename records a printer's new name.
func (b *busyFile) rename(id, name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.names[id] = name
	b.writeLocked()
}

// keep writes the file again if it could not be written, has gone or was
// changed, as by a second printherd started by hand with the same folder.
func (b *busyFile) keep(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		b.mu.Lock()
		if !b.onDiskLocked() {
			b.ok = false
		}
		b.writeLocked()
		b.mu.Unlock()
	}
}

// onDiskLocked reports whether the file is a normal file that holds what was
// written last. The size is compared first, so nothing large is read.
func (b *busyFile) onDiskLocked() bool {
	fi, err := os.Lstat(b.path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != int64(len(b.written)) {
		return false
	}
	data, err := os.ReadFile(b.path)
	return err == nil && string(data) == b.written
}

// stop ends all writing.
func (b *busyFile) stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = true
}

func (b *busyFile) writeLocked() {
	if b.stopped {
		return
	}
	lines := make([]string, 0, len(b.states))
	for id, st := range b.states {
		name, ok := b.names[id]
		if !ok {
			name = id
		}
		// A name from a config.json edited by hand must stay one field.
		name = strings.NewReplacer("\t", " ", "\n", " ", "\r", " ").Replace(name)
		lines = append(lines, name+"\t"+string(st)+"\n")
	}
	slices.Sort(lines)
	content := strings.Join(lines, "")
	if b.ok && content == b.written {
		return
	}
	if err := replaceFile(b.path, content); err != nil {
		// An old file could say "nothing is busy" when something is. With
		// no file at all, the installer asks the person instead.
		os.Remove(b.path)
		b.ok = false
		if !b.warned {
			b.warned = true
			slog.Warn("cannot write the busy file: the installer will ask if the printers are idle", "file", b.path, "err", err)
		}
		return
	}
	b.written, b.ok = content, true
}

// replaceFile puts content in path, mode 0644, so that a reader sees the old
// content or the new one. It does not sync: the file is in RAM and only
// matters while this program runs.
func replaceFile(path, content string) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	if _, err = f.WriteString(content); err != nil {
		return err
	}
	// CreateTemp makes it 0600.
	if err = f.Chmod(0o644); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
