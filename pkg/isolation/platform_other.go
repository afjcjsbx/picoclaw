//go:build !linux && !windows && !darwin

package isolation

import (
	"os/exec"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func applyNativePlatformIsolation(cmd *exec.Cmd, isolation config.IsolationConfig, root string) error {
	// Unsupported platforms currently keep the command unchanged. Callers rely on
	// Preflight and higher-level checks to surface unsupported isolation modes.
	return nil
}

func postStartNativePlatformIsolation(cmd *exec.Cmd, isolation config.IsolationConfig, root string) error {
	return nil
}

func cleanupPendingNativePlatformResources(cmd *exec.Cmd) {
}
