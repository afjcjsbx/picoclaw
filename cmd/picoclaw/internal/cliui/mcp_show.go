package cliui

import (
	"fmt"
	"io"
	"strings"
)

// MCPShowServer holds the server metadata for PrintMCPShow.
type MCPShowServer struct {
	Name              string
	Type              string
	Target            string
	Enabled           bool
	EffectiveDeferred bool     // resolved value (per-server override or global default)
	DeferredExplicit  bool     // true = per-server override set, false = inherited from global
	EnvKeys           []string // sorted env var names (values intentionally omitted)
	EnvFile           string
	Headers           []string // sorted header names
}

// MCPShowTool holds one tool's info for PrintMCPShow.
type MCPShowTool struct {
	Name        string
	Description string
	Parameters  []MCPShowParam
}

// MCPShowParam is one parameter entry.
type MCPShowParam struct {
	Name        string
	Type        string
	Description string
	Required    bool
}

// PrintMCPShow renders the mcp show output.
// w is where the output is written; pass cmd.OutOrStdout() from cobra commands.
func PrintMCPShow(w io.Writer, server MCPShowServer, tools []MCPShowTool, disabled bool) {
	fmt.Fprintf(w, "%s %s\n", label(w, "Server:"), server.Name)
	fmt.Fprintf(w, "%s   %s\n", label(w, "Type:"), server.Type)
	fmt.Fprintf(w, "%s %s\n", label(w, "Target:"), server.Target)
	enabled := paint(w, sgrGreen, "yes")
	if !server.Enabled {
		enabled = paint(w, sgrRed, "no")
	}
	fmt.Fprintf(w, "%s %s\n", label(w, "Enabled:"), enabled)
	deferredLabel := boolWord(server.EffectiveDeferred)
	if !server.DeferredExplicit {
		deferredLabel += " (default)"
	}
	fmt.Fprintf(w, "%s %s\n", label(w, "Deferred:"), deferredLabel)
	if len(server.EnvKeys) > 0 {
		fmt.Fprintf(w, "%s %s\n", label(w, "Env vars:"), strings.Join(server.EnvKeys, ", "))
	}
	if server.EnvFile != "" {
		fmt.Fprintf(w, "%s %s\n", label(w, "Env file:"), server.EnvFile)
	}
	if len(server.Headers) > 0 {
		fmt.Fprintf(w, "%s %s\n", label(w, "Headers:"), strings.Join(server.Headers, ", "))
	}
	fmt.Fprintln(w)

	if disabled {
		fmt.Fprintln(w, "Server is disabled; skipping tool discovery.")
		return
	}
	if len(tools) == 0 {
		fmt.Fprintln(w, "No tools exposed by this server.")
		return
	}

	fmt.Fprintf(w, "%s\n", label(w, fmt.Sprintf("Tools (%d):", len(tools))))
	for _, tool := range tools {
		fmt.Fprintf(w, "  %s\n", paint(w, sgrBlue, tool.Name))
		if tool.Description != "" {
			fmt.Fprintf(w, "    %s\n", truncateDescription(tool.Description, 120))
		}
		if len(tool.Parameters) == 0 {
			fmt.Fprintln(w, "    Parameters: none")
			continue
		}
		for _, p := range tool.Parameters {
			line := fmt.Sprintf("    - %s", p.Name)
			if p.Type != "" {
				line += fmt.Sprintf(" (%s", p.Type)
				if p.Required {
					line += ", required"
				}
				line += ")"
			} else if p.Required {
				line += " (required)"
			}
			if p.Description != "" {
				line += ": " + truncateDescription(p.Description, 80)
			}
			fmt.Fprintln(w, line)
		}
	}
}

// MCPListRow is one row in the mcp list output.
type MCPListRow struct {
	Name              string
	Type              string
	Target            string
	Status            string // "enabled", "disabled", "ok (N tools)", "error"
	EffectiveDeferred bool   // resolved value (per-server override or global default)
	DeferredExplicit  bool   // true = per-server override set, false = inherited from global
}

// PrintMCPList renders the mcp list output.
func PrintMCPList(w io.Writer, rows []MCPListRow) {
	headers := []string{"Name", "Type", "Command", "Status", "Deferred"}
	tableRows := make([][]string, len(rows))
	for i, r := range rows {
		deferred := boolWord(r.EffectiveDeferred)
		if !r.DeferredExplicit {
			deferred += " (default)"
		}
		tableRows[i] = []string{r.Name, r.Type, r.Target, r.Status, deferred}
	}
	printPlainTable(w, headers, tableRows)
}

// printPlainTable renders an ASCII table sized to its widest cells.
func printPlainTable(w io.Writer, headers []string, rows [][]string) {
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = len(h)
	}
	for _, row := range rows {
		for i, cell := range row {
			if len(cell) > widths[i] {
				widths[i] = len(cell)
			}
		}
	}
	border := func() {
		fmt.Fprint(w, "+")
		for _, width := range widths {
			fmt.Fprint(w, strings.Repeat("-", width+2)+"+")
		}
		fmt.Fprintln(w)
	}
	// Cells are padded by their raw length, then painted, so escapes never
	// skew the column widths.
	writeRow := func(row []string, header bool) {
		fmt.Fprint(w, "|")
		for i, cell := range row {
			padded := cell + strings.Repeat(" ", widths[i]-len(cell))
			if header {
				padded = label(w, padded)
			}
			fmt.Fprintf(w, " %s |", padded)
		}
		fmt.Fprintln(w)
	}
	border()
	writeRow(headers, true)
	border()
	for _, row := range rows {
		writeRow(row, false)
	}
	border()
}

func boolWord(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// truncateDescription strips newlines, collapses whitespace, and caps length.
func truncateDescription(s string, maxLen int) string {
	// collapse newlines and repeated spaces into a single space
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxLen {
		return s
	}
	// cut at last space before maxLen
	cut := s[:maxLen]
	if idx := strings.LastIndex(cut, " "); idx > maxLen/2 {
		cut = cut[:idx]
	}
	return cut + "…"
}
