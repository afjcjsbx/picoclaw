package tools

import (
	"context"
	"fmt"
	"runtime/debug"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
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

func hasChildTracker(ctx context.Context) bool {
	_, ok := ctx.Value(childTrackerKey{}).(ChildTracker)
	return ok
}

// SpawnTool exposes the async spawn surface. The batch size is capped by the
// spawner's configured per-parent max_concurrent through
// SubTurnConcurrencyLimiter.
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

// SubagentDelegationGuidance is shared by the spawn tool description and the
// agent's subagent orchestration prompt so the two stay in sync.
const SubagentDelegationGuidance = "For requests with 2+ independent parts, call `spawn` with `tasks[]` (or one call per part) instead of doing those parts sequentially yourself. " +
	"Delegate reasoning-heavy work that would flood this context with intermediate results; keep one- or two-step mechanical work local. " +
	"Children start fresh: put everything they need in `task`/`context`. Use `spawn_status` only to inspect/control live children, never poll or sleep."

func (t *SpawnTool) Description() string {
	return "Spawn isolated subagents for independent work. " + SubagentDelegationGuidance +
		" Ack returns a child_id per task; wait=true waits for sync results, otherwise follow-ups arrive consolidated per group."
}

func (t *SpawnTool) Parameters() map[string]any {
	// Keep the batch item schema compact: the top-level properties already
	// describe the same fields, so item properties carry types only. The
	// properties must exist, though: schema-constrained models (and providers
	// that sanitize JSON Schema, such as Gemini) treat an object without
	// properties as empty and send "{}" items, which fails runtime validation.
	// Every item is still validated in prepareRequests.
	itemSchema := map[string]any{
		"type":        "object",
		"description": "Batch item: task (required), context/label/group/agent_id, timeout_seconds/inactivity_timeout_seconds, output_schema; top-level descriptions apply.",
		"properties": map[string]any{
			"task":                       map[string]any{"type": "string"},
			"context":                    map[string]any{"type": "string"},
			"label":                      map[string]any{"type": "string"},
			"group":                      map[string]any{"type": "string"},
			"agent_id":                   map[string]any{"type": "string"},
			"timeout_seconds":            map[string]any{"type": "number"},
			"inactivity_timeout_seconds": map[string]any{"type": "number"},
			"output_schema":              map[string]any{"type": "object"},
		},
		"required": []string{"task"},
	}

	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"task": map[string]any{
				"type":        "string",
				"description": "One goal; use tasks for a batch.",
			},
			"context": map[string]any{
				"type":        "string",
				"description": "Shared background for the goal or batch items.",
			},
			"label": map[string]any{
				"type":        "string",
				"description": "Short label for a single task.",
			},
			"group": map[string]any{
				"type":        "string",
				"description": "Group name; same-group batch results are consolidated.",
			},
			"agent_id": map[string]any{
				"type":        "string",
				"description": "Target peer agent ID.",
			},
			"timeout_seconds": map[string]any{
				"type":        "number",
				"description": "Wall-clock limit in seconds; 0 uses the default.",
			},
			"inactivity_timeout_seconds": map[string]any{
				"type":        "number",
				"description": "No-progress limit in seconds; 0 disables it.",
			},
			"output_schema": map[string]any{
				"type":        "object",
				"description": "Optional JSON schema for the final result.",
			},
			"tasks": map[string]any{
				"type":        "array",
				"description": "Batch goals; capped by max_concurrent.",
				"items":       itemSchema,
			},
			"wait": map[string]any{
				"type":        "boolean",
				"description": "Wait for completion instead of returning now.",
			},
		},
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
	requests, batchID, wait, errResult := t.prepareRequests(args)
	if errResult != nil {
		return errResult
	}
	if len(requests) == 0 {
		return toolshared.ErrorResult("no subagent tasks were provided")
	}
	if t.runner.spawner == nil {
		return toolshared.ErrorResult("spawner not configured")
	}

	// Reserve admission for every task before running or acknowledging. The
	// batch size is already capped at max_concurrent, so a full batch can wait
	// for existing children but never for another task in the same batch.
	tasks, errResult := t.reserveSlots(ctx, requests)
	if errResult != nil {
		return errResult
	}
	if wait {
		return t.executeWait(ctx, tasks, batchID)
	}

	useCollector := cb != nil || hasChildTracker(ctx)
	deliverInternally := !useCollector

	groups := map[string]*spawnGroup{}
	var groupOrder []*spawnGroup
	if useCollector {
		for i := range tasks {
			key := tasks[i].req.Group
			if key == "" {
				key = tasks[i].req.ChildID
			}
			if key == "" {
				key = fmt.Sprintf("task-%d", i)
			}
			group := groups[key]
			if group == nil {
				group = &spawnGroup{
					key:     key,
					label:   tasks[i].req.Group,
					results: make(chan spawnTaskResult, len(tasks)),
					done:    beginCollectorSink(ctx),
				}
				groups[key] = group
				groupOrder = append(groupOrder, group)
			}
			group.expected++
			tasks[i].group = group
		}
	}

	for _, group := range groupOrder {
		go t.collectGroup(ctx, cb, batchID, group)
	}

	for i := range tasks {
		task := tasks[i]
		go t.runTask(ctx, task, deliverInternally)
	}

	next := "You will receive results as follow-up messages; do not poll, sleep or use exec to wait."
	if hasChildTracker(ctx) {
		next = "Results are delivered to you automatically before you finish; do not poll, sleep or use exec to wait."
	}
	return toolshared.AsyncResult(formatSpawnAck(requests, batchID, next))
}

