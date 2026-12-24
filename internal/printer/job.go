package printer

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/fimarkaj/printherd/internal/marlin"
)

// JobState is where a print job is in its life cycle.
type JobState string

const (
	JobRunning     JobState = "running"
	JobPaused      JobState = "paused"
	JobFinished    JobState = "finished"
	JobFailed      JobState = "failed"
	JobInterrupted JobState = "interrupted"
	JobCancelled   JobState = "cancelled"
)

// Job describes the print job streamed to a printer: the one running now,
// or the last one, which stays in the snapshot after it ends until the
// next StartJob.
type Job struct {
	// File is the base name of the G-code file.
	File string
	// State is "" when no job has been started.
	State JobState
	// Percent is 0..100. It comes from the file's M73 P values once one has
	// run, and from Bytes/Size before that or when the file has none.
	Percent float64
	// MinutesLeft is from the file's M73 R values, or -1 when unknown.
	MinutesLeft int
	// Bytes of the file acknowledged by the printer, out of Size.
	Bytes, Size int64
	// StoppedAtPrinter is set on a cancelled job that was stopped at the
	// printer (its knob, or the firmware aborting) rather than by Cancel.
	StoppedAtPrinter bool
	// Speed is the speed percentage printherd last set with M220: 100 when
	// the job starts, then whatever SetSpeed asked for. A change made on
	// the printer's own knob is not reported over USB and is not shown.
	Speed int
}

// Speed limits for SetSpeed, in percent.
const (
	MinSpeed = 50
	MaxSpeed = 200
)

var (
	// ErrNotIdle is returned by StartJob unless the printer is connected,
	// idle and free of errors.
	ErrNotIdle = errors.New("printer is not idle")
	// ErrStartedSince is returned by StartJob with IfStarts when another
	// print has started in the meantime.
	ErrStartedSince = errors.New("another print was started since")
	// ErrNoJob is returned by Pause, Resume, Cancel and SetSpeed without a running
	// or paused job.
	ErrNoJob = errors.New("no job running")
	// ErrNeedsAttention is returned by Pause, Resume and SetSpeed while the printer
	// is waiting for a person at the printer (needs_attention). Cancel
	// still works.
	ErrNeedsAttention = errors.New("the printer is waiting for someone at the printer")
	// ErrPrinting is returned by Restart while a USB job is printing,
	// pausing, paused or needing attention, or its cancel sequence is
	// still being sent: resetting the board would kill the print.
	ErrPrinting = errors.New("a print is running: cancel it first")
	// ErrSDPrinting is returned by Restart while the printer is printing
	// from its own SD card.
	ErrSDPrinting = errors.New("the printer is printing from its SD card")
	// ErrNotConnected is returned by Announce while there is no working
	// link: disconnected, connecting, or the link lost. Announce never
	// opens or reopens the port.
	ErrNotConnected = errors.New("printer not connected")
	// ErrClosed is returned by every call after Close.
	ErrClosed = errors.New("printer closed")
)

// errRestartedJob is the last error after the firmware said "start" in
// the middle of a job.
const errRestartedJob = "printer restarted during print"

// cancelSequence runs after the line in flight when a running job is
// cancelled: heaters and fan off, lift 10 mm, home X, motors off.
var cancelSequence = []string{"M104 S0", "M140 S0", "M107", "G91", "G1 Z10 F600", "G90", "G28 X", "M84"}

// pausedCancelSequence cancels a paused job where it stands. M603 is
// Prusa's stop print: it clears the paused print the firmware saved in RAM
// without resuming it (M602 would reheat, go back down onto the part and
// unretract first), lifts Z, parks and cools down. Heaters off follows in
// case the firmware does not know M603.
var pausedCancelSequence = append([]string{"M603"}, heatersOff...)

// heatersOff turns the nozzle and bed heaters and the print fan off. It is
// sent whenever a job fails or is interrupted while the link is up, and
// after a stop from the printer's knob.
var heatersOff = []string{"M104 S0", "M140 S0", "M107"}

// errLongLine ends a job whose file has a command longer than
// marlin.MaxCommand: it is not G-code for a printer.
var errLongLine = errors.New("a line is far too long to be G-code")

