// Package library is the G-code file library. It works in one of two modes:
//
//   - Local (the default): a normal folder on the Pi, created when missing.
//   - Share (RequireMount): the mount point of a network share. The folder
//     is never created, and never written to while nothing is mounted on it.
//
// Every operation re-checks that the library directory is usable, so a
// missing folder or an unreachable share never crashes the program:
// operations return ErrOffline and the caller shows "Library offline".
//
// The library also keeps an in-memory "ready" file per printer: the file a
// PrusaSlicer "upload and print" pre-selected. Being ready never starts a
// print; the dashboard still asks for the bed-clear confirmation.
package library

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Errors returned by the library. Callers match them with errors.Is.
var (
	// ErrOffline means the library directory cannot be used: it is missing,
	// unreadable or not writable or, in share mode, not mounted or its
	// server is unreachable.
	ErrOffline = errors.New("library offline")
	// ErrNoSpace means the disk is too full to save the file.
	ErrNoSpace = errors.New("not enough disk space")
	// ErrInvalidName means the name is empty, contains a path separator,
	// tries to escape the directory, or has characters we refuse.
	ErrInvalidName = errors.New("invalid file name")
	// ErrNotGcode means the name does not end in .gcode.
	ErrNotGcode = errors.New("only .gcode files are accepted")
	// ErrNotFound means no such file in the library.
	ErrNotFound = errors.New("file not found")
	// ErrTooBig means the file is larger than MaxFileSize.
	ErrTooBig = errors.New("file too large")
)

// MaxFileSize is the largest G-code file that is saved or printed. A print
// runs from a copy in RAM, so there has to be a limit; files for an MK3 are
// rarely above a tenth of this.
const MaxFileSize = 500_000_000

// maxNameLen is the longest file name we accept (bytes). Most file
// systems, NTFS behind a Windows share included, cap at 255.
const maxNameLen = 255

// tempPrefix marks in-progress uploads. Valid names may not start with a
// dot, so a temp file can never collide with or be listed as a real file.
const tempPrefix = ".upload-"

// File is one G-code file in the library.
type File struct {
	Name    string
	Size    int64
	ModTime time.Time
}

// Library is safe for concurrent use.
type Library struct {
	dir string
	// isMount is set in share mode (RequireMount): it must report true for
	// dir before any operation.
	isMount func(string) (bool, error)
	// stagingDir and stagingDelay are set by Staging (see staging.go).
	stagingDir   string
	stagingDelay time.Duration
	// afterCopy, if set, runs between Stage's copy and its re-check of the
	// source. Tests use it to change the source mid-copy.
	afterCopy func()
	// link makes a hard link; os.Link unless a test pretends the share
	// cannot link.
	link func(oldname, newname string) error
	// probe asks the share's server something (see health.go).
	probe func(dir string) error
	// usage is diskUsage, unless a test fakes a full disk.
	usage func(dir string) (used, free, total uint64, err error)
	// maxFile is MaxFileSize, unless a test makes it smaller.
	maxFile int64

	mu sync.Mutex
	// staging is how many bytes the copies being made right now will need.
	staging uint64
	ready   map[string]string // printer name -> file name
	// downErr is the network error that showed the share unreachable,
	// until a probe reaches it again (see health.go).
	downErr error
}

// Option configures a Library.
type Option func(*Library)

// RequireMount selects share mode: dir is the mount point of a network
// share, and the library is offline whenever isMount reports that nothing
// is mounted there. An unmounted share leaves an empty directory on the
// Pi's own disk; files written there would never reach the share. A check
// that cannot tell (it returns an error) trusts the directory.
func RequireMount(isMount func(dir string) (bool, error)) Option {
	return func(l *Library) { l.isMount = isMount }
}

// UsageProbe replaces the question for the disk's free space. Tests use it
// to fake a nearly full disk.
func UsageProbe(usage func(dir string) (used, free, total uint64, err error)) Option {
	return func(l *Library) { l.usage = usage }
}

// FileLimit replaces MaxFileSize. Tests use it.
func FileLimit(n int64) Option {
	return func(l *Library) { l.maxFile = n }
}