// reserveSlots acquires one concurrency slot per task before any child starts.
func (t *SpawnTool) reserveSlots(
	ctx context.Context,
	requests []subagentRequest,
) ([]*spawnTask, *toolshared.ToolResult) {
	tasks := make([]*spawnTask, len(requests))
	waiter, ok := t.runner.spawner.(SubTurnSlotWaiter)
	if !ok {
		for i := range requests {
			tasks[i] = &spawnTask{req: requests[i]}
		}
		return tasks, nil
	}

	for i := range requests {
		release, err := waiter.WaitForSubTurnSlot(ctx)
		if err != nil {
			releaseSpawnSlots(tasks)
			return nil, toolshared.ErrorResult(fmt.Sprintf("Spawn failed: %v", err)).WithError(err)
		}
		tasks[i] = &spawnTask{req: requests[i], slotHeld: true, slotRelease: release}
	}
	return tasks, nil
}

// executeWait runs every task synchronously and returns one structured result.
func (t *SpawnTool) executeWait(ctx context.Context, tasks []*spawnTask, batchID string) *toolshared.ToolResult {
	type indexedResult struct {
		index  int
		result groupedTaskResult
	}

	results := make(chan indexedResult, len(tasks))
	for i, task := range tasks {
		go func(index int, task *spawnTask) {
			results <- indexedResult{
				index: index,
				result: groupedTaskResult{
					req:    task.req,
					result: t.runSyncTask(ctx, task),
				},
			}
		}(i, task)
	}

	ordered := make([]groupedTaskResult, len(tasks))
	for range tasks {
		item := <-results
		ordered[item.index] = item.result
	}

	if batchID == "" && len(ordered) == 1 {
		return t.runner.formatResult(ordered[0].req, subagentForeground, ordered[0].result)
	}
	return formatSyncBatchResult(batchID, ordered)
}

func (t *SpawnTool) runSyncTask(ctx context.Context, task *spawnTask) (result *toolshared.ToolResult) {
	if task.slotRelease != nil {
		defer task.slotRelease()
	}
	defer func() {
		if r := recover(); r != nil {
			logger.ErrorCF("spawn", "sync spawn panic recovered",
				map[string]any{
					"panic": fmt.Sprintf("%v", r),
					"stack": string(debug.Stack()),
				})
			result = toolshared.ErrorResult("spawn failed unexpectedly").
				WithError(fmt.Errorf("spawn panic: %v", r))
		}
	}()

	cfg := t.runner.config(task.req, false)
	cfg.SlotHeld = task.slotHeld
	cfg.SlotRelease = task.slotRelease

	res, err := t.runner.spawner.SpawnSubTurn(ctx, cfg)
	if err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("Spawn failed: %v", err)).WithError(err)
	}
	if res == nil {
		return toolshared.ErrorResult("spawn returned no result")
	}
	applyOutputSchema(&task.req, res)
	return res
}

