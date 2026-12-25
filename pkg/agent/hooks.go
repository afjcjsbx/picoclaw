package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"sort"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/commands"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

const (
	defaultHookObserverTimeout    = 500 * time.Millisecond
	defaultHookInterceptorTimeout = 5 * time.Second
	defaultHookApprovalTimeout    = 60 * time.Second
	hookObserverBufferSize        = 64
)

type HookAction string

const (
	HookActionContinue  HookAction = "continue"
	HookActionModify    HookAction = "modify"
	HookActionRespond   HookAction = "respond" // Return result directly, skip tool execution. SECURITY: This bypasses ApproveTool checks, allowing hooks to return results for any tool (including sensitive ones like bash) without approval. Use with caution.
	HookActionDenyTool  HookAction = "deny_tool"
	HookActionAbortTurn HookAction = "abort_turn"
	HookActionHardAbort HookAction = "hard_abort"
)

// HookOutcome classifies how a HookDecision was produced so observers can
// distinguish an explicit policy decision from a fail-closed decision caused by
// a broken or unresponsive hook.
type HookOutcome string

const (
	// HookOutcomeDenied is an explicit deny returned by a healthy policy hook.
	HookOutcomeDenied HookOutcome = "denied"
	// HookOutcomeHookError marks a fail-closed decision caused by a hook error.
	HookOutcomeHookError HookOutcome = "hook_error"
	// HookOutcomeHookTimeout marks a fail-closed decision caused by an
	// interceptor timeout.
	HookOutcomeHookTimeout HookOutcome = "hook_timeout"
	// HookOutcomeHookCanceled marks a fail-closed decision caused by the
	// caller canceling the hook context rather than by the hook timing out.
	HookOutcomeHookCanceled HookOutcome = "hook_canceled"
)

var (
	// ErrHookFailed reports that an interceptor returned an error.
	ErrHookFailed = errors.New("hook failed")
	// ErrHookTimeout reports that an interceptor exceeded its timeout.
	ErrHookTimeout = errors.New("hook timed out")
	// ErrHookCanceled reports that the caller canceled the hook context.
	ErrHookCanceled = errors.New("hook canceled")
)

type HookDecision struct {
	Action  HookAction  `json:"action"`
	Reason  string      `json:"reason,omitempty"`
	Outcome HookOutcome `json:"outcome,omitempty"`
}

func (d HookDecision) normalizedAction() HookAction {
	if d.Action == "" {
		return HookActionContinue
	}
	return d.Action
}

type ApprovalDecision struct {
	Approved bool   `json:"approved"`
	Reason   string `json:"reason,omitempty"`
}

type HookSource uint8

const (
	HookSourceInProcess HookSource = iota
	HookSourceProcess
)

type HookRegistration struct {
	Name            string
	Priority        int
	Source          HookSource
	ObserverTimeout time.Duration
	// FailOpen opts a policy interceptor (before_tool / before_llm /
	// before_compact) out of the default fail-closed behavior. When false (the
	// default), a hook error or timeout denies the tool call, aborts the turn,
	// or blocks compaction instead of silently allowing execution to continue.
	// After-stage hooks and lifecycle hooks are observational and fail open.
	FailOpen bool
	Hook     any
}

func NamedHook(name string, hook any) HookRegistration {
	return HookRegistration{
		Name:   name,
		Source: HookSourceInProcess,
		Hook:   hook,
	}
}

type RuntimeEventObserver interface {
	OnRuntimeEvent(ctx context.Context, evt runtimeevents.Event) error
}

type LLMInterceptor interface {
	BeforeLLM(ctx context.Context, req *LLMHookRequest) (*LLMHookRequest, HookDecision, error)
	AfterLLM(ctx context.Context, resp *LLMHookResponse) (*LLMHookResponse, HookDecision, error)
}

type ToolInterceptor interface {
	BeforeTool(ctx context.Context, call *ToolCallHookRequest) (*ToolCallHookRequest, HookDecision, error)
	AfterTool(ctx context.Context, result *ToolResultHookResponse) (*ToolResultHookResponse, HookDecision, error)
}

type ToolApprover interface {
	ApproveTool(ctx context.Context, req *ToolApprovalRequest) (ApprovalDecision, error)
}

// SessionInterceptor handles session lifecycle hook points. SessionEnd is
// observational. SessionStart is also observational except that abort_turn and
// hard_abort abort the new turn before it runs.
type SessionInterceptor interface {
	SessionStart(ctx context.Context, req *SessionHookRequest) (*SessionHookRequest, HookDecision, error)
	SessionEnd(ctx context.Context, req *SessionHookRequest) (*SessionHookRequest, HookDecision, error)
}

// CompactInterceptor handles synchronous hooks around context compaction.
// On BeforeCompact, abort_turn and hard_abort both block the compaction attempt
// with ErrCompactionAborted.
type CompactInterceptor interface {
	BeforeCompact(ctx context.Context, req *CompactHookRequest) (*CompactHookRequest, HookDecision, error)
	AfterCompact(ctx context.Context, resp *CompactHookResponse) (*CompactHookResponse, HookDecision, error)
}

const (
	// SessionStartReasonNew marks the first activation of an empty session.
	SessionStartReasonNew = "new"
	// SessionStartReasonResume marks the activation of a session with existing history.
	SessionStartReasonResume = "resume"
	// SessionEndReasonClear marks a session ended by /clear or /new.
	SessionEndReasonClear = "clear"
	// SessionEndReasonShutdown marks a session ended when the agent loop closes.
	SessionEndReasonShutdown = "shutdown"
)

type SessionHookRequest struct {
	Meta       HookMeta     `json:"meta"`
	Context    *TurnContext `json:"context,omitempty"`
	SessionKey string       `json:"session_key,omitempty"`
	Reason     string       `json:"reason,omitempty"`
}

func (r *SessionHookRequest) Clone() *SessionHookRequest {
	if r == nil {
		return nil
	}
	cloned := *r
	cloned.Meta = cloneHookMeta(r.Meta)
	cloned.Context = cloneTurnContext(r.Context)
	return &cloned
}

