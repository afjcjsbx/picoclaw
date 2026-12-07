package tools

import (
	"context"
	"fmt"
	"runtime/debug"
	"strings"

	"github.com/sipeed/picoclaw/pkg/logger"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

// ChildTracker lets a turn count the async children it spawns so it can join
// them before finishing. Begin is called synchronously, before the child
// goroutine starts; the returned func is called exactly once with the child's
// final result (errors included) and takes over delivering it to the turn.
type ChildTracker interface {
	Begin() (done func(*toolshared.ToolResult))
}

type childTrackerKey struct{}

// WithChildTracker returns a context whose async spawns are tracked by t.
func WithChildTracker(ctx context.Context, t ChildTracker) context.Context {
	return context.WithValue(ctx, childTrackerKey{}, t)
}

// beginChild returns nil when ctx has no tracker (untracked, fire-and-forget).
func beginChild(ctx context.Context) func(*toolshared.ToolResult) {
	if t, ok := ctx.Value(childTrackerKey{}).(ChildTracker); ok {
		return t.Begin()
	}
	return nil
}

type SpawnTool struct {
	runner subagentRunner
}

// Compile-time check: SpawnTool implements AsyncExecutor.
var _ toolshared.AsyncExecutor = (*SpawnTool)(nil)

func NewSpawnTool() *SpawnTool {
	return &SpawnTool{}
}

// SetSpawner sets the SubTurnSpawner for direct sub-turn execution.
func (t *SpawnTool) SetSpawner(spawner SubTurnSpawner) {
	t.runner.spawner = spawner
}

func (t *SpawnTool) Name() string {
	return "spawn"
}

func (t *SpawnTool) Description() string {
	return "Spawn a subagent to handle a task in the background. Use this for complex or time-consuming tasks that can run independently. " +
		"Call it several times in one step to run subagents in parallel. " +
		"The acknowledgement returns a child_id; pass it to spawn_status to inspect the running subagent. " +
		"The result arrives automatically when the subagent is done; never poll or sleep to wait for it."
}

func (t *SpawnTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"task": map[string]any{
				"type":        "string",
				"description": "The task for subagent to complete",
			},
			"label": map[string]any{
				"type":        "string",
				"description": "Optional short label for the task (for display)",
			},
			"agent_id": map[string]any{
				"type":        "string",
				"description": "Optional target agent ID to delegate the task to",
			},
		},
		"required": []string{"task"},
	}
}

func (t *SpawnTool) SetAllowlistChecker(check func(targetAgentID string) bool) {
	t.runner.allowlistCheck = check
}

func (t *SpawnTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	return t.execute(ctx, args, nil)
}

// ExecuteAsync implements AsyncExecutor. The callback is passed through to the
// subagent manager as a call parameter — never stored on the SpawnTool instance.
func (t *SpawnTool) ExecuteAsync(
	ctx context.Context,
	args map[string]any,
	cb toolshared.AsyncCallback,
) *toolshared.ToolResult {
	return t.execute(ctx, args, cb)
}

