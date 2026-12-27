package agent

import (
	"fmt"

	"github.com/spf13/cobra"
)

func NewAgentCommand() *cobra.Command {
	var (
		message      string
		input        string
		sessionKey   string
		model        string
		outputFormat string
		maxTurns     int
		noSession    bool
		debug        bool
	)

	cmd := &cobra.Command{
		Use:   "agent",
		Short: "Interact with the agent directly",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := normalizeOutputFormat(outputFormat)
			if err != nil {
				return err
			}
			if message != "" && input != "" {
				return fmt.Errorf("--message and --input cannot be used together")
			}
			if isMachineOutputFormat(format) && message == "" && input == "" {
				return fmt.Errorf("--output-format %s requires --message or --input", format)
			}
			if cmd.Flags().Changed("max-turns") && maxTurns <= 0 {
				return fmt.Errorf("--max-turns must be greater than 0")
			}
			return agentCmd(runOptions{
				message:      message,
				input:        input,
				sessionKey:   sessionKey,
				model:        model,
				outputFormat: format,
				maxTurns:     maxTurns,
				noSession:    noSession,
				debug:        debug,
			}, cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}

	cmd.Flags().BoolVarP(&debug, "debug", "d", false, "Enable debug logging")
	cmd.Flags().StringVarP(&message, "message", "m", "", "Send a single message (non-interactive mode)")
	cmd.Flags().StringVarP(&input, "input", "i", "", "Read the message from a file (use - for stdin)")
	cmd.Flags().StringVarP(&sessionKey, "session", "s", "cli:default", "Session key")
	cmd.Flags().StringVarP(&model, "model", "", "", "Model to use")
	cmd.Flags().StringVar(&outputFormat, "output-format", outputFormatText, "Output format: text, json, or stream-json")
	cmd.Flags().IntVar(&maxTurns, "max-turns", 0, "Maximum agent tool iterations for this run (default: config value)")
	cmd.Flags().BoolVar(&noSession, "no-session", false, "Do not load or persist session history (in-memory session)")

	return cmd
}
