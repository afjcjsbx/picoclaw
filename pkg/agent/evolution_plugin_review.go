package agent

import (
	"context"
	"fmt"
	"strings"
)

// evolutionPluginID is the configured plugin entry id used by the optional
// evolution plugin. When that plugin is mounted, /learn forwards explicit
// review requests to its process hook.
const evolutionPluginID = "evolution"

type evolutionReviewHook interface {
	PluginID() string
	TriggerEvolutionReview(ctx context.Context, workspace, focus string) error
}

// TriggerEvolutionReview forwards an explicit evolution review to the
// configured evolution plugin, if one is enabled and mounted.
func (al *AgentLoop) TriggerEvolutionReview(ctx context.Context, workspace, focus string) error {
	if al == nil || al.hooks == nil {
		return fmt.Errorf("evolution plugin is not enabled")
	}
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return fmt.Errorf("workspace is required")
	}
	for _, reg := range al.hooks.snapshotHooks() {
		hook, ok := reg.Hook.(evolutionReviewHook)
		if !ok || hook.PluginID() != evolutionPluginID {
			continue
		}
		return hook.TriggerEvolutionReview(ctx, workspace, strings.TrimSpace(focus))
	}
	return fmt.Errorf("evolution plugin is not enabled")
}
