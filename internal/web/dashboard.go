package web

import (
	"fmt"
	"strings"
	"time"

	"github.com/fimarkaj/printherd/internal/printer"
)

// cardView is one printer card, formatted for display. The template
// renders it on page load and the "printer" live event carries it as JSON,
// so all formatting happens here and the page script only places text.
type cardView struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	State      string  `json:"state"` // a printer.State; also the card's CSS class
	StateLabel string  `json:"stateLabel"`
	Nozzle     string  `json:"nozzle"`
	Bed        string  `json:"bed"`
	File       string  `json:"file"`
	JobLabel   string  `json:"jobLabel"` // the job's outcome once it has ended
	Percent    float64 `json:"percent"`
	PercentTxt string  `json:"percentText"`
	TimeLeft   string  `json:"timeLeft"`
	LastError  string  `json:"lastError"`
	// Cause is the kind of trouble LastError is about (a printer.Cause).
	Cause string `json:"cause"`
	// Cancelling: the print is cancelled, but the printer still works on the
	// line it had, which may be a heat-up. No button does anything until then.
	Cancelling bool `json:"cancelling"`
	// Attention says why the printer needs someone at it, or is "".
	Attention string `json:"attention"`
	Ready     string `json:"ready"` // file pre-selected for this printer
	CanPause  bool   `json:"canPause"`
	CanResume bool   `json:"canResume"`
	CanCancel bool   `json:"canCancel"`
	// CanSpeed shows the speed buttons: printing, pausing or paused.
	// Speed is "Speed 120% (set from dashboard)" then, else "".
	CanSpeed bool   `json:"canSpeed"`
	Speed    string `json:"speed"`
	CanClear bool   `json:"canClear"`
	// CanIdentify shows Identify: the printer has a working link, so its
	// LCD can say who it is (a printing printer gets the message only).
	CanIdentify bool `json:"canIdentify"`
	// CanRestart shows Restart: idle, error, disconnected, or
	// connection_lost once the job is marked interrupted. RestartConfirm is
	// the question the page asks first, or "".
	CanRestart     bool   `json:"canRestart"`
	RestartConfirm string `json:"restartConfirm"`
	// CanStart is true when the printer is idle: it shows Start, the
	// "Ready to start" button and the multi-start checkbox.
	CanStart bool `json:"canStart"`
	// Alert is the alert kind ("finished", "failed", "interrupted",
	// "connection_lost", "needs_attention", "stopped_at_printer") or "".
	// AlertID is new each time one fires.
	Alert     string `json:"alert"`
	AlertID   int64  `json:"alertId"`
	AlertText string `json:"alertText"`
	// Pi is the linked Pi the printer is on ("Pi 2"), "" for this Pi's own.
	Pi string `json:"pi"`
	// Clash warns that the name is also used on another Pi, or is "".
	Clash string `json:"clash"`
	// GcodeURL is where the 3D view loads the running or paused job's
	// G-code (its staged copy), or "" when there is none to show. Acked
	// is how many of its bytes the printer has acknowledged: drawn solid,
	// the rest as a ghost.
	GcodeURL string `json:"gcodeUrl"`
	Acked    int64  `json:"acked"`

	// What the card shows, worked out by derive (the page only places it).
	// DoneAt is the clock time the print should end, "" when unknown.
	DoneAt string `json:"doneAt"`
	// Pct is the progress as "42%"; HasJob says the card shows progress.
	Pct    string `json:"pct"`
	HasJob bool   `json:"hasJob"`
	// Free: idle with nothing waiting to be dealt with.
	Free bool `json:"free"`
	// Group is the filter group: free, printing, needs or offline.
	Group string `json:"group"`
	// Pic is the picture (idle, printing, paused, attention, finished);
	// Dim greys it; Badge is the icon on it ("" for none).
	Pic   string `json:"pic"`
	Dim   bool   `json:"dim"`
	Badge string `json:"badge"`
	// Note is the one quiet line under the progress, Hint the line on a
	// free card.
	Note string `json:"note"`
	Hint string `json:"hint"`
	// Why explains an error under its text, "" when the cause is not
	// known, and Steps, a line each, say what to do about it. ClearStep:
	// the last step is Clear error. All are empty outside the error state.
	Why       string `json:"why"`
	Steps     string `json:"steps"`
	ClearStep bool   `json:"clearStep"`
	// SDPrinting: the printer prints from its SD card, also while the card
	// shows an error. SDHeld: the link was lost during such a print, which
	// may still be running; reopening the port would end it.
	SDPrinting bool `json:"sdPrinting"`
	SDHeld     bool `json:"sdHeld"`
	// Model: the card can show the 3D model of its job (GcodeURL, and a
	// state in which a job is on the bed).
	Model bool `json:"model"`
}

