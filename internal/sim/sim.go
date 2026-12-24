// Package sim is a fake Prusa MK3 for tests. It speaks the stock firmware's
// line protocol over an in-memory pipe and injects faults on demand, so the
// rest of the program can be tested without hardware.
//
// A Printer is the device; Open plugs a host into it and returns the host's
// end of the link as an io.ReadWriteCloser, just like opening the serial
// port. Opening resets the firmware state the way the DTR toggle does.
package sim

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fimarkaj/printherd/internal/marlin"
)

// ErrPortBusy is returned by Open while another host holds the link.
var ErrPortBusy = errors.New("sim: port already open")

// garbage is the line EmitGarbage sends: line noise with no newline in it.
const garbage = "\x00\xff\x13\x8fZ#~\xfe"

// Options configures a Printer. The zero value is a usable MK3 in real time.
type Options struct {
	// Ambient is the room temperature heaters start at and cool toward.
	// Default 22.
	Ambient float64
	// HeatRate is how many degrees a heater moves toward its target per
	// firmware second. Default 2.
	HeatRate float64
	// Second is the length of one firmware second: the unit for M155 S<n>,
	// HeatRate and the once-a-second report while M109/M190 wait. Tests
	// shrink it to run fast. Default time.Second.
	Second time.Duration
	// BusyInterval is the gap between "echo:busy: <reason>" keepalives
	// while Busy is in effect. Default 2 firmware seconds.
	BusyInterval time.Duration
	// BootDelay is how long after Open the firmware takes to print "start".
	// Anything the host sends before then is lost, as on a real reset.
	BootDelay time.Duration
	// BootLines are extra lines printed right after "start".
	BootLines []string
	// PrusaWaitLoop makes M109/M190 waits report the way the MK3's wait
	// loop does, "T:150.2 E:0 W:?" once a second, with no targets, and
	// holds back M155 auto-reports until the wait ends.
	PrusaWaitLoop bool
	// PauseDelay is how long M601 takes before it pauses: the firmware
	// first finishes the moves already planned, sending
	// "echo:busy: processing", and only then sends M601's ok and
	// "//action:paused". Default 0, at once.
	PauseDelay time.Duration
	// Forget keeps no record of the commands that ran, so Received returns
	// nothing. For a simulator that runs for long, such as with -sim: the
	// record grows with every line of every print.
	Forget bool
	// LegacyActions writes host actions the way firmware up to 3.13 does,
	// "// action:pause", instead of 3.14's "//action:pause".
	LegacyActions bool
}

// Status is a snapshot of the simulated printer.
type Status struct {
	Connected                            bool
	Nozzle, NozzleTarget, Bed, BedTarget float64
	LastLine                             int
	AutoReport                           time.Duration // 0 when off
	Paused                               bool
	// FilamentChange is true from RunOut until FinishFilamentChange.
	FilamentChange bool
}

// Printer is one simulated MK3. Its methods are safe for concurrent use.
type Printer struct {
	ambient, heatRate float64
	second, tick      time.Duration
	busyInterval      time.Duration
	bootDelay         time.Duration
	bootLines         []string
	prusaWaitLoop     bool
	pauseDelay        time.Duration
	legacyActions     bool

	mu  sync.Mutex
	cur *session // nil when unplugged

	// Physical state; survives a reset.
	nozzle, bed     float64
	sdDone, sdTotal int64

	// Fault switches; survive a reset.
	corrupt int
	dropOK  int

	// frozen is a hung firmware: it reads nothing and says nothing.
	// Cleared by Open and Restart.
	frozen bool
	// stopped is a firmware halted by a safety error (Shutdown). It keeps
	// the printer from running anything until the next Open or Restart.
	stopped bool
	// bootGen tells a scheduled boot whether a newer reset replaced it.
	bootGen int

	// Firmware state; reset by Open.
	booted                  bool
	held                    []string // received, not yet processed
	lastStep                time.Time
	nozzleTarget, bedTarget float64
	lastN                   int
	autoReport              time.Duration
	nextReport              time.Time
	paused                  bool
	pauseAt                 time.Time // an M601 still finishing planned moves; zero when none
	pausedAtN               int       // the line M601 paused at; M602 rewinds to the one after
	filamentChange          bool      // an M600 waiting for the user (RunOut)
	savedNozzle             float64   // nozzle target when M601 paused
	waitFor                 heater
	nextWaitReport          time.Time
	// resuming is set while M602 reheats the nozzle: the wait reports in
	// the short "T:.. E:0 W:?" form and ends with "//action:resumed".
	resuming            bool
	busyUntil, nextBusy time.Time
	busyReason          string
	received            []string
	forget              bool // Options.Forget
}

