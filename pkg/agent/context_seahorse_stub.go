//go:build no_seahorse || mipsle || netbsd || (freebsd && arm)

package agent

import (
	"fmt"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// newSeahorseContextManager is unavailable when seahorse is excluded from the
// build (no_seahorse tag) or on platforms where the required dependencies have
// no stable build path for this project (mipsle, netbsd, freebsd/arm).
func newSeahorseContextManager(_ *AgentLoop) (ContextManager, error) {
	return nil, fmt.Errorf("seahorse context manager is not available in this build")
}

func logSummarizerReloadTarget(ContextManager, *AgentRegistry, *config.Config) {}
