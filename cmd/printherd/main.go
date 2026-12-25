// Command printherd runs the print farm controller.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.bug.st/serial"

	"github.com/fimarkaj/printherd/internal/config"
	"github.com/fimarkaj/printherd/internal/discovery"
	"github.com/fimarkaj/printherd/internal/library"
	"github.com/fimarkaj/printherd/internal/printer"
	"github.com/fimarkaj/printherd/internal/sim"
	"github.com/fimarkaj/printherd/internal/web"
	"github.com/fimarkaj/printherd/internal/web/auth"
)

// version is set at build time with -ldflags "-X main.version=v1.2.3".
// Without it, buildVersion looks at what the Go toolchain recorded.
var version string

// buildVersion is the version shown by -version, in the log and in Settings.
func buildVersion() string {
	if version != "" {
		return version
	}
	info, _ := debug.ReadBuildInfo()
	return versionFrom(info)
}

// versionFrom is the version of a build without -ldflags: the module's
// version, else "dev" with the commit it was built from, else "dev".
func versionFrom(info *debug.BuildInfo) string {
	if info == nil {
		return "dev"
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	var rev, dirty string
	for _, s := range info.Settings {
		switch {
		case s.Key == "vcs.revision":
			rev = s.Value
		case s.Key == "vcs.modified" && s.Value == "true":
			dirty = "+dirty"
		}
	}
	if rev == "" {
		return "dev"
	}
	return "dev-" + rev[:min(len(rev), 12)] + dirty
}

// baudRate is the MK3's USB serial speed.
const baudRate = 115200

// shutdownTimeout bounds how long open HTTP requests (an upload, say) may
// hold up shutdown.
const shutdownTimeout = 5 * time.Second

// stagingDelay is how long a staged copy is kept after the last job
// printing from it ends.
const stagingDelay = time.Hour

// libraryProbeInterval is how often the library checks that its file system
// still answers (library.Watch).
const libraryProbeInterval = 15 * time.Second

type options struct {
	// settings holds config.json, on the Pi's own disk.
	settings string
	// library is the G-code library: a normal folder on the Pi or, with
	// libraryShare, the mount point of a network share.
	library      string
	libraryShare bool
	// staging holds the copies prints run from, in RAM.
	staging string
	listen  string
	sim     int
	// simPrefix names the simulated printers: <prefix>01, <prefix>02, ...
	// Two sims linked to each other need different prefixes, because
	// printer names are unique across linked Pis.
	simPrefix string
	// serialLog logs every line to and from every printer.
	serialLog bool
	// port, if set, is the serial port of the one real printer to run,
	// named P01, instead of discovering printers on USB.
	port string
	// version prints the version and exits.
	version bool
	// onListen, if set, is called with the HTTP address once it listens.
	// Tests use it to find a ":0" port.
	onListen func(net.Addr)
	// wrapListener, if set, wraps the HTTP listener. Tests use it to make
	// the server fail.
	wrapListener func(net.Listener) net.Listener
}

func main() {
	o, err := parseFlags(os.Args[1:])
	if err != nil {
		// parseFlags has already printed the error.
		os.Exit(2)
	}
	if o.version {
		fmt.Println("printherd", buildVersion())
		return
	}

	// Logs go to stdout for journald. The printer actors log their state
	// changes through the default logger.
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, nil)))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, o); err != nil {
		slog.Error("exit", "err", err)
		os.Exit(1)
	}
}

