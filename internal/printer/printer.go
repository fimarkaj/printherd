// Package printer runs one goroutine per printer: it opens the link,
// completes the handshake with the stock Prusa firmware, keeps a live
// status snapshot and streams print jobs one line in flight at a time.
// Other goroutines reach the actor only through requests (StartJob, Pause,
// Resume, Cancel, ClearError, SetSpeed, Restart) and snapshots. It talks to an io.ReadWriteCloser, never to a serial
// library, so real ports and internal/sim both plug in.
//
// During a USB job the actor also follows what the printer reports on its
// own: host-action lines from the knob ("// action:pause", "resume",
// "cancel"), the firmware pausing or resuming itself (M601/M602, an M600
// filament change), a filament runout, and "echo:busy: paused for user".
// Anything that needs a person at the printer puts the printer in
// needs_attention; nothing ever times out or cancels the job for it.
package printer

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fimarkaj/printherd/internal/marlin"
)

// State is where a printer is in its life cycle.
type State string

const (
	StateDisconnected State = "disconnected"
	StateConnecting   State = "connecting"
	StateIdle         State = "idle"
	StatePrinting     State = "printing"
	// StatePausing is a pause that has been asked for (M601 sent) but not
	// yet confirmed by the printer. M601 waits for the moves already
	// planned to finish, and behind a heat-up or bed levelling that can
	// take minutes.
	StatePausing State = "pausing"
	StatePaused  State = "paused"
	// StateNeedsAttention is a USB job the printer is holding until a
	// person deals with it at the printer: a filament runout or M600
	// filament change, or an M0 / stopped-firmware "paused for user" wait.
	// Snapshot.Attention says why.
	StateNeedsAttention State = "needs_attention"
	StateConnectionLost State = "connection_lost"
	StateError          State = "error"
	// StateSDPrinting is a print started from the printer's own SD card,
	// found by M27. Nothing can be started over USB until it ends, and a
	// lost link is held like a lost job: reopening the port resets the
	// printer and would kill the print.
	StateSDPrinting State = "sd_printing"
)

// Cause says what kind of trouble LastError is about, for the advice shown
// with it. "" is a cause that is not known.
type Cause string

const (
	// CauseNoAnswer: the port opened, but the printer sent no "start".
	CauseNoAnswer Cause = "no_answer"
	// CausePort: the port could not be opened (PortError).
	CausePort Cause = "port"
	// CauseSafety: the firmware stopped itself with a safety error.
	CauseSafety Cause = "safety"
	// CauseRestarted: the printer restarted in the middle of a job.
	CauseRestarted Cause = "restarted"
	// CauseSilent: the printer stopped answering in the middle of a job.
	CauseSilent Cause = "silent"
	// CauseRejected: the printer refused the same line again and again.
	CauseRejected Cause = "rejected"
	// CauseFile: the job's file could not be read any more.
	CauseFile Cause = "file"
)

// PortError is returned by a printer's open function to say in plain words
// why the port cannot be opened. Msg is shown on the dashboard as it is.
type PortError struct {
	Msg string
	Err error
}

func (e *PortError) Error() string { return e.Msg }
func (e *PortError) Unwrap() error { return e.Err }

// Snapshot is a copy of a printer's status at one moment.
type Snapshot struct {
	Name  string
	State State
	// Temp is the latest temperature report. It is zero until the first
	// report after connecting, and is cleared when the link ends.
	Temp marlin.Temperature
	// TempAt is when Temp arrived; zero when there is none.
	TempAt time.Time
	// LastError is the latest firmware "Error:" line, link failure or
	// unexpected restart. It is cleared when a new connection sees "start",
	// when a job starts and by ClearError.
	LastError string
	// Cause is the kind of trouble LastError is about.
	Cause Cause
	// Attention says why the printer needs a person during the job, or
	// is "". It is set exactly while State is needs_attention.
	Attention string
	// Job is the job being streamed, or the last one.
	Job Job
	// SD is the progress of a print from the printer's own SD card, from
	// M27; zero when there is none.
	SD marlin.SDProgress
	// SDHeld is set while the link is lost during a print from the
	// printer's own SD card (connection_lost): the print may still be
	// running, and reopening the port would reset the printer and end it.
	SDHeld bool
	// Starts counts the prints seen to start on this printer, also from its
	// SD card. See IfStarts.
	Starts int
	// Updated is when anything in the snapshot last changed.
	Updated time.Time
}

// setError sets LastError and its cause; an empty msg clears both.
func (s *Snapshot) setError(cause Cause, msg string) { s.Cause, s.LastError = cause, msg }

// timing holds every interval the actor uses, so tests can shrink them.
type timing struct {
	startTimeout  time.Duration // wait for "start" after opening
	tempTimeout   time.Duration // no auto-report for this long: poll M105
	pollInterval  time.Duration // M105 polling period
	retryInterval time.Duration // gap between connection attempts; first step of the error backoff
	retryMax      time.Duration // the error backoff stops doubling here
	okTimeout     time.Duration // no sign of progress for this long: resend the line in flight
	failTimeout   time.Duration // during a job, still nothing this long after that resend: fail the job
	sdPoll        time.Duration // M27 polling period while idle; 0 polls only during the handshake
	hostKeepalive time.Duration // M79 period during a job; 0 never sends M79
	closeTimeout  time.Duration // Close during a job: how long to try turning the heaters off
}

var defaultTiming = timing{
	startTimeout:  10 * time.Second,
	tempTimeout:   5 * time.Second,
	pollInterval:  2 * time.Second,
	retryInterval: 5 * time.Second,
	retryMax:      60 * time.Second,
	okTimeout:     10 * time.Second,
	failTimeout:   30 * time.Second,
	sdPoll:        5 * time.Second,
	// Firmware 3.14 offers Resume on the knob for a USB print only while
	// the host has sent M79 within the last 30 s.
	hostKeepalive: 10 * time.Second,
	// The program allows 10 s for closing all printers (closeAll in
	// cmd/printherd), and they close at the same time.
	closeTimeout: 8 * time.Second,
}

// maxRejects is how many Resends in a row, with no new line acknowledged,
// the actor accepts before giving up. A line the firmware rejects every
// time (too long for its buffer, or a cable that garbles everything) would
// otherwise be resent forever.
const maxRejects = 10

// errNoStart ends a connection attempt whose firmware never said "start".
var errNoStart = errors.New("no \"start\" from firmware")

// noAnswer is the last error after errNoStart.
const noAnswer = "No answer. Is the printer switched on?"

// errRestart ends a connection because Restart asked for the link to be
// reopened.
var errRestart = errors.New("restart requested")

