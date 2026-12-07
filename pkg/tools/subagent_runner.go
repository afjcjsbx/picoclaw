package tools

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sipeed/picoclaw/pkg/routing"
	"github.com/sipeed/picoclaw/pkg/textutil"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

// subagentMode selects the prompt and result contract of one subagent call.
type subagentMode int

const (
	// subagentBackground is the async spawn tool: the parent is acknowledged
	// immediately and the result arrives later.
	subagentBackground subagentMode = iota
	// subagentForeground is the sync subagent tool: the caller waits.
	subagentForeground
	// subagentDelegate is the sync delegate tool: the caller waits and the
	// child runs as a specific peer agent.
	subagentDelegate
)

// subagentRequest is the validated, shared shape of a spawn/subagent/delegate
// call.
type subagentRequest struct {
	Context           string
	Goal              string
	Label             string
	Group             string
	TargetAgentID     string
	ChildID           string
	OutputSchema      map[string]any
	Timeout           time.Duration
	InactivityTimeout time.Duration
	Outcome           *SubTurnOutcome
}

// subagentRunner is the single execution path behind spawn, subagent and
// delegate. The tools differ only in validation policy, prompt, sync/async
// delivery and result formatting.
type subagentRunner struct {
	spawner        SubTurnSpawner
	allowlistCheck func(targetAgentID string) bool
	selfAgentID    string
}

// validate checks the common tool arguments and resolves the target agent.
// Delegate requires agent_id and rejects self-delegation; spawn and subagent
// treat it as an optional peer target.
func (r *subagentRunner) validate(args map[string]any, mode subagentMode) (subagentRequest, *toolshared.ToolResult) {
	req := subagentRequest{
		Context: strings.TrimSpace(stringArg(args, "context")),
		Label:   stringArg(args, "label"),
		Group:   strings.TrimSpace(stringArg(args, "group")),
	}

	goal, _ := args["task"].(string)
	if strings.TrimSpace(goal) == "" {
		goal, _ = args["goal"].(string)
	}
	if strings.TrimSpace(goal) == "" {
		return req, toolshared.ErrorResult("task is required and must be a non-empty string")
	}
	req.Goal = goal

	if timeout, errResult := durationSecondsArg(args, "timeout_seconds"); errResult != nil {
		return req, errResult
	} else {
		req.Timeout = timeout
	}
	if timeout, errResult := durationSecondsArg(args, "inactivity_timeout_seconds"); errResult != nil {
		return req, errResult
	} else {
		req.InactivityTimeout = timeout
	}

	if raw, ok := args["output_schema"]; ok && raw != nil {
		schema, ok := raw.(map[string]any)
		if !ok {
			return req, toolshared.ErrorResult("output_schema must be an object")
		}
		req.OutputSchema = schema
	}

	if mode == subagentForeground {
		// The sync subagent tool has no agent_id argument; ignore one passed
		// programmatically instead of silently changing its meaning.
		return req, nil
	}

	target := strings.TrimSpace(stringArg(args, "agent_id"))
	if mode == subagentDelegate {
		if target == "" {
			return req, toolshared.ErrorResult("agent_id is required and must be a non-empty string")
		}
		target = routing.NormalizeAgentID(target)
		if r.selfAgentID != "" && target == r.selfAgentID {
			return req, toolshared.ErrorResult("cannot delegate to self")
		}
	}

	if target != "" && r.allowlistCheck != nil && !r.allowlistCheck(target) {
		if mode == subagentDelegate {
			return req, toolshared.ErrorResult(fmt.Sprintf("not allowed to delegate to agent %q", target))
		}
		return req, toolshared.ErrorResult(fmt.Sprintf("not allowed to spawn agent '%s'", target))
	}

	req.TargetAgentID = target
	return req, nil
}

// prepare validates a request and allocates its live handle and outcome.
func (r *subagentRunner) prepare(args map[string]any, mode subagentMode) (subagentRequest, *toolshared.ToolResult) {
	req, errResult := r.validate(args, mode)
	if errResult != nil {
		return req, errResult
	}
	r.allocate(&req)
	return req, nil
}

// allocate assigns the child ID and the structured outcome that the engine
// fills on return. Batch callers allocate once per task.
func (r *subagentRunner) allocate(req *subagentRequest) {
	req.ChildID = r.nextSubTurnID()
	req.Outcome = &SubTurnOutcome{ChildID: req.ChildID}
}