// feedBudget is about how much of a file one feed reads without finding a
// command, so that a long comment or a stretch of blank lines does not keep
// a cancel waiting.
const feedBudget = 256 << 10

// jobRun is the actor's side of a running job. Only the actor goroutine
// touches it.
type jobRun struct {
	name  string
	f     *os.File
	r     *bufio.Reader
	size  int64
	line  []byte // the line being read, up to its comment
	skip  bool   // the rest of that line is comment
	read  int64  // bytes taken from the file
	acked int64  // bytes of the file the printer has acknowledged
	// paused stops streaming: a pause asked for here, on the knob, or
	// reported by the firmware.
	paused bool
	// pausing is set from sending M601 until the printer confirms it.
	pausing bool
	// fwPaused is set between the firmware's "action:paused" and
	// "action:resumed".
	fwPaused bool
	// attention is why the printer needs a person, or "". attnBusy marks
	// one known only from "paused for user", which clears when the
	// firmware acknowledges a line again.
	attention string
	attnBusy  bool

	m73     bool // an M73 P line has run; Percent comes from M73 now
	pct     float64
	minutes int

	onEnd func() // OnJobEnd, or nil

	ifStarts    int // IfStarts, when checkStarts is set
	checkStarts bool

	started time.Time // when StartJob was called
	source  string    // JobSource
}