// errRestarted is the last error after the firmware said "start" again
// in the middle of a session.
const errRestarted = "printer restarted unexpectedly"

// Printer is one printer's actor. Its methods are safe for concurrent use.
type Printer struct {
	name string
	open func() (io.ReadWriteCloser, error)
	t    timing
	// setup is sent during the handshake after M110 N0 and before
	// M155 S2. It is empty outside tests, which use it to put commands
	// such as M109 in flight before there is a job API.
	setup []string
	log   *slog.Logger
	// serialLog logs every line sent and received; see WithSerialLog.
	serialLog bool

	reqs      chan request
	done      chan struct{}
	exited    chan struct{}
	closeOnce sync.Once

	// errStreak counts connection attempts in a row that ended in the
	// error state. Only the actor goroutine touches it.
	errStreak int
	// job is the job being streamed; nil when there is none. Only the
	// actor goroutine touches it.
	job *jobRun
	// sd is set while M27 reports a print from the printer's own SD card.
	// Only the actor goroutine touches it.
	sd bool
	// sdStarted is when the SD print was first seen.
	sdStarted time.Time

	mu     sync.Mutex
	snap   Snapshot
	subs   map[<-chan Snapshot]chan Snapshot
	closed bool
	// jobHook is SetJobEndHook's.
	jobHook func(JobRecord)
}

// New starts the actor for the printer called name. open is called to
// open the link; opening resets the printer, so the actor opens it only
// to connect and never reopens it during a job.
func New(name string, open func() (io.ReadWriteCloser, error), opts ...Option) *Printer {
	return newPrinter(name, open, defaultTiming, opts...)
}

// Option changes how New sets up a printer.
type Option func(*Printer)

// WithSerialLog logs every line sent to and received from the printer at
// Info level, as "serial" with dir "tx" or "rx". It is for confirming
// firmware behaviour on real hardware; a print logs thousands of lines.
func WithSerialLog() Option { return func(p *Printer) { p.serialLog = true } }

// withSetup sends cmds during the handshake after M110 N0; see setup.
func withSetup(cmds ...string) Option { return func(p *Printer) { p.setup = cmds } }

func newPrinter(name string, open func() (io.ReadWriteCloser, error), t timing, opts ...Option) *Printer {
	p := &Printer{
		name:   name,
		open:   open,
		t:      t,
		log:    slog.With("printer", name),
		reqs:   make(chan request),
		done:   make(chan struct{}),
		exited: make(chan struct{}),
		snap:   Snapshot{Name: name, State: StateDisconnected, Updated: time.Now()},
		subs:   make(map[<-chan Snapshot]chan Snapshot),
	}
	for _, o := range opts {
		o(p)
	}
	go p.run()
	return p
}

// Status returns the current snapshot.
func (p *Printer) Status() Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snap
}

// Subscribe returns a channel that receives the current snapshot and then
// every change. It holds only the latest snapshot: a reader that falls
// behind skips to the newest one and never blocks the printer. Release it
// with Unsubscribe. It is closed by Unsubscribe or Close.
func (p *Printer) Subscribe() <-chan Snapshot {
	ch := make(chan Snapshot, 1)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		close(ch)
		return ch
	}
	ch <- p.snap
	p.subs[ch] = ch
	return ch
}

// Unsubscribe stops and closes a channel returned by Subscribe.
func (p *Printer) Unsubscribe(ch <-chan Snapshot) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.subs[ch]; ok {
		delete(p.subs, ch)
		close(c)
	}
}

// Close stops the actor, closes the link and every subscription, and
// waits for the goroutine to finish. During a job, or while the heaters
// off of an ended one is not confirmed yet, it first tries to turn the
// heaters off, for at most closeTimeout. A printer that is still busy with
// its last line by then, with a heat-up for example, gets nothing.
func (p *Printer) Close() {
	p.closeOnce.Do(func() { close(p.done) })
	<-p.exited
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		p.closed = true
		for k, c := range p.subs {
			delete(p.subs, k)
			close(c)
		}
	}
}

// update changes the snapshot and offers the result to every subscriber.
func (p *Printer) update(fn func(*Snapshot)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	before := p.snap.State
	fn(&p.snap)
	p.snap.Updated = time.Now()
	if p.snap.State != before {
		p.log.Info("state", "from", before, "to", p.snap.State, "last_error", p.snap.LastError)
	}
	for _, c := range p.subs {
		offer(c, p.snap)
	}
}

// offer puts s in c, replacing whatever the reader has not taken yet.
// The caller holds p.mu and is the only sender, so it never blocks.
func offer(c chan Snapshot, s Snapshot) {
	select {
	case c <- s:
		return
	default:
	}
	select {
	case <-c:
	default:
	}
	select {
	case c <- s:
	default:
	}
}

func (p *Printer) stopping() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// run connects, and after each attempt or lost link waits and tries again.
// A link lost during a job is the exception: the printer stays in
// connection_lost until ClearError or Restart, because reopening the port
// resets it. Restart closes the link and loops straight back to connect.
func (p *Printer) run() {
	defer close(p.exited)
	for {
		err := p.connect()
		if p.stopping() {
			p.sd = false
			p.finishJob(JobInterrupted, nil)
			p.update(func(s *Snapshot) {
				s.State = StateDisconnected
				s.Temp, s.TempAt = marlin.Temperature{}, time.Time{}
			})
			return
		}
		if errors.Is(err, errRestart) {
			p.log.Info("restarting the printer: reopening the link")
			continue
		}
		if p.job != nil {
			p.log.Error("link lost during a job; waiting for ClearError", "err", err)
			p.finishJob(JobInterrupted, func(s *Snapshot) {
				s.State = StateConnectionLost
				s.setError("", err.Error())
				s.Temp, s.TempAt = marlin.Temperature{}, time.Time{}
			})
			p.wait(0)
			continue
		}
		if p.sd {
			p.log.Error("link lost during a print from the printer's SD card; waiting for ClearError", "err", err)
			p.sd = false
			p.recordJob(JobRecord{Started: p.sdStarted, State: JobInterrupted, Source: "sd"})
			p.update(func(s *Snapshot) {
				s.State = StateConnectionLost
				s.setError("", "link lost during a print from the printer's SD card: "+err.Error())
				s.Temp, s.TempAt = marlin.Temperature{}, time.Time{}
				s.SD = marlin.SDProgress{}
				s.SDHeld = true
			})
			p.wait(0)
			continue
		}
		state, wait := StateDisconnected, p.t.retryInterval
		if errors.Is(err, errNoStart) {
			state, wait = StateError, p.backoff()
			p.errStreak++
		}
		p.update(func(s *Snapshot) {
			s.State = state
			var pe *PortError
			switch {
			case errors.Is(err, errNoStart):
				s.setError(CauseNoAnswer, noAnswer)
			case errors.As(err, &pe):
				s.setError(CausePort, pe.Msg)
			case err != nil:
				s.setError("", err.Error())
			}
			s.Temp, s.TempAt = marlin.Temperature{}, time.Time{}
		})
		p.wait(wait)
	}
}

