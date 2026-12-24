package marlin

import (
	"strconv"
	"strings"
)

// Response is one parsed line from the printer. The concrete type is one of
// OK, Resend, Busy, Error, Temperature, SDProgress, Start, Action or Other.
type Response interface{ isResponse() }

// OK acknowledges the line in flight. The MK3 answers M105 on the ok line
// itself ("ok T:210.0 /210.0 B:60.0 /60.0 ..."); Temp holds that report,
// and is nil on a plain ok.
type OK struct{ Temp *Temperature }

// Resend asks for the stream to be rewound to Line.
type Resend struct{ Line int }

// Busy is an "echo:busy: <reason>" keepalive, such as "processing" or
// "paused for user". Whatever the reason, wait without timing out.
type Busy struct{ Reason string }

// WaitingForUser reports whether the firmware is waiting for a person at
// the printer: "paused for user" (an M600 filament change, M0/M1, a
// stopped printer) or "paused for input".
func (b Busy) WaitingForUser() bool { return strings.HasPrefix(b.Reason, "paused for") }

// Action is a host-action line, which stock Prusa firmware sends during a
// USB print to tell the host what happened at the printer or to ask it to
// act. Firmware up to 3.13 writes "// action:<name>", 3.14 writes
// "//action:<name>"; both parse. Name is the word after "action:", Arg
// the rest of the line ("notification Filament runout detected!" has Name
// "notification" and Arg "Filament runout detected!").
//
// The names the MK3 sends: "pause" and "resume" (the knob asks the host to
// pause or resume a USB print), "paused" and "resumed" (the firmware
// itself paused or resumed: M601/M602, an M600 filament change), "cancel"
// (the print was stopped at the printer; the firmware has already dropped
// its queue and parks on its own), "notification", and a few the host
// ignores ("ready", "not_ready", "start", "shutdown", "uvlo_*",
// "dump_available").
type Action struct{ Name, Arg string }

// Error is a firmware "Error:" line. Msg is the text after the prefix.
type Error struct{ Msg string }

// Temperature is a temperature report (M105 reply or M155 auto-report).
type Temperature struct {
	Nozzle, NozzleTarget float64
	Bed, BedTarget       float64
}

// SDProgress is an M27 reply for a print running from the printer's SD card.
type SDProgress struct{ Done, Total int64 }

// Start is the line the firmware prints after a reset.
type Start struct{}

// Other is any line not recognised above, kept verbatim.
type Other struct{ Raw string }

func (OK) isResponse()          {}
func (Resend) isResponse()      {}
func (Busy) isResponse()        {}
func (Error) isResponse()       {}
func (Temperature) isResponse() {}
func (SDProgress) isResponse()  {}
func (Start) isResponse()       {}
func (Action) isResponse()      {}
func (Other) isResponse()       {}

// ParseResponse classifies one line received from the printer. It never
// fails: anything unrecognised or malformed comes back as Other.
func ParseResponse(line string) Response {
	s := strings.TrimSpace(line)
	switch {
	case s == "ok":
		return OK{}
	case strings.HasPrefix(s, "ok "):
		if t, ok := parseTemperature(strings.TrimSpace(s[len("ok "):])); ok {
			return OK{Temp: &t}
		}
		return OK{}
	case s == "start":
		return Start{}
	case strings.HasPrefix(s, "echo:busy:"):
		return Busy{Reason: strings.TrimSpace(strings.TrimPrefix(s, "echo:busy:"))}
	case strings.HasPrefix(s, "Resend:"):
		n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(s, "Resend:")))
		if err != nil || n < 0 {
			break
		}
		return Resend{Line: n}
	case strings.HasPrefix(s, "//"):
		if a, ok := parseAction(s[2:]); ok {
			return a
		}
	case strings.HasPrefix(s, "Error:"):
		return Error{Msg: strings.TrimSpace(strings.TrimPrefix(s, "Error:"))}
	case strings.HasPrefix(s, "T:"):
		if t, ok := parseTemperature(s); ok {
			return t
		}
	case strings.HasPrefix(s, "SD printing byte "):
		if p, ok := parseSDProgress(strings.TrimPrefix(s, "SD printing byte ")); ok {
			return p
		}
	}
	return Other{Raw: line}
}

// parseTemperature reads the T: and B: current/target pairs and ignores the
// rest (T0:, @:, B@:, P:, A:). The target may follow as "/x" in the same or
// the next field. T: is required; B: is read when present.
func parseTemperature(s string) (Temperature, bool) {
	var t Temperature
	var haveNozzle bool
	fields := strings.Fields(s)
	for i := 0; i < len(fields); i++ {
		key, val, found := strings.Cut(fields[i], ":")
		if !found || (key != "T" && key != "B") {
			continue
		}
		cur, tgt, hasTgt := strings.Cut(val, "/")
		if !hasTgt && i+1 < len(fields) && strings.HasPrefix(fields[i+1], "/") {
			tgt, hasTgt = fields[i+1][1:], true
			i++
		}
		c, err1 := strconv.ParseFloat(cur, 64)
		g, err2 := strconv.ParseFloat(tgt, 64)
		if !hasTgt || err1 != nil || err2 != nil {
			return Temperature{}, false
		}
		if key == "T" {
			t.Nozzle, t.NozzleTarget, haveNozzle = c, g, true
		} else {
			t.Bed, t.BedTarget = c, g
		}
	}
	return t, haveNozzle
}

// parseAction reads " action:<name> <arg>" or "action:<name> <arg>".
func parseAction(s string) (Action, bool) {
	rest, ok := strings.CutPrefix(strings.TrimLeft(s, " "), "action:")
	if !ok {
		return Action{}, false
	}
	name, arg, _ := strings.Cut(strings.TrimSpace(rest), " ")
	if name == "" {
		return Action{}, false
	}
	return Action{Name: name, Arg: strings.TrimSpace(arg)}, true
}

func parseSDProgress(s string) (SDProgress, bool) {
	a, b, ok := strings.Cut(strings.TrimSpace(s), "/")
	if !ok {
		return SDProgress{}, false
	}
	done, err1 := strconv.ParseInt(a, 10, 64)
	total, err2 := strconv.ParseInt(b, 10, 64)
	if err1 != nil || err2 != nil || done < 0 || total < 0 {
		return SDProgress{}, false
	}
	return SDProgress{Done: done, Total: total}, true
}
