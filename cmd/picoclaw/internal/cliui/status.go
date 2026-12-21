package cliui

import (
	"fmt"
	"io"
	"os"
	"strings"
)

// ProviderRow holds one provider's display name and status value.
type ProviderRow struct {
	Name string
	Val  string
}

// StatusReport is a structured status view for PrintStatus.
type StatusReport struct {
	Logo          string
	Version       string
	Build         string
	ConfigPath    string
	ConfigOK      bool
	WorkspacePath string
	WorkspaceOK   bool
	Model         string
	Providers     []ProviderRow
	OAuthLines    []string // each full line "provider (method): state"
}

// PrintStatus renders picoclaw status.
func PrintStatus(r StatusReport) {
	w := os.Stdout
	fmt.Fprintf(w, "%s %s\n", r.Logo, paint(w, sgrRed, "picoclaw Status"))
	fmt.Fprintf(w, "%s %s\n", label(w, "Version:"), r.Version)
	if r.Build != "" {
		fmt.Fprintf(w, "%s %s\n", label(w, "Build:"), r.Build)
	}
	fmt.Fprintln(w)

	printPathLine(w, "Config", r.ConfigPath, r.ConfigOK)
	printPathLine(w, "Workspace", r.WorkspacePath, r.WorkspaceOK)

	if r.ConfigOK {
		fmt.Fprintf(w, "%s %s\n", label(w, "Model:"), r.Model)
		for _, p := range r.Providers {
			fmt.Fprintf(w, "%s %s\n", label(w, p.Name+":"), styleProviderVal(w, p.Val))
		}
		if len(r.OAuthLines) > 0 {
			fmt.Fprintln(w, "\n"+label(w, "OAuth/Token Auth:"))
			for _, line := range r.OAuthLines {
				fmt.Fprintf(w, "  %s\n", line)
			}
		}
	}
}

func printPathLine(w io.Writer, name, path string, ok bool) {
	fmt.Fprintln(w, label(w, name+":"), path, mark(w, ok))
}

func styleProviderVal(w io.Writer, s string) string {
	switch {
	case s == "✓" || strings.HasPrefix(s, "✓ "):
		return paint(w, sgrGreen, s)
	case s == "not set":
		return paint(w, sgrGray, s)
	}
	return s
}