// next reads the file up to its next command. It returns "" when feedBudget
// is used up first (call it again), and io.EOF at the end of the file. However
// long a line is, no more than a buffer of it is held in memory.
func (j *jobRun) next() (string, error) {
	for n := 0; n < feedBudget; {
		b, err := j.r.ReadSlice('\n')
		if err != nil && err != io.EOF && err != bufio.ErrBufferFull {
			return "", err
		}
		n += len(b)
		j.read += int64(len(b))
		if !j.skip {
			// Where marlin.Clean cuts the line.
			if i := bytes.IndexAny(b, ";*"); i >= 0 {
				b, j.skip = b[:i], true
			}
			j.line = append(j.line, b...)
			if len(bytes.TrimRight(j.line, "\r\n")) > marlin.MaxCommand {
				return "", errLongLine
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		cmd, ok := marlin.Clean(string(j.line))
		j.line, j.skip = j.line[:0], false
		if ok {
			return cmd, nil
		}
		if err == io.EOF {
			return "", io.EOF
		}
	}
	return "", nil
}

type reqKind int

const (
	reqStart reqKind = iota
	reqPause
	reqResume
	reqCancel
	reqClear
	reqSpeed
	reqRestart
	reqAnnounce
)

// request is a call from another goroutine to the actor. The actor
// answers every request on reply exactly once.
type request struct {
	kind  reqKind
	job   *jobRun // reqStart; owned by the actor only if it answers nil
	speed int     // reqSpeed, already clamped
	msg   string  // reqAnnounce, already cleaned
	beeps int     // reqAnnounce
	reply chan error
}

// JobOption configures a job started by StartJob.
type JobOption func(*jobRun)

// OnJobEnd makes StartJob call fn once the job has ended, whether it
// finished, failed, was cancelled or was interrupted, after its file is
// closed. fn runs on the printer's goroutine and must not block or call
// the printer. It is not called when StartJob returns an error.
func OnJobEnd(fn func()) JobOption { return func(j *jobRun) { j.onEnd = fn } }

// IfStarts makes StartJob refuse with ErrStartedSince unless
// Snapshot.Starts is still n: the bed was seen clear when it was n.
func IfStarts(n int) JobOption { return func(j *jobRun) { j.ifStarts, j.checkStarts = n, true } }

// JobSource says where the job came from ("prusaslicer" or "browser"); it
// is only passed on in the JobRecord.
func JobSource(src string) JobOption { return func(j *jobRun) { j.source = src } }

// JobRecord describes a job that has ended, for the hook set with
// SetJobEndHook. Printer is the name the actor was started with.
type JobRecord struct {
	Printer string
	// File is the job's name (JobName); empty for a print from the
	// printer's own SD card, whose file name is not known.
	File           string
	Started, Ended time.Time
	// State is JobFinished, JobCancelled, JobFailed or JobInterrupted.
	State JobState
	// Source is the JobSource, or "sd" for an SD-card print.
	Source string
}

// SetJobEndHook sets fn to be called for every job that ends (and for
// every print from the printer's SD card that ends), once, on the
// printer's goroutine: fn must not block or call the printer. The
// outcome of an SD print is only known roughly: it is "finished" when M27
// stops reporting it, "interrupted" when the link is lost.
func (p *Printer) SetJobEndHook(fn func(JobRecord)) {
	p.mu.Lock()
	p.jobHook = fn
	p.mu.Unlock()
}

func (p *Printer) recordJob(r JobRecord) {
	p.mu.Lock()
	fn := p.jobHook
	p.mu.Unlock()
	if fn != nil {
		r.Printer, r.Ended = p.name, time.Now()
		fn(r)
	}
}

// JobName sets the name the job is shown and logged under, such as the
// file's path in the library. By default it is the base name of the path
// given to StartJob.
func JobName(name string) JobOption { return func(j *jobRun) { j.name = name } }

// StartJob opens the G-code file at path and streams it to the printer,
// one line in flight at a time. It returns ErrNotIdle unless the printer
// is connected and idle. It does not ask whether the bed is clear; callers
// must have done that.
func (p *Printer) StartJob(path string, opts ...JobOption) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err == nil && fi.IsDir() {
		err = fmt.Errorf("%s is a directory", path)
	}
	if err != nil {
		f.Close()
		return err
	}
	j := &jobRun{
		name:    filepath.Base(path),
		f:       f,
		r:       bufio.NewReaderSize(f, 32<<10),
		size:    fi.Size(),
		minutes: -1,
		started: time.Now(),
	}
	for _, o := range opts {
		o(j)
	}
	if err := p.do(request{kind: reqStart, job: j}); err != nil {
		f.Close()
		return err
	}
	return nil
}

// Pause stops streaming and sends M601. The state is pausing until the
// printer confirms, then paused. Pausing a paused job does nothing. It
// returns ErrNeedsAttention while the printer waits for a person.
func (p *Printer) Pause() error { return p.do(request{kind: reqPause}) }

// Resume sends M602 and continues streaming. Resuming a running job does
// nothing. It returns ErrNeedsAttention while the printer waits for a
// person; that is resolved at the printer.
func (p *Printer) Resume() error { return p.do(request{kind: reqResume}) }

// Cancel stops streaming and lets the line in flight finish. A running
// job then gets the heaters and fan off, a 10 mm lift, X homed and the
// motors off; a paused job is stopped where it is with M603 and heaters
// off. The printer is idle once that sequence is acknowledged.
func (p *Printer) Cancel() error { return p.do(request{kind: reqCancel}) }

// ClearError acknowledges an error and clears LastError. After a link lost
// mid-job (connection_lost) it allows the printer to reconnect; after a
// failed or interrupted job (error) it resynchronises line numbers and
// returns the printer to idle. Elsewhere it only clears LastError.
func (p *Printer) ClearError() error { return p.do(request{kind: reqClear}) }

// SetSpeed sets the print speed to pct percent with M220, clamped to
// MinSpeed..MaxSpeed. The command goes after the line in flight, before
// the file's next line. It works while a job is printing, pausing or
// paused; it returns ErrNoJob without one and ErrNeedsAttention while the
// printer waits for someone at it.
func (p *Printer) SetSpeed(pct int) error {
	return p.do(request{kind: reqSpeed, speed: min(max(pct, MinSpeed), MaxSpeed)})
}

// Beep is the command Announce sends for each beep: 880 Hz for 200 ms.
const Beep = "M300 S880 P200"

// Announce shows msg on the printer's LCD with M117 and, when beeps is
// above 0 and the printer is idle, sounds that many beeps. A printer that
// is printing, paused, or printing from its SD card gets only the message,
// never a beep. The commands go through the printer's own link after the
// line in flight and before the next line of a job, the same way the speed
// buttons do, so a streamed file stays intact and in order. It never opens
// or reopens the port: while there is no working link it returns
// ErrNotConnected, and ErrNotIdle while the printer is in an error state.
func (p *Printer) Announce(msg string, beeps int) error {
	return p.do(request{kind: reqAnnounce, msg: lcdText(msg), beeps: min(max(beeps, 0), 10)})
}

// lcdText cleans msg for an M117 line: printable ASCII only, no ";" or
// "*", which would end the command, and no longer than 40 characters.
func lcdText(msg string) string {
	var b strings.Builder
	for _, r := range msg {
		switch {
		case r == ';' || r == '*':
			b.WriteByte(' ')
		case r >= ' ' && r < 0x7f:
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if len(out) > 40 {
		out = strings.TrimSpace(out[:40])
	}
	return out
}

// Restart resets the printer's board by closing the link and opening it
// again, which toggles DTR like the board's reset button, then reconnects
// through "start" and the handshake. It clears an error that stopped the
// printer. It is never called automatically.
func (p *Printer) Restart() error { return p.do(request{kind: reqRestart}) }

func (p *Printer) do(r request) error {
	r.reply = make(chan error, 1)
	select {
	case p.reqs <- r:
	case <-p.exited:
		return ErrClosed
	}
	return <-r.reply
}

// answerOffline answers a request while there is no working link. It
// reports whether the request asks to connect now: ClearError or Restart.
// Both reopen the port, and so reset the printer, the same way.
func (p *Printer) answerOffline(r request) bool {
	switch r.kind {
	case reqStart:
		r.reply <- ErrNotIdle
	case reqClear:
		p.update(func(s *Snapshot) { s.setError("", "") })
		r.reply <- nil
		return true
	case reqRestart:
		r.reply <- nil
		return true
	case reqAnnounce:
		r.reply <- ErrNotConnected
	default:
		r.reply <- ErrNoJob
	}
	return false
}

// finishJob ends the current job in state js, closes its file, and applies
// fn to the same snapshot update.
func (p *Printer) finishJob(js JobState, fn func(*Snapshot)) {
	j := p.job
	if j == nil {
		return
	}
	p.job = nil
	j.f.Close()
	p.log.Info("job ended", "file", j.name, "state", js)
	p.update(func(s *Snapshot) {
		s.Job.State = js
		s.Job.Bytes = j.acked
		s.Attention = ""
		if fn != nil {
			fn(s)
		}
	})
	p.recordJob(JobRecord{File: j.name, Started: j.started, State: js, Source: j.source})
	if j.onEnd != nil {
		j.onEnd()
	}
}

// jobAcked records that the file line cmd, ending at byte end, was
// acknowledged. The snapshot changes only when the shown progress does,
// so a fast stream does not flood subscribers.
func (p *Printer) jobAcked(j *jobRun, cmd string, end int64) {
	if p.job != j {
		return
	}
	j.acked = end
	if pct, mins, ok := parseM73(cmd); ok {
		if pct >= 0 {
			j.m73, j.pct = true, pct
		}
		if mins >= 0 {
			j.minutes = mins
		}
	}
	pct := j.pct
	if !j.m73 && j.size > 0 {
		pct = 100 * float64(j.acked) / float64(j.size)
	}
	pct = math.Floor(pct*10) / 10
	p.mu.Lock()
	same := p.snap.Job.Percent == pct && p.snap.Job.MinutesLeft == j.minutes
	p.mu.Unlock()
	if same {
		return
	}
	p.update(func(s *Snapshot) {
		s.Job.Percent, s.Job.MinutesLeft, s.Job.Bytes = pct, j.minutes, j.acked
	})
}

// parseM73 reads PrusaSlicer's "M73 P<percent> R<minutes left>". Either
// value is -1 when absent. The silent-mode "M73 Q.. S.." form is ignored.
func parseM73(cmd string) (pct float64, mins int, ok bool) {
	f := strings.Fields(cmd)
	if len(f) == 0 || !strings.EqualFold(f[0], "M73") {
		return 0, 0, false
	}
	pct, mins = -1, -1
	for _, a := range f[1:] {
		if len(a) < 2 {
			continue
		}
		v, err := strconv.ParseFloat(a[1:], 64)
		if err != nil || v < 0 {
			continue
		}
		switch a[0] {
		case 'P', 'p':
			pct = min(v, 100)
		case 'R', 'r':
			mins = int(v)
		}
	}
	return pct, mins, pct >= 0 || mins >= 0
}