func parseFlags(args []string) (options, error) {
	var o options
	fs := flag.NewFlagSet("printherd", flag.ContinueOnError)
	fs.StringVar(&o.settings, "settings-dir", "/var/lib/printherd", "settings directory (config.json), on the Pi")
	fs.StringVar(&o.library, "library-dir", "/var/lib/printherd/library", "G-code library: a folder on the Pi, created when missing")
	fs.BoolVar(&o.libraryShare, "library-share", false, "-library-dir is the mount point of a network share: use it only while the share is mounted, and never create it")
	fs.StringVar(&o.staging, "staging-dir", "/run/printherd", "RAM-backed directory for the copies prints run from")
	fs.StringVar(&o.listen, "listen", ":8080", "HTTP listen address")
	fs.IntVar(&o.sim, "sim", 0, "run N simulated printers instead of real ones")
	fs.StringVar(&o.simPrefix, "sim-prefix", "SIM", "name simulated printers <prefix>01, <prefix>02, ... (use different prefixes for two linked sims)")
	fs.StringVar(&o.port, "port", "", "run one real printer, named P01, on this serial port (e.g. /dev/ttyACM0 or COM5) instead of discovering printers")
	fs.BoolVar(&o.serialLog, "serial-log", false, "log every line sent to and received from each printer (for hardware tests; very verbose)")
	fs.BoolVar(&o.version, "version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return o, err // already printed, with the usage
	}
	dirGiven := false
	fs.Visit(func(f *flag.Flag) { dirGiven = dirGiven || f.Name == "library-dir" })
	if o.libraryShare && (!dirGiven || o.library == "") {
		err := errors.New("-library-share needs -library-dir: give the folder where the network share is mounted")
		fmt.Fprintln(fs.Output(), err)
		return o, err
	}
	return o, nil
}