// nextSubTurnID asks the spawner for the handle synchronously. Without an
// allocator the engine generates the ID inside SpawnSubTurn.
func (r *subagentRunner) nextSubTurnID() string {
	allocator, ok := r.spawner.(SubTurnIDAllocator)
	if !ok {
		return ""
	}
	return allocator.NextSubTurnID()
}

// maxBatchTasks returns the per-call batch cap. Production uses the configured
// per-parent max_concurrent; mock spawners without the interface fall back to a
// safe upper bound.
func (r *subagentRunner) maxBatchTasks() int {
	limiter, ok := r.spawner.(SubTurnConcurrencyLimiter)
	if !ok {
		return 32
	}
	if n := limiter.MaxSubTurnsPerCall(); n > 0 {
		return n
	}
	return 32
}

// config builds the SubTurnConfig for one call. Async controls delivery only;
// the goal/context contract and target come from the request.
func (r *subagentRunner) config(req subagentRequest, async bool) SubTurnConfig {
	return SubTurnConfig{
		Context:           req.Context,
		Goal:              req.Goal,
		Async:             async,
		TargetAgentID:     req.TargetAgentID,
		ChildID:           req.ChildID,
		Label:             req.Label,
		Timeout:           req.Timeout,
		InactivityTimeout: req.InactivityTimeout,
		Outcome:           req.Outcome,
	}
}

// call invokes the configured spawner. It leaves the nil-spawner message to
// each tool so the error matches that tool's public contract.
func (r *subagentRunner) call(
	ctx context.Context,
	req subagentRequest,
	mode subagentMode,
	async bool,
) (*toolshared.ToolResult, error) {
	return r.spawner.SpawnSubTurn(ctx, r.config(req, async))
}

// applyOutputSchema validates a child result against the optional schema and
// records the outcome. A schema failure does not discard the child's output:
// the result is still delivered with schema_valid=false.
func applyOutputSchema(req *subagentRequest, result *toolshared.ToolResult) {
	if req.OutputSchema == nil || req.Outcome == nil {
		return
	}
	errors := validateOutputSchema(result.ContentForLLM(), req.OutputSchema)
	req.Outcome.SchemaValid = len(errors) == 0
	req.Outcome.SchemaErrors = errors
}

// formatResult turns a child ToolResult into the structured model-visible block
// used by spawn, subagent and delegate.
func (r *subagentRunner) formatResult(
	req subagentRequest,
	mode subagentMode,
	result *toolshared.ToolResult,
) *toolshared.ToolResult {
	block := formatSubagentBlock(req, result)
	if mode == subagentDelegate {
		block = fmt.Sprintf("[Response from agent %q]\n%s", req.TargetAgentID, block)
	}

	out := &toolshared.ToolResult{
		ForLLM:  block,
		IsError: result.IsError || result.Err != nil,
		Async:   mode == subagentBackground,
	}
	switch mode {
	case subagentForeground:
		userContent := result.ForUser
		if userContent == "" {
			userContent = result.ContentForLLM()
		}
		out.ForUser = textutil.TruncateBytes(userContent, 500)
	case subagentBackground:
		if result.ForUser != "" {
			out.ForUser = textutil.TruncateBytes(result.ForUser, 1000)
		}
	case subagentDelegate:
		if result.ForUser != "" {
			out.ForUser = textutil.TruncateBytes(result.ForUser, 1000)
		}
	}
	return out
}