type heater int

const (
	noHeater heater = iota
	nozzleHeater
	bedHeater
)

// New returns a powered-on printer with nothing plugged in.
func New(opts Options) *Printer {
	p := &Printer{
		ambient:      opts.Ambient,
		heatRate:     opts.HeatRate,
		second:       opts.Second,
		busyInterval: opts.BusyInterval,
		bootDelay:    opts.BootDelay,
		bootLines:    opts.BootLines,

		prusaWaitLoop: opts.PrusaWaitLoop,
		pauseDelay:    opts.PauseDelay,
		forget:        opts.Forget,
		legacyActions: opts.LegacyActions,
	}
	if p.ambient == 0 {
		p.ambient = 22
	}
	if p.heatRate == 0 {
		p.heatRate = 2
	}
	if p.second <= 0 {
		p.second = time.Second
	}
	if p.busyInterval <= 0 {
		p.busyInterval = 2 * p.second
	}
	p.tick = max(p.second/10, time.Millisecond)
	p.nozzle, p.bed = p.ambient, p.ambient
	return p
}

// Open plugs a host in and returns its end of the link. The printer resets:
// line numbers, heater targets, auto-report and pause are cleared, and
// "start" is sent after BootDelay. Its signature fits a printer's open func.
func (p *Printer) Open() (io.ReadWriteCloser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cur != nil {
		return nil, ErrPortBusy
	}
	hostEnd, devEnd := net.Pipe()
	s := &session{p: p, dev: devEnd, done: make(chan struct{}), outSig: make(chan struct{}, 1)}
	p.cur = s
	p.resetLocked()

	lines := make(chan string, 16)
	go s.readLoop(lines)
	go s.writeLoop()
	go p.run(s, lines)
	p.scheduleBootLocked()
	return &conn{host: hostEnd, s: s}, nil
}

// resetLocked clears the firmware state the way a reset does.
func (p *Printer) resetLocked() {
	p.booted = false
	p.frozen = false
	p.stopped = false
	p.held = nil
	p.lastStep = time.Now()
	p.nozzleTarget, p.bedTarget = 0, 0
	p.lastN = 0
	p.autoReport = 0
	p.paused = false
	p.pauseAt = time.Time{}
	p.filamentChange = false
	p.savedNozzle = 0
	p.waitFor = noHeater
	p.resuming = false
	p.busyUntil = time.Time{}
	p.received = nil
	p.bootGen++
}

// scheduleBootLocked prints "start" after BootDelay, unless the session
// ends or another reset comes first.
func (p *Printer) scheduleBootLocked() {
	if p.bootDelay <= 0 {
		p.bootLocked()
		return
	}
	s, gen := p.cur, p.bootGen
	time.AfterFunc(p.bootDelay, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.cur == s && p.bootGen == gen {
			p.bootLocked()
		}
	})
}

// Restart reboots the firmware without the host reopening the port, as a
// power cycle or a watchdog reset does: the firmware state is cleared,
// anything received during BootDelay is lost, and then it says "start" on
// the same link. Nothing happens if no host is plugged in.
func (p *Printer) Restart() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cur == nil {
		return
	}
	p.resetLocked()
	p.scheduleBootLocked()
}