func run(ctx context.Context, o options) error {
	if o.sim < 0 || o.sim > 99 {
		return fmt.Errorf("-sim %d: want 0..99", o.sim)
	}
	if o.sim > 0 && o.port != "" {
		return errors.New("-sim and -port cannot be used together")
	}
	slog.Info("printherd starting", "version", buildVersion(), "settings", o.settings, "library", o.library,
		"staging", o.staging, "listen", o.listen, "sim", o.sim, "port", o.port)

	if o.sim > 0 {
		// Simulation is a dev mode: create the dirs so a fresh checkout
		// works. On the Pi systemd creates the settings and staging dirs.
		// The library creates its own folder, unless it is a share.
		for _, d := range []string{o.settings, o.staging} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				slog.Warn("cannot create dir", "dir", d, "err", err)
			}
		}
	}
	cfg, err := config.Load(o.settings)
	if err != nil {
		slog.Warn("config", "err", err)
	}
	if up := cfg.Upgraded(); len(up) > 0 {
		// Once ever: the settings are now in config.json.
		slog.Warn("these new settings are on, because this version was installed over one that always worked that way; an admin can switch them off in Settings", "settings", strings.Join(up, ", "))
	}
	if cfg.StorageMissing() {
		slog.Warn("settings storage missing: settings are kept in memory only", "dir", o.settings)
	}
	lib := newLibrary(o, isMountPoint)
	if err := lib.Available(); err != nil {
		slog.Warn("library offline: uploads and Start are refused", "dir", o.library, "err", err)
	}
	// Nothing is being uploaded yet, so every unfinished upload is a leftover.
	if err := lib.ClearUploads(); err != nil {
		slog.Warn("cannot remove unfinished uploads", "dir", o.library, "err", err)
	}
	go lib.Watch(ctx, libraryProbeInterval)
	// No job is running yet, so every copy in staging is a leftover.
	if err := lib.ClearStaging(); err != nil {
		slog.Warn("cannot empty the staging dir: Start may fail", "dir", o.staging, "err", err)
	}

	// Listen before opening any printer port: opening a port resets the
	// printer, and a program that cannot serve would only restart and
	// reset them again.
	ln, err := net.Listen("tcp", o.listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	slog.Info("dashboard listening", "addr", ln.Addr().String())
	if o.wrapListener != nil {
		ln = o.wrapListener(ln)
	}

	f := newFleet()
	if o.serialLog {
		slog.Warn("serial log on: every line to and from each printer is logged")
		f.opts = append(f.opts, printer.WithSerialLog())
	}
	defer f.closeAll()
	// Cancelled before closeAll runs, on every way out, so discovery stops
	// and closeAll does not wait for it forever.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The installer reads this file before it restarts the service. It is
	// written only now that the port is ours, and it stops before closeAll,
	// so closing the printers does not empty it.
	busy := newBusyFile(o.staging)
	defer busy.stop()
	go busy.keep(ctx, busyRetry)

	// done ends every live dashboard stream before the HTTP shutdown, which
	// would otherwise wait for them.
	done := make(chan struct{})
	var srv *web.Server
	apiKey := func() string {
		var k string
		cfg.View(func(c *config.Config) { k = c.APIKey })
		return k
	}
	api := web.NewAPI(lib, apiKey, func(name string) bool { return srv.HasPrinter(name) },
		// PrusaSlicer's "upload and print" starts an idle printer at once,
		// if an admin allows it.
		web.WithStart(func(name, file string) error { return srv.StartUpload(name, file) }),
		// A printer's old names keep working in PrusaSlicer URLs.
		web.WithResolver(func(name string) (string, bool) { return srv.Resolve(name) }))
	login := auth.New(cfg)
	login.Version = buildVersion()
	srv = web.New(web.Deps{
		Library: lib,
		Config:  cfg,
		API:     api,
		// The same key lets a main Pi show and control this Pi's printers
		// (the link API), and is checked before forwarding PrusaSlicer
		// uploads to a linked Pi.
		APIKey: apiKey,
		Auth:   login,
		Done:   done,
		// The API's printer check (srv.HasPrinter) follows renames by
		// itself; this only records them.
		OnRename: func(id, oldName, newName string) {
			busy.rename(id, newName)
			slog.Info("printer renamed", "printer", id, "from", oldName, "to", newName)
		},
	})
	f.onAdd = func(name string, p *printer.Printer) {
		srv.AddPrinter(name, p)
		busy.watch(name, p)
	}

	if code := login.SetupCode(); code != "" {
		if o.sim > 0 {
			fmt.Printf("\n  No admin password yet. Open the dashboard and type this setup code:\n\n      %s\n\n", code)
		} else {
			slog.Warn("no admin password yet: open the dashboard and type this setup code to set one. It works once, and changes at every start", "setup_code", code)
		}
	}

	hs := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		// No read or write timeout: uploads of large G-code files and
		// live-update streams run for as long as they need. internal/web
		// ends uploads that stall or crawl.
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- hs.Serve(ln) }()

	startPrinters(ctx, o, f, cfg, discovery.Scan, openSerial)
	if o.onListen != nil {
		o.onListen(ln.Addr())
	}

	// A server that stopped by itself is an error: run returns it, main
	// exits non-zero and systemd restarts the service.
	var runErr error
	select {
	case <-ctx.Done():
	case err := <-serveErr:
		runErr = fmt.Errorf("http server stopped: %w", err)
		slog.Error("http server stopped", "err", err)
	}
	cancel()
	slog.Info("shutting down")
	close(done)
	sctx, scancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer scancel()
	if err := hs.Shutdown(sctx); err != nil {
		slog.Warn("http shutdown", "err", err)
	}
	return runErr
}

// startPrinters adds the printer actors: o.sim simulated printers, the one
// real printer on o.port, or else every printer discovery finds with scan.
func startPrinters(ctx context.Context, o options, f *fleet, cfg *config.Config, scan func() ([]discovery.Device, error), openPath func(string) (io.ReadWriteCloser, error)) {
	switch {
	case o.sim > 0:
		for i := 1; i <= o.sim; i++ {
			sp := sim.New(sim.Options{Forget: true})
			f.add(fmt.Sprintf("%s%02d", cmp.Or(o.simPrefix, "SIM"), i), sp.Open)
		}
	case o.port != "":
		slog.Info("using one printer on a fixed port; discovery is off", "printer", "P01", "port", o.port)
		f.add("P01", func() (io.ReadWriteCloser, error) { return openPath(o.port) })
	default:
		f.discover(ctx, cfg, scan, openPath)
	}
}