func (t *SpawnTool) execute(
	ctx context.Context,
	args map[string]any,
	cb toolshared.AsyncCallback,
) *toolshared.ToolResult {
	req, errResult := t.runner.prepare(args, subagentBackground)
	if errResult != nil {
		return errResult
	}

	// Use spawner if available (direct SpawnSubTurn call)
	if t.runner.spawner != nil {
		// Reserve admission before acknowledging. If all slots are busy the
		// tool call waits (bounded by concurrency_timeout_sec) instead of
		// acknowledging a task that the parent turn would drop on exit.
		slotHeld := false
		var slotRelease func()
		if waiter, ok := t.runner.spawner.(SubTurnSlotWaiter); ok {
			release, err := waiter.WaitForSubTurnSlot(ctx)
			if err != nil {
				return toolshared.ErrorResult(fmt.Sprintf("Spawn failed: %v", err)).WithError(err)
			}
			slotHeld = true
			slotRelease = release
		}

		// Tracked children (sub-turn parents and CLI root turns) are joined
		// before the parent finishes; untracked root turns deliver via the
		// callback/bus.
		track := beginChild(ctx)
		deliverInternally := cb == nil && track == nil

		go func() {
			// Release the slot if this goroutine dies before spawnSubTurn takes
			// ownership. The release function is idempotent.
			if slotRelease != nil {
				defer slotRelease()
			}
			// Recover panics in this goroutine: it outlives the registry's
			// synchronous recover, so an unrecovered panic would crash the
			// whole process instead of failing the spawned task.
			result := func() (spawnResult *toolshared.ToolResult) {
				defer func() {
					if r := recover(); r != nil {
						logger.ErrorCF("spawn", "spawn goroutine panic recovered",
							map[string]any{
								"panic": fmt.Sprintf("%v", r),
								"stack": string(debug.Stack()),
							})
						spawnResult = toolshared.ErrorResult("spawn failed unexpectedly").
							WithError(fmt.Errorf("spawn panic: %v", r))
					}
				}()

				cfg := t.runner.config(req, subagentBackground, deliverInternally)
				cfg.Critical = true // Background spawn should survive parent turn completion
				cfg.SlotHeld = slotHeld
				cfg.SlotRelease = slotRelease

				res, err := t.runner.spawner.SpawnSubTurn(ctx, cfg)
				if err != nil {
					return toolshared.ErrorResult(fmt.Sprintf("Spawn failed: %v", err)).WithError(err)
				}
				if res == nil {
					return toolshared.ErrorResult("spawn returned no result")
				}
				return res
			}()

			if result != nil && result.ForLLM != "" {
				// Several children report back to the same parent: say who this is.
				tagged := *result
				tagged.ForLLM = fmt.Sprintf(
					"[Result from subagent %s]\n%s",
					spawnSource(req.Label, req.TargetAgentID),
					result.ForLLM,
				)
				result = &tagged
			}

			if track != nil {
				track(result)
			} else if cb != nil {
				cb(ctx, result)
			}
		}()

		// Return immediate acknowledgment, saying what happens next so the model
		// does not invent its own wait (exec sleep, polling).
		next := "You will receive its result as a follow-up message; do not poll, sleep or use exec to wait."
		if track != nil {
			next = "Its result is delivered to you automatically before you finish; " +
				"do not poll, sleep or use exec to wait."
		}
		return toolshared.AsyncResult(spawnAck(req, next))
	}

	// Fallback: spawner not configured
	return toolshared.ErrorResult("spawner not configured")
}

// spawnAck names the new child, its label and target agent, and includes the
// handle the model can pass to spawn_status. Spawners without an ID allocator
// fall back to the previous label-only wording.
func spawnAck(req subagentRequest, next string) string {
	if req.ChildID == "" {
		if req.Label != "" {
			return fmt.Sprintf("Spawned subagent '%s' for task: %s\n%s", req.Label, req.Task, next)
		}
		return fmt.Sprintf("Spawned subagent for task: %s\n%s", req.Task, next)
	}

	details := []string{"status: running"}
	if req.Label != "" {
		details = append(details, fmt.Sprintf("label: %q", req.Label))
	}
	if req.TargetAgentID != "" {
		details = append(details, "agent: "+req.TargetAgentID)
	}
	return fmt.Sprintf("Spawned subagent child_id=%s (%s) for task: %s\n%s",
		req.ChildID, strings.Join(details, ", "), req.Task, next)
}

// spawnSource names a spawned subagent for result attribution.
func spawnSource(label, agentID string) string {
	switch {
	case label != "" && agentID != "" && label != agentID:
		return fmt.Sprintf("%q (agent %s)", label, agentID)
	case label != "":
		return fmt.Sprintf("%q", label)
	case agentID != "":
		return fmt.Sprintf("%q", agentID)
	}
	return "(unnamed)"
}