// derive fills the display fields from the rest. It runs on every card,
// also those of a linked Pi (which may run an older build without them).
func (v *cardView) derive() {
	st := printer.State(v.State)
	v.Free = st == printer.StateIdle && v.Alert == ""
	switch st {
	case printer.StatePrinting, printer.StateSDPrinting, printer.StatePausing:
		v.Group = "printing"
	case printer.StateDisconnected, printer.StateConnecting, "offline":
		v.Group = "offline"
	default:
		v.Group = "needs"
	}
	if v.Free {
		v.Group = "free"
	}
	if st == printer.StateIdle {
		switch v.Alert {
		case "":
			v.StateLabel = "Free"
		case "finished":
			v.StateLabel = "Finished"
		case "failed":
			v.StateLabel = "Failed"
		case "interrupted":
			v.StateLabel = "Interrupted"
		case "stopped_at_printer":
			v.StateLabel = "Stopped"
		}
	}
	running := st == printer.StatePrinting || st == printer.StatePausing || st == printer.StatePaused ||
		st == printer.StateNeedsAttention || st == printer.StateSDPrinting
	v.HasJob = !v.Free && (v.Percent > 0 || running) && st != printer.StateError
	v.Pct = fmt.Sprintf("%d%%", int(v.Percent+0.5))
	v.Dim, v.Badge = false, ""
	switch {
	case st == "offline":
		v.Pic, v.Dim, v.Badge = "idle", true, "server-off"
	case st == printer.StateConnectionLost || st == printer.StateDisconnected:
		v.Pic, v.Dim, v.Badge = "idle", true, "unplug"
	case st == printer.StateConnecting:
		v.Pic, v.Dim, v.Badge = "idle", true, "power"
	case st == printer.StateNeedsAttention || st == printer.StateError:
		v.Pic = "attention"
	case st == printer.StatePaused || st == printer.StatePausing:
		v.Pic = "paused"
	case st == printer.StatePrinting || st == printer.StateSDPrinting:
		v.Pic = "printing"
	case v.Alert == "finished":
		v.Pic = "finished"
	case v.Alert == "failed" || v.Alert == "interrupted":
		v.Pic = "attention"
	default:
		v.Pic = "idle"
	}
	switch {
	case st == "offline":
		pi := v.Pi
		if pi == "" {
			pi = "The linked Pi"
		}
		v.Note = pi + " isn't answering. Its printers keep printing."
	case v.Cancelling:
		v.Note = "Cancelling. The heaters can still be on."
		if v.Attention != "" {
			v.Note = "Cancelling. First: " + v.Attention
		}
	case st == printer.StateNeedsAttention:
		v.Note = v.Attention
	case st == printer.StateError:
		v.Note = v.LastError
	case v.Alert == "interrupted" || v.Alert == "failed" || st == printer.StateConnectionLost:
		v.Note = v.AlertText
		if v.Note == "" {
			v.Note = "Lost its USB connection."
		}
	case v.Alert == "finished":
		v.Note = "Take the part off the bed."
	case v.Alert == "stopped_at_printer":
		v.Note = v.AlertText
	case st == printer.StatePaused:
		v.Note = "Paused. Open it to resume."
	case st == printer.StateConnecting:
		v.Note = "Connecting…"
	case st == printer.StateDisconnected && printer.Cause(v.Cause) == printer.CausePort:
		v.Note = v.LastError
	case st == printer.StateDisconnected:
		v.Note = "Switched off or unplugged."
	default:
		v.Note = ""
	}
	v.Why, v.Steps, v.ClearStep = "", "", false
	if st == printer.StateError {
		var steps []string
		v.Why, steps, v.ClearStep = errorAdvice(printer.Cause(v.Cause))
		v.Steps = strings.Join(steps, "\n")
		if v.SDPrinting {
			// The usual advice is about a printer that has stopped.
			v.Why = "The printer is printing from its own SD card now."
			v.Steps = "Wait until the print has finished, or stop it at the printer."
			v.ClearStep, v.CanRestart = true, false
		}
	}
	v.Hint = ""
	if v.Free {
		v.Hint = "Tap to start a print"
		if v.Ready != "" {
			v.Hint = "Ready: " + v.Ready
		}
	}
	v.Model = v.GcodeURL != "" && (st == printer.StatePrinting || st == printer.StatePausing ||
		st == printer.StatePaused || st == printer.StateNeedsAttention)
}

// Class is the card's CSS class list.
func (v cardView) Class() string {
	c := "card state-" + v.State
	if v.Alert != "" {
		c += " alert alert-" + v.Alert
	}
	if v.Model {
		c += " has-model"
	}
	if len([]rune(v.Name)) > 6 {
		c += " long-name"
	}
	return c
}