// wait answers requests until d has passed, ClearError or an accepted
// Restart is called, or the printer is closed. With d 0 only those
// requests or Close end it.
func (p *Printer) wait(d time.Duration) {
	var timeout <-chan time.Time
	if d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		timeout = t.C
	}
	for {
		select {
		case <-p.done:
			return
		case <-timeout:
			return
		case r := <-p.reqs:
			if p.answerOffline(r) {
				return
			}
		}
	}
}

// backoff is the wait before the next attempt after an error: it doubles
// from retryInterval with each error in a row, up to retryMax.
func (p *Printer) backoff() time.Duration {
	d := p.t.retryInterval
	for range p.errStreak {
		if d >= p.t.retryMax {
			break
		}
		d *= 2
	}
	return min(d, p.t.retryMax)
}

// connect opens the link, waits for "start", runs the handshake and then
// keeps status and streams jobs until the link ends or Close is called.
func (p *Printer) connect() error {
	p.update(func(s *Snapshot) { s.State, s.SDHeld = StateConnecting, false })
	port, err := p.open()
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	defer port.Close()
	stop := make(chan struct{})
	defer close(stop)
	lines, readErr := readLines(port, stop)

	// The firmware drops anything sent before it boots. Lines read
	// together with "start" are handled after the handshake is queued.
	timer := time.NewTimer(p.t.startTimeout)
	defer timer.Stop()
	var afterStart []string
	for booted := false; !booted; {
		select {
		case <-p.done:
			return nil
		case err := <-readErr:
			return fmt.Errorf("link lost: %w", err)
		case <-timer.C:
			return fmt.Errorf("%w within %v", errNoStart, p.t.startTimeout)
		case r := <-p.reqs:
			if p.answerOffline(r) && r.kind == reqRestart {
				return errRestart
			}
		case batch := <-lines:
			for i, l := range batch {
				p.traceRx(l)
				if _, ok := marlin.ParseResponse(l).(marlin.Start); ok {
					booted, afterStart = true, batch[i+1:]
					break
				}
			}
		}
	}
	p.update(func(s *Snapshot) { s.setError("", "") })

	lk := &link{w: port, resumeN: -1}
	if p.serialLog {
		lk.trace = func(line string) { p.log.Info("serial", "dir", "tx", "line", strings.TrimSpace(line)) }
	}
	// idle: the handshake is done. stuck: an error ended a job and the
	// printer stays in the error state until ClearError. cancelling: the
	// cancel sequence is still being sent. cooling: heatersOff, queued
	// after a job failed or was interrupted, is not all acknowledged yet.
	var idle, stuck, cancelling, cooling bool
	// halted: stuck because the firmware stopped itself with a safety error.
	// A reset of the firmware, ClearError or Restart ends it; printherd
	// never sends M999.
	var halted bool
	// stopped: a safety stop was reported since the last handshake or
	// ClearError, also while stuck for another reason. Such a printer is
	// not asked about its SD card.
	var stopped bool
	// synced: the handshake has completed on this boot. A boot-only host
	// action after it means the firmware rebooted and "start" was missed.
	var synced bool
	// rebootPending: a missed reboot was detected while a line was in
	// flight. The firmware answers that stale line with an Error, a Resend
	// and an ok, all of which are dropped; the handshake runs at that ok (or
	// when the line has been quiet for okTimeout).
	var rebootPending bool
	var held string // an Error: line held back until its Resend is seen
	var lastAuto, lastPoll, lastSD, lastM79 time.Time
	// sendAll queues cmds in order; done, if set, runs when the last one
	// is acknowledged.
	sendAll := func(cmds []string, done func()) error {
		for i, c := range cmds {
			var onAck func()
			if i == len(cmds)-1 {
				onAck = done
			}
			if err := lk.enqueue(c, onAck); err != nil {
				return err
			}
		}
		return nil
	}
	// coolDown queues heatersOff so no heater stays on after a job ends
	// badly. If a reset drops it before the last ok, handshake queues it
	// again.
	coolDown := func() error {
		cooling = true
		return sendAll(heatersOff, func() { cooling = false })
	}
	// handshake starts line numbering from scratch and turns on
	// auto-report. It runs after every "start", including a reboot in the
	// middle of a session: whatever was in flight is gone with it.
	handshake := func() error {
		lk.reset()
		idle, held, cancelling = false, "", false
		synced, rebootPending, stopped = false, false, false
		if err := lk.enqueue("M110 N0", nil); err != nil {
			return err
		}
		if cooling {
			if err := coolDown(); err != nil {
				return err
			}
		}
		for _, c := range p.setup {
			if err := lk.enqueue(c, nil); err != nil {
				return err
			}
		}
		if err := lk.enqueue("M155 S2", nil); err != nil {
			return err
		}
		// M27 before going idle: a print running from the printer's own
		// SD card must never look idle, or Start would stream onto it.
		return lk.enqueue("M27", func() {
			idle, synced, lastAuto, lastSD = true, true, time.Now(), time.Now()
			p.errStreak = 0
			if !stuck {
				p.update(func(s *Snapshot) { s.State = p.idleState() })
			}
		})
	}
	// fail ends the job when it cannot go on. The port stays open:
	// closing it would reset a printer that may still be printing.
	// Line numbering starts again and the heaters and fan are turned off.
	// Until ClearError nothing else is sent, apart from the M27 poll.
	fail := func(cause Cause, msg string) error {
		p.log.Error("job failed", "err", msg)
		lk.reset()
		idle, held, stuck = false, "", true
		p.finishJob(JobFailed, func(s *Snapshot) {
			s.State = StateError
			s.setError(cause, msg)
		})
		if err := lk.enqueue("M110 N0", nil); err != nil {
			return err
		}
		return coolDown()
	}
	// giveUp stops sending after the firmware rejected the same line too
	// often. A job fails; otherwise the printer goes to error. Either way
	// nothing more is sent until ClearError, apart from fail's heaters off
	// and the M27 poll.
	giveUp := func(msg string) error {
		if p.job != nil {
			return fail(CauseRejected, msg)
		}
		p.log.Error("giving up on line", "err", msg)
		lk.reset()
		wasStuck, wasCancelling := stuck, cancelling
		idle, held, cancelling, stuck = false, "", false, true
		if wasStuck {
			return nil // LastError keeps what went wrong first
		}
		p.update(func(s *Snapshot) {
			s.State = StateError
			s.setError(CauseRejected, msg)
		})
		if wasCancelling {
			// The cancel sequence did not get through, so the heaters can
			// still be on: try once more, as fail does.
			if err := lk.enqueue("M110 N0", nil); err != nil {
				return err
			}
			return coolDown()
		}
		return nil
	}
	// shutdown follows a firmware safety stop (MINTEMP, MAXTEMP, thermal
	// runaway, "Printer stopped due to errors", kill()). A job fails with
	// the firmware's message; otherwise the printer goes to error. The
	// first message is kept: a later "Printer stopped" line adds nothing.
	shutdown := func(msg string) error {
		p.log.Error("firmware safety shutdown", "msg", msg)
		stopped = true
		if stuck {
			return nil
		}
		halted, cancelling = true, false
		msg = "Firmware safety shutdown: " + msg
		if p.job != nil {
			return fail(CauseSafety, msg)
		}
		stuck = true
		p.update(func(s *Snapshot) {
			s.State = StateError
			s.setError(CauseSafety, msg)
			if s.Job.State == JobCancelled && s.Job.StoppedAtPrinter {
				// The error followed the firmware's own cancel: this was
				// a failure, not a stop from the knob.
				s.Job.State, s.Job.StoppedAtPrinter = JobFailed, false
			}
		})
		return nil
	}
	// again is ready when feed stopped in the middle of a stretch without
	// commands and wants another turn.
	var again <-chan struct{}
	// feed puts the next line of the job on the link once nothing else is
	// in flight or queued, so control commands go first.
	feed := func() error {
		again = nil
		j := p.job
		if j == nil || j.paused || stuck || lk.inflight != nil || len(lk.queue) > 0 {
			return nil
		}
		cmd, err := j.next()
		switch {
		case err == io.EOF: // every line has been acknowledged
			j.acked = j.read
			p.finishJob(JobFinished, func(s *Snapshot) {
				s.State = StateIdle
				s.Job.Percent, s.Job.MinutesLeft = 100, 0
			})
			return nil
		case err != nil:
			return fail(CauseFile, fmt.Sprintf("read %s: %v", j.name, err))
		case cmd == "":
			again = ready
			return nil
		}
		end := j.read
		if !isCmd(cmd, "M601") {
			return lk.enqueue(cmd, func() { p.jobAcked(j, cmd, end) })
		}
		// A pause in the file. The firmware says "action:paused"
		// only after M601's ok, and no line may go out in between:
		// stop streaming now, pausing until it is acknowledged.
		p.log.Info("pause in the G-code file")
		j.paused, j.pausing = true, true
		p.showJob(j)
		return lk.enqueue(cmd, func() {
			p.jobAcked(j, cmd, end)
			if p.job == j && j.pausing {
				j.pausing = false
				p.showJob(j)
			}
		})
	}
	// pause stops streaming and sends M601. The printer stays pausing
	// until it confirms: M601's ok, which the firmware sends only once the
	// moves already planned are done, or "action:paused".
	pause := func(j *jobRun) error {
		if j.paused {
			return nil
		}
		j.paused, j.pausing = true, true
		p.showJob(j)
		return lk.enqueue("M601", func() {
			if p.job == j && j.pausing {
				j.pausing = false
				p.showJob(j)
			}
		})
	}
	// resume sends M602 and streams again once it is acknowledged.
	resume := func(j *jobRun) error {
		if !j.paused {
			return nil
		}
		j.paused, j.pausing = false, false
		p.showJob(j)
		return lk.enqueue("M602", nil)
	}
	// endCancel is the last step of a cancel: the printer is idle again.
	endCancel := func() {
		cancelling = false
		if !stuck {
			p.update(func(s *Snapshot) { s.State = StateIdle })
		}
	}
	// afterReboot records that the firmware rebooted in the middle of the
	// session, however it was noticed: "start", or a missed one. A job is
	// interrupted and the printer goes to error, never resuming, and the
	// handshake that follows turns the heaters off. Idle, the handshake
	// only resynchronises line numbers and turns auto-report back on; it
	// sends heaters off only if those of an earlier failed job were never
	// acknowledged (cooling).
	afterReboot := func() {
		switch {
		case p.job != nil:
			p.log.Error(errRestartedJob)
			stuck, halted, cooling = true, false, true
			p.finishJob(JobInterrupted, func(s *Snapshot) {
				s.State = StateError
				s.setError(CauseRestarted, errRestartedJob)
			})
		case halted:
			// A reset at the printer ends a safety shutdown.
			p.log.Warn("printer restarted after a safety shutdown")
			stuck, halted = false, false
			p.update(func(s *Snapshot) {
				s.State = StateConnecting
				s.setError("", "")
			})
		case stuck:
			p.log.Warn(errRestarted)
		default:
			p.log.Warn(errRestarted)
			p.update(func(s *Snapshot) {
				s.State = StateConnecting
				s.setError("", errRestarted)
			})
		}
	}
	// missedReboot is afterReboot for a reboot noticed without "start".
	// With a line in flight the handshake waits for the firmware's
	// answer to it (see rebootPending).
	missedReboot := func(sign string) error {
		if rebootPending {
			return nil
		}
		p.log.Error("firmware rebooted and its start line was missed", "sign", sign)
		afterReboot()
		if lk.inflight != nil {
			rebootPending = true
			lk.since = time.Now()
			return nil
		}
		return handshake()
	}
	// hostAction follows a "// action:" line from the printer.
	hostAction := func(a marlin.Action) error {
		j := p.job
		if a.Name == "dump_available" && synced {
			// Printed by the firmware while it boots. The one that belongs
			// to the boot we saw came before the handshake finished.
			return missedReboot("action:" + a.Name)
		}
		if a.Name == "notification" {
			p.log.Info("printer notification", "msg", a.Arg)
			if j != nil && strings.Contains(strings.ToLower(a.Arg), "runout") {
				p.needAttention(j, attnRunout, false)
			}
			return nil
		}
		if j == nil {
			p.log.Info("host action outside a USB job; ignored", "action", a.Name)
			return nil
		}
		switch a.Name {
		case "pause":
			// Pause chosen on the knob: the firmware leaves it to the host.
			p.log.Info("pause asked for at the printer")
			return pause(j)
		case "resume":
			// Resume chosen on the knob (firmware 3.14, after an M601 pause).
			p.log.Info("resume asked for at the printer")
			j.attention, j.attnBusy = "", false
			if !j.paused {
				p.showJob(j)
			}
			return resume(j)
		case "paused":
			// The firmware paused: after our M601, or on its own for an
			// M600 filament change (runout, or M600 in the file).
			if !j.paused {
				p.log.Info("printer paused the print on its own")
			}
			j.paused, j.pausing, j.fwPaused = true, false, true
			p.showJob(j)
		case "resumed":
			// The firmware resumed: after our M602, at the end of an M600,
			// or from its own menu (firmware up to 3.13).
			j.paused, j.pausing, j.fwPaused = false, false, false
			j.attention, j.attnBusy = "", false
			p.showJob(j)
		case "cancel":
			// Stop chosen at the printer (or the firmware aborting). The
			// firmware has already dropped its queue (acknowledging the
			// dropped line just before this, which the batched read keeps
			// from letting the next file line out) and parks and cools down
			// on its own, so the cancel sequence is not sent. Whatever was
			// in flight is forgotten: the handshake numbers lines from 0
			// again. Heaters off follows, to be sure.
			p.log.Warn("print stopped at the printer", "file", j.name)
			p.finishJob(JobCancelled, func(s *Snapshot) { s.Job.StoppedAtPrinter = true })
			if err := handshake(); err != nil {
				return err
			}
			cancelling = true
			return sendAll(heatersOff, endCancel)
		default:
			p.log.Info("host action ignored", "action", a.Name, "arg", a.Arg)
		}
		return nil
	}
	// handle answers one request and returns any link error.
	handle := func(r request) error {
		var reply, err error
		j := p.job
		switch r.kind {
		case reqStart:
			if !idle || stuck || cancelling || rebootPending || j != nil || p.sd {
				reply = ErrNotIdle
				break
			}
			if r.job.checkStarts && r.job.ifStarts != p.Status().Starts {
				reply = ErrStartedSince
				break
			}
			p.job = r.job
			p.log.Info("job started", "file", r.job.name, "bytes", r.job.size)
			p.update(func(s *Snapshot) {
				s.Starts++
				s.State = StatePrinting
				// Only a printer free of trouble gets here (not stuck), so
				// whatever is still shown is from before this job.
				s.setError("", "")
				s.Job = Job{File: r.job.name, State: JobRunning, MinutesLeft: -1, Size: r.job.size, Speed: 100}
			})
			// The firmware keeps M220 from the last print: start at 100%.
			// feed waits for the queue, so this goes before the first line.
			err = lk.enqueue("M220 S100", nil)
		case reqPause:
			switch {
			case j == nil:
				reply = ErrNoJob
			case j.attention != "":
				reply = ErrNeedsAttention
			default:
				err = pause(j)
			}
		case reqResume:
			switch {
			case j == nil:
				reply = ErrNoJob
			case j.attention != "":
				reply = ErrNeedsAttention
			default:
				err = resume(j)
			}
		case reqSpeed:
			switch {
			case j == nil:
				reply = ErrNoJob
			case j.attention != "":
				reply = ErrNeedsAttention
			default:
				p.update(func(s *Snapshot) { s.Job.Speed = r.speed })
				err = lk.enqueue(fmt.Sprintf("M220 S%d", r.speed), nil)
			}
		case reqAnnounce:
			switch {
			case !idle || rebootPending:
				reply = ErrNotConnected
			case stuck:
				reply = ErrNotIdle
			case r.msg == "":
				reply = errors.New("empty message")
			default:
				err = lk.enqueue("M117 "+r.msg, nil)
				// Beeps only for an idle printer: not during a job, a
				// print from its SD card, or a cancel in progress.
				if j == nil && !p.sd && !cancelling {
					for range r.beeps {
						if err == nil {
							err = lk.enqueue(Beep, nil)
						}
					}
				}
			}
		case reqCancel:
			if j == nil {
				reply = ErrNoJob
				break
			}
			// The line in flight, if any, finishes first: one line in
			// flight, always. A paused job is stopped where it is (M603),
			// so the firmware does not stay paused with the print saved in
			// RAM, and M602 is never sent: it would reheat and put the
			// nozzle back on the part.
			p.finishJob(JobCancelled, nil)
			cancelling = true
			// A filament change (runout, M600) is not an M601 pause: the
			// firmware waits at its screen, not with a saved print, and
			// the plain sequence runs once someone answers it.
			//
			// Whatever was queued behind that line is dropped, or a
			// resume asked for just before would still be sent. The first
			// pause or resume dropped tells what the firmware is doing: one
			// that waits for M602 is paused, one that waits for M601 is not.
			paused := j.paused
			for _, c := range lk.queue {
				if isCmd(c.cmd, "M601") || isCmd(c.cmd, "M602") {
					paused = isCmd(c.cmd, "M602")
					break
				}
			}
			lk.queue, lk.hist = nil, nil
			seq := cancelSequence
			if paused && j.attention == "" {
				seq = pausedCancelSequence
			}
			err = sendAll(seq, endCancel)
		case reqClear:
			if !stuck {
				p.update(func(s *Snapshot) { s.setError("", "") })
				break
			}
			stuck, halted, stopped = false, false, false
			if idle {
				p.update(func(s *Snapshot) {
					s.State = p.idleState()
					s.setError("", "")
				})
			} else {
				p.update(func(s *Snapshot) {
					s.State = StateConnecting
					s.setError("", "")
				})
				err = handshake()
			}
		case reqRestart:
			if j != nil || cancelling {
				reply = ErrPrinting
				break
			}
			if p.sd {
				reply = ErrSDPrinting
				break
			}
			r.reply <- nil
			return errRestart
		}
		r.reply <- reply
		return err
	}
	// onLine handles one line from the printer.
	onLine := func(l string) (err error) {
		p.traceRx(l)
		switch r := marlin.ParseResponse(l).(type) {
		case marlin.Start:
			afterReboot()
			err = handshake()
		case marlin.OK:
			if rebootPending {
				err = handshake()
				break
			}
			if r.Temp != nil {
				p.setTemp(*r.Temp)
			}
			lk.since = time.Now()
			var dup bool
			acks := lk.acks
			dup, err = lk.ok()
			if j := p.job; j != nil && j.attnBusy && lk.acks != acks {
				// The firmware is taking lines again: whoever it waited
				// for (an M0, say) has answered it.
				j.attention, j.attnBusy = "", false
				p.showJob(j)
			}
			if held != "" {
				if dup {
					p.log.Info("resent line was already accepted", "firmware", held)
				} else {
					p.firmwareError(held, stuck)
				}
				held = ""
			}
		case marlin.Resend:
			lk.since = time.Now()
			if rebootPending {
				break
			}
			if c := lk.inflight; c != nil && synced && lk.resumeN < 0 && r.Line <= 1 && c.n-r.Line > histMax {
				// Far behind what a resend could be: numbering has started
				// over, so the firmware has rebooted.
				err = missedReboot(fmt.Sprintf("Resend: %d while at line %d", r.Line, c.n))
				break
			}
			if c := lk.inflight; c != nil && isCmd(c.cmd, "M602") && held == "" && !lk.rejected {
				// M602 resumed a USB print. The firmware has wound its
				// line counter back to the line after the pause and
				// sends this Resend and an ok, then its own ok for the
				// M602. Nothing needs sending again: number on from
				// the line it asks for. (A rejected M602 comes with an
				// Error line first and takes the normal path.)
				lk.resumeN = r.Line
				break
			}
			lk.resend = r.Line
			if lk.rejects++; lk.rejects >= maxRejects {
				what := fmt.Sprintf("line %d", r.Line)
				if c := lk.inflight; c != nil {
					what = fmt.Sprintf("line %d (%s)", c.n, c.cmd)
				}
				err = giveUp(fmt.Sprintf("firmware rejected %s %d times in a row", what, lk.rejects))
			}
		case marlin.Busy:
			lk.since = time.Now()
			if j := p.job; j != nil && r.WaitingForUser() && j.attention == "" {
				if j.fwPaused {
					// An M600 filament change, waiting at its screen.
					p.needAttention(j, attnFilamentChange, false)
				} else {
					p.needAttention(j, "The printer is waiting for someone at its screen ("+r.Reason+").", true)
				}
			}
		case marlin.Action:
			err = hostAction(r)
		case marlin.Error:
			if isShutdownMessage(r.Msg) {
				err = shutdown(r.Msg)
				break
			}
			if rebootPending {
				break // the stale line's rejection; the handshake follows its ok
			}
			if last, ok := errorLastLine(r.Msg); ok && last == 0 && synced && lk.resumeN < 0 {
				// "Last Line: 0" while numbering is well past the handshake: a
				// fresh firmware counting from 0 again. (Right after M110 N0 the
				// last line is also 0, but our own count is then below 3.)
				if c := lk.inflight; c != nil && c.n >= 3 && !isCmd(c.cmd, "M602") {
					err = missedReboot(r.Msg)
					break
				}
			}
			lk.rejected = true
			if lk.inflight != nil && lk.inflight.timedOut {
				// Probably the firmware rejecting our duplicate;
				// the Resend that follows tells.
				held = r.Msg
			} else {
				p.firmwareError(r.Msg, stuck)
			}
		case marlin.Temperature:
			if lk.heatWait() {
				lk.since = time.Now()
			}
			lastAuto = time.Now()
			p.setTemp(r)
		case marlin.SDProgress:
			p.sdProgress(r, idle && !stuck && !cancelling)
		case marlin.Other:
			raw := strings.TrimSpace(r.Raw)
			switch {
			case isShutdownMessage(raw):
				err = shutdown(raw)
			case lk.heatWait() && strings.HasPrefix(raw, "T:"):
				// The MK3's heat-wait loop prints a short line such as
				// "T:150.2 E:0 W:?" about once a second. It has no
				// targets, so it does not parse as a report, but it is
				// the sign that the wait is still running.
				lk.since = time.Now()
			case raw == "Not SD printing":
				p.sdEnded(idle && !stuck && !cancelling)
			default:
				p.log.Debug("ignored line", "line", r.Raw)
			}
		}
		return err
	}
	if err := handshake(); err != nil {
		return fmt.Errorf("link lost: %w", err)
	}
	for _, l := range afterStart {
		if err := onLine(l); err != nil {
			return fmt.Errorf("link lost: %w", err)
		}
	}

	tick := time.NewTicker(max(p.t.pollInterval/4, time.Millisecond))
	defer tick.Stop()
	// closing: Close was called while heaters may be on because of a job.
	// Nothing of the job is sent any more; the loop goes on only until
	// heatersOff is acknowledged, or closeTimeout has passed.
	var closing bool
	var closeLimit <-chan time.Time
	done := p.done
	for {
		var err error
		select {
		case <-done:
			if p.job == nil && !cancelling && !cooling {
				return nil
			}
			p.log.Warn("closing during a job: trying to turn the heaters off")
			defer func() {
				if cooling {
					p.log.Error("closed without the printer confirming heaters off: check the printer, its heaters may still be on")
				} else {
					p.log.Info("heaters off confirmed before closing")
				}
			}()
			closing, done, closeLimit = true, nil, time.After(p.t.closeTimeout)
			p.finishJob(JobInterrupted, nil)
			idle, stuck, cancelling = false, true, false
			if !cooling {
				// As for a cancel: the line in flight ends first, and what
				// waits behind it is dropped, or an M602 could still go out.
				lk.queue, lk.hist = nil, nil
				err = coolDown()
			}
		case <-closeLimit:
			return nil
		case err := <-readErr:
			return fmt.Errorf("link lost: %w", err)
		case <-again:
		case r := <-p.reqs:
			if closing {
				r.reply <- ErrClosed
				break
			}
			if err = handle(r); errors.Is(err, errRestart) {
				return err
			}
		case batch := <-lines:
			// A whole read at a time, before feed runs: when the knob
			// stops a print, the firmware's ok for the dropped line comes
			// right before "//action:cancel", and that ok must not let
			// the next file line out.
			for _, l := range batch {
				if err = onLine(l); err != nil {
					break
				}
			}
		case now := <-tick.C:
			// The ok timer. Only signs that the firmware is working on
			// the line in flight restart it: ok, busy and Resend always,
			// temperature lines only during an M109, M190 or M116 wait,
			// when the MK3 sends a temperature line about every second
			// and nothing else until the ok. Do not let every temperature
			// line restart it: M155 auto-reports arrive every 2 s no
			// matter what, so the link is never silent, and a lost ok
			// would stall the job forever.
			//
			// A timeout is not an error. Resending the line in flight is
			// safe because of the line number: either the firmware runs
			// it, or it was already run and the firmware answers
			// "Resend: n+1", which acknowledges it. During a job the line
			// is resent once; if failTimeout then passes with still no
			// sign of progress, the job fails (or, in the error state, the
			// line is given up on).
			if c := lk.inflight; c != nil {
				quiet := now.Sub(lk.since)
				switch {
				case rebootPending:
					if quiet >= p.t.okTimeout {
						// The stale line drew no answer; go on without it.
						err = handshake()
					}
				case c.timedOut && (p.job != nil || stuck):
					if quiet < p.t.failTimeout {
						break
					}
					msg := fmt.Sprintf("printer stopped responding: no ok for line %d (%s)", c.n, c.cmd)
					if p.job != nil {
						err = fail(CauseSilent, msg)
					} else {
						// In the error state the same wait ends in giving up
						// on the line, so a dead printer is not sent fail's
						// heaters off forever.
						p.log.Error("giving up on line", "err", msg)
						lk.reset()
					}
				case quiet >= p.t.okTimeout:
					p.log.Warn("no ok, resending", "line", c.n, "cmd", c.cmd)
					c.timedOut = true
					err = lk.transmit()
				}
			}
			if err == nil && idle && len(lk.queue) == 0 &&
				now.Sub(lastAuto) >= p.t.tempTimeout && now.Sub(lastPoll) >= p.t.pollInterval {
				lastPoll = now
				err = lk.enqueue("M105", nil)
			}
			if err == nil && p.job != nil && p.t.hostKeepalive > 0 && len(lk.queue) == 0 &&
				now.Sub(lastM79) >= p.t.hostKeepalive {
				lastM79 = now
				err = lk.enqueue("M79", nil)
			}
			// Also while the card shows an error: someone can start a
			// print from the SD card then, and a restart of the program
			// would end it. Never after a safety stop, and after a failed
			// job (not idle) only once this boot's handshake was through.
			if err == nil && (idle || stuck && synced) && !stopped && !cancelling && !closing &&
				p.job == nil && p.t.sdPoll > 0 &&
				lk.inflight == nil && len(lk.queue) == 0 && now.Sub(lastSD) >= p.t.sdPoll {
				lastSD = now
				err = lk.enqueue("M27", nil)
			}
		}
		if err == nil && closing && (!cooling || lk.inflight == nil && len(lk.queue) == 0) {
			return nil // confirmed, or given up on after too many rejections
		}
		if err == nil {
			err = feed()
		}
		if err != nil {
			return fmt.Errorf("link lost: %w", err)
		}
	}
}