// formatSubagentBlock renders the structured header plus the child's result.
func formatSubagentBlock(req subagentRequest, result *toolshared.ToolResult) string {
	outcome := req.Outcome
	status := SubTurnStatusCompleted
	reason := ""
	durationMS := int64(0)
	truncated := false
	spillPath := ""
	timeoutPhase := ""
	lastEventAgeMS := int64(0)
	schemaValid := true
	schemaErrors := []string(nil)

	if outcome != nil {
		if outcome.Status != "" {
			status = outcome.Status
		}
		reason = outcome.Reason
		durationMS = outcome.Duration.Milliseconds()
		truncated = outcome.Truncated
		spillPath = outcome.SpillPath
		timeoutPhase = outcome.TimeoutPhase
		lastEventAgeMS = outcome.LastEventAge.Milliseconds()
		if len(outcome.SchemaErrors) > 0 || (req.OutputSchema != nil && !outcome.SchemaValid) {
			schemaValid = outcome.SchemaValid
			schemaErrors = outcome.SchemaErrors
		}
	} else if result.IsError || result.Err != nil {
		status = SubTurnStatusFailed
	}
	if result.Err != nil && reason == "" {
		reason = result.Err.Error()
	}
	if result.IsError && status == SubTurnStatusCompleted {
		status = SubTurnStatusFailed
	}

	var b strings.Builder
	b.WriteString("[Subagent result]")
	b.WriteString(" child_id=" + fallbackString(req.ChildID, "(unknown)"))
	b.WriteString(" status=" + status)
	b.WriteString(fmt.Sprintf(" duration_ms=%d", durationMS))
	b.WriteString(fmt.Sprintf(" truncated=%t", truncated))
	if reason != "" {
		b.WriteString(fmt.Sprintf(" reason=%q", truncateRunes(reason, 300)))
	}
	if req.Group != "" {
		b.WriteString(fmt.Sprintf(" group=%q", req.Group))
	}
	if req.Label != "" {
		b.WriteString(fmt.Sprintf(" label=%q", req.Label))
	}
	if req.TargetAgentID != "" {
		b.WriteString(" agent=" + req.TargetAgentID)
	}
	if timeoutPhase != "" {
		b.WriteString(" timeout_phase=" + timeoutPhase)
	}
	if lastEventAgeMS > 0 {
		b.WriteString(fmt.Sprintf(" last_event_age_ms=%d", lastEventAgeMS))
	}
	if req.OutputSchema != nil {
		b.WriteString(fmt.Sprintf(" schema_valid=%t", schemaValid))
		if len(schemaErrors) > 0 {
			b.WriteString(" schema_errors=" + fmt.Sprintf("%q", strings.Join(schemaErrors, "; ")))
		}
	}
	if spillPath != "" {
		b.WriteString(" full_output=" + spillPath)
	}

	body := strings.TrimSpace(result.ContentForLLM())
	if body == "" {
		body = "(no output)"
	}
	b.WriteString("\nGoal:\n")
	b.WriteString(req.Goal)
	b.WriteString("\n\nResult:\n")
	b.WriteString(body)
	return b.String()
}

// formatGroupResult consolidates the results of one spawn group into a single
// follow-up. Each task keeps its own structured block; the whole message is
// bounded so a large fan-out cannot flood the parent context.
func formatGroupResult(batchID, group string, results []groupedTaskResult) *toolshared.ToolResult {
	const maxGroupRunes = 16000

	var b strings.Builder
	b.WriteString(fmt.Sprintf("[Subagent group result] batch=%s", batchID))
	if group != "" {
		b.WriteString(fmt.Sprintf(" group=%q", group))
	}
	counts := map[string]int{}
	for _, item := range results {
		status := SubTurnStatusCompleted
		if item.req.Outcome != nil && item.req.Outcome.Status != "" {
			status = item.req.Outcome.Status
		} else if item.result.IsError || item.result.Err != nil {
			status = SubTurnStatusFailed
		}
		counts[status]++
	}
	b.WriteString(fmt.Sprintf(" tasks=%d", len(results)))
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

	body := boundRunes(strings.TrimSpace(b.String()), maxGroupRunes)
	isError := true
	for _, item := range results {
		if !item.result.IsError && item.result.Err == nil {
			isError = false
			break
		}
	}
	return &toolshared.ToolResult{
		ForLLM:  body,
		IsError: isError,
		Async:   true,
	}
}

type groupedTaskResult struct {
	req    subagentRequest
	result *toolshared.ToolResult
}

func durationSecondsArg(args map[string]any, name string) (time.Duration, *toolshared.ToolResult) {
	raw, ok := args[name]
	if !ok || raw == nil {
		return 0, nil
	}
	var seconds float64
	switch value := raw.(type) {
	case float64:
		seconds = value
	case float32:
		seconds = float64(value)
	case int:
		seconds = float64(value)
	case int64:
		seconds = float64(value)
	default:
		return 0, toolshared.ErrorResult(name + " must be a number of seconds")
	}
	if seconds < 0 {
		return 0, toolshared.ErrorResult(name + " must not be negative")
	}
	return time.Duration(seconds * float64(time.Second)), nil
}

func boundRunes(text string, maxRunes int) string {
	total := utf8.RuneCountInString(text)
	if total <= maxRunes {
		return text
	}
	head, tail := textutil.HeadTailBudgets(maxRunes)
	headEnd, tailStart := textutil.HeadTailOffsets(text, head, tail)
	return text[:headEnd] +
		textutil.HeadTailNotice("SUBTURN RESULT", total-maxRunes, total) +
		text[tailStart:]
}

func truncateRunes(text string, maxRunes int) string {
	if utf8.RuneCountInString(text) <= maxRunes {
		return text
	}
	return textutil.RunePrefix(text, maxRunes-1) + "…"
}

func fallbackString(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}