// RestartMissingStart reboots the firmware like Restart, but the host never
// sees a clean "start": the firmware prints lines instead (a garbled
// "start", boot-only host actions such as "//action:dump_available", or
// nothing at all) at once, and then takes commands. Line numbers, targets
// and auto-report are reset, so the next numbered line the host sends draws
// "Line Number is not Last Line Number+1, Last Line: 0" and "Resend: 1".
func (p *Printer) RestartMissingStart(lines ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cur == nil {
		return
	}
	p.resetLocked()
	p.booted = true
	p.send(lines...)
}

// Freeze hangs the firmware: from now on it processes nothing and sends
// nothing, not even auto-reports, until the next Open or Restart.
func (p *Printer) Freeze() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.frozen = true
}

func (p *Printer) bootLocked() {
	p.booted = true
	p.send("start")
	for _, l := range p.bootLines {
		p.send(l)
	}
}

// Shutdown is a safety stop by the firmware (MINTEMP, MAXTEMP, thermal
// runaway): it prints "Error:" + reason and then, as Stop() does, "Error:
// Printer stopped due to errors. Supervision required." Queued commands
// are lost, the heaters go off, and from then on every command except
// M105, M110 and M155 is refused with an Error line and an ok (the real
// firmware wants M999). No "//action:cancel" is sent. A reset (Open or
// Restart) clears it.
func (p *Printer) Shutdown(reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cur == nil {
		return
	}
	p.held = nil
	p.waitFor, p.resuming = noHeater, false
	p.busyUntil = time.Time{}
	p.nozzleTarget, p.bedTarget = 0, 0
	p.stopped = true
	p.send("Error:"+reason, "Error:Printer stopped due to errors. Supervision required.")
}

// Recover ends a Shutdown without a reset, as if the cause had gone and the
// firmware accepted commands again.
func (p *Printer) Recover() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = false
}

// Status returns a snapshot of the printer.
func (p *Printer) Status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Status{
		Connected:    p.cur != nil,
		Nozzle:       p.nozzle,
		NozzleTarget: p.nozzleTarget,
		Bed:          p.bed,
		BedTarget:    p.bedTarget,
		LastLine:     p.lastN,
		AutoReport:   p.autoReport,
		Paused:       p.paused,

		FilamentChange: p.filamentChange,
	}
}

// Received returns every command accepted since the last Open, in order,
// without line numbers or checksums.
func (p *Printer) Received() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.received...)
}

// SetSDPrint makes M27 report a print from the printer's own SD card at
// done of total bytes. total 0 means no SD print.
func (p *Printer) SetSDPrint(done, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sdDone, p.sdTotal = done, total
}

// CorruptNext makes the next n numbered lines fail their checksum, as if
// they were garbled on the wire, so each draws an error and a resend.
func (p *Printer) CorruptNext(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.corrupt += n
}

// DropNextOK swallows the next "ok" the printer would send. The command
// itself still runs. Each call drops one more.
func (p *Printer) DropNextOK() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dropOK++
}

// EmitGarbage sends one line of binary noise now.
func (p *Printer) EmitGarbage() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.send(garbage)
}

// Busy keeps the printer busy for d starting now: it sends
// "echo:busy: <reason>" right away and every BusyInterval, and holds any
// command it receives until d has passed. The firmware's reasons include
// "processing" (the default when reason is ""), "paused for user" and
// "paused for input".
func (p *Printer) Busy(d time.Duration, reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cur == nil {
		return
	}
	now := time.Now()
	p.busyUntil = now.Add(d)
	p.nextBusy = now.Add(p.busyInterval)
	if reason == "" {
		reason = "processing"
	}
	p.busyReason = reason
	p.send("echo:busy: " + reason)
}

// Say sends one line to the host now, as the firmware would, without
// changing any state.
func (p *Printer) Say(line string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.send(line)
}

// KnobPause is Pause chosen on the LCD knob during a USB print. Like the
// real firmware, the printer only sends "//action:pause" and leaves the
// pausing to the host.
func (p *Printer) KnobPause() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.action("pause")
}

// KnobResume is Resume chosen on the knob after a USB print was paused
// with M601 (firmware 3.14): the printer sends "//action:resume" and waits
// for the host's M602.
func (p *Printer) KnobResume() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.action("resume")
}