// Attention reasons the printer reports through host actions.
const (
	attnRunout         = "Filament runout: load new filament at the printer and confirm on its screen."
	attnFilamentChange = "Filament change: the printer is waiting for someone at its screen."
)

// needAttention records that the job needs a person at the printer.
// fromBusy marks a reason known only from "paused for user": the next
// acknowledged line clears it. Others clear on "action:resumed".
func (p *Printer) needAttention(j *jobRun, why string, fromBusy bool) {
	if j.attention == why {
		return
	}
	p.log.Warn("printer needs attention", "reason", why)
	j.attention, j.attnBusy = why, fromBusy
	p.showJob(j)
}

// showJob puts the running job's state in the snapshot.
func (p *Printer) showJob(j *jobRun) {
	st, js := StatePrinting, JobRunning
	switch {
	case j.attention != "":
		st, js = StateNeedsAttention, JobPaused
	case j.pausing:
		st, js = StatePausing, JobPaused
	case j.paused:
		st, js = StatePaused, JobPaused
	}
	p.update(func(s *Snapshot) { s.State, s.Job.State, s.Attention = st, js, j.attention })
}

// traceRx logs a received line when WithSerialLog is on.
func (p *Printer) traceRx(line string) {
	if p.serialLog {
		p.log.Info("serial", "dir", "rx", "line", strings.TrimSpace(line))
	}
}

