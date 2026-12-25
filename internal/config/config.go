// Package config keeps config.json in the settings directory: printer names,
// the login password hash, the PrusaSlicer API key and the session secret.
//
// A missing or unwritable settings directory never stops the program: Load then
// returns a config that lives only in memory and StorageMissing reports true.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
)

// FileName is the config file's name inside the settings directory.
const FileName = "config.json"

// ErrStorageMissing is returned by Save when the config lives only in memory.
var ErrStorageMissing = errors.New("config: storage missing, settings are kept in memory only")

// Config is the program's persistent settings. Read the fields inside View
// and change them inside Update (or under the same rules, then Save), since
// web handlers and printer wiring use one Config from many goroutines.
type Config struct {
	// Printers maps a printer key (USB serial number, or USB port path when
	// two printers share a serial) to its display name.
	Printers map[string]string `json:"printers"`
	// OldNames maps a printer key to the names it had before a rename. They
	// keep working in the PrusaSlicer API (a printer's old name resolves to
	// its current one) until removed. Optional: an old config.json without
	// it loads and saves back unchanged.
	OldNames map[string][]string `json:"old_names,omitempty"`
	// PasswordHash is the bcrypt hash of the shared login password; empty
	// until the first-run setup sets one.
	PasswordHash string `json:"password_hash"`
	// APIKey is the key PrusaSlicer sends in X-Api-Key.
	APIKey string `json:"api_key"`
	// SessionSecret signs login cookies. Rotating it logs every browser out.
	SessionSecret []byte `json:"session_secret"`
	// LinkedPis are other printherd Pis whose printers this one shows and
	// controls (see LinkedPi). Optional: absent in older configs.
	LinkedPis []LinkedPi `json:"linked_pis,omitempty"`
	// AllowDirectStart lets PrusaSlicer's "upload and print" start an idle
	// printer at once, with no bed-clear question.
	AllowDirectStart bool `json:"allow_direct_start"`
	// AllowGuests lets people use the dashboard without a password. The
	// field keeps its older name, so that existing config files still work.
	AllowGuests bool `json:"allow_students"`
	// OnByUpgrade lists the settings above (by their JSON names) that are on
	// only because this config.json is from before they existed, when both
	// were always on. An entry goes away when an admin sets that setting.
	OnByUpgrade []string `json:"on_by_upgrade,omitempty"`
	// SetupPending is true from the first password of a new install until
	// someone finishes or dismisses the setup page, then false. Absent: the
	// first-run setup never began here, as on an upgraded install. See
	// BeginSetup.
	SetupPending *bool `json:"setup_pending,omitempty"`
	// SlicerProfiles maps a printer key, as in Printers, to the model and
	// nozzle chosen for the PrusaSlicer setup file. A printer without an
	// entry gets the default. Optional.
	SlicerProfiles map[string]SlicerProfile `json:"slicer_profiles,omitempty"`

	mu sync.RWMutex
	// upgraded is the part of OnByUpgrade that this Load added.
	upgraded []string
	// saveMu serializes Save so concurrent saves never race on the rename
	// and the last snapshot taken is the last one written.
	saveMu  sync.Mutex
	dir     string
	missing bool
}

// SlicerProfile is which PrusaSlicer printer profile fits a printer. The
// values are the ones the setup page offers (see internal/web).
type SlicerProfile struct {
	Model  string `json:"model"`
	Nozzle string `json:"nozzle"`
}

// AutoName reports whether name is one printherd gave a printer itself,
// which nobody has replaced yet.
func AutoName(name string) bool {
	return strings.HasPrefix(strings.ToLower(name), "unnamed-")
}

// Setup reports whether the first-run setup is still to be finished.
func (c *Config) Setup() (pending bool) {
	c.View(func(c *Config) { pending = c.SetupPending != nil && *c.SetupPending })
	return pending
}

// BeginSetup marks the setup as pending, inside Update, when the first
// password is set. A password set again after a reset changes nothing on a
// farm that is already in use: one where the setup began before, or that has
// a printer somebody named, a saved PrusaSlicer choice or a linked Pi.
func (c *Config) BeginSetup() {
	if c.SetupPending != nil || len(c.OldNames) > 0 || len(c.SlicerProfiles) > 0 || len(c.LinkedPis) > 0 {
		return
	}
	for _, n := range c.Printers {
		if !AutoName(n) {
			return
		}
	}
	on := true
	c.SetupPending = &on
}

