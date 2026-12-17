//go:build no_mcp

package mcp

import (
	"github.com/spf13/cobra"

	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal"
	picomcp "github.com/afjcjsbx/picoclaw/pkg/mcp"
)

// NewMCPCommand returns a hidden placeholder so that `picoclaw mcp ...` explains
// why it is unavailable instead of failing with an unknown command.
func NewMCPCommand() *cobra.Command {
	return internal.NewUnsupportedPlaceholderCommand("mcp", picomcp.ErrUnsupported)
}