// KnobCancel is Stop chosen on the knob during a USB print; see KnobStop.
func (p *Printer) KnobCancel() { p.KnobStop() }

// KnobStop chooses Stop print on the LCD. See stopLocked.
func (p *Printer) KnobStop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopLocked(false)
}

// RunOut triggers the filament sensor during a USB print, as stock
// firmware 3.14 handles it: it notifies the host, rewinds the host to the
// line after the last one it ran ("Resend: n" and ok; anything received
// and not run is flushed), then runs M600, which sends "//action:paused"
// and waits for the user, sending "echo:busy: paused for user", until
// FinishFilamentChange. Commands sent meanwhile wait.
func (p *Printer) RunOut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cur == nil {
		return
	}
	p.held = nil
	p.send(p.actionLine("notification Filament runout detected!"))
	p.send(fmt.Sprintf("Resend: %d", p.lastN+1))
	p.ok()
	p.action("paused")
	p.filamentChange = true
	p.busyReason = "paused for user"
	p.nextBusy = time.Now().Add(p.busyInterval)
	p.send("echo:busy: paused for user")
}

// FinishFilamentChange is the user loading new filament and confirming
// on the printer: M600 ends, the printer sends "//action:resumed" and
// carries on with the commands it holds.
func (p *Printer) FinishFilamentChange() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.filamentChange {
		return
	}
	p.filamentChange = false
	p.action("resumed")
}

func (p *Printer) actionLine(a string) string {
	if p.legacyActions {
		return "// action:" + a
	}
	return "//action:" + a
}

func (p *Printer) action(name string) { p.send(p.actionLine(name)) }

// stopLocked stops the print as Prusa-Firmware's print_stop does (Stop on
// the LCD, or M603): commands received but not yet run are dropped, each
// with an ok and its line number counted (cmdqueue_reset); any heater wait
// ends; heaters and fan go off; pause and the saved print are cleared; and
// "//action:cancel" is sent. ackRunning adds an ok for the command being
// run (M603 itself). The oks and the action line go out in one write, as
// the firmware prints them back to back.
func (p *Printer) stopLocked(ackRunning bool) {
	var out []string
	okLine := func() {
		if p.dropOK > 0 {
			p.dropOK--
			return
		}
		out = append(out, "ok")
	}
	if ackRunning {
		okLine()
	}
	for _, l := range p.held {
		if n, ok := p.lineNumberLocked(l); ok {
			p.lastN = n
			okLine()
		}
	}
	p.held = nil
	p.waitFor, p.resuming = noHeater, false
	p.busyUntil = time.Time{}
	p.nozzleTarget, p.bedTarget = 0, 0
	p.paused, p.savedNozzle, p.pauseAt, p.filamentChange = false, 0, time.Time{}, false
	p.send(append(out, p.actionLine("cancel"))...)
}

// lineNumberLocked returns the number of a line the firmware would accept
// next: numbered, N one past the last line, and a good checksum.
func (p *Printer) lineNumberLocked(raw string) (int, bool) {
	line := strings.TrimSpace(raw)
	star := strings.IndexByte(line, '*')
	if line == "" || line[0] != 'N' || star < 0 {
		return 0, false
	}
	body := line[:star]
	num, _, _ := strings.Cut(body[1:], " ")
	n, err := strconv.Atoi(num)
	sum, err2 := strconv.Atoi(strings.TrimSpace(line[star+1:]))
	if err != nil || err2 != nil || n != p.lastN+1 || sum != int(marlin.Checksum(body)) {
		return 0, false
	}
	return n, true
}

// Disconnect pulls the cable: from now on the host's reads and writes
// return io.EOF. A later Open plugs it back in.
func (p *Printer) Disconnect() {
	p.mu.Lock()
	s := p.cur
	p.mu.Unlock()
	if s != nil {
		s.dropped.Store(true)
		s.close()
	}
}

