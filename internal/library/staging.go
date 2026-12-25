package library

// Staging: a print never streams from the library. Start copies the file into
// the staging directory, a RAM-backed folder on the Pi, and the printer
// streams from that copy, so a share that drops off the network, or a
// file that is deleted or replaced mid-print, does not affect the print. Each copy lives in its own folder under
// the staging directory and keeps the file's name, so the printer's card
// still shows it.
//
// A copy is removed the cleanup delay (an hour in production) after the
// last job using it ends. A copy that no job takes is removed by Discard
// (the bed-clear question expired), or else the same delay after it was
// made.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/fimarkaj/printherd/internal/marlin"
)

var (
	// ErrStagedGone is returned by Staged.Hold once the copy has been removed.
	ErrStagedGone = errors.New("the staged copy has already been removed")

	// ErrZeroFilled means the copy has a run of zeroRun or more NUL bytes:
	// space a copying program allocated up front and has not written yet,
	// or a damaged file.
	ErrZeroFilled = errors.New("still being copied or damaged")
	// ErrLongLine means a command in the file is longer than
	// marlin.MaxCommand: it is not G-code for a printer.
	ErrLongLine = errors.New("a line is far too long to be G-code")

	// ErrStillCopying means the source's size or modified time changed
	// while it was being staged: someone is still writing it.
	ErrStillCopying = errors.New("still being copied")

	// ErrStagingFull means the staging dir, which is in RAM, has no room
	// for the copy.
	ErrStagingFull = errors.New("not enough room for a print copy")
)

// stagingReserve is what a copy must leave free in the staging dir: on the
// Pi it is part of /run, which the system needs too.
const stagingReserve = 16 << 20

const (
	// zeroRun is the shortest run of NUL bytes that makes a file incomplete.
	zeroRun = 512

	// endMarker closes the config block PrusaSlicer writes at the end of
	// every file; it must be within the last endTail bytes.
	endMarker = "; prusaslicer_config = end"
	endTail   = 64 << 10
)

// Staging makes Stage copy files into dir, and removes each copy delay
// after the last job using it ends.
func Staging(dir string, delay time.Duration) Option {
	return func(l *Library) { l.stagingDir, l.stagingDelay = dir, delay }
}

// Staged is a copy of a library file in the staging directory. Each job
// streaming from it calls Hold before it starts and Release when it ends.
type Staged struct {
	l     *Library
	dir   string // the copy's own folder in the staging dir
	path  string
	noEnd bool // see MissingEndMarker

	// Guarded by l.mu.
	holds   int
	gen     int // bumped on every Hold and Release; a stale timer does nothing
	removed bool
}

// Path is the local path of the copy, to give the printer.
func (s *Staged) Path() string { return s.path }

// ID names the copy: the base name of its own folder, different for every
// Stage. The dashboard puts it in the 3D view's URL so a browser never
// shows a cached view of another copy.
func (s *Staged) ID() string { return filepath.Base(s.dir) }

// Open opens the copy for reading, such as to serve it to the dashboard's
// 3D view. It works while the library is offline. It returns ErrStagedGone
// once the copy has been removed.
func (s *Staged) Open() (*os.File, error) {
	s.l.mu.Lock()
	defer s.l.mu.Unlock()
	if s.removed {
		return nil, ErrStagedGone
	}
	f, err := os.Open(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrStagedGone
	}
	return f, err
}

// MissingEndMarker reports that the copy does not end like a PrusaSlicer
// file: it may be truncated, or come from another tool. It can still be
// printed; the bed-clear question warns about it.
func (s *Staged) MissingEndMarker() bool { return s.noEnd }

// Hold records that a job is about to stream from the copy, which keeps it
// until the matching Release. It returns ErrStagedGone if the copy has
// already been removed.
func (s *Staged) Hold() error {
	s.l.mu.Lock()
	defer s.l.mu.Unlock()
	if s.removed {
		return ErrStagedGone
	}
	s.holds++
	s.gen++
	return nil
}