// errorLastLine reads the "Last Line: n" the firmware appends to its
// numbering and checksum errors.
func errorLastLine(msg string) (int, bool) {
	_, rest, ok := strings.Cut(msg, "Last Line:")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(rest))
	return n, err == nil
}

// isShutdownMessage reports whether a line from the printer is one of the
// firmware's safety-stop messages: a MINTEMP / MAXTEMP trip, thermal runaway,
// "Printer stopped due to errors" or "Printer halted. kill() called!". The
// caller strips any "Error:" prefix.
func isShutdownMessage(msg string) bool {
	m := strings.ToLower(msg)
	for _, k := range []string{"mintemp", "maxtemp", "thermal runaway", "printer stopped due to errors", "kill() called", "printer halted"} {
		if strings.Contains(m, k) {
			return true
		}
	}
	return false
}

// isCmd reports whether the G-code line cmd is the command code, such as
// "M602".
func isCmd(cmd, code string) bool {
	f := strings.Fields(cmd)
	return len(f) > 0 && strings.EqualFold(f[0], code)
}

// idleState is the state of a connected printer with no USB job.
func (p *Printer) idleState() State {
	if p.sd {
		return StateSDPrinting
	}
	return StateIdle
}

// sdProgress records an M27 report; during a USB job it is ignored. shown
// reports whether the state may change now (connected, idle and free of
// errors); otherwise only the progress is kept.
func (p *Printer) sdProgress(r marlin.SDProgress, shown bool) {
	if p.job != nil {
		return
	}
	if r.Total <= 0 {
		p.sdEnded(shown)
		return
	}
	if !p.sd {
		p.log.Info("print from the printer's SD card detected", "done", r.Done, "total", r.Total)
		p.sdStarted = time.Now()
	}
	started := !p.sd
	p.sd = true
	p.update(func(s *Snapshot) {
		if started {
			s.Starts++
		}
		s.SD = r
		if shown {
			s.State = StateSDPrinting
		}
	})
}