// run is the firmware loop for one session: it queues received lines,
// advances the heaters, and processes lines while nothing is blocking.
func (p *Printer) run(s *session, lines <-chan string) {
	t := time.NewTicker(p.tick)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case line, ok := <-lines:
			if !ok {
				return
			}
			p.mu.Lock()
			if p.cur == s && p.booted {
				p.held = append(p.held, line)
			}
			p.mu.Unlock()
		case now := <-t.C:
			p.mu.Lock()
			if p.cur == s {
				p.stepLocked(now)
			}
			p.mu.Unlock()
		}
		p.mu.Lock()
		if p.cur == s {
			for len(p.held) > 0 && !p.frozen && !p.blockedLocked(time.Now()) {
				line := p.held[0]
				p.held = p.held[1:]
				p.handleLocked(line)
			}
		}
		p.mu.Unlock()
	}
}

func (p *Printer) blockedLocked(now time.Time) bool {
	return p.waitFor != noHeater || now.Before(p.busyUntil) || !p.pauseAt.IsZero() || p.filamentChange
}

// stepLocked advances time to now: heaters, auto-report, busy keepalives
// and any M109/M190 wait.
func (p *Printer) stepLocked(now time.Time) {
	step := p.heatRate * float64(now.Sub(p.lastStep)) / float64(p.second)
	p.lastStep = now
	p.nozzle = p.approach(p.nozzle, p.nozzleTarget, step)
	p.bed = p.approach(p.bed, p.bedTarget, step)

	if p.autoReport > 0 && !now.Before(p.nextReport) && !((p.prusaWaitLoop || p.resuming) && p.waitFor != noHeater) {
		p.send(p.tempLine())
		p.nextReport = now.Add(p.autoReport)
	}
	if (now.Before(p.busyUntil) || p.filamentChange) && !now.Before(p.nextBusy) {
		p.send("echo:busy: " + p.busyReason)
		p.nextBusy = now.Add(p.busyInterval)
	}
	if !p.pauseAt.IsZero() && !now.Before(p.pauseAt) {
		p.pauseLocked()
	}
	if p.waitFor != noHeater {
		cur, tgt := p.nozzle, p.nozzleTarget
		if p.waitFor == bedHeater {
			cur, tgt = p.bed, p.bedTarget
		}
		if math.Abs(cur-tgt) <= 1 {
			p.waitFor = noHeater
			if p.resuming {
				p.resuming = false
				p.resumeLocked()
			}
			p.ok()
		} else if !now.Before(p.nextWaitReport) {
			if p.prusaWaitLoop || p.resuming {
				p.send(fmt.Sprintf("T:%.1f E:0 W:?", cur))
			} else {
				p.send(p.tempLine())
			}
			p.nextWaitReport = now.Add(p.second)
		}
	}
}

// approach moves cur one step toward tgt. A target below ambient (heater
// off) cools toward ambient.
func (p *Printer) approach(cur, tgt, step float64) float64 {
	tgt = max(tgt, p.ambient)
	if math.Abs(tgt-cur) <= step {
		return tgt
	}
	if tgt > cur {
		return cur + step
	}
	return cur - step
}

// handleLocked checks one received line the way Marlin 1.x does: line
// number first, then checksum. A rejected line gets an Error, a Resend for
// the expected line and an ok.
func (p *Printer) handleLocked(raw string) {
	line := strings.TrimSpace(raw)
	if line == "" {
		return
	}
	cmd := line
	if line[0] == 'N' {
		body := line
		// Like the firmware: the checksum covers everything before the
		// first '*'.
		star := strings.IndexByte(line, '*')
		if star >= 0 {
			body = line[:star]
		}
		num, rest, _ := strings.Cut(body[1:], " ")
		n, err := strconv.Atoi(num)
		if err != nil || (n != p.lastN+1 && !strings.Contains(rest, "M110")) {
			p.reject("Line Number is not Last Line Number+1")
			return
		}
		if star < 0 {
			p.reject("No Checksum with line number")
			return
		}
		sum, err := strconv.Atoi(strings.TrimSpace(line[star+1:]))
		corrupt := p.corrupt > 0
		if corrupt {
			p.corrupt--
		}
		if corrupt || err != nil || sum != int(marlin.Checksum(body)) {
			p.reject("checksum mismatch")
			return
		}
		p.lastN = n
		cmd = strings.TrimSpace(rest)
	} else if strings.ContainsRune(line, '*') {
		p.reject("No Line Number with checksum")
		return
	}
	p.exec(cmd)
}

