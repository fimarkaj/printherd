package main

import (
	"errors"
	"io/fs"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"go.bug.st/serial"

	"github.com/fimarkaj/printherd/internal/config"
	"github.com/fimarkaj/printherd/internal/discovery"
	"github.com/fimarkaj/printherd/internal/printer"
)

func TestExplainPort(t *testing.T) {
	cause := errors.New("technical text")
	for _, c := range []struct {
		code serial.PortErrorCode
		want string
	}{
		{serial.PermissionDenied, "dialout group"},
		{serial.PortBusy, "in use by another program"},
		{serial.InvalidSerialPort, "technical text"},
		{-1, "technical text"},
	} {
		err := explainPort("/dev/ttyACM0", c.code, cause)
		var pe *printer.PortError
		if !errors.As(err, &pe) || !strings.Contains(pe.Msg, c.want) || !strings.Contains(pe.Msg, "/dev/ttyACM0") {
			t.Errorf("code %d: %v, want a plain message with %q and the port", c.code, err, c.want)
		}
		if !errors.Is(err, cause) {
			t.Errorf("code %d: the cause is lost", c.code)
		}
	}
	// A port that is gone is an unplugged printer, not a port problem.
	for _, err := range []error{explainPort("x", serial.PortNotFound, cause), explainPort("x", -1, fs.ErrNotExist)} {
		var pe *printer.PortError
		if errors.As(err, &pe) {
			t.Errorf("missing port explained as %q", pe.Msg)
		}
	}
	if _, err := openSerial(filepath.Join(t.TempDir(), "no-port")); err == nil {
		t.Error("a missing port opened")
	}
}

func TestNoPrintersIsLoggedOnce(t *testing.T) {
	b := logTo(t)
	f := newFleet()
	defer f.closeAll()
	cfg, _ := config.Load(t.TempDir())
	count := func() int { return strings.Count(b.String(), "no printers found") }
	f.sync(cfg, nil, nil)
	f.sync(cfg, nil, nil)
	if count() != 1 {
		t.Errorf("logged %d times, want once: %s", count(), b)
	}
	f.keys["K"] = "P01" // known already, so no actor starts
	f.sync(cfg, []discovery.Device{{Key: "K", DevPath: "/dev/ttyACM0"}}, nil)
	f.sync(cfg, nil, nil)
	if count() != 2 {
		t.Errorf("logged %d times after the last printer left, want twice", count())
	}
}

func TestVersion(t *testing.T) {
	mod := func(v string, kv ...string) *debug.BuildInfo {
		i := &debug.BuildInfo{Main: debug.Module{Version: v}}
		for n := 0; n < len(kv); n += 2 {
			i.Settings = append(i.Settings, debug.BuildSetting{Key: kv[n], Value: kv[n+1]})
		}
		return i
	}
	const rev = "0123456789abcdef0123"
	for _, c := range []struct {
		info *debug.BuildInfo
		want string
	}{
		{nil, "dev"},
		{mod(""), "dev"},
		{mod("(devel)"), "dev"},
		{mod("v1.2.3", "vcs.revision", rev), "v1.2.3"},
		{mod("(devel)", "vcs.revision", rev), "dev-0123456789ab"},
		{mod("(devel)", "vcs.revision", rev, "vcs.modified", "true"), "dev-0123456789ab+dirty"},
	} {
		if got := versionFrom(c.info); got != c.want {
			t.Errorf("versionFrom(%+v) = %q, want %q", c.info, got, c.want)
		}
	}
	old := version
	defer func() { version = old }()
	version = "v9.9.9"
	if got := buildVersion(); got != "v9.9.9" {
		t.Errorf("buildVersion() = %q, want the one from -ldflags", got)
	}
	if o, err := parseFlags([]string{"-version"}); err != nil || !o.version {
		t.Errorf("-version: %+v, %v", o, err)
	}
}
