package internal

import "github.com/spf13/cobra"

// NewUnsupportedPlaceholderCommand returns a hidden command that fails with err.
// Build tags use it to keep a command name resolvable while explaining that the
// feature is not compiled into this build.
func NewUnsupportedPlaceholderCommand(use string, err error) *cobra.Command {
	return &cobra.Command{
		Use:                use,
		Hidden:             true,
		DisableFlagParsing: true,
		Args:               cobra.ArbitraryArgs,
		RunE: func(*cobra.Command, []string) error {
			return err
		},
	}
}