// sdEnded records that M27 reports no SD print.
func (p *Printer) sdEnded(shown bool) {
	if !p.sd {
		return
	}
	p.log.Info("print from the printer's SD card ended")
	p.sd = false
	p.recordJob(JobRecord{Started: p.sdStarted, State: JobFinished, Source: "sd"})
	p.update(func(s *Snapshot) {
		s.SD = marlin.SDProgress{}
		if shown && s.State == StateSDPrinting {
			s.State = StateIdle
		}
	})
}

// firmwareError logs an "Error:" line and shows it as LastError, unless
// the printer is stuck in the error state, whose LastError says what went
// wrong first.
func (p *Printer) firmwareError(msg string, stuck bool) {
	p.log.Warn("firmware error", "msg", msg)
	if stuck {
		return
	}
	p.update(func(s *Snapshot) { s.setError("", msg) })
}

func (p *Printer) setTemp(t marlin.Temperature) {
	p.update(func(s *Snapshot) { s.Temp, s.TempAt = t, time.Now() })
}

// readLines reads the link until it fails, sending the complete lines of
// each read together, so lines the firmware sent back to back are handled
// as one batch. The error that ended it arrives on the second channel.
func readLines(r io.Reader, stop <-chan struct{}) (<-chan []string, <-chan error) {
	lines := make(chan []string, 16)
	errc := make(chan error, 1)
	go func() {
		buf := make([]byte, 4096)
		var pending []byte
		for {
			n, err := r.Read(buf)
			pending = append(pending, buf[:n]...)
			var batch []string
			for {
				i := bytes.IndexByte(pending, '\n')
				if i < 0 {
					break
				}
				batch = append(batch, strings.TrimSuffix(string(pending[:i]), "\r"))
				pending = pending[i+1:]
			}
			if len(pending) > maxLineLen {
				pending = nil // noise with no newline in sight
			}
			pending = append([]byte(nil), pending...)
			if len(batch) > 0 {
				select {
				case lines <- batch:
				case <-stop:
					return
				}
			}
			if err != nil {
				errc <- err
				return
			}
		}
	}()
	return lines, errc
}

