//go:build !acp

package main

import "github.com/spf13/cobra"

func acpCommand() *cobra.Command {
	return nil
}

func acpExitCode(err error) (int, bool) {
	return 0, false
}