// newLibrary opens the G-code library and logs which mode it is in. By
// default it is a normal folder on the Pi. With -library-share the library
// dir must be a mount point: while the share is not mounted the dir is an
// empty folder on the Pi's own disk, and an upload saved there would never
// reach the share. The library checks the mount on every operation, so the
// dashboard shows "Library offline" while it is down and recovers by itself
// when the OS mounts it again. Prints run from copies staged in the staging
// dir.
func newLibrary(o options, isMount func(string) (bool, error)) *library.Library {
	staging := library.Staging(o.staging, stagingDelay)
	mounted, err := isMount(o.library)
	if !o.libraryShare {
		slog.Info("library is a local folder", "dir", o.library)
		if (err == nil && mounted) || underMountDir(o.library) {
			slog.Warn("the library folder looks like the mount point of a share or another disk, but -library-share is not set: whenever nothing is mounted there, G-code is saved on the Pi's own disk. Add -library-share if the folder must be mounted",
				"dir", o.library)
		}
		return library.New(o.library, staging)
	}
	slog.Info("library is a network share", "dir", o.library)
	if err == nil && !mounted {
		slog.Error("library dir is not a mount point: is the share mounted? The library stays offline until it is; nothing is written to the Pi's disk",
			"dir", o.library)
	}
	return library.New(o.library, staging, library.RequireMount(isMount))
}

// underMountDir reports whether dir is in a place where other disks and
// shares are usually mounted.
func underMountDir(dir string) bool {
	dir = path.Clean(filepath.ToSlash(dir))
	return strings.HasPrefix(dir, "/mnt/") || strings.HasPrefix(dir, "/media/")
}

// openSerial opens a real printer port at 115200 8N1. Opening resets the
// printer (DTR toggle); the printer actor waits for "start".
func openSerial(path string) (io.ReadWriteCloser, error) {
	port, err := serial.Open(path, &serial.Mode{
		BaudRate: baudRate,
		DataBits: 8,
		Parity:   serial.NoParity,
		StopBits: serial.OneStopBit,
	})
	if err != nil {
		var pe *serial.PortError
		if errors.As(err, &pe) {
			return nil, explainPort(path, pe.Code(), err)
		}
		return nil, explainPort(path, -1, err)
	}
	return port, nil
}

// explainPort says in plain words why the port at path did not open; code
// is the serial library's, or -1. A port that is not there stays as it is:
// the printer was unplugged a moment ago, and its card says so.
func explainPort(path string, code serial.PortErrorCode, err error) error {
	switch {
	case code == serial.PortNotFound || errors.Is(err, fs.ErrNotExist):
		return err
	case code == serial.PermissionDenied:
		return &printer.PortError{Err: err, Msg: "No permission to use the printer's port " + path +
			". The user that runs printherd must be in the dialout group."}
	case code == serial.PortBusy:
		return &printer.PortError{Err: err, Msg: "The printer's port " + path +
			" is in use by another program. Close that program; printherd tries again by itself."}
	}
	return &printer.PortError{Err: err, Msg: "Cannot open the printer's port " + path + ": " + err.Error()}
}

// fleet holds the running printer actors, by name.
type fleet struct {
	mu       sync.Mutex
	printers map[string]*printer.Printer
	// devPaths maps a printer key to the device it is on now. It changes
	// as printers are replugged; an absent key means unplugged.
	devPaths map[string]string
	// keys maps a printer key to its actor's name.
	keys map[string]string
	wg   sync.WaitGroup
	// onAdd, if set, is called with every new actor (the dashboard).
	onAdd func(name string, p *printer.Printer)
	// opts are passed to every new actor.
	opts []printer.Option
	// saidNone: the log already says that no printer is connected. Only
	// sync touches it.
	saidNone bool
}