// ready is a channel that is always ready to receive from.
var ready = func() <-chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

// maxLineLen is the longest line kept; the firmware's are far shorter.
const maxLineLen = 4096

// link numbers and sends commands with exactly one line in flight.
type link struct {
	w        io.Writer
	nextN    int
	inflight *command
	queue    []command
	// resend is the line the last "Resend:" asked for, or -1. The ok that
	// follows a Resend belongs to it and acknowledges nothing new.
	resend int
	// since is when the line in flight was sent or the firmware last
	// showed progress on it; see the ok timer in connect.
	since time.Time
	// hist holds the last acknowledged lines, oldest first, so a Resend
	// for an earlier line can rewind and replay them.
	hist []command
	// rejects counts Resends since a line was last acknowledged.
	rejects int
	// rejected is set by an Error line and cleared by the next ok: a
	// Resend that follows one is a rejection.
	rejected bool
	// acks counts acknowledged lines.
	acks int
	// resumeN is the line the firmware asked for after an M602 resumed a
	// USB print, or -1; see the Resend case in connect. resumeOK is set
	// once the ok that belongs to that Resend has arrived.
	resumeN  int
	resumeOK bool
	// trace, if set, sees every line sent.
	trace func(line string)
}

// histMax is how many acknowledged lines a link keeps for rewinding.
const histMax = 32

