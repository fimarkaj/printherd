package library

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// A local library shares its disk with the settings and the print history
// (and usually with the whole operating system), so an upload must not fill
// it. In share mode the disk is another computer's, and only a disk that is
// really full refuses a file.

// spaceReserve is what an upload must leave free on a local library's disk.
const spaceReserve = 256 << 20

// spaceStep is how many bytes are written at most before the free space is
// asked again: something else may be filling the disk too.
const spaceStep = 8 << 20

// CheckSpace returns ErrNoSpace if saving size more bytes would take a local
// library's disk below its reserve. A size below 0 means unknown and counts
// as 0. In share mode, or when the free space is not known, it returns nil.
func (l *Library) CheckSpace(size int64) error {
	_, err := l.room(uint64(max(size, 0)))
	return err
}

// room returns how many bytes may be written before asking again, which is
// at least want, or ErrNoSpace.
func (l *Library) room(want uint64) (uint64, error) {
	if l.Shared() {
		return max(want, spaceStep), nil
	}
	_, free, _, err := l.usage(l.dir)
	if err != nil {
		return max(want, spaceStep), nil
	}
	if free < spaceReserve || free-spaceReserve < want {
		return 0, fmt.Errorf("%w: %d MiB free, and %d MiB must stay free", ErrNoSpace, free>>20, uint64(spaceReserve)>>20)
	}
	return max(want, min(free-spaceReserve, spaceStep)), nil
}

// spaceWriter writes to w for as long as the disk has room.
type spaceWriter struct {
	l    *Library
	w    io.Writer
	left uint64 // bytes that may be written before asking again
}

func (s *spaceWriter) Write(p []byte) (int, error) {
	if uint64(len(p)) > s.left {
		left, err := s.l.room(uint64(len(p)))
		if err != nil {
			return 0, err
		}
		s.left = left
	}
	n, err := s.w.Write(p)
	s.left -= uint64(n)
	return n, err
}

// isFull reports whether err says the disk, or the user's quota, is full.
func isFull(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

// saveErr turns a failed write into ErrNoSpace or ErrOffline where it is one.
func (l *Library) saveErr(err error) error {
	if isFull(err) {
		return fmt.Errorf("%w: %v", ErrNoSpace, err)
	}
	return l.offlineIfNet(err)
}

// ClearUploads removes unfinished uploads that a previous run left in a
// local library: they are hidden, so nobody would find out what fills the
// disk. Call it before the first Save. On a share it does nothing: another
// Pi may be uploading there.
func (l *Library) ClearUploads() error {
	if l.Shared() {
		return nil
	}
	ents, err := os.ReadDir(l.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range ents {
		if n := e.Name(); strings.HasPrefix(n, tempPrefix) && strings.HasSuffix(n, ".tmp") {
			errs = append(errs, os.Remove(filepath.Join(l.dir, n)))
		}
	}
	return errors.Join(errs...)
}