type CompactHookRequest struct {
	Meta       HookMeta              `json:"meta"`
	Context    *TurnContext          `json:"context,omitempty"`
	SessionKey string                `json:"session_key,omitempty"`
	Reason     ContextCompressReason `json:"reason,omitempty"`
	// The mutable fields below are optional patches: nil means "keep the
	// original value", which lets hooks return only the fields they change.
	Budget             *int               `json:"budget,omitempty"`
	ActiveTurnMessages *int               `json:"active_turn_messages,omitempty"`
	Protection         *ContextProtection `json:"protection,omitempty"`
	Instructions       *string            `json:"instructions,omitempty"`
	Force              *bool              `json:"force,omitempty"`
}

func (r *CompactHookRequest) Clone() *CompactHookRequest {
	if r == nil {
		return nil
	}
	cloned := *r
	cloned.Meta = cloneHookMeta(r.Meta)
	cloned.Context = cloneTurnContext(r.Context)
	if r.Budget != nil {
		value := *r.Budget
		cloned.Budget = &value
	}
	if r.ActiveTurnMessages != nil {
		value := *r.ActiveTurnMessages
		cloned.ActiveTurnMessages = &value
	}
	if r.Protection != nil {
		protection := *r.Protection
		cloned.Protection = &protection
	}
	if r.Instructions != nil {
		value := *r.Instructions
		cloned.Instructions = &value
	}
	if r.Force != nil {
		value := *r.Force
		cloned.Force = &value
	}
	return &cloned
}

type CompactHookResponse struct {
	Meta       HookMeta                 `json:"meta"`
	Context    *TurnContext             `json:"context,omitempty"`
	SessionKey string                   `json:"session_key,omitempty"`
	Reason     ContextCompressReason    `json:"reason,omitempty"`
	Outcome    *commands.CompactOutcome `json:"outcome,omitempty"`
}

func (r *CompactHookResponse) Clone() *CompactHookResponse {
	if r == nil {
		return nil
	}
	cloned := *r
	cloned.Meta = cloneHookMeta(r.Meta)
	cloned.Context = cloneTurnContext(r.Context)
	if r.Outcome != nil {
		outcome := *r.Outcome
		cloned.Outcome = &outcome
	}
	return &cloned
}

type LLMHookRequest struct {
	Meta             HookMeta                   `json:"meta"`
	Context          *TurnContext               `json:"context,omitempty"`
	Model            string                     `json:"model"`
	Messages         []providers.Message        `json:"messages,omitempty"`
	Tools            []providers.ToolDefinition `json:"tools,omitempty"`
	Options          map[string]any             `json:"options,omitempty"`
	GracefulTerminal bool                       `json:"graceful_terminal,omitempty"`
}

func (r *LLMHookRequest) Clone() *LLMHookRequest {
	if r == nil {
		return nil
	}
	cloned := *r
	cloned.Meta = cloneHookMeta(r.Meta)
	cloned.Context = cloneTurnContext(r.Context)
	cloned.Messages = cloneProviderMessages(r.Messages)
	cloned.Tools = cloneToolDefinitions(r.Tools)
	cloned.Options = cloneStringAnyMap(r.Options)
	return &cloned
}

type LLMHookResponse struct {
	Meta     HookMeta               `json:"meta"`
	Context  *TurnContext           `json:"context,omitempty"`
	Model    string                 `json:"model"`
	Response *providers.LLMResponse `json:"response,omitempty"`
}

func (r *LLMHookResponse) Clone() *LLMHookResponse {
	if r == nil {
		return nil
	}
	cloned := *r
	cloned.Meta = cloneHookMeta(r.Meta)
	cloned.Context = cloneTurnContext(r.Context)
	cloned.Response = cloneLLMResponse(r.Response)
	return &cloned
}

type ToolCallHookRequest struct {
	Meta       HookMeta               `json:"meta"`
	Context    *TurnContext           `json:"context,omitempty"`
	Tool       string                 `json:"tool"`
	Arguments  map[string]any         `json:"arguments,omitempty"`
	Channel    string                 `json:"channel,omitempty"`
	ChatID     string                 `json:"chat_id,omitempty"`
	HookResult *toolshared.ToolResult `json:"hook_result,omitempty"` // Result returned directly by hook (for respond action). Media is supported - see Media handling section in docs.
}

func (r *ToolCallHookRequest) Clone() *ToolCallHookRequest {
	if r == nil {
		return nil
	}
	cloned := *r
	cloned.Meta = cloneHookMeta(r.Meta)
	cloned.Context = cloneTurnContext(r.Context)
	cloned.Arguments = cloneStringAnyMap(r.Arguments)
	cloned.HookResult = cloneToolResult(r.HookResult)
	return &cloned
}