// New returns a library rooted at dir. It does not touch the disk; a
// missing dir is created (local mode) or reported (share mode) by each
// operation, not here.
func New(dir string, opts ...Option) *Library {
	l := &Library{dir: dir, ready: make(map[string]string), link: os.Link, probe: statfsProbe, usage: diskUsage, maxFile: MaxFileSize}
	for _, o := range opts {
		o(l)
	}
	return l
}

// Dir returns the library directory.
func (l *Library) Dir() string { return l.dir }

// Shared reports whether the library is a network share (RequireMount)
// rather than a normal folder on the Pi.
func (l *Library) Shared() bool { return l.isMount != nil }

// Available reports nil if the library directory is usable, and else
// ErrOffline. In local mode a missing directory is created, also when it
// was deleted while the program runs. In share mode it is never created,
// because it is the share's mount point; the library is then also offline
// while nothing is mounted there or its server was found unreachable (see
// health.go).
func (l *Library) Available() error {
	if err := l.down(); err != nil {
		return fmt.Errorf("%w: %v", ErrOffline, err)
	}
	fi, err := os.Stat(l.dir)
	if errors.Is(err, fs.ErrNotExist) && !l.Shared() {
		if err := os.MkdirAll(l.dir, 0o755); err != nil {
			return fmt.Errorf("%w: cannot create the folder: %v", ErrOffline, err)
		}
		slog.Info("library folder created", "dir", l.dir)
		fi, err = os.Stat(l.dir)
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrOffline, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%w: %s is not a directory", ErrOffline, l.dir)
	}
	if l.Shared() {
		if mounted, err := l.isMount(l.dir); err == nil && !mounted {
			return fmt.Errorf("%w: %s is not mounted", ErrOffline, l.dir)
		}
	}
	return nil
}

// ValidName checks that name is a plain .gcode file name with no path
// component. It returns ErrInvalidName or ErrNotGcode.
func ValidName(name string) error {
	if strings.Contains(name, "/") {
		return fmt.Errorf("%w: must not contain a path", ErrInvalidName)
	}
	if err := validSegment(name); err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Ext(name), ".gcode") {
		return ErrNotGcode
	}
	return nil
}

// ValidNewName is ValidName for a file that is about to be added. It also
// refuses names that cannot be used on a Windows share (con.gcode) and
// characters that make a name read differently from what it is. Files that
// are in the library already keep working.
func ValidNewName(name string) error {
	if err := ValidName(name); err != nil {
		return err
	}
	stem, _, _ := strings.Cut(name, ".")
	stem = strings.ToUpper(strings.TrimSpace(stem))
	switch stem {
	case "CON", "PRN", "AUX", "NUL":
		return fmt.Errorf("%w: reserved by Windows", ErrInvalidName)
	}
	if r := []rune(stem); len(r) == 4 && (stem[:3] == "COM" || stem[:3] == "LPT") && strings.ContainsRune("0123456789¹²³", r[3]) {
		return fmt.Errorf("%w: reserved by Windows", ErrInvalidName)
	}
	for _, r := range name {
		if unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
			return fmt.Errorf("%w: contains a text direction or line character", ErrInvalidName)
		}
	}
	return nil
}

// maxPathLen is the longest library path we accept (bytes), folders
// included.
const maxPathLen = 1024

// ValidPath checks that p is a library path: one or more slash-separated
// segments, each a plain name that does not start with a dot, the last a
// .gcode file name. Absolute paths, "..", empty segments and backslashes
// are refused. It returns ErrInvalidName or ErrNotGcode.
func ValidPath(p string) error {
	if len(p) > maxPathLen {
		return fmt.Errorf("%w: longer than %d bytes", ErrInvalidName, maxPathLen)
	}
	segs := strings.Split(p, "/")
	for _, s := range segs[:len(segs)-1] {
		if err := validSegment(s); err != nil {
			return err
		}
	}
	return ValidName(segs[len(segs)-1])
}