func newFleet() *fleet {
	return &fleet{
		printers: map[string]*printer.Printer{},
		devPaths: map[string]string{},
		keys:     map[string]string{},
	}
}

func (f *fleet) add(name string, open func() (io.ReadWriteCloser, error)) *printer.Printer {
	p := printer.New(name, open, f.opts...)
	f.mu.Lock()
	f.printers[name] = p
	onAdd := f.onAdd
	f.mu.Unlock()
	slog.Info("printer added", "printer", name)
	if onAdd != nil {
		onAdd(name, p)
	}
	return p
}

// discover scans USB every 3 s in the background. A newly seen printer
// gets a name from cfg and an actor; a known one only has its device path
// updated, and the actor finds it on its next connection attempt. Actors
// are never stopped for an unplugged printer, so a job's link loss stays
// visible as connection_lost.
func (f *fleet) discover(ctx context.Context, cfg *config.Config, scan func() ([]discovery.Device, error), openPath func(string) (io.ReadWriteCloser, error)) {
	devs := discovery.Watch(ctx, discovery.Interval, scan, func(err error) {
		slog.Warn("usb scan failed", "err", err)
	})
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		for list := range devs {
			f.sync(cfg, list, openPath)
		}
	}()
}

func (f *fleet) sync(cfg *config.Config, list []discovery.Device, openPath func(string) (io.ReadWriteCloser, error)) {
	if len(list) == 0 && !f.saidNone {
		msg := "no printers found on USB: connect one to the Pi with a USB cable; it is found by itself"
		if runtime.GOOS != "linux" {
			msg = "no printers found: printers are searched for on Linux only; use -port for one printer, or -sim"
		}
		slog.Warn(msg)
	}
	f.saidNone = len(list) == 0
	seen := map[string]string{}
	for _, d := range list {
		seen[d.Key] = d.DevPath
	}

	f.mu.Lock()
	var added []discovery.Device
	for key, path := range seen {
		if old, ok := f.devPaths[key]; !ok || old != path {
			slog.Info("usb printer found", "key", key, "dev", path)
		}
		if _, ok := f.keys[key]; !ok {
			for _, d := range list {
				if d.Key == key {
					added = append(added, d)
				}
			}
		}
	}
	for key, path := range f.devPaths {
		if _, ok := seen[key]; !ok {
			slog.Info("usb printer gone", "key", key, "dev", path)
		}
	}
	f.devPaths = seen
	f.mu.Unlock()

	sort.Slice(added, func(i, j int) bool { return added[i].USBPortPath < added[j].USBPortPath })
	for _, d := range added {
		name, created, err := cfg.PrinterName(d.Key)
		if err != nil {
			slog.Warn("printer name not saved", "key", d.Key, "name", name, "err", err)
		}
		if created {
			slog.Info("new printer named", "key", d.Key, "name", name, "serial", d.SerialNumber, "usb_port", d.USBPortPath)
		}
		key := d.Key
		f.mu.Lock()
		f.keys[key] = name
		f.mu.Unlock()
		f.add(name, func() (io.ReadWriteCloser, error) {
			f.mu.Lock()
			path, ok := f.devPaths[key]
			f.mu.Unlock()
			if !ok {
				return nil, errors.New("printer not plugged in")
			}
			return openPath(path)
		})
	}
}

// closeAll stops discovery's consumer and every actor, closing their ports.
func (f *fleet) closeAll() {
	f.wg.Wait()
	f.mu.Lock()
	ps := make([]*printer.Printer, 0, len(f.printers))
	for _, p := range f.printers {
		ps = append(ps, p)
	}
	f.mu.Unlock()

	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for _, p := range ps {
			wg.Add(1)
			go func() {
				defer wg.Done()
				p.Close()
			}()
		}
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		slog.Info("shutdown complete", "printers", len(ps))
	case <-time.After(10 * time.Second):
		slog.Warn("shutdown timed out waiting for printers")
	}
}