func (p *Printer) reject(msg string) {
	p.send(fmt.Sprintf("Error:%s, Last Line: %d", msg, p.lastN))
	p.send(fmt.Sprintf("Resend: %d", p.lastN+1))
	p.ok()
}

// exec runs one accepted command and acknowledges it. Commands the sim
// does not model are acknowledged and otherwise ignored.
func (p *Printer) exec(cmd string) {
	f := strings.Fields(cmd)
	if len(f) == 0 {
		p.ok()
		return
	}
	if !p.forget {
		p.received = append(p.received, cmd)
	}
	if p.stopped {
		switch strings.ToUpper(f[0]) {
		case "M105", "M110", "M155":
		default:
			p.send("Error:Printer stopped due to errors. Fix the error and use M999 to restart.")
			p.ok()
			return
		}
	}
	now := time.Now()
	switch strings.ToUpper(f[0]) {
	case "M104":
		if v, ok := param(f, 'S'); ok {
			p.nozzleTarget = v
		}
	case "M140":
		if v, ok := param(f, 'S'); ok {
			p.bedTarget = v
		}
	case "M109", "M190":
		h, tgt := nozzleHeater, &p.nozzleTarget
		if strings.ToUpper(f[0]) == "M190" {
			h, tgt = bedHeater, &p.bedTarget
		}
		if v, ok := param(f, 'S'); ok {
			*tgt = v
		} else if v, ok := param(f, 'R'); ok {
			*tgt = v
		}
		if *tgt > p.ambient {
			p.waitFor = h
			p.nextWaitReport = now.Add(p.second)
			return // ok comes when the target is reached
		}
	case "M105":
		p.send("ok " + p.tempLine())
		return
	case "M155":
		if v, ok := param(f, 'S'); ok {
			p.autoReport = time.Duration(v * float64(p.second))
			p.nextReport = now.Add(p.autoReport)
		}
	case "M110":
		if v, ok := param(f, 'N'); ok {
			p.lastN = int(v)
		}
	case "M27":
		if p.sdTotal > 0 {
			p.send(fmt.Sprintf("SD printing byte %d/%d", p.sdDone, p.sdTotal))
		} else {
			p.send("Not SD printing")
		}
	case "M601":
		if p.paused || !p.pauseAt.IsZero() {
			break
		}
		p.pausedAtN = p.lastN
		if p.pauseDelay > 0 {
			// Finishing the planned moves first.
			p.pauseAt = now.Add(p.pauseDelay)
			p.busyUntil, p.busyReason = p.pauseAt, "processing"
			p.nextBusy = now.Add(p.busyInterval)
			return // ok comes with the pause
		}
		p.pauseLocked()
		return
	case "M603":
		// Prusa's stop print. The ok comes from cmdqueue_reset, before
		// "//action:cancel".
		p.stopLocked(true)
		return
	case "M602":
		if !p.paused {
			break
		}
		// lcd_resume_print: the nozzle is heated back to its temperature
		// before the pause first (in the MK3's wait loop, so no ok until it
		// is there); then the print resumes (see resumeLocked), then M602's
		// own ok.
		p.paused = false
		p.nozzleTarget = p.savedNozzle
		if p.nozzleTarget > p.ambient && math.Abs(p.nozzle-p.nozzleTarget) > 1 {
			p.waitFor, p.resuming = nozzleHeater, true
			p.nextWaitReport = now.Add(p.second)
			return
		}
		p.resumeLocked()
	}
	p.ok()
}

// pauseLocked ends an M601: ok, then the firmware parks, turns the
// nozzle heater off and says so.
func (p *Printer) pauseLocked() {
	p.pauseAt = time.Time{}
	p.paused = true
	p.savedNozzle, p.nozzleTarget = p.nozzleTarget, 0
	p.ok()
	p.action("paused")
}