func formatSyncBatchResult(batchID string, results []groupedTaskResult) *toolshared.ToolResult {
	const maxBatchRunes = 24000
	if batchID == "" {
		batchID = "batch"
	}

	counts := map[string]int{}
	isError := true
	for _, item := range results {
		status := SubTurnStatusCompleted
		if item.req.Outcome != nil && item.req.Outcome.Status != "" {
			status = item.req.Outcome.Status
		} else if item.result.IsError || item.result.Err != nil {
			status = SubTurnStatusFailed
		}
		counts[status]++
		if !item.result.IsError && item.result.Err == nil {
			isError = false
		}
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("[Spawn batch result] batch=%s tasks=%d", batchID, len(results)))
	for _, status := range []string{
		SubTurnStatusCompleted,
		SubTurnStatusFailed,
		SubTurnStatusTimeout,
		SubTurnStatusCanceled,
	} {
		if n := counts[status]; n > 0 {
			b.WriteString(fmt.Sprintf(" %s=%d", status, n))
		}
	}
	b.WriteString("\n")
	for _, item := range results {
		b.WriteString("\n")
		b.WriteString(formatSubagentBlock(item.req, item.result))
		b.WriteString("\n")
	}

	return &toolshared.ToolResult{
		ForLLM:  boundRunes(strings.TrimSpace(b.String()), maxBatchRunes),
		IsError: isError,
	}
}

// prepareRequests parses either the single task surface or the batch tasks[]
// surface. It returns the requests in spawn order and a batch ID when the call
// used the batch form.
func (t *SpawnTool) prepareRequests(args map[string]any) ([]subagentRequest, string, bool, *toolshared.ToolResult) {
	wait, _ := args["wait"].(bool)
	rawTasks, hasTasks := args["tasks"]
	taskValue, hasTask := args["task"]
	taskText, _ := taskValue.(string)

	if hasTasks && rawTasks != nil {
		if hasTask && strings.TrimSpace(taskText) != "" {
			return nil, "", false, toolshared.ErrorResult("provide either task or tasks, not both")
		}
		items, ok := taskMapSlice(rawTasks)
		if !ok {
			return nil, "", false, toolshared.ErrorResult("tasks must be an array of objects")
		}
		if len(items) == 0 {
			return nil, "", false, toolshared.ErrorResult("tasks must contain at least one task")
		}
		maxItems := t.runner.maxBatchTasks()
		if len(items) > maxItems {
			return nil, "", false, toolshared.ErrorResult(fmt.Sprintf(
				"too many tasks: %d requested, max_concurrent allows %d per spawn call",
				len(items), maxItems,
			))
		}

		defaults := map[string]any{}
		for _, key := range []string{
			"context",
			"group",
			"agent_id",
			"timeout_seconds",
			"inactivity_timeout_seconds",
			"output_schema",
		} {
			if value, ok := args[key]; ok && value != nil {
				defaults[key] = value
			}
		}

		requests := make([]subagentRequest, 0, len(items))
		for i, item := range items {
			merged := make(map[string]any, len(defaults)+len(item))
			for key, value := range defaults {
				merged[key] = value
			}
			for key, value := range item {
				merged[key] = value
			}

			req, errResult := t.runner.validate(merged, subagentBackground)
			if errResult != nil {
				return nil, "", false, prefixedTaskError(i, errResult)
			}
			t.runner.allocate(&req)
			requests = append(requests, req)
		}
		return requests, batchIDFor(requests), wait, nil
	}

	req, errResult := t.runner.prepare(args, subagentBackground)
	if errResult != nil {
		return nil, "", false, errResult
	}
	return []subagentRequest{req}, "", wait, nil
}

// spawnTask couples one request with the concurrency slot reserved for it.
type spawnTask struct {
	req         subagentRequest
	slotHeld    bool
	slotRelease func()
	group       *spawnGroup
}

// spawnGroup collects the results of tasks that share a group (or of one
// ungrouped task) and delivers a single follow-up.
type spawnGroup struct {
	key      string
	label    string
	expected int
	results  chan spawnTaskResult
	done     func(*toolshared.ToolResult)
}

type spawnTaskResult struct {
	req    subagentRequest
	result *toolshared.ToolResult
}

// beginCollectorSink reserves one tracked child for a group. It returns nil when
// the caller uses the async callback instead of a child tracker.
func beginCollectorSink(ctx context.Context) func(*toolshared.ToolResult) {
	return beginChild(ctx)
}

func (t *SpawnTool) runTask(ctx context.Context, task *spawnTask, deliverInternally bool) {
	if task.slotRelease != nil {
		defer task.slotRelease()
	}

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

		cfg := t.runner.config(task.req, deliverInternally)
		cfg.Critical = true // Background spawn should survive parent turn completion
		cfg.SlotHeld = task.slotHeld
		cfg.SlotRelease = task.slotRelease

		res, err := t.runner.spawner.SpawnSubTurn(ctx, cfg)
		if err != nil {
			return toolshared.ErrorResult(fmt.Sprintf("Spawn failed: %v", err)).WithError(err)
		}
		if res == nil {
			return toolshared.ErrorResult("spawn returned no result")
		}
		applyOutputSchema(&task.req, res)
		return res
	}()

	if task.group != nil {
		task.group.results <- spawnTaskResult{req: task.req, result: result}
	}
}

