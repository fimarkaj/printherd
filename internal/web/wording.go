package web

import (
	"github.com/fimarkaj/printherd/internal/library"
	"github.com/fimarkaj/printherd/internal/printer"
)

// What people read when the library cannot be used. A local library is a
// folder on the Pi; only a library that is a network share is called a
// shared folder. Every page, script and API answer takes its text from here.
//
// The scripts look for the word "offline" (preview.js), and PrusaSlicer
// shows API errors as they are, so each text is one line.

// libraryOffline is the short form, for JSON errors.
const libraryOffline = "library offline"

func shared(l *library.Library) bool { return l != nil && l.Shared() }

// offlineText says that the library cannot be used, and why.
func offlineText(l *library.Library) string {
	if shared(l) {
		return "Library offline: the shared folder is not reachable."
	}
	return "Library offline: the library folder is missing or cannot be opened."
}

// saveOfflineText is for an upload that could not be written.
func saveOfflineText(l *library.Library) string {
	if shared(l) {
		return "Library offline: the shared folder is not reachable or not writable. Upload refused."
	}
	return "Library offline: the library folder is missing or not writable. Upload refused."
}

// noSpaceText is for an upload that does not fit on the disk.
func noSpaceText(l *library.Library) string {
	if shared(l) {
		return "Not enough disk space: the shared folder's disk is full. Delete old files, then upload again."
	}
	return "Not enough disk space on the Pi: an upload must leave some space free for the system. Delete old files from the library, then upload again."
}

// librarySubtitle is the line under the Library page's title.
func librarySubtitle(l *library.Library) string {
	where := "G-code files stored on the Pi."
	if shared(l) {
		where = "G-code files in the shared folder."
	}
	return where + " Open one to see it in 3D and send it to a printer."
}

// errorAdvice is what the error panel says under the error's own text: why
// it happened, and what to do. clear says that Clear error is the last step;
// it is not when the printer comes back by itself. A linked Pi of another
// version may send no cause, or one this Pi does not know: then nothing is
// claimed about the reason.
func errorAdvice(c printer.Cause) (why string, steps []string, clear bool) {
	const usb = "Check the USB cable between the printer and the Pi."
	switch c {
	case printer.CauseNoAnswer:
		return "The Pi sees the printer's USB connection, but the printer sends nothing.",
			[]string{"Switch the printer on.", usb, "Wait a minute: the Pi tries again by itself."}, false
	case printer.CauseSafety:
		return "The printer stopped itself for safety. The text above is its own message.",
			[]string{"Look at the printer. If something is wrong with it, switch it off.",
				"Find the reason first. For a temperature error, check the cable and plug of the part it names.",
				"Press the printer's reset button."}, true
	case printer.CauseRestarted:
		return "Its power was interrupted, someone pressed its reset button, or it restarted by itself. The print cannot be continued.",
			[]string{"Take the part off the bed.", "If nobody reset the printer, check its power cable."}, true
	case printer.CauseSilent:
		return "The printer was printing and then sent no more answers.",
			[]string{"Look at the printer: is it switched on, and does its screen show a message?", usb}, true
	case printer.CauseRejected:
		return "The printer refused the same command again and again. A bad USB cable or a damaged file can cause this.",
			[]string{usb, "If it happens again with the same file, slice that file again."}, true
	case printer.CauseFile:
		return "The Pi could not read its copy of the file any more.",
			[]string{"Take the part off the bed.", "Start the print again later. If it fails again, upload the file again."}, true
	}
	return "", []string{"Look at the printer: is it switched on, and does its screen show a message?", usb}, true
}
