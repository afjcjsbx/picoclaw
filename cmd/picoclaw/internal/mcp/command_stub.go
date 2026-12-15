//go:build no_mcp

package mcp

import (
	"github.com/spf13/cobra"

	picomcp "github.com/sipeed/picoclaw/pkg/mcp"
)

// NewMCPCommand returns a hidden placeholder so that `picoclaw mcp ...` explains
// why it is unavailable instead of failing with an unknown command.
func NewMCPCommand() *cobra.Command {
	return &cobra.Command{
		Use:                "mcp",
		Hidden:             true,
		DisableFlagParsing: true,
		Args:               cobra.ArbitraryArgs,
		RunE: func(*cobra.Command, []string) error {
			return picomcp.ErrUnsupported
		},
	}
}