// EndSetup marks a pending setup as done, inside Update.
func (c *Config) EndSetup() {
	if c.SetupPending != nil {
		off := false
		c.SetupPending = &off
	}
}

// Load reads config.json from dir. On first load it generates an API key and
// a session secret and saves them.
//
// AllowDirectStart and AllowGuests are off on a new install, and also when
// config.json cannot be read. A config.json from before they existed gets
// both on, as it always was, which is saved and reported by Upgraded.
//
// Load always returns a usable Config. If dir is missing or unwritable, the
// Config lives in memory only (StorageMissing reports true) and err says why.
// If config.json is unreadable JSON, it is moved aside to config.json.bad, a
// fresh config is started, and err says so. The caller should log err and
// carry on.
func Load(dir string) (*Config, error) {
	c := &Config{dir: dir, Printers: map[string]string{}}
	var problems []error

	info, err := os.Stat(dir)
	switch {
	case err != nil:
		c.missing = true
		problems = append(problems, fmt.Errorf("settings dir %s: %w", dir, err))
	case !info.IsDir():
		c.missing = true
		problems = append(problems, fmt.Errorf("settings dir %s is not a directory", dir))
	}

	if !c.missing {
		data, err := os.ReadFile(c.path())
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// First run.
		case err != nil:
			// The file is there but cannot be read. Never overwrite it.
			c.missing = true
			problems = append(problems, fmt.Errorf("read %s: %w", c.path(), err))
		default:
			if err := json.Unmarshal(data, c); err != nil {
				bad := c.path() + ".bad"
				problems = append(problems, fmt.Errorf("parse %s: %w; moved it to %s and started fresh", c.path(), err, bad))
				// Nothing half-read may stay, linked Pis and settings included.
				c = &Config{dir: dir}
				if rerr := os.Rename(c.path(), bad); rerr != nil {
					c.missing = true
					problems = append(problems, fmt.Errorf("move bad config aside: %w", rerr))
				}
			} else {
				c.upgrade(data)
			}
		}
	}
	if c.Printers == nil {
		c.Printers = map[string]string{}
	}

	if !c.missing {
		if err := checkWritable(dir); err != nil {
			c.missing = true
			problems = append(problems, fmt.Errorf("settings dir %s is not writable: %w", dir, err))
		}
	}

	changed := len(c.upgraded) > 0
	if c.APIKey == "" {
		c.APIKey = NewAPIKey()
		changed = true
	}
	if len(c.SessionSecret) == 0 {
		c.SessionSecret = NewSessionSecret()
		changed = true
	}
	if changed && !c.missing {
		if err := c.Save(); err != nil {
			problems = append(problems, err)
		}
	}
	return c, errors.Join(problems...)
}

// The JSON names of the two settings, as used in OnByUpgrade.
const (
	KeyDirectStart = "allow_direct_start"
	KeyGuests      = "allow_students"
)

// upgrade turns on the settings that data, a config.json that parsed, does
// not mention.
func (c *Config) upgrade(data []byte) {
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return
	}
	has := func(key string) bool {
		for k := range raw {
			if strings.EqualFold(k, key) { // as encoding/json matches it
				return true
			}
		}
		return false
	}
	if !has(KeyDirectStart) {
		c.AllowDirectStart = true
		c.upgraded = append(c.upgraded, KeyDirectStart)
	}
	if !has(KeyGuests) {
		c.AllowGuests = true
		c.upgraded = append(c.upgraded, KeyGuests)
	}
	for _, k := range c.upgraded {
		if !slices.Contains(c.OnByUpgrade, k) {
			c.OnByUpgrade = append(c.OnByUpgrade, k)
		}
	}
}

// Upgraded returns the settings (KeyDirectStart, KeyGuests) that this Load
// turned on because config.json did not have them yet. Later Loads find them
// in the file and return none, so the caller can log it once.
func (c *Config) Upgraded() []string { return slices.Clone(c.upgraded) }

// DirectStart reports AllowDirectStart.
func (c *Config) DirectStart() (on bool) {
	c.View(func(c *Config) { on = c.AllowDirectStart })
	return on
}

// Guests reports AllowGuests.
func (c *Config) Guests() (on bool) {
	c.View(func(c *Config) { on = c.AllowGuests })
	return on
}

