package integrationtools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/fork"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// forkPeerTimeout is slightly above a forked child's default A2A task timeout
// (300s) so a blocking a2a_call does not cancel a still-working child first.
const forkPeerTimeout = 330 * time.Second

// ForkTool spawns a separate PicoClaw gateway process and exposes it to the
// a2a_* tools as a dynamic peer.
type ForkTool struct {
	manager *fork.Manager
	hub     *A2AHub
}

// NewForkTool builds the fork tool backed by manager and hub.
func NewForkTool(manager *fork.Manager, hub *A2AHub) *ForkTool {
	return &ForkTool{manager: manager, hub: hub}
}

func (t *ForkTool) Name() string { return "fork" }

func (t *ForkTool) Description() string {
	return "Spawn a new PicoClaw process (not a subagent) with the same configuration as this instance. " +
		"The child runs its own gateway and exposes an A2A endpoint on loopback. " +
		"After fork, use the returned agent name with a2a_call to delegate tasks, a2a_discover to inspect it, " +
		"and kill with the returned child_id to stop it. Call fork again for more children."
}

func (t *ForkTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{
				"type":        "string",
				"description": "Optional unique A2A agent name for the child (1-64 chars: letters, digits, '.', '_', '-'). Defaults to fork-<id>.",
			},
		},
	}
}

func (t *ForkTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	if t.manager == nil {
		return toolshared.ErrorResult("fork manager not configured")
	}
	name, _ := args["name"].(string)
	child, err := t.manager.Spawn(ctx, name)
	if err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("fork failed: %v", err)).WithError(err)
	}
	if t.hub != nil {
		if err := t.hub.AddPeer(child.Name, child.URL, child.Token, forkPeerTimeout); err != nil {
			_, _ = t.manager.Kill(context.Background(), child.ID)
			return toolshared.ErrorResult(
				fmt.Sprintf("fork failed to register A2A agent %q: %v", child.Name, err),
			).WithError(err)
		}
	}
	return toolshared.NewToolResult(fmt.Sprintf(
		"Forked PicoClaw child_id=%s pid=%d agent=%s url=%s\n"+
			"Delegate with a2a_call(agent=%q, message=...); stop it with kill(child_id=%q).",
		child.ID, child.PID, child.Name, child.URL, child.Name, child.ID,
	))
}

// KillTool stops a child spawned by ForkTool.
type KillTool struct {
	manager *fork.Manager
	hub     *A2AHub
}

// NewKillTool builds the kill tool backed by manager and hub.
func NewKillTool(manager *fork.Manager, hub *A2AHub) *KillTool {
	return &KillTool{manager: manager, hub: hub}
}

func (t *KillTool) Name() string { return "kill" }

func (t *KillTool) Description() string {
	return "Stop a PicoClaw child process previously spawned by the fork tool. " +
		"The child is removed from the A2A agent list and its process tree is terminated."
}

func (t *KillTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"child_id": map[string]any{
				"type":        "string",
				"description": "child_id returned by fork",
			},
		},
		"required": []string{"child_id"},
	}
}

func (t *KillTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	if t.manager == nil {
		return toolshared.ErrorResult("fork manager not configured")
	}
	id, _ := args["child_id"].(string)
	id = strings.TrimSpace(id)
	if id == "" {
		return toolshared.ErrorResult("child_id is required")
	}
	child, ok := t.manager.Get(id)
	if !ok {
		return toolshared.ErrorResult(fmt.Sprintf("unknown fork child_id %q", id))
	}
	if t.hub != nil {
		t.hub.RemovePeer(child.Name)
	}
	_, err := t.manager.Kill(ctx, id)
	if errors.Is(err, fork.ErrChildExited) {
		return toolshared.NewToolResult(fmt.Sprintf(
			"Fork child child_id=%s pid=%d agent=%s had already exited; cleaned up.",
			child.ID, child.PID, child.Name,
		))
	}
	if err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("kill failed: %v", err)).WithError(err)
	}
	return toolshared.NewToolResult(fmt.Sprintf(
		"Killed fork child child_id=%s pid=%d agent=%s", child.ID, child.PID, child.Name,
	))
}
