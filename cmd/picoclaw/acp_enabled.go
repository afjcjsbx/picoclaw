//go:build acp

package main

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/sipeed/picoclaw/cmd/picoclaw/internal/acp"
)

func acpCommand() *cobra.Command {
	return acp.NewACPCommand()
}

func acpExitCode(err error) (int, bool) {
	var exitErr *acp.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.Code, true
	}
	return 0, false
}