// Scale is the progress bar's scaleX value.
func (v cardView) Scale() string { return fmt.Sprintf("%.4f", min(max(v.Percent, 0), 100)/100) }

// blankCard is the card the page clones for a printer that appears after
// it loaded; the first live event fills it in.
func blankCard() cardView {
	v := cardView{
		State: string(printer.StateDisconnected), StateLabel: stateLabels[printer.StateDisconnected],
		Nozzle: dash, Bed: dash, File: dash, PercentTxt: dash, TimeLeft: dash,
	}
	v.derive()
	return v
}

var stateLabels = map[printer.State]string{
	printer.StateDisconnected:   "Disconnected",
	printer.StateConnecting:     "Connecting",
	printer.StateIdle:           "Free",
	printer.StatePrinting:       "Printing",
	printer.StatePausing:        "Pausing…",
	printer.StatePaused:         "Paused",
	printer.StateNeedsAttention: "Needs attention",
	printer.StateConnectionLost: "Connection lost",
	printer.StateError:          "Error",
	printer.StateSDPrinting:     "Printing from SD",
}

// identifiable is the states with a working link, where Identify works.
var identifiable = map[printer.State]bool{
	printer.StateIdle: true, printer.StatePrinting: true, printer.StatePausing: true,
	printer.StatePaused: true, printer.StateNeedsAttention: true, printer.StateSDPrinting: true,
}

var jobLabels = map[printer.JobState]string{
	printer.JobFinished:    "Finished",
	printer.JobFailed:      "Failed",
	printer.JobInterrupted: "Print interrupted",
	printer.JobCancelled:   "Cancelled",
}

const dash = "–"

// cancelling reports whether a cancelled job still waits for the printer to
// finish the line in flight.
func cancelling(snap printer.Snapshot) bool {
	switch snap.State {
	case printer.StatePrinting, printer.StatePausing, printer.StatePaused, printer.StateNeedsAttention:
		return snap.Job.State == printer.JobCancelled
	}
	return false
}

func (s *server) card(id string, snap printer.Snapshot) cardView {
	name := s.name(id)
	v := cardView{
		ID:         id,
		Name:       name,
		State:      string(snap.State),
		StateLabel: stateLabels[snap.State],
		Nozzle:     dash,
		Bed:        dash,
		File:       dash,
		PercentTxt: dash,
		TimeLeft:   dash,
		LastError:  snap.LastError,
		Cause:      string(snap.Cause),
		Attention:  snap.Attention,
		SDPrinting: snap.SD.Total > 0,
		SDHeld:     snap.SDHeld,
		CanPause:   snap.State == printer.StatePrinting,
		CanResume:  snap.State == printer.StatePaused,
		CanCancel: snap.State == printer.StatePrinting || snap.State == printer.StatePaused ||
			snap.State == printer.StatePausing || snap.State == printer.StateNeedsAttention,
		CanClear: snap.LastError != "" || snap.State == printer.StateError ||
			snap.State == printer.StateConnectionLost,
		CanIdentify: identifiable[snap.State],
		CanStart:    snap.State == printer.StateIdle,
		CanSpeed: snap.State == printer.StatePrinting || snap.State == printer.StatePausing ||
			snap.State == printer.StatePaused,
	}
	if cancelling(snap) {
		v.Cancelling, v.StateLabel = true, "Cancelling…"
		v.CanPause, v.CanResume, v.CanCancel, v.CanSpeed = false, false, false, false
	}
	if v.CanSpeed {
		// The knob's own changes are not reported over USB: say whose
		// number this is.
		v.Speed = fmt.Sprintf("Speed %d%% (set from dashboard)", snap.Job.Speed)
	}
	switch snap.State {
	case printer.StateIdle, printer.StateError, printer.StateDisconnected:
		v.CanRestart, v.RestartConfirm = true, "Restart "+name+"?"
	case printer.StateConnectionLost:
		// Only once the job is marked interrupted. After a link lost during
		// an SD print, which may still be running, the card offers only
		// Clear error.
		// An interrupted job can also be an earlier one, still in the
		// snapshot when an SD print loses the link.
		if snap.Job.State == printer.JobInterrupted && !snap.SDHeld {
			v.CanRestart, v.RestartConfirm = true, name+"'s print is lost. Restart the printer?"
		}
	}
	s.mu.Lock()
	v.Clash = s.linkClashLocked(name, "")
	s.mu.Unlock()
	if a, ok := s.alertFor(id); ok {
		v.Alert, v.AlertID, v.AlertText = a.Kind, a.ID, alertText(name, a)
	}
	if v.StateLabel == "" {
		v.StateLabel = string(snap.State)
	}
	if !snap.TempAt.IsZero() {
		t := snap.Temp
		v.Nozzle = fmt.Sprintf("%.1f / %.0f °C", t.Nozzle, t.NozzleTarget)
		v.Bed = fmt.Sprintf("%.1f / %.0f °C", t.Bed, t.BedTarget)
	}
	j := snap.Job
	if j.State != "" {
		v.File = j.File
		v.Percent = min(max(j.Percent, 0), 100)
		v.PercentTxt = fmt.Sprintf("%.1f %%", v.Percent)
		v.JobLabel = jobLabels[j.State]
		if j.State == printer.JobCancelled && j.StoppedAtPrinter {
			v.JobLabel = "Stopped at printer"
		}
		if v.GcodeURL = s.gcodeURL(id, snap); v.GcodeURL != "" {
			v.Acked = j.Bytes
		}
		if (j.State == printer.JobRunning || j.State == printer.JobPaused) && j.MinutesLeft >= 0 {
			v.TimeLeft = formatMinutes(j.MinutesLeft)
		}
	}
	if snap.State == printer.StateSDPrinting && snap.SD.Total > 0 {
		v.File, v.JobLabel, v.TimeLeft = "(printer's SD card)", "", dash
		v.Percent = min(max(100*float64(snap.SD.Done)/float64(snap.SD.Total), 0), 100)
		v.PercentTxt = fmt.Sprintf("%.1f %%", v.Percent)
	}
	if snap.SDHeld {
		// What is left of an earlier job says nothing about the SD print.
		v.File, v.JobLabel, v.TimeLeft = "(printer's SD card)", "", dash
		v.Percent, v.PercentTxt, v.GcodeURL, v.Acked = 0, "", "", 0
	}
	if (j.State == printer.JobRunning || j.State == printer.JobPaused) && j.MinutesLeft >= 0 {
		v.DoneAt = s.now().Add(time.Duration(j.MinutesLeft) * time.Minute).Format("15:04")
	}
	if s.lib != nil {
		if f, ok := s.lib.Ready(name); ok {
			v.Ready = f
		}
	}
	v.derive()
	return v
}

