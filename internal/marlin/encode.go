// Package marlin is the pure protocol layer for Prusa MK3-family printers on
// stock Prusa firmware: line numbering, checksums and response parsing.
// It does no I/O.
package marlin

import (
	"strconv"
	"strings"
)

// MaxCommand is the longest command, in bytes before any comment, that is
// accepted from a file. The firmware's own line buffer is far smaller (96
// bytes, from its source), so nothing a printer understands is refused. A
// longer one would keep the link busy, and a cancel waiting, for its whole
// length.
const MaxCommand = 512

// Clean strips a ';' comment and surrounding whitespace from one line of
// G-code. It also cuts the line at the first '*': the firmware checksums
// only up to the first '*', so a line with one inside the command (an M117
// message, say) would be rejected every time it is sent. It reports false
// when nothing is left, meaning the line must be skipped and must not
// consume a line number.
func Clean(line string) (string, bool) {
	if i := strings.IndexAny(line, ";*"); i >= 0 {
		line = line[:i]
	}
	line = strings.TrimSpace(line)
	return line, line != ""
}

// Checksum returns the XOR of every byte in s.
func Checksum(s string) byte {
	var c byte
	for i := 0; i < len(s); i++ {
		c ^= s[i]
	}
	return c
}

// Encode returns cmd as a numbered, checksummed line ready to send:
// "N<lineNo> <cmd>*<checksum>\n". The comment is stripped first. If cmd is
// blank or only a comment, Encode returns "" and the caller must not spend
// lineNo on it; use Clean to decide before numbering.
func Encode(lineNo int, cmd string) string {
	cmd, ok := Clean(cmd)
	if !ok {
		return ""
	}
	body := "N" + strconv.Itoa(lineNo) + " " + cmd
	return body + "*" + strconv.Itoa(int(Checksum(body))) + "\n"
}
