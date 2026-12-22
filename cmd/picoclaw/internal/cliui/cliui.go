// Package cliui renders human-oriented CLI output as plain text. Colors are
// ANSI 16-color escapes, written only when the destination is a terminal and
// colors are not disabled (--no-color, NO_COLOR, TERM=dumb). With colors off
// the output is byte-identical to what a pipe receives.
package cliui

import (
	"io"
	"os"
	"sync/atomic"

	"golang.org/x/term"
)

// SGR parameters of the 16-color palette: every terminal renders them, so no
// color-profile detection is needed.
const (
	sgrBlue  = "1;34"
	sgrRed   = "1;31"
	sgrGreen = "32"
	sgrGray  = "90"
)

var colorsOff atomic.Bool

// isTerminal is a variable so tests can force the colored path.
var isTerminal = term.IsTerminal

// Init turns colors off for this process when disableAnsiColors is true (e.g.
// --no-color, NO_COLOR, or TERM=dumb).
func Init(disableAnsiColors bool) {
	colorsOff.Store(disableAnsiColors)
}

// paint wraps s in an SGR escape when w is a terminal and colors are enabled.
func paint(w io.Writer, sgr, s string) string {
	f, ok := w.(*os.File)
	if !ok || colorsOff.Load() || !isTerminal(int(f.Fd())) {
		return s
	}
	return "\x1b[" + sgr + "m" + s + "\x1b[0m"
}

// label paints the "Key:" part of a "Key: value" line.
func label(w io.Writer, key string) string {
	return paint(w, sgrBlue, key)
}

// mark is a green check or a red cross.
func mark(w io.Writer, ok bool) string {
	if ok {
		return paint(w, sgrGreen, "✓")
	}
	return paint(w, sgrRed, "✗")
}
