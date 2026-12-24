package library

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"syscall"
	"time"
)

// This matters when the library is a network share (RequireMount). A cifs
// share whose server has gone away stays mounted, and the kernel keeps
// answering a stat of the mount point and even a directory listing from
// its cache. Only opening a file (or asking the server anything new)
// fails, after the mount's timeout, with "host is down". So Available
// cannot see a dead share by itself: the library remembers the last
// network error it met (markDown) until a probe reaches the share again.

// netErrnos are the errors a network file system returns when its server
// cannot be reached.
var netErrnos = []error{
	syscall.EHOSTDOWN,
	syscall.EHOSTUNREACH,
	syscall.ENETDOWN,
	syscall.ENETUNREACH,
	syscall.ETIMEDOUT,
	syscall.ECONNREFUSED,
	syscall.ECONNRESET,
	syscall.ECONNABORTED,
	syscall.ENOTCONN,
	syscall.ESTALE,
}

// isNetErr reports whether err says the share's server is unreachable.
func isNetErr(err error) bool {
	for _, e := range netErrnos {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// markDown records that the share is unreachable. Every operation then
// returns ErrOffline at once, without waiting for the mount's timeout,
// until the probe in Watch reaches the share again.
func (l *Library) markDown(err error) {
	l.mu.Lock()
	was := l.downErr
	l.downErr = err
	l.mu.Unlock()
	if was == nil {
		slog.Warn("library unreachable: uploads and Start are refused", "dir", l.dir, "err", err)
	}
}

// markUp clears markDown.
func (l *Library) markUp() {
	l.mu.Lock()
	was := l.downErr
	l.downErr = nil
	l.mu.Unlock()
	if was != nil {
		slog.Info("library reachable again", "dir", l.dir)
	}
}

// down returns the recorded network error, or nil.
func (l *Library) down() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.downErr
}

// offlineIfNet turns a network error into ErrOffline (and remembers it).
// Other errors come back unchanged.
func (l *Library) offlineIfNet(err error) error {
	if err == nil || !isNetErr(err) {
		return err
	}
	l.markDown(err)
	return fmt.Errorf("%w: %v", ErrOffline, err)
}

// ShareProbe replaces the check Watch and Probe run against the share
// (by default, asking for its free space). Tests use it to fake a
// server that has gone away.
func ShareProbe(probe func(dir string) error) Option {
	return func(l *Library) { l.probe = probe }
}

// Watch asks the library's file system for its free space every interval,
// until ctx ends, so a share whose server goes away shows as offline
// without anyone having to try a Start first, and one that comes back is
// used again. The probe runs in its own goroutine: on a dead share it takes
// as long as the mount's timeout, and nothing else waits for it. For a
// local folder the probe costs next to nothing and finds no network errors.
func (l *Library) Watch(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		l.Probe()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Probe checks the library once. A network error marks it down; success
// marks it up. Any other error (a missing or unmounted dir) is left to
// Available's own checks.
func (l *Library) Probe() {
	if err := l.probe(l.dir); err == nil {
		l.markUp()
	} else if isNetErr(err) {
		l.markDown(err)
	}
}

// statfsProbe asks the file system for its free space, which a network
// file system has to ask its server for.
func statfsProbe(dir string) error {
	_, _, _, err := diskUsage(dir)
	return err
}
