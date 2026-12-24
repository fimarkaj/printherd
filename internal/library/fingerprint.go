package library

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
)

// Fingerprint identifies what is in a file, whatever its name. Two Pis
// compare fingerprints before one prints a file that was chosen on the
// other.
type Fingerprint struct {
	Size   int64
	SHA256 string // lower-case hex
}

// fingerprint reads r to its end, a small buffer at a time.
func fingerprint(r io.Reader) (Fingerprint, error) {
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return Fingerprint{}, err
	}
	return Fingerprint{Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// Fingerprint reads the staged copy itself, the file the printer will print
// from.
func (s *Staged) Fingerprint() (Fingerprint, error) {
	f, err := s.Open()
	if err != nil {
		return Fingerprint{}, err
	}
	defer f.Close()
	return fingerprint(f)
}

// Fingerprint reads the library file name, without making a copy. Its
// errors are those of Stage: ErrOffline, ErrNotFound, ErrTooBig, and
// ErrStillCopying when the file changes meanwhile.
func (l *Library) Fingerprint(name string) (Fingerprint, error) {
	f, before, err := l.Open(name)
	if err != nil {
		return Fingerprint{}, err
	}
	defer f.Close()
	if before.Size() > l.maxFile {
		return Fingerprint{}, fmt.Errorf("reading %s: %w", name, ErrTooBig)
	}
	fp, err := fingerprint(io.LimitReader(f, before.Size()+1))
	if err != nil {
		l.offlineIfNet(err)
		return Fingerprint{}, fmt.Errorf("%w: reading %s: %v", ErrOffline, name, err)
	}
	after, err := os.Stat(f.Name())
	if err != nil {
		return Fingerprint{}, l.readErr(name, err)
	}
	if fp.Size != before.Size() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return Fingerprint{}, fmt.Errorf("reading %s: %w", name, ErrStillCopying)
	}
	return fp, nil
}