type command struct {
	n     int
	cmd   string
	onAck func()
	// timedOut is set once the line has been resent after an ok timeout.
	timedOut bool
}

// heatWait reports whether the line in flight waits for a heater, so the
// firmware answers with temperature lines instead of busy until its ok.
func (l *link) heatWait() bool {
	if l.inflight == nil {
		return false
	}
	f := strings.Fields(l.inflight.cmd)
	if len(f) == 0 {
		return false
	}
	switch strings.ToUpper(f[0]) {
	case "M109", "M190", "M116", "M602":
		// M602 reheats the nozzle to its temperature before the pause
		// in the same wait loop as M109 (wait_for_heater).
		return true
	}
	return false
}

// reset forgets everything sent or queued and numbers from 0 again.
func (l *link) reset() {
	l.nextN, l.inflight, l.queue, l.resend, l.hist, l.rejects = 0, nil, nil, -1, nil, 0
	l.rejected, l.resumeN, l.resumeOK = false, -1, false
}

func (l *link) enqueue(cmd string, onAck func()) error {
	l.queue = append(l.queue, command{cmd: cmd, onAck: onAck})
	return l.pump()
}

// pump sends the next queued command if nothing is in flight.
func (l *link) pump() error {
	if l.inflight != nil || len(l.queue) == 0 {
		return nil
	}
	c := l.queue[0]
	l.queue = l.queue[1:]
	c.n = l.nextN
	l.nextN++
	l.inflight = &c
	return l.transmit()
}

func (l *link) transmit() error {
	l.since = time.Now()
	line := marlin.Encode(l.inflight.n, l.inflight.cmd)
	if l.trace != nil {
		l.trace(line)
	}
	_, err := io.WriteString(l.w, line)
	return err
}

// ok handles a plain "ok": either the end of a Resend or the
// acknowledgement of the line in flight. dup reports that it ended a
// Resend showing the line in flight had already been accepted.
func (l *link) ok() (dup bool, err error) {
	l.rejected = false
	if l.resumeN >= 0 && l.inflight != nil {
		if !l.resumeOK {
			// The ok that goes with the Resend after M602.
			l.resumeOK = true
			return false, nil
		}
		// M602's own ok. Number on from the line the firmware wants; the
		// history no longer matches its numbering.
		n := l.resumeN
		l.resumeN, l.resumeOK = -1, false
		l.ack()
		l.nextN, l.hist = n, nil
		return false, l.pump()
	}
	if l.resend >= 0 {
		n := l.resend
		l.resend = -1
		return l.rewind(n)
	}
	if l.inflight == nil {
		return false, nil
	}
	l.ack()
	return false, l.pump()
}

func (l *link) ack() {
	c := l.inflight
	l.inflight = nil
	l.rejects = 0
	l.acks++
	if len(l.hist) == histMax {
		l.hist = append(l.hist[:0], l.hist[1:]...)
	}
	l.hist = append(l.hist, command{n: c.n, cmd: c.cmd})
	if c.onAck != nil {
		c.onAck()
	}
}

// rewind answers "Resend: n". With one line in flight the firmware wants
// either that line again, or the one after it, which means the line in
// flight was accepted and its ok was lost. An earlier line still in the
// history is replayed from there, followed by the line in flight. Anything
// else means the numbering drifted; the line in flight is resent under the
// number the firmware expects.
func (l *link) rewind(n int) (dup bool, err error) {
	c := l.inflight
	switch {
	case c == nil:
		l.nextN = n
		return false, nil
	case n == c.n:
		return false, l.transmit()
	case n == c.n+1:
		l.ack()
		return true, l.pump()
	case n < c.n && l.replay(n):
		return false, l.pump()
	default:
		c.n, l.nextN = n, n+1
		return false, l.transmit()
	}
}

// replay puts the acknowledged lines from n on, then the line in flight,
// back at the front of the queue to be sent again under their own
// numbers. Their onAck already ran and is not run again. It reports false,
// changing nothing, unless the history holds every line from n up to the
// one in flight.
func (l *link) replay(n int) bool {
	c := l.inflight
	i := len(l.hist) - (c.n - n)
	if i < 0 || i >= len(l.hist) {
		return false
	}
	for k, h := range l.hist[i:] {
		if h.n != n+k {
			return false
		}
	}
	q := make([]command, 0, len(l.hist)-i+1+len(l.queue))
	q = append(q, l.hist[i:]...)
	q = append(q, command{cmd: c.cmd, onAck: c.onAck})
	l.queue = append(q, l.queue...)
	l.hist = l.hist[:i]
	l.inflight, l.nextN = nil, n
	return true
}