// validSegment checks one name in a library path, a folder's or the
// file's: not empty, "." or "..", not hidden, no \ or : (Windows path
// syntax), no control characters, at most maxNameLen bytes.
func validSegment(s string) error {
	switch {
	case s == "", s == ".", s == "..":
		return fmt.Errorf("%w: empty, . or ..", ErrInvalidName)
	case len(s) > maxNameLen:
		return fmt.Errorf("%w: longer than %d bytes", ErrInvalidName, maxNameLen)
	case strings.ContainsAny(s, `\:`):
		return fmt.Errorf("%w: must not contain \\ or :", ErrInvalidName)
	case strings.HasPrefix(s, "."):
		return fmt.Errorf("%w: must not start with a dot", ErrInvalidName)
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return fmt.Errorf("%w: contains a control character", ErrInvalidName)
		}
	}
	return nil
}

// Path returns the absolute path of the library file at the library path
// name (see ValidPath). It validates the path but does not check that the
// file exists.
func (l *Library) Path(name string) (string, error) {
	if err := ValidPath(name); err != nil {
		return "", err
	}
	return filepath.Join(l.dir, filepath.FromSlash(name)), nil
}

// Open opens the library file name for reading, such as for the
// dashboard's 3D preview. It returns ErrOffline when the library is
// offline and ErrNotFound when there is no such regular file (a
// folder or a symlink counts as none, as in List).
func (l *Library) Open(name string) (*os.File, fs.FileInfo, error) {
	src, err := l.Path(name)
	if err != nil {
		return nil, nil, err
	}
	if err := l.Available(); err != nil {
		return nil, nil, err
	}
	if err := l.noLinks(name); err != nil {
		return nil, nil, err
	}
	fi, err := os.Lstat(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, l.readErr(name, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, ErrNotFound
	}
	f, err := os.Open(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, l.readErr(name, err)
	}
	return f, fi, nil
}

// noLinks returns ErrNotFound unless every folder in the library path name
// is a real folder. A symlink could lead out of the library.
func (l *Library) noLinks(name string) error {
	for i, c := range name {
		if c != '/' {
			continue
		}
		fi, err := os.Lstat(filepath.Join(l.dir, filepath.FromSlash(name[:i])))
		if errors.Is(err, fs.ErrNotExist) || err == nil && !fi.IsDir() {
			return ErrNotFound
		}
		if err != nil {
			return l.readErr(name, err)
		}
	}
	return nil
}

// List returns every .gcode file in the library and its subfolders, newest
// first. Names are library paths such as "alice/bracket.gcode". Hidden
// files and folders, temp uploads and other file types are skipped, and
// symlinks are not followed.
func (l *Library) List() ([]File, error) {
	if err := l.Available(); err != nil {
		return nil, err
	}
	files := []File{}
	err := filepath.WalkDir(l.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == l.dir {
				return err
			}
			return nil // an unreadable subfolder hides only itself
		}
		if p == l.dir {
			return nil
		}
		if d.IsDir() {
			if validSegment(d.Name()) != nil {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(l.dir, p)
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		name := filepath.ToSlash(rel)
		if ValidPath(name) != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil // removed while walking
		}
		files = append(files, File{Name: name, Size: info.Size(), ModTime: info.ModTime()})
		return nil
	})
	if err != nil {
		if isNetErr(err) {
			return nil, l.offlineIfNet(err)
		}
		return nil, fmt.Errorf("%w: %v", ErrOffline, err)
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].ModTime.Equal(files[j].ModTime) {
			return files[i].ModTime.After(files[j].ModTime)
		}
		return files[i].Name < files[j].Name
	})
	return files, nil
}