// resumeLocked resumes a print paused by M601, once the nozzle is hot
// again: restore_print_file_state winds the line counter back to the line
// after the pause and asks for it, flushing anything received meanwhile;
// then "resumed". M602's own ok follows.
func (p *Printer) resumeLocked() {
	p.held = nil
	p.lastN = p.pausedAtN
	p.send(fmt.Sprintf("Resend: %d", p.lastN+1))
	p.ok()
	p.action("resumed")
}

// param returns the numeric value of the parameter starting with letter.
func param(fields []string, letter byte) (float64, bool) {
	for _, f := range fields[1:] {
		if len(f) > 1 && (f[0] == letter || f[0] == letter+'a'-'A') {
			v, err := strconv.ParseFloat(f[1:], 64)
			return v, err == nil
		}
	}
	return 0, false
}

func (p *Printer) ok() {
	if p.dropOK > 0 {
		p.dropOK--
		return
	}
	p.send("ok")
}

// tempLine formats temperatures the way the MK3 does for M105 and M155.
func (p *Printer) tempLine() string {
	power := func(cur, tgt float64) int {
		if tgt > cur {
			return 127
		}
		return 0
	}
	return fmt.Sprintf("T:%.1f /%.1f B:%.1f /%.1f T0:%.1f /%.1f @:%d B@:%d P:%.1f A:%.1f",
		p.nozzle, p.nozzleTarget, p.bed, p.bedTarget, p.nozzle, p.nozzleTarget,
		power(p.nozzle, p.nozzleTarget), power(p.bed, p.bedTarget), p.bed, p.ambient)
}

// send queues lines to the host on the current session, to be written
// together.
func (p *Printer) send(lines ...string) {
	if p.cur != nil && !p.frozen {
		p.cur.enqueue(lines...)
	}
}

// session is one plug-in of a host: the device end of the pipe plus the
// goroutines that read from and write to it.
type session struct {
	p       *Printer
	dev     net.Conn
	done    chan struct{}
	once    sync.Once
	dropped atomic.Bool

	outMu  sync.Mutex
	out    []string
	outSig chan struct{}
}

// enqueue never blocks, so the firmware loop cannot stall on a host that
// is slow to read.
func (s *session) enqueue(lines ...string) {
	s.outMu.Lock()
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	s.out = append(s.out, b.String())
	s.outMu.Unlock()
	select {
	case s.outSig <- struct{}{}:
	default:
	}
}

func (s *session) writeLoop() {
	for {
		select {
		case <-s.done:
			return
		case <-s.outSig:
		}
		s.outMu.Lock()
		batch := s.out
		s.out = nil
		s.outMu.Unlock()
		for _, line := range batch {
			if _, err := io.WriteString(s.dev, line); err != nil {
				s.close()
				return
			}
		}
	}
}

func (s *session) readLoop(lines chan<- string) {
	defer close(lines)
	r := bufio.NewReader(s.dev)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			s.close()
			return
		}
		select {
		case lines <- line:
		case <-s.done:
			return
		}
	}
}

func (s *session) close() {
	s.once.Do(func() {
		close(s.done)
		s.dev.Close()
	})
	s.p.mu.Lock()
	if s.p.cur == s {
		s.p.cur = nil
	}
	s.p.mu.Unlock()
}

// conn is the host's end of the link. After Disconnect every read and
// write returns io.EOF.
type conn struct {
	host net.Conn
	s    *session
}

func (c *conn) Read(b []byte) (int, error) {
	if c.s.dropped.Load() {
		return 0, io.EOF
	}
	n, err := c.host.Read(b)
	if err != nil && c.s.dropped.Load() {
		err = io.EOF
	}
	return n, err
}

func (c *conn) Write(b []byte) (int, error) {
	if c.s.dropped.Load() {
		return 0, io.EOF
	}
	n, err := c.host.Write(b)
	if err != nil && c.s.dropped.Load() {
		err = io.EOF
	}
	return n, err
}

func (c *conn) Close() error {
	err := c.host.Close()
	c.s.close()
	return err
}