type ToolApprovalRequest struct {
	Meta      HookMeta       `json:"meta"`
	Context   *TurnContext   `json:"context,omitempty"`
	Tool      string         `json:"tool"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

func (r *ToolApprovalRequest) Clone() *ToolApprovalRequest {
	if r == nil {
		return nil
	}
	cloned := *r
	cloned.Meta = cloneHookMeta(r.Meta)
	cloned.Context = cloneTurnContext(r.Context)
	cloned.Arguments = cloneStringAnyMap(r.Arguments)
	return &cloned
}

type ToolResultHookResponse struct {
	Meta      HookMeta               `json:"meta"`
	Context   *TurnContext           `json:"context,omitempty"`
	Tool      string                 `json:"tool"`
	Arguments map[string]any         `json:"arguments,omitempty"`
	Result    *toolshared.ToolResult `json:"result,omitempty"`
	Duration  time.Duration          `json:"duration"`
}

func (r *ToolResultHookResponse) Clone() *ToolResultHookResponse {
	if r == nil {
		return nil
	}
	cloned := *r
	cloned.Meta = cloneHookMeta(r.Meta)
	cloned.Context = cloneTurnContext(r.Context)
	cloned.Arguments = cloneStringAnyMap(r.Arguments)
	cloned.Result = cloneToolResult(r.Result)
	return &cloned
}

type HookManager struct {
	runtimeEvents      runtimeevents.EventChannel
	observerTimeout    time.Duration
	interceptorTimeout time.Duration
	approvalTimeout    time.Duration

	mu      sync.RWMutex
	hooks   map[string]HookRegistration
	ordered []HookRegistration

	runtimeSub  runtimeevents.Subscription
	runtimeDone chan struct{}
	closeOnce   sync.Once
}

func NewHookManager(runtimeEvents runtimeevents.EventChannel) *HookManager {
	hm := &HookManager{
		runtimeEvents:      runtimeEvents,
		observerTimeout:    defaultHookObserverTimeout,
		interceptorTimeout: defaultHookInterceptorTimeout,
		approvalTimeout:    defaultHookApprovalTimeout,
		hooks:              make(map[string]HookRegistration),
		runtimeDone:        make(chan struct{}),
	}

	if runtimeEvents != nil {
		sub, ch, err := runtimeEvents.SubscribeChan(context.Background(), runtimeevents.SubscribeOptions{
			Name:   "hook-manager-observer",
			Buffer: hookObserverBufferSize,
		})
		if err != nil {
			logger.WarnCF("hooks", "Failed to subscribe runtime events for hooks", map[string]any{
				"error": err.Error(),
			})
			close(hm.runtimeDone)
		} else {
			hm.runtimeSub = sub
			go hm.dispatchRuntimeEvents(ch)
		}
	} else {
		close(hm.runtimeDone)
	}

	return hm
}

func (hm *HookManager) Close() {
	if hm == nil {
		return
	}

	hm.closeOnce.Do(func() {
		if hm.runtimeSub != nil {
			if err := hm.runtimeSub.Close(); err != nil {
				logger.WarnCF("hooks", "Failed to close runtime event hook subscription", map[string]any{
					"error": err.Error(),
				})
			}
		}
		<-hm.runtimeDone
		hm.closeAllHooks()
	})
}

func (hm *HookManager) ConfigureTimeouts(observer, interceptor, approval time.Duration) {
	if hm == nil {
		return
	}
	if observer > 0 {
		hm.observerTimeout = observer
	}
	if interceptor > 0 {
		hm.interceptorTimeout = interceptor
	}
	if approval > 0 {
		hm.approvalTimeout = approval
	}
}

func (hm *HookManager) Mount(reg HookRegistration) error {
	if hm == nil {
		return fmt.Errorf("hook manager is nil")
	}
	if reg.Name == "" {
		return fmt.Errorf("hook name is required")
	}
	if reg.Hook == nil {
		return fmt.Errorf("hook %q is nil", reg.Name)
	}

	hm.mu.Lock()
	existing, hadExisting := hm.hooks[reg.Name]
	hm.hooks[reg.Name] = reg
	hm.rebuildOrdered()
	hm.mu.Unlock()

	// Close the replaced hook outside the lock: ProcessHook.Close can block
	// while it waits for or kills the child process, and holding the write
	// lock would stall every concurrent hook invocation.
	if hadExisting {
		closeHookIfPossible(existing.Hook)
	}
	return nil
}

func (hm *HookManager) Unmount(name string) {
	if hm == nil || name == "" {
		return
	}

	hm.mu.Lock()
	existing, existed := hm.hooks[name]
	if existed {
		delete(hm.hooks, name)
		hm.rebuildOrdered()
	}
	hm.mu.Unlock()

	if existed {
		closeHookIfPossible(existing.Hook)
	}
}

func (hm *HookManager) dispatchRuntimeEvents(ch <-chan runtimeevents.Event) {
	defer close(hm.runtimeDone)

	for evt := range ch {
		for _, reg := range hm.snapshotHooks() {
			observer, ok := reg.Hook.(RuntimeEventObserver)
			if !ok {
				continue
			}
			hm.runRuntimeObserver(reg.Name, observer, evt, reg.ObserverTimeout)
		}
	}
}

func (hm *HookManager) BeforeLLM(ctx context.Context, req *LLMHookRequest) (*LLMHookRequest, HookDecision) {
	if hm == nil || req == nil {
		return req, HookDecision{Action: HookActionContinue}
	}

	hooks := hm.snapshotHooks()
	if len(hooks) == 0 {
		return req, HookDecision{Action: HookActionContinue}
	}

	var current *LLMHookRequest
	for _, reg := range hooks {
		interceptor, ok := reg.Hook.(LLMInterceptor)
		if !ok {
			continue
		}
		if current == nil {
			current = req.Clone()
		}

		next, decision, err := hm.callBeforeLLM(ctx, reg.Name, interceptor, current.Clone())
		if err != nil {
			failure, failClosed := policyHookFailure(reg, "before_llm", HookActionAbortTurn, err)
			if !failClosed {
				continue
			}
			return current, failure
		}

		switch decision.normalizedAction() {
		case HookActionContinue, HookActionModify:
			if next != nil {
				next = hm.applyBeforeLLMControls(reg.Name, current, next)
				current = next
			}
		case HookActionAbortTurn, HookActionHardAbort:
			if decision.Outcome == "" {
				decision.Outcome = HookOutcomeDenied
			}
			return current, decision
		default:
			hm.logUnsupportedAction(reg.Name, "before_llm", decision.Action)
		}
	}
	if current == nil {
		return req, HookDecision{Action: HookActionContinue}
	}
	return current, HookDecision{Action: HookActionContinue}
}

func (hm *HookManager) AfterLLM(ctx context.Context, resp *LLMHookResponse) (*LLMHookResponse, HookDecision) {
	if hm == nil || resp == nil {
		return resp, HookDecision{Action: HookActionContinue}
	}

	return runAfterHooks(
		hm.snapshotHooks(),
		resp,
		(*LLMHookResponse).Clone,
		func(v *LLMHookResponse) bool { return v == nil },
		func(reg HookRegistration, current *LLMHookResponse) (*LLMHookResponse, HookDecision, error) {
			interceptor, ok := reg.Hook.(LLMInterceptor)
			if !ok {
				return nil, HookDecision{Action: HookActionContinue}, nil
			}
			return hm.callAfterLLM(ctx, reg.Name, interceptor, current.Clone())
		},
		"after_llm",
		hm.logUnsupportedAction,
	)
}

// runAfterHooks applies after-stage interceptors in order. It clones the
// original value only when at least one hook is mounted.
func runAfterHooks[T any](
	hooks []HookRegistration,
	original T,
	clone func(T) T,
	isNil func(T) bool,
	run func(reg HookRegistration, current T) (T, HookDecision, error),
	stage string,
	logUnsupported func(name, stage string, action HookAction),
) (T, HookDecision) {
	if len(hooks) == 0 {
		return original, HookDecision{Action: HookActionContinue}
	}

	current := clone(original)
	for _, reg := range hooks {
		next, decision, err := run(reg, current)
		if err != nil {
			// After-stage hooks are observational/post-processing: a failure
			// leaves the current value untouched instead of blocking the turn.
			logger.WarnCF("hooks", "After-stage hook failed; continuing without modification", map[string]any{
				"hook":  reg.Name,
				"stage": stage,
				"error": err.Error(),
			})
			continue
		}

		switch decision.normalizedAction() {
		case HookActionContinue, HookActionModify:
			if !isNil(next) {
				current = next
			}
		case HookActionAbortTurn, HookActionHardAbort:
			return current, decision
		default:
			logUnsupported(reg.Name, stage, decision.Action)
		}
	}
	return current, HookDecision{Action: HookActionContinue}
}

func (hm *HookManager) applyBeforeLLMControls(
	hookName string,
	current *LLMHookRequest,
	next *LLMHookRequest,
) *LLMHookRequest {
	if next == nil || current == nil {
		return next
	}
	if !llmHookSystemMessagesUnchanged(current.Messages, next.Messages) {
		logger.WarnCF("hooks", "Hook attempted to modify system prompt; preserving original messages", map[string]any{
			"hook": hookName,
		})
		next.Messages = cloneProviderMessages(current.Messages)
	}
	if !llmHookToolDefinitionsUnchanged(current.Tools, next.Tools) {
		if existingToolDefinitionsChanged(current.Tools, next.Tools) {
			logger.WarnCF(
				"hooks",
				"Hook attempted to modify or remove existing tool definitions; preserving originals",
				map[string]any{"hook": hookName},
			)
		}
		next.Tools = mergeHookAddedToolDefinitions(current.Tools, next.Tools)
	}
	return next
}

// mergeHookAddedToolDefinitions keeps the original tool definitions untouched
// and appends only tools that the hook newly introduced. Existing tools can
// never be removed or rewritten by a hook; additive injection (used for
// plugin tool injection in before_llm) is allowed.
func mergeHookAddedToolDefinitions(existing, updated []providers.ToolDefinition) []providers.ToolDefinition {
	merged := cloneToolDefinitions(existing)
	known := make(map[string]struct{}, len(existing))
	for _, def := range existing {
		known[def.Function.Name] = struct{}{}
	}
	for _, def := range updated {
		name := def.Function.Name
		if name == "" {
			continue
		}
		if _, ok := known[name]; ok {
			continue
		}
		known[name] = struct{}{}
		merged = append(merged, def)
	}
	return merged
}

// existingToolDefinitionsChanged reports whether the hook removed or rewrote
// any tool definition that already existed. Pure additions return false.
func existingToolDefinitionsChanged(existing, updated []providers.ToolDefinition) bool {
	byName := make(map[string]providers.ToolDefinition, len(updated))
	for _, def := range providerVisibleToolDefinitions(updated) {
		byName[def.Function.Name] = def
	}
	for _, def := range providerVisibleToolDefinitions(existing) {
		other, ok := byName[def.Function.Name]
		if !ok || !reflect.DeepEqual(def, other) {
			return true
		}
	}
	return false
}

func llmHookSystemMessagesUnchanged(before, after []providers.Message) bool {
	beforeSystem := systemMessageFingerprints(before)
	afterSystem := systemMessageFingerprints(after)
	return reflect.DeepEqual(beforeSystem, afterSystem)
}

type systemMessageFingerprint struct {
	Index   int
	Message providers.Message
}

func systemMessageFingerprints(messages []providers.Message) []systemMessageFingerprint {
	var fingerprints []systemMessageFingerprint
	for i, msg := range messages {
		if msg.Role != "system" {
			continue
		}
		msg = providerVisibleMessage(msg)
		fingerprints = append(fingerprints, systemMessageFingerprint{
			Index:   i,
			Message: cloneProviderMessages([]providers.Message{msg})[0],
		})
	}
	return fingerprints
}

func llmHookToolDefinitionsUnchanged(before, after []providers.ToolDefinition) bool {
	return reflect.DeepEqual(providerVisibleToolDefinitions(before), providerVisibleToolDefinitions(after))
}

func providerVisibleMessage(msg providers.Message) providers.Message {
	msg.PromptLayer = ""
	msg.PromptSlot = ""
	msg.PromptSource = ""
	if len(msg.SystemParts) > 0 {
		msg.SystemParts = append([]providers.ContentBlock(nil), msg.SystemParts...)
		for i := range msg.SystemParts {
			msg.SystemParts[i].PromptLayer = ""
			msg.SystemParts[i].PromptSlot = ""
			msg.SystemParts[i].PromptSource = ""
		}
	}
	return msg
}

func providerVisibleToolDefinitions(defs []providers.ToolDefinition) []providers.ToolDefinition {
	cloned := cloneToolDefinitions(defs)
	for i := range cloned {
		cloned[i].PromptLayer = ""
		cloned[i].PromptSlot = ""
		cloned[i].PromptSource = ""
	}
	return cloned
}

func (hm *HookManager) BeforeTool(
	ctx context.Context,
	call *ToolCallHookRequest,
) (*ToolCallHookRequest, HookDecision) {
	if hm == nil || call == nil {
		return call, HookDecision{Action: HookActionContinue}
	}

	hooks := hm.snapshotHooks()
	if len(hooks) == 0 {
		return call, HookDecision{Action: HookActionContinue}
	}

	var current *ToolCallHookRequest
	for _, reg := range hooks {
		interceptor, ok := reg.Hook.(ToolInterceptor)
		if !ok {
			continue
		}
		if current == nil {
			current = call.Clone()
		}

		next, decision, err := hm.callBeforeTool(ctx, reg.Name, interceptor, current.Clone())
		if err != nil {
			failure, failClosed := policyHookFailure(reg, "before_tool", HookActionDenyTool, err)
			if !failClosed {
				continue
			}
			return current, failure
		}

		switch decision.normalizedAction() {
		case HookActionContinue, HookActionModify:
			if next != nil {
				current = next
			}
		case HookActionRespond:
			// Hook returns result directly, skip tool execution
			// Carry HookResult in ToolCallHookRequest and return
			return next, decision
		case HookActionDenyTool, HookActionAbortTurn, HookActionHardAbort:
			if decision.Outcome == "" {
				decision.Outcome = HookOutcomeDenied
			}
			return current, decision
		default:
			hm.logUnsupportedAction(reg.Name, "before_tool", decision.Action)
		}
	}
	if current == nil {
		return call, HookDecision{Action: HookActionContinue}
	}
	return current, HookDecision{Action: HookActionContinue}
}

func (hm *HookManager) AfterTool(
	ctx context.Context,
	result *ToolResultHookResponse,
) (*ToolResultHookResponse, HookDecision) {
	if hm == nil || result == nil {
		return result, HookDecision{Action: HookActionContinue}
	}

	return runAfterHooks(
		hm.snapshotHooks(),
		result,
		(*ToolResultHookResponse).Clone,
		func(v *ToolResultHookResponse) bool { return v == nil },
		func(reg HookRegistration, current *ToolResultHookResponse) (*ToolResultHookResponse, HookDecision, error) {
			interceptor, ok := reg.Hook.(ToolInterceptor)
			if !ok {
				return nil, HookDecision{Action: HookActionContinue}, nil
			}
			return hm.callAfterTool(ctx, reg.Name, interceptor, current.Clone())
		},
		"after_tool",
		hm.logUnsupportedAction,
	)
}

func (hm *HookManager) ApproveTool(ctx context.Context, req *ToolApprovalRequest) ApprovalDecision {
	if hm == nil || req == nil {
		return ApprovalDecision{Approved: true}
	}

	hooks := hm.snapshotHooks()
	if len(hooks) == 0 {
		return ApprovalDecision{Approved: true}
	}

	for _, reg := range hooks {
		approver, ok := reg.Hook.(ToolApprover)
		if !ok {
			continue
		}

		decision, ok := hm.callApproveTool(ctx, reg.Name, approver, req.Clone())
		if !ok {
			return ApprovalDecision{
				Approved: false,
				Reason:   fmt.Sprintf("tool approval hook %q failed", reg.Name),
			}
		}
		if !decision.Approved {
			return decision
		}
	}

	return ApprovalDecision{Approved: true}
}

// SessionStart runs session lifecycle start hooks. Lifecycle hook failures are
// logged and fail open so a broken observer cannot prevent a session from
// starting; an explicit abort decision is returned to the caller.
func (hm *HookManager) SessionStart(
	ctx context.Context,
	req *SessionHookRequest,
) (*SessionHookRequest, HookDecision) {
	if hm == nil || req == nil {
		return req, HookDecision{Action: HookActionContinue}
	}
	return runLifecycleHooks(
		hm.snapshotHooks(),
		"session_start",
		req,
		(*SessionHookRequest).Clone,
		func(v *SessionHookRequest) bool { return v == nil },
		func(reg HookRegistration, current *SessionHookRequest) (*SessionHookRequest, HookDecision, error) {
			interceptor, ok := reg.Hook.(SessionInterceptor)
			if !ok {
				return nil, HookDecision{Action: HookActionContinue}, nil
			}
			return hm.callSessionHook(
				ctx,
				reg.Name,
				"session_start",
				func(hookCtx context.Context) (*SessionHookRequest, HookDecision, error) {
					return interceptor.SessionStart(hookCtx, current.Clone())
				},
			)
		},
		hm.logUnsupportedAction,
	)
}

// SessionEnd runs session lifecycle end hooks with fail-open error handling.
func (hm *HookManager) SessionEnd(
	ctx context.Context,
	req *SessionHookRequest,
) (*SessionHookRequest, HookDecision) {
	if hm == nil || req == nil {
		return req, HookDecision{Action: HookActionContinue}
	}
	return runLifecycleHooks(
		hm.snapshotHooks(),
		"session_end",
		req,
		(*SessionHookRequest).Clone,
		func(v *SessionHookRequest) bool { return v == nil },
		func(reg HookRegistration, current *SessionHookRequest) (*SessionHookRequest, HookDecision, error) {
			interceptor, ok := reg.Hook.(SessionInterceptor)
			if !ok {
				return nil, HookDecision{Action: HookActionContinue}, nil
			}
			return hm.callSessionHook(
				ctx,
				reg.Name,
				"session_end",
				func(hookCtx context.Context) (*SessionHookRequest, HookDecision, error) {
					return interceptor.SessionEnd(hookCtx, current.Clone())
				},
			)
		},
		hm.logUnsupportedAction,
	)
}

// BeforeCompact runs policy hooks before a compaction attempt. Failures follow
// the same fail-closed policy as before_llm/before_tool unless FailOpen is set;
// an abort decision tells the caller to skip this compaction.
func (hm *HookManager) BeforeCompact(
	ctx context.Context,
	req *CompactHookRequest,
) (*CompactHookRequest, HookDecision) {
	if hm == nil || req == nil {
		return req, HookDecision{Action: HookActionContinue}
	}

	hooks := hm.snapshotHooks()
	if len(hooks) == 0 {
		return req, HookDecision{Action: HookActionContinue}
	}

	var current *CompactHookRequest
	for _, reg := range hooks {
		interceptor, ok := reg.Hook.(CompactInterceptor)
		if !ok {
			continue
		}
		if current == nil {
			current = req.Clone()
		}
		next, decision, err := runInterceptorHook(
			ctx,
			hm.interceptorTimeout,
			reg.Name,
			"before_compact",
			func(hookCtx context.Context) (*CompactHookRequest, HookDecision, error) {
				return interceptor.BeforeCompact(hookCtx, current.Clone())
			},
		)
		if err != nil {
			failure, failClosed := policyHookFailure(reg, "before_compact", HookActionAbortTurn, err)
			if !failClosed {
				continue
			}
			return current, failure
		}
		switch decision.normalizedAction() {
		case HookActionContinue, HookActionModify:
			if next != nil {
				current = mergeCompactHookRequest(current, next)
			}
		case HookActionAbortTurn, HookActionHardAbort:
			if decision.Outcome == "" {
				decision.Outcome = HookOutcomeDenied
			}
			return current, decision
		default:
			hm.logUnsupportedAction(reg.Name, "before_compact", decision.Action)
		}
	}
	if current == nil {
		return req, HookDecision{Action: HookActionContinue}
	}
	return current, HookDecision{Action: HookActionContinue}
}

// AfterCompact runs post-compaction hooks. Like the other after-stage hooks it
// fails open and passes through modifications in registration order.
func (hm *HookManager) AfterCompact(
	ctx context.Context,
	resp *CompactHookResponse,
) (*CompactHookResponse, HookDecision) {
	if hm == nil || resp == nil {
		return resp, HookDecision{Action: HookActionContinue}
	}
	return runAfterHooks(
		hm.snapshotHooks(),
		resp,
		(*CompactHookResponse).Clone,
		func(v *CompactHookResponse) bool { return v == nil },
		func(reg HookRegistration, current *CompactHookResponse) (*CompactHookResponse, HookDecision, error) {
			interceptor, ok := reg.Hook.(CompactInterceptor)
			if !ok {
				return nil, HookDecision{Action: HookActionContinue}, nil
			}
			return runInterceptorHook(
				ctx,
				hm.interceptorTimeout,
				reg.Name,
				"after_compact",
				func(hookCtx context.Context) (*CompactHookResponse, HookDecision, error) {
					return interceptor.AfterCompact(hookCtx, current.Clone())
				},
			)
		},
		"after_compact",
		hm.logUnsupportedAction,
	)
}

func runLifecycleHooks[T any](
	hooks []HookRegistration,
	stage string,
	original T,
	clone func(T) T,
	isNil func(T) bool,
	run func(reg HookRegistration, current T) (T, HookDecision, error),
	logUnsupported func(name, stage string, action HookAction),
) (T, HookDecision) {
	if len(hooks) == 0 {
		return original, HookDecision{Action: HookActionContinue}
	}

	current := clone(original)
	for _, reg := range hooks {
		next, decision, err := run(reg, current)
		if err != nil {
			logger.WarnCF("hooks", "Lifecycle hook failed; continuing", map[string]any{
				"hook":  reg.Name,
				"stage": stage,
				"error": err.Error(),
			})
			continue
		}
		switch decision.normalizedAction() {
		case HookActionContinue, HookActionModify:
			if !isNil(next) {
				current = next
			}
		case HookActionAbortTurn, HookActionHardAbort:
			if decision.Outcome == "" {
				decision.Outcome = HookOutcomeDenied
			}
			return current, decision
		default:
			logUnsupported(reg.Name, stage, decision.Action)
		}
	}
	return current, HookDecision{Action: HookActionContinue}
}

// mergeCompactHookRequest applies the optional fields set on patch to base,
// preserving the original request metadata and every omitted field.
func mergeCompactHookRequest(base, patch *CompactHookRequest) *CompactHookRequest {
	if base == nil {
		return patch.Clone()
	}
	if patch == nil {
		return base
	}
	merged := base.Clone()
	if patch.Budget != nil {
		value := *patch.Budget
		merged.Budget = &value
	}
	if patch.ActiveTurnMessages != nil {
		value := *patch.ActiveTurnMessages
		merged.ActiveTurnMessages = &value
	}
	if patch.Protection != nil {
		protection := *patch.Protection
		merged.Protection = &protection
	}
	if patch.Instructions != nil {
		value := *patch.Instructions
		merged.Instructions = &value
	}
	if patch.Force != nil {
		value := *patch.Force
		merged.Force = &value
	}
	return merged
}

func (hm *HookManager) callSessionHook(
	parent context.Context,
	name, stage string,
	fn func(ctx context.Context) (*SessionHookRequest, HookDecision, error),
) (*SessionHookRequest, HookDecision, error) {
	return runInterceptorHook(
		parent,
		hm.interceptorTimeout,
		name,
		stage,
		fn,
	)
}

func (hm *HookManager) rebuildOrdered() {
	hm.ordered = hm.ordered[:0]
	for _, reg := range hm.hooks {
		hm.ordered = append(hm.ordered, reg)
	}
	sort.SliceStable(hm.ordered, func(i, j int) bool {
		if hm.ordered[i].Source != hm.ordered[j].Source {
			return hm.ordered[i].Source < hm.ordered[j].Source
		}
		if hm.ordered[i].Priority == hm.ordered[j].Priority {
			return hm.ordered[i].Name < hm.ordered[j].Name
		}
		return hm.ordered[i].Priority < hm.ordered[j].Priority
	})
}

func (hm *HookManager) snapshotHooks() []HookRegistration {
	hm.mu.RLock()
	defer hm.mu.RUnlock()

	if len(hm.ordered) == 0 {
		return nil
	}
	snapshot := make([]HookRegistration, len(hm.ordered))
	copy(snapshot, hm.ordered)
	return snapshot
}

func (hm *HookManager) closeAllHooks() {
	hm.mu.Lock()
	hooks := make([]any, 0, len(hm.hooks))
	for name, reg := range hm.hooks {
		hooks = append(hooks, reg.Hook)
		delete(hm.hooks, name)
	}
	hm.ordered = nil
	hm.mu.Unlock()

	for _, hook := range hooks {
		closeHookIfPossible(hook)
	}
}

func (hm *HookManager) runRuntimeObserver(
	name string,
	observer RuntimeEventObserver,
	evt runtimeevents.Event,
	timeout time.Duration,
) {
	if timeout <= 0 {
		timeout = hm.observerTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- observer.OnRuntimeEvent(ctx, evt)
	}()

	select {
	case err := <-done:
		if err != nil {
			logger.WarnCF("hooks", "Runtime event observer failed", map[string]any{
				"hook":  name,
				"event": evt.Kind.String(),
				"error": err.Error(),
			})
		}
	case <-ctx.Done():
		logger.WarnCF("hooks", "Runtime event observer timed out", map[string]any{
			"hook":       name,
			"event":      evt.Kind.String(),
			"timeout_ms": timeout.Milliseconds(),
		})
	}
}

func (hm *HookManager) callBeforeLLM(
	parent context.Context,
	name string,
	interceptor LLMInterceptor,
	req *LLMHookRequest,
) (*LLMHookRequest, HookDecision, error) {
	return runInterceptorHook(
		parent,
		hm.interceptorTimeout,
		name,
		"before_llm",
		func(ctx context.Context) (*LLMHookRequest, HookDecision, error) {
			return interceptor.BeforeLLM(ctx, req)
		},
	)
}

func (hm *HookManager) callAfterLLM(
	parent context.Context,
	name string,
	interceptor LLMInterceptor,
	resp *LLMHookResponse,
) (*LLMHookResponse, HookDecision, error) {
	return runInterceptorHook(
		parent,
		hm.interceptorTimeout,
		name,
		"after_llm",
		func(ctx context.Context) (*LLMHookResponse, HookDecision, error) {
			return interceptor.AfterLLM(ctx, resp)
		},
	)
}

func (hm *HookManager) callBeforeTool(
	parent context.Context,
	name string,
	interceptor ToolInterceptor,
	call *ToolCallHookRequest,
) (*ToolCallHookRequest, HookDecision, error) {
	return runInterceptorHook(
		parent,
		hm.interceptorTimeout,
		name,
		"before_tool",
		func(ctx context.Context) (*ToolCallHookRequest, HookDecision, error) {
			return interceptor.BeforeTool(ctx, call)
		},
	)
}

func (hm *HookManager) callAfterTool(
	parent context.Context,
	name string,
	interceptor ToolInterceptor,
	resultView *ToolResultHookResponse,
) (*ToolResultHookResponse, HookDecision, error) {
	return runInterceptorHook(
		parent,
		hm.interceptorTimeout,
		name,
		"after_tool",
		func(ctx context.Context) (*ToolResultHookResponse, HookDecision, error) {
			return interceptor.AfterTool(ctx, resultView)
		},
	)
}

// approvalTimeoutOverrider lets an approver that waits for a human choose its
// own deadline instead of hooks.defaults.approval_timeout_ms.
type approvalTimeoutOverrider interface {
	ApprovalTimeout() time.Duration
}

func (hm *HookManager) callApproveTool(
	parent context.Context,
	name string,
	approver ToolApprover,
	req *ToolApprovalRequest,
) (ApprovalDecision, bool) {
	timeout := hm.approvalTimeout
	if o, ok := approver.(approvalTimeoutOverrider); ok {
		if d := o.ApprovalTimeout(); d > 0 {
			timeout = d
		}
	}
	return runApprovalHook(
		parent,
		timeout,
		name,
		"approve_tool",
		func(ctx context.Context) (ApprovalDecision, error) {
			return approver.ApproveTool(ctx, req)
		},
	)
}

// hookFailureError carries the hook and stage that failed so callers can build
// a fail-closed decision with an actionable reason and outcome.
type hookFailureError struct {
	hook     string
	stage    string
	timedOut bool
	canceled bool
	timeout  time.Duration
	cause    error
}

func (e *hookFailureError) Error() string {
	if e.canceled {
		return fmt.Sprintf("%s hook %q canceled", e.stage, e.hook)
	}
	if e.timedOut {
		if e.timeout > 0 {
			return fmt.Sprintf("%s hook %q timed out after %s", e.stage, e.hook, e.timeout)
		}
		return fmt.Sprintf("%s hook %q timed out", e.stage, e.hook)
	}
	if e.cause == nil {
		return fmt.Sprintf("%s hook %q failed", e.stage, e.hook)
	}
	return fmt.Sprintf("%s hook %q failed: %v", e.stage, e.hook, e.cause)
}

func (e *hookFailureError) Unwrap() []error {
	sentinel := ErrHookFailed
	switch {
	case e.canceled:
		sentinel = ErrHookCanceled
	case e.timedOut:
		sentinel = ErrHookTimeout
	}
	if e.cause == nil || e.cause == sentinel {
		return []error{sentinel}
	}
	return []error{sentinel, e.cause}
}

// newHookFailureError classifies an interceptor failure from the parent and
// hook context states so a caller cancellation is not mislabeled as a hook
// timeout, and a hook that returns ctx.Err() at its own deadline is not
// mislabeled as a plain error.
func newHookFailureError(
	parent context.Context,
	ctx context.Context,
	name string,
	stage string,
	timeout time.Duration,
	cause error,
) *hookFailureError {
	failure := &hookFailureError{
		hook:  name,
		stage: stage,
		cause: cause,
	}
	if parent != nil && parent.Err() != nil {
		parentErr := parent.Err()
		failure.cause = parentErr
		failure.canceled = errors.Is(parentErr, context.Canceled)
		failure.timedOut = !failure.canceled
		return failure
	}
	if ctx != nil && ctx.Err() != nil {
		failure.timedOut = true
		failure.timeout = timeout
		if failure.cause == nil {
			failure.cause = ctx.Err()
		}
	}
	return failure
}

func hookFailureDecision(err error, action HookAction) HookDecision {
	outcome := HookOutcomeHookError
	switch {
	case errors.Is(err, ErrHookCanceled):
		outcome = HookOutcomeHookCanceled
	case errors.Is(err, ErrHookTimeout):
		outcome = HookOutcomeHookTimeout
	}
	return HookDecision{
		Action:  action,
		Reason:  err.Error(),
		Outcome: outcome,
	}
}

// policyHookFailure resolves a before-stage policy hook error. It returns the
// fail-closed decision and true, or false when the registration opted into
// fail_open and processing should continue.
func policyHookFailure(
	reg HookRegistration,
	stage string,
	failClosedAction HookAction,
	err error,
) (HookDecision, bool) {
	if reg.FailOpen {
		logger.WarnCF("hooks", "Policy hook failed; continuing because fail_open is set", map[string]any{
			"hook":  reg.Name,
			"stage": stage,
			"error": err.Error(),
		})
		return HookDecision{}, false
	}
	failure := hookFailureDecision(err, failClosedAction)
	logger.WarnCF("hooks", "Policy hook failed; enforcing fail-closed action", map[string]any{
		"hook":    reg.Name,
		"stage":   stage,
		"action":  string(failure.Action),
		"outcome": string(failure.Outcome),
		"reason":  failure.Reason,
	})
	return failure, true
}

func runInterceptorHook[T any](
	parent context.Context,
	timeout time.Duration,
	name string,
	stage string,
	fn func(ctx context.Context) (T, HookDecision, error),
) (T, HookDecision, error) {
	var zero T

	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	type result struct {
		value    T
		decision HookDecision
		err      error
	}
	done := make(chan result, 1)
	go func() {
		value, decision, err := fn(ctx)
		done <- result{value: value, decision: decision, err: err}
	}()

	select {
	case res := <-done:
		if res.err != nil {
			logger.WarnCF("hooks", "Interceptor hook failed", map[string]any{
				"hook":  name,
				"stage": stage,
				"error": res.err.Error(),
			})
			return zero, HookDecision{}, newHookFailureError(parent, ctx, name, stage, timeout, res.err)
		}
		return res.value, res.decision, nil
	case <-ctx.Done():
		failure := newHookFailureError(parent, ctx, name, stage, timeout, nil)
		if failure.canceled {
			logger.WarnCF("hooks", "Interceptor hook canceled", map[string]any{
				"hook":  name,
				"stage": stage,
			})
		} else {
			logger.WarnCF("hooks", "Interceptor hook timed out", map[string]any{
				"hook":       name,
				"stage":      stage,
				"timeout_ms": timeout.Milliseconds(),
			})
		}
		return zero, HookDecision{}, failure
	}
}

func runApprovalHook(
	parent context.Context,
	timeout time.Duration,
	name string,
	stage string,
	fn func(ctx context.Context) (ApprovalDecision, error),
) (ApprovalDecision, bool) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	type result struct {
		decision ApprovalDecision
		err      error
	}
	done := make(chan result, 1)
	go func() {
		decision, err := fn(ctx)
		done <- result{decision: decision, err: err}
	}()

	select {
	case res := <-done:
		if res.err != nil {
			logger.WarnCF("hooks", "Approval hook failed", map[string]any{
				"hook":  name,
				"stage": stage,
				"error": res.err.Error(),
			})
			return ApprovalDecision{}, false
		}
		return res.decision, true
	case <-ctx.Done():
		logger.WarnCF("hooks", "Approval hook timed out", map[string]any{
			"hook":       name,
			"stage":      stage,
			"timeout_ms": timeout.Milliseconds(),
		})
		return ApprovalDecision{
			Approved: false,
			Reason:   fmt.Sprintf("tool approval hook %q timed out", name),
		}, true
	}
}

func (hm *HookManager) logUnsupportedAction(name, stage string, action HookAction) {
	logger.WarnCF("hooks", "Hook returned unsupported action for stage", map[string]any{
		"hook":   name,
		"stage":  stage,
		"action": action,
	})
}

func cloneProviderMessages(messages []providers.Message) []providers.Message {
	if len(messages) == 0 {
		return nil
	}

	cloned := make([]providers.Message, len(messages))
	for i, msg := range messages {
		cloned[i] = msg
		if len(msg.Media) > 0 {
			cloned[i].Media = append([]string(nil), msg.Media...)
		}
		if len(msg.SystemParts) > 0 {
			cloned[i].SystemParts = append([]providers.ContentBlock(nil), msg.SystemParts...)
		}
		if len(msg.ToolCalls) > 0 {
			cloned[i].ToolCalls = cloneProviderToolCalls(msg.ToolCalls)
		}
	}
	return cloned
}

func cloneProviderToolCalls(calls []providers.ToolCall) []providers.ToolCall {
	if len(calls) == 0 {
		return nil
	}

	cloned := make([]providers.ToolCall, len(calls))
	for i, call := range calls {
		cloned[i] = call
		if call.Function != nil {
			fn := *call.Function
			cloned[i].Function = &fn
		}
		if call.Arguments != nil {
			cloned[i].Arguments = cloneStringAnyMap(call.Arguments)
		}
		if call.ExtraContent != nil {
			extra := *call.ExtraContent
			if call.ExtraContent.Google != nil {
				google := *call.ExtraContent.Google
				extra.Google = &google
			}
			cloned[i].ExtraContent = &extra
		}
	}
	return cloned
}

func cloneToolDefinitions(defs []providers.ToolDefinition) []providers.ToolDefinition {
	if len(defs) == 0 {
		return nil
	}

	cloned := make([]providers.ToolDefinition, len(defs))
	for i, def := range defs {
		cloned[i] = def
		cloned[i].Function.Parameters = cloneStringAnyMap(def.Function.Parameters)
	}
	return cloned
}

func cloneLLMResponse(resp *providers.LLMResponse) *providers.LLMResponse {
	if resp == nil {
		return nil
	}
	cloned := *resp
	cloned.ToolCalls = cloneProviderToolCalls(resp.ToolCalls)
	if len(resp.ReasoningDetails) > 0 {
		cloned.ReasoningDetails = append(cloned.ReasoningDetails[:0:0], resp.ReasoningDetails...)
	}
	if resp.Usage != nil {
		usage := *resp.Usage
		cloned.Usage = &usage
	}
	return &cloned
}

func cloneStringAnyMap(src map[string]any) map[string]any {
	if src == nil {
		return map[string]any{}
	}
	return maps.Clone(src)
}

func cloneToolResult(result *toolshared.ToolResult) *toolshared.ToolResult {
	if result == nil {
		return nil
	}

	cloned := *result
	if len(result.Media) > 0 {
		cloned.Media = append([]string(nil), result.Media...)
	}
	if len(result.ArtifactTags) > 0 {
		cloned.ArtifactTags = append([]string(nil), result.ArtifactTags...)
	}
	if len(result.Messages) > 0 {
		cloned.Messages = make([]providers.Message, len(result.Messages))
		copy(cloned.Messages, result.Messages)
	}
	return &cloned
}

func closeHookIfPossible(hook any) {
	closer, ok := hook.(io.Closer)
	if !ok {
		return
	}
	if err := closer.Close(); err != nil {
		logger.WarnCF("hooks", "Failed to close hook", map[string]any{
			"error": err.Error(),
		})
	}
}
