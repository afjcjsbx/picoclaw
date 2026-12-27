package cliui

import (
	"io"
	"strconv"
)

// PluginListRow is one row in the plugin list output.
type PluginListRow struct {
	ID          string
	Name        string
	State       string // runtime state, or "disabled", "pending", "not enabled"
	Root        string
	Diagnostics int
}

// PrintPluginList renders the plugin list output.
func PrintPluginList(w io.Writer, rows []PluginListRow) {
	tableRows := make([][]string, len(rows))
	for i, r := range rows {
		tableRows[i] = []string{r.ID, r.Name, r.State, r.Root, strconv.Itoa(r.Diagnostics)}
	}
	printPlainTable(w, []string{"ID", "Name", "State", "Root", "Diag"}, tableRows)
}
