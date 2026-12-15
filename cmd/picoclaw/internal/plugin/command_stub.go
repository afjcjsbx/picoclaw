//go:build no_mcp

package plugin

import (
	"errors"

	"github.com/spf13/cobra"
)

// ErrUnsupported reports a plugin operation in a build made with the no_mcp tag.
var ErrUnsupported = errors.New("plugin support is not included in this build (built with the no_mcp tag)")

// NewPluginCommand returns a hidden placeholder so that `picoclaw plugin ...`
// explains why it is unavailable instead of failing with an unknown command.
func NewPluginCommand() *cobra.Command {
	return &cobra.Command{
		Use:                "plugin",
		Hidden:             true,
		DisableFlagParsing: true,
		Args:               cobra.ArbitraryArgs,
		RunE: func(*cobra.Command, []string) error {
			return ErrUnsupported
		},
	}
}
