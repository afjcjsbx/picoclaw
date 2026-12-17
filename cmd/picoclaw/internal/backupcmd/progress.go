package backupcmd

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/term"

	backuppkg "github.com/afjcjsbx/picoclaw/pkg/backup"
)

// progressPrinter renders throttled backup progress to stderr. On a terminal
// it updates one line in place; otherwise it writes periodic log lines.
type progressPrinter struct {
	out      io.Writer
	terminal bool
	last     time.Time
	lineOpen bool
	lineLen  int
	lastLine string
}

func newProgressPrinter(out io.Writer) *progressPrinter {
	terminal := false
	if file, ok := out.(*os.File); ok {
		terminal = term.IsTerminal(int(file.Fd()))
	}
	return &progressPrinter{out: out, terminal: terminal}
}

func (p *progressPrinter) Update(event backuppkg.ProgressEvent) {
	line := formatProgress(event)
	if line == "" {
		if event.Done {
			p.endLine()
		}
		return
	}
	if line == p.lastLine {
		if event.Done {
			p.endLine()
		}
		return
	}

	now := time.Now()
	if !event.Done && !p.last.IsZero() {
		interval := 5 * time.Second
		if p.terminal {
			interval = 200 * time.Millisecond
		}
		if now.Sub(p.last) < interval {
			return
		}
	}
	if p.terminal {
		padding := ""
		if p.lineLen > len(line) {
			padding = strings.Repeat(" ", p.lineLen-len(line))
		}
		fmt.Fprintf(p.out, "\r%s%s", line, padding)
		p.lineOpen = true
		p.lineLen = len(line)
	} else {
		fmt.Fprintln(p.out, line)
	}
	p.last = now
	p.lastLine = line
	if event.Done {
		p.endLine()
	}
}

// Finish closes an in-place terminal line after an error or an early return.
func (p *progressPrinter) Finish() {
	p.endLine()
}

func (p *progressPrinter) endLine() {
	if p.terminal && p.lineOpen {
		fmt.Fprintln(p.out)
		p.lineOpen = false
		p.lineLen = 0
	}
}

func formatProgress(event backuppkg.ProgressEvent) string {
	switch event.Phase {
	case backuppkg.PhaseScan:
		if event.Files == 0 {
			return ""
		}
		return fmt.Sprintf("Scanning: %s, %s", formatFiles(event.Files), formatBytes(event.Bytes))
	case backuppkg.PhaseWrite:
		if event.TotalFiles > 0 {
			pct := float64(event.Files) * 100 / float64(event.TotalFiles)
			return fmt.Sprintf(
				"Writing: %d/%d files (%.0f%%), %s/%s",
				event.Files, event.TotalFiles, pct, formatBytes(event.Bytes), formatBytes(event.TotalBytes),
			)
		}
		if event.Files == 0 {
			return ""
		}
		return fmt.Sprintf("Writing: %s, %s", formatFiles(event.Files), formatBytes(event.Bytes))
	case backuppkg.PhaseFinalize:
		return "Finalizing archive..."
	default:
		return ""
	}
}

func formatFiles(n int) string {
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}