// formatMinutes turns minutes left into "45 min" or "2 h 05 min".
func formatMinutes(m int) string {
	if m < 60 {
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d h %02d min", m/60, m%60)
}

// libraryView is the library panel, formatted for display.
type libraryView struct {
	// Offline is true when the library cannot be used: uploads and Start
	// are refused. OfflineText says so in words (see wording.go).
	Offline     bool   `json:"offline"`
	OfflineText string `json:"offlineText"`
	// Subtitle is the line under the Library page's title.
	Subtitle string `json:"-"`
	// SettingsMissing is true when the settings dir is missing or not
	// writable: settings are kept in memory only.
	SettingsMissing bool       `json:"settingsMissing"`
	Files           []fileView `json:"files"`
	// Space is "12.3 GB free of 57.6 GB", or "" when unknown.
	Space   string  `json:"space"`
	UsedPct float64 `json:"usedPct"`
	// Warn is true from 90% full.
	Warn bool `json:"warn"`
}

type fileView struct {
	Name     string `json:"name"`
	Size     string `json:"size"`
	Modified string `json:"modified"`
	// Bytes and MTime (Unix seconds) are the raw values, for sorting.
	Bytes int64 `json:"bytes"`
	MTime int64 `json:"mtime"`
}

// warnUsedPct is the disk usage from which the panel warns.
const warnUsedPct = 90

func (s *server) libraryView() libraryView {
	v := libraryView{Files: []fileView{}, SettingsMissing: s.cfg != nil && s.cfg.StorageMissing(),
		OfflineText: offlineText(s.lib), Subtitle: librarySubtitle(s.lib)}
	if s.lib == nil {
		v.Offline = true
		return v
	}
	files, err := s.lib.List()
	if err != nil {
		v.Offline = true
		return v
	}
	for _, f := range files {
		v.Files = append(v.Files, fileView{
			Name:     f.Name,
			Size:     humanBytes(uint64(max(f.Size, 0))),
			Modified: f.ModTime.Local().Format("2006-01-02 15:04"),
			Bytes:    max(f.Size, 0),
			MTime:    f.ModTime.Unix(),
		})
	}
	if used, free, total, err := s.usage(); err == nil && total > 0 {
		v.UsedPct = float64(int(1000*float64(used)/float64(total))) / 10
		v.Warn = v.UsedPct >= warnUsedPct
		v.Space = fmt.Sprintf("%s free of %s", humanBytes(free), humanBytes(total))
	}
	return v
}

func humanBytes(n uint64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "kMGTPE"[exp])
}