// Save streams r into the library's top folder under name and returns the
// name it was saved as. An existing file is never replaced: a taken name
// becomes "name (2).gcode", "name (3).gcode", and so on. The data goes
// to a temp file in the same directory and is synced first, so a reader
// never sees a half-written file. n is the number of bytes written. A file
// above MaxFileSize gives ErrTooBig and leaves nothing behind. In
// local mode it returns ErrNoSpace, and leaves nothing behind, when the file
// would take the disk below its reserve (see space.go).
func (l *Library) Save(name string, r io.Reader) (saved string, n int64, err error) {
	if err := ValidNewName(name); err != nil {
		return "", 0, err
	}
	if err := l.Available(); err != nil {
		return "", 0, err
	}
	if err := l.CheckSpace(0); err != nil {
		return "", 0, err
	}
	tmp, err := os.CreateTemp(l.dir, tempPrefix+"*.tmp")
	if isFull(err) {
		return "", 0, fmt.Errorf("%w: %v", ErrNoSpace, err)
	}
	if err != nil {
		l.offlineIfNet(err)
		return "", 0, fmt.Errorf("%w: cannot write to %s: %v", ErrOffline, l.dir, err)
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()
	n, err = io.Copy(&spaceWriter{l: l, w: tmp}, &sizeLimit{r: r, left: l.maxFile})
	if err != nil {
		return "", n, fmt.Errorf("saving %s: %w", name, l.saveErr(err))
	}
	if err := tmp.Sync(); err != nil {
		return "", n, fmt.Errorf("saving %s: %w", name, l.saveErr(err))
	}
	if err := tmp.Close(); err != nil {
		return "", n, fmt.Errorf("saving %s: %w", name, l.saveErr(err))
	}
	saved, err = l.placeNew(tmpName, name)
	if err != nil {
		return "", n, fmt.Errorf("saving %s: %w", name, l.saveErr(err))
	}
	ok = true
	return saved, n, nil
}

// sizeLimit reads from r and fails with ErrTooBig after left bytes.
type sizeLimit struct {
	r    io.Reader
	left int64
}

func (s *sizeLimit) Read(p []byte) (int, error) {
	// One byte more than allowed is asked for: it tells a file of exactly
	// the limit from a larger one.
	if int64(len(p)) > s.left+1 {
		p = p[:s.left+1]
	}
	n, err := s.r.Read(p)
	if s.left -= int64(n); s.left < 0 {
		return 0, ErrTooBig
	}
	return n, err
}

// maxCopies bounds the " (n)" suffixes placeNew tries.
const maxCopies = 1000

// placeNew moves the finished temp file tmp into the library under name,
// or under "name (2).gcode", "name (3).gcode", ... if name is taken. It
// never replaces a file. A hard link fails atomically when the name
// exists; where the share cannot link, it checks that the name is free
// and renames, which can only race with someone saving the same name on
// the share at the same instant. l.mu serialises printherd's own uploads.
func (l *Library) placeNew(tmp, name string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; i <= maxCopies; i++ {
		cand := name
		if i > 1 {
			cand = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		if err := ValidName(cand); err != nil {
			return "", err // the suffix made the name too long
		}
		dst := filepath.Join(l.dir, cand)
		err := l.link(tmp, dst)
		switch {
		case err == nil:
			os.Remove(tmp)
			return cand, nil
		case errors.Is(err, fs.ErrExist):
			continue
		}
		// No hard links here (a cifs share): check, then rename.
		if _, err := os.Lstat(dst); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if err := os.Rename(tmp, dst); err != nil {
			return "", err
		}
		return cand, nil
	}
	return "", fmt.Errorf("%w: %d files are already named like %s", ErrInvalidName, maxCopies, name)
}

// Delete removes a file from the library and clears it from every
// printer's ready slot.
func (l *Library) Delete(name string) error {
	p, err := l.Path(name)
	if err != nil {
		return err
	}
	if err := l.Available(); err != nil {
		return err
	}
	if err := l.noLinks(name); err != nil {
		return err
	}
	if err := os.Remove(p); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return l.offlineIfNet(err)
	}
	l.mu.Lock()
	for printer, f := range l.ready {
		if f == name {
			delete(l.ready, printer)
		}
	}
	l.mu.Unlock()
	return nil
}

// Usage reports disk space on the file system holding the library, in
// bytes: used = total - free-for-anyone, free = available to this user.
func (l *Library) Usage() (used, free, total uint64, err error) {
	if err := l.Available(); err != nil {
		return 0, 0, 0, err
	}
	used, free, total, err = l.usage(l.dir)
	return used, free, total, l.offlineIfNet(err)
}

// SetReady pre-selects file for printer. It only records the choice; it
// never starts a print.
func (l *Library) SetReady(printer, file string) {
	l.mu.Lock()
	l.ready[printer] = file
	l.mu.Unlock()
}

// Ready returns the pre-selected file for printer, if any.
func (l *Library) Ready(printer string) (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, ok := l.ready[printer]
	return f, ok
}

// ClearReady removes printer's pre-selected file.
func (l *Library) ClearReady(printer string) {
	l.mu.Lock()
	delete(l.ready, printer)
	l.mu.Unlock()
}