// Release records that a job holding the copy has ended, or never started.
// After the last Release the copy is removed once the cleanup delay has
// passed with no new Hold.
func (s *Staged) Release() {
	s.l.mu.Lock()
	defer s.l.mu.Unlock()
	if s.holds > 0 {
		s.holds--
	}
	s.gen++
	if s.holds == 0 {
		s.removeAfterDelay()
	}
}

// Discard removes the copy now unless a job holds it: no job will take it.
func (s *Staged) Discard() {
	s.l.mu.Lock()
	if s.removed || s.holds > 0 {
		s.l.mu.Unlock()
		return
	}
	s.removed = true
	s.l.mu.Unlock()
	os.RemoveAll(s.dir)
}

// removeAfterDelay schedules the copy's removal. l.mu must be held.
func (s *Staged) removeAfterDelay() {
	gen := s.gen
	time.AfterFunc(s.l.stagingDelay, func() {
		s.l.mu.Lock()
		if s.removed || s.holds > 0 || s.gen != gen {
			s.l.mu.Unlock()
			return
		}
		s.removed = true
		s.l.mu.Unlock()
		os.RemoveAll(s.dir)
	})
}

// srcReader marks the errors of reading the source file with srcErr, so a
// failed copy can tell the library from the staging dir.
type srcReader struct{ r io.Reader }

// srcErr is a read error from the library mid-copy: it went away.
type srcErr struct{ err error }

func (e srcErr) Error() string { return e.err.Error() }

func (r srcReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF {
		err = srcErr{err}
	}
	return n, err
}

// Stage copies the library file name into the staging directory and
// returns the copy. Every call makes a fresh copy, so a file
// replaced in the library is always printed in its latest version. It
// returns ErrOffline when the library is offline, ErrNotFound when there is
// no such file, ErrTooBig above MaxFileSize, and ErrStagingFull when the copy
// does not fit.
func (l *Library) Stage(name string) (*Staged, error) {
	src, err := l.Path(name)
	if err != nil {
		return nil, err
	}
	if l.stagingDir == "" {
		return nil, errors.New("no staging directory")
	}
	in, before, err := l.Open(name)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	if before.Size() > l.maxFile {
		return nil, fmt.Errorf("staging %s: %w", name, ErrTooBig)
	}
	free, err := l.claimStaging(uint64(before.Size()))
	if err != nil {
		return nil, fmt.Errorf("staging %s: %w", name, err)
	}
	defer free()

	dir, err := os.MkdirTemp(l.stagingDir, "job-")
	if err != nil {
		return nil, fmt.Errorf("staging %s: %w", name, err)
	}
	kept := false
	defer func() {
		if !kept {
			os.RemoveAll(dir)
		}
	}()
	path := filepath.Join(dir, filepath.Base(src))
	var zeros zeroScan
	var long lineScan
	// No more than was claimed, even if the file is growing.
	n, err := copyTo(path, io.LimitReader(in, before.Size()+1), io.MultiWriter(&zeros, &long))
	if err != nil {
		var se srcErr
		if errors.As(err, &se) {
			l.offlineIfNet(se.err)
			return nil, fmt.Errorf("%w: reading %s: %v", ErrOffline, name, se.err)
		}
		if isFull(err) {
			return nil, fmt.Errorf("staging %s: %w: %v", name, ErrStagingFull, err)
		}
		return nil, fmt.Errorf("staging %s: %w", name, err)
	}
	if l.afterCopy != nil {
		l.afterCopy()
	}
	// Someone may still be copying the file into the folder: then its size or modified
	// time moves under us. Stat the path, not the open file, so a file
	// replaced by a rename counts too.
	after, err := os.Stat(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, l.readErr(name, err)
	}
	if n != before.Size() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return nil, fmt.Errorf("staging %s: %w", name, ErrStillCopying)
	}
	if zeros.found {
		return nil, fmt.Errorf("staging %s: %w", name, ErrZeroFilled)
	}
	if long.found {
		return nil, fmt.Errorf("staging %s: %w", name, ErrLongLine)
	}
	hasEnd, err := hasEndMarker(path, n)
	if err != nil {
		return nil, fmt.Errorf("staging %s: %w", name, err)
	}

	kept = true
	s := &Staged{l: l, dir: dir, path: path, noEnd: !hasEnd}
	l.mu.Lock()
	s.removeAfterDelay()
	l.mu.Unlock()
	return s, nil
}