func (t *SpawnTool) collectGroup(
	ctx context.Context,
	cb toolshared.AsyncCallback,
	batchID string,
	group *spawnGroup,
) {
	results := make([]groupedTaskResult, 0, group.expected)
	for i := 0; i < group.expected; i++ {
		taskResult := <-group.results
		// A child stopped by the parent already produced its "Stopped
		// subagent" acknowledgement. Do not send a second canceled follow-up.
		if taskResult.result != nil && taskResult.result.SuppressDelivery {
			continue
		}
		results = append(results, groupedTaskResult{req: taskResult.req, result: taskResult.result})
	}

	if len(results) == 0 {
		// Still release the parent's join/wait group, but queue no message.
		if group.done != nil {
			group.done(nil)
		}
		return
	}

	var result *toolshared.ToolResult
	if len(results) == 1 {
		result = t.runner.formatResult(results[0].req, subagentBackground, results[0].result)
	} else {
		result = formatGroupResult(batchID, group.label, results)
	}
	if batchID != "" {
		result.ForLLM = fmt.Sprintf("[batch %s]\n%s", batchID, result.ForLLM)
	}

	if group.done != nil {
		group.done(result)
	} else if cb != nil {
		cb(ctx, result)
	}
}

func releaseSpawnSlots(tasks []*spawnTask) {
	for _, task := range tasks {
		if task != nil && task.slotRelease != nil {
			task.slotRelease()
		}
	}
}

// formatSpawnAck names every new child and includes the handle the model can
// pass to spawn_status. The batch form lists one line per task.
func formatSpawnAck(requests []subagentRequest, batchID, next string) string {
	if batchID == "" && len(requests) == 1 {
		return formatSingleSpawnAck(requests[0], next)
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("Spawned %s (batch=%s):\n", spawnedCountLabel(len(requests)), batchID))
	for _, req := range requests {
		line := "- child_id=" + fallbackString(req.ChildID, "(unknown)")
		line += " status=running"
		if req.Label != "" {
			line += fmt.Sprintf(" label=%q", req.Label)
		}
		if req.Group != "" {
			line += fmt.Sprintf(" group=%q", req.Group)
		}
		if req.TargetAgentID != "" {
			line += " agent=" + req.TargetAgentID
		}
		line += " goal=" + fmt.Sprintf("%q", previewRunes(req.Goal, 160))
		b.WriteString(line)
		b.WriteString("\n")
	}
	b.WriteString(next)
	return b.String()
}

func formatSingleSpawnAck(req subagentRequest, next string) string {
	if req.ChildID == "" {
		if req.Label != "" {
			return fmt.Sprintf("Spawned subagent '%s' for task: %s\n%s", req.Label, req.Goal, next)
		}
		return fmt.Sprintf("Spawned subagent for task: %s\n%s", req.Goal, next)
	}

	details := []string{"status: running"}
	if req.Label != "" {
		details = append(details, fmt.Sprintf("label: %q", req.Label))
	}
	if req.TargetAgentID != "" {
		details = append(details, "agent: "+req.TargetAgentID)
	}
	return fmt.Sprintf("Spawned subagent child_id=%s (%s) for task: %s\n%s",
		req.ChildID, strings.Join(details, ", "), req.Goal, next)
}

func spawnedCountLabel(n int) string {
	if n == 1 {
		return "1 subagent"
	}
	return fmt.Sprintf("%d subagents", n)
}

func batchIDFor(requests []subagentRequest) string {
	if len(requests) == 0 {
		return "batch"
	}
	if requests[0].ChildID != "" {
		return "batch-" + requests[0].ChildID
	}
	return "batch"
}

func taskMapSlice(raw any) ([]map[string]any, bool) {
	switch typed := raw.(type) {
	case []map[string]any:
		out := make([]map[string]any, len(typed))
		copy(out, typed)
		return out, true
	case []any:
		out := make([]map[string]any, 0, len(typed))
		for _, item := range typed {
			object, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			out = append(out, object)
		}
		return out, true
	default:
		return nil, false
	}
}

func prefixedTaskError(index int, errResult *toolshared.ToolResult) *toolshared.ToolResult {
	return toolshared.ErrorResult(fmt.Sprintf("tasks[%d]: %s", index, errResult.ForLLM)).WithError(errResult.Err)
}

func previewRunes(text string, maxRunes int) string {
	text = strings.Join(strings.Fields(text), " ")
	return truncateRunes(text, maxRunes)
}
