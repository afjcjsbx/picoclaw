package cliui

import (
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// FormatCLIError formats an error for stderr. When ctx is the command that was
// running when the error occurred and the message is a usage error, the
// command help is appended.
func FormatCLIError(msg string, ctx *cobra.Command) string {
	msg = strings.TrimRight(msg, "\n")
	s := paint(os.Stderr, sgrRed, "Error:") + " " + msg + "\n"
	if ctx != nil && showErrHint(msg) {
		s += "\n" + RenderCommandHelp(ctx)
	}
	return s
}

func showErrHint(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "unknown flag") ||
		strings.Contains(m, "unknown shorthand flag") ||
		strings.Contains(m, "flag needs an argument") ||
		strings.Contains(m, "invalid argument") ||
		strings.Contains(m, "required flag") ||
		strings.Contains(m, "usage:")
}
