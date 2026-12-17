//go:build no_mcp

package agent

import "github.com/afjcjsbx/picoclaw/pkg/config"

// registerExtensionManagerTools is a no-op in no_mcp builds.
func (al *AgentLoop) registerExtensionManagerTools(*config.Config, *AgentInstance, string) {}