// SetAllow changes the setting with this JSON name, inside Update. The
// setting is then the admin's own choice, no longer one from an upgrade.
func (c *Config) SetAllow(key string, on bool) {
	switch key {
	case KeyDirectStart:
		c.AllowDirectStart = on
	case KeyGuests:
		c.AllowGuests = on
	}
	c.OnByUpgrade = slices.DeleteFunc(slices.Clone(c.OnByUpgrade), func(k string) bool { return k == key })
}

// StorageMissing reports whether the settings directory was missing or
// unwritable at Load, so the config lives only in memory. It stays true
// until the program restarts: a disk that reappears later is never overwritten
// with in-memory settings.
func (c *Config) StorageMissing() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.missing
}

// Dir is the settings directory the config was loaded from.
func (c *Config) Dir() string { return c.dir }

// View calls fn with the config read-locked. fn must not change it or call
// other Config methods.
func (c *Config) View(fn func(c *Config)) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	fn(c)
}

// Update calls fn with the config locked and then saves it. The change
// stays in memory even if saving fails; the error is returned.
func (c *Config) Update(fn func(c *Config)) error {
	c.mu.Lock()
	fn(c)
	c.mu.Unlock()
	return c.Save()
}

// Save writes config.json atomically: a temp file in the same directory is
// written, synced and renamed over the old one, so a power cut leaves either
// the old file or the new one. It returns ErrStorageMissing when the config
// lives only in memory.
func (c *Config) Save() error {
	c.saveMu.Lock()
	defer c.saveMu.Unlock()
	c.mu.RLock()
	missing := c.missing
	data, err := json.MarshalIndent(c, "", "  ")
	c.mu.RUnlock()
	if missing {
		return ErrStorageMissing
	}
	if err != nil {
		return fmt.Errorf("config: encode: %w", err)
	}
	data = append(data, '\n')
	if err := writeAtomic(c.path(), data); err != nil {
		return fmt.Errorf("config: save: %w", err)
	}
	return nil
}

// PrinterName returns the name for a printer key. An unknown key gets the
// name "unnamed-" plus the key's first 6 characters, which is saved. If that
// name is taken, "-2", "-3", ... is added so every printer's name stays
// unique. created reports whether the name is new; err is a save failure
// (the name is still kept in memory).
func (c *Config) PrinterName(key string) (name string, created bool, err error) {
	c.mu.Lock()
	if n, ok := c.Printers[key]; ok {
		c.mu.Unlock()
		return n, false, nil
	}
	base := "unnamed-" + firstN(key, 6)
	name = base
	for i := 2; c.nameTakenLocked(name); i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	c.Printers[key] = name
	c.mu.Unlock()
	return name, true, c.Save()
}

// Keys returns the known printer keys, sorted.
func (c *Config) Keys() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	keys := make([]string, 0, len(c.Printers))
	for k := range c.Printers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (c *Config) nameTakenLocked(name string) bool {
	for _, n := range c.Printers {
		if strings.EqualFold(n, name) {
			return true
		}
	}
	for _, olds := range c.OldNames {
		for _, n := range olds {
			if strings.EqualFold(n, name) {
				return true
			}
		}
	}
	return false
}

func (c *Config) path() string { return filepath.Join(c.dir, FileName) }

// NewAPIKey returns a random 32-character hex API key.
func NewAPIKey() string {
	b := make([]byte, 16)
	rand.Read(b) // never fails; panics if the OS has no randomness
	return strings.ToUpper(hex.EncodeToString(b))
}

// NewSessionSecret returns 32 random bytes for signing cookies.
func NewSessionSecret() []byte {
	b := make([]byte, 32)
	rand.Read(b)
	return b
}

func firstN(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

// checkWritable proves dir accepts new files by creating and removing one.
func checkWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".writetest-*")
	if err != nil {
		return err
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

// writeAtomic replaces path with data via temp file, fsync and rename.
func writeAtomic(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			os.Remove(tmp)
		}
	}()
	if err = f.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		f.Close()
		return err
	}
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	syncDir(dir)
	return nil
}

// syncDir makes the rename durable. Directories cannot be synced on
// Windows, and a failure here does not undo the rename, so it is ignored.
func syncDir(dir string) {
	if runtime.GOOS == "windows" {
		return
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}