// claimStaging makes sure that a copy of size bytes fits in the staging dir,
// next to the copies being made right now. free gives the claim back.
func (l *Library) claimStaging(size uint64) (free func(), err error) {
	_, avail, _, uerr := l.usage(l.stagingDir)
	l.mu.Lock()
	defer l.mu.Unlock()
	if uerr == nil && avail < size+l.staging+stagingReserve {
		return nil, fmt.Errorf("%w: %d MiB free", ErrStagingFull, avail>>20)
	}
	l.staging += size
	return func() {
		l.mu.Lock()
		l.staging -= size
		l.mu.Unlock()
	}, nil
}

// readErr is the error for a library file that would not open: offline if
// the library has gone, else that file's own problem (permissions, say).
func (l *Library) readErr(name string, err error) error {
	if isNetErr(err) {
		return l.offlineIfNet(err)
	}
	if off := l.Available(); off != nil {
		return off
	}
	return fmt.Errorf("reading %s: %w", name, err)
}

// zeroScan is a writer that looks for a run of zeroRun or more NUL bytes,
// across Write calls.
type zeroScan struct {
	run   int // NUL bytes at the end of what was written so far
	found bool
}

func (z *zeroScan) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 && !z.found {
		i := bytes.IndexByte(p, 0)
		if i < 0 {
			z.run = 0
			break
		}
		if i > 0 {
			z.run = 0
		}
		p = p[i:]
		j := 0
		for j < len(p) && p[j] == 0 {
			j++
		}
		z.run += j
		z.found = z.run >= zeroRun
		p = p[j:]
	}
	return n, nil
}

// lineScan is a writer that looks for a line with more than marlin.MaxCommand
// bytes before its comment, across Write calls. Comments may be of any length.
type lineScan struct {
	n       int  // command bytes of the current line so far
	comment bool // the rest of the current line is comment
	found   bool
}

func (l *lineScan) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 && !l.found {
		line, rest, end := bytes.Cut(p, []byte("\n"))
		if !l.comment {
			if i := bytes.IndexAny(line, ";*"); i >= 0 {
				line, l.comment = line[:i], true
			}
			l.n += len(bytes.TrimRight(line, "\r"))
			l.found = l.n > marlin.MaxCommand
		}
		if end {
			l.n, l.comment = 0, false
		}
		p = rest
	}
	return n, nil
}

// hasEndMarker reports whether endMarker is in the last endTail bytes of
// the size-byte file at path.
func hasEndMarker(path string, size int64) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	off := max(size-endTail, 0)
	tail := make([]byte, size-off)
	if _, err := f.ReadAt(tail, off); err != nil && err != io.EOF {
		return false, err
	}
	return bytes.Contains(tail, []byte(endMarker)), nil
}

// copyTo copies r into a new file at path, and also into scan. It returns
// the number of bytes copied.
func copyTo(path string, r io.Reader, scan io.Writer) (int64, error) {
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(io.MultiWriter(out, scan), srcReader{r})
	if err != nil {
		out.Close()
		return n, err
	}
	return n, out.Close()
}

// BusyFile is the name of the file in the staging directory that lists the
// printers a restart would interrupt. The program writes it and the
// installer reads it, so it is not a leftover to clear away.
const BusyFile = "busy"

// ClearStaging removes everything in the staging directory except BusyFile:
// copies left over from a previous run. It leaves the directory itself. A
// second printherd started by hand clears the folder before it finds the
// port taken, and must not remove the running one's BusyFile.
func (l *Library) ClearStaging() error {
	if l.stagingDir == "" {
		return nil
	}
	ents, err := os.ReadDir(l.stagingDir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range ents {
		if e.Name() == BusyFile {
			continue
		}
		if err := os.RemoveAll(filepath.Join(l.stagingDir, e.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
