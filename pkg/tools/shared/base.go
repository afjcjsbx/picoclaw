package toolshared

import (
	"context"
	"maps"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/session"
)

// Tool is the interface that all tools must implement.
type Tool interface {
	Name() string
	Description() string
	Parameters() map[string]any
	Execute(ctx context.Context, args map[string]any) *ToolResult
}

const (
	ToolPromptLayerCapability = "capability"
	ToolPromptSlotTooling     = "tooling"
	ToolPromptSlotMCP         = "mcp"
	ToolPromptSourceRegistry  = "tool_registry:native"
	ToolPromptSourceDiscovery = "tool_registry:discovery"
)

type PromptMetadata struct {
	Layer  string
	Slot   string
	Source string
}

type PromptMetadataProvider interface {
	PromptMetadata() PromptMetadata
}

// ExactNameExecutor is an optional interface for registered tools that may be
// executed by their exact name before discovery promotes them. It affects
// execution only: the tool's schema remains hidden while its TTL is zero.
type ExactNameExecutor interface {
	Tool
	AllowExactNameExecution() bool
}

// RootOnlyTool marks a tool that must never be exposed to or invoked from a
// subagent turn. Subturn tool registries drop these tools when cloned and the
// tools also reject execution when the turn context says it is a subagent.
type RootOnlyTool interface {
	RootOnly() bool
}

// ByteRangeReader is implemented by a read_file tool that can read a byte range
// with offset and length. The spill guidance tells the model exact byte ranges
// only when the registered read_file is one; the line-only mode reports false
// and rejects those arguments.
type ByteRangeReader interface {
	ReadsByteRange() bool
}

// --- Request-scoped tool context (channel / chatID) ---
//
// Carried via context.Value so that concurrent tool calls each receive
// their own immutable copy — no mutable state on singleton tool instances.
//
// Keys are unexported pointer-typed vars — guaranteed collision-free,
// and only accessible through the helper functions below.

type toolCtxKey struct{ name string }

var (
	ctxKeyChannel          = &toolCtxKey{"channel"}
	ctxKeyChatID           = &toolCtxKey{"chatID"}
	ctxKeyMessageID        = &toolCtxKey{"messageID"}
	ctxKeyReplyToMessageID = &toolCtxKey{"replyToMessageID"}
	ctxKeyAgentID          = &toolCtxKey{"agentID"}
	ctxKeySessionKey       = &toolCtxKey{"sessionKey"}
	ctxKeySessionScope     = &toolCtxKey{"sessionScope"}
	ctxKeySubTurn          = &toolCtxKey{"subTurn"}
	ctxKeyInboundOrigin    = &toolCtxKey{"inboundOrigin"}
)

// WithToolContext returns a child context carrying channel and chatID.
func WithToolContext(ctx context.Context, channel, chatID string) context.Context {
	ctx = context.WithValue(ctx, ctxKeyChannel, channel)
	ctx = context.WithValue(ctx, ctxKeyChatID, chatID)
	return ctx
}

// WithToolMessageContext returns a child context carrying inbound message IDs.
func WithToolMessageContext(ctx context.Context, messageID, replyToMessageID string) context.Context {
	ctx = context.WithValue(ctx, ctxKeyMessageID, messageID)
	ctx = context.WithValue(ctx, ctxKeyReplyToMessageID, replyToMessageID)
	return ctx
}

// WithToolInboundContext returns a child context carrying channel/chat and inbound IDs.
func WithToolInboundContext(
	ctx context.Context,
	channel, chatID, messageID, replyToMessageID string,
) context.Context {
	ctx = WithToolContext(ctx, channel, chatID)
	ctx = WithToolMessageContext(ctx, messageID, replyToMessageID)
	return ctx
}

// WithToolSessionContext returns a child context carrying turn-scoped session metadata.
func WithToolSessionContext(
	ctx context.Context,
	agentID, sessionKey string,
	scope *session.SessionScope,
) context.Context {
	ctx = context.WithValue(ctx, ctxKeyAgentID, agentID)
	ctx = context.WithValue(ctx, ctxKeySessionKey, sessionKey)
	ctx = context.WithValue(ctx, ctxKeySessionScope, session.CloneScope(scope))
	return ctx
}

// ToolChannel extracts the channel from ctx, or "" if unset.
func ToolChannel(ctx context.Context) string {
	v, ok := ctx.Value(ctxKeyChannel).(string)
	if !ok {
		return ""
	}
	return v
}

// ToolChatID extracts the chatID from ctx, or "" if unset.
func ToolChatID(ctx context.Context) string {
	v, ok := ctx.Value(ctxKeyChatID).(string)
	if !ok {
		return ""
	}
	return v
}

// ToolMessageID extracts the current inbound message ID from ctx, or "" if unset.
func ToolMessageID(ctx context.Context) string {
	v, ok := ctx.Value(ctxKeyMessageID).(string)
	if !ok {
		return ""
	}
	return v
}

// ToolAgentID extracts the active turn's agent ID from ctx, or "" if unset.
func ToolAgentID(ctx context.Context) string {
	v, ok := ctx.Value(ctxKeyAgentID).(string)
	if !ok {
		return ""
	}
	return v
}

// ToolSessionKey extracts the active turn's session key from ctx, or "" if unset.
func ToolSessionKey(ctx context.Context) string {
	v, ok := ctx.Value(ctxKeySessionKey).(string)
	if !ok {
		return ""
	}
	return v
}

// WithToolInboundOrigin carries the complete inbound routing context (channel,
// account, chat, topic, sender, message IDs) so tools that need to ask the
// originating user for input can reach the same conversation and verify the
// reply comes from the requester.
func WithToolInboundOrigin(ctx context.Context, origin *bus.InboundContext) context.Context {
	if origin == nil {
		return ctx
	}
	cloned := *origin
	cloned.Raw = maps.Clone(origin.Raw)
	cloned.ReplyHandles = maps.Clone(origin.ReplyHandles)
	return context.WithValue(ctx, ctxKeyInboundOrigin, &cloned)
}

// ToolInboundOrigin returns a defensive copy of the inbound context attached
// to a tool call, or nil when the call has no interactive origin.
func ToolInboundOrigin(ctx context.Context) *bus.InboundContext {
	origin, _ := ctx.Value(ctxKeyInboundOrigin).(*bus.InboundContext)
	if origin == nil {
		return nil
	}
	cloned := *origin
	cloned.Raw = maps.Clone(origin.Raw)
	cloned.ReplyHandles = maps.Clone(origin.ReplyHandles)
	return &cloned
}

// ToolSessionScope extracts the active turn's structured session scope from ctx.
func ToolSessionScope(ctx context.Context) *session.SessionScope {
	scope, ok := ctx.Value(ctxKeySessionScope).(*session.SessionScope)
	if !ok {
		return nil
	}
	return session.CloneScope(scope)
}

// WithToolSubTurn marks whether the active tool call runs inside a subagent.
func WithToolSubTurn(ctx context.Context, subTurn bool) context.Context {
	return context.WithValue(ctx, ctxKeySubTurn, subTurn)
}

// ToolIsSubTurn reports whether the active tool call runs inside a subagent.
func ToolIsSubTurn(ctx context.Context) bool {
	v, _ := ctx.Value(ctxKeySubTurn).(bool)
	return v
}

// AsyncCallback is a function type that async tools use to notify completion.
// When an async tool finishes its work, it calls this callback with the result.
//
// The ctx parameter allows the callback to be canceled if the agent is shutting down.
// The result parameter contains the tool's execution result.
type AsyncCallback func(ctx context.Context, result *ToolResult)

// AsyncExecutor is an optional interface that tools can implement to support
// asynchronous execution with completion callbacks.
//
// Unlike the old AsyncTool pattern (SetCallback + Execute), AsyncExecutor
// receives the callback as a parameter of ExecuteAsync. This eliminates the
// data race where concurrent calls could overwrite each other's callbacks
// on a shared tool instance.
//
// This is useful for:
//   - Long-running operations that shouldn't block the agent loop
//   - Subagent spawns that complete independently
//   - Background tasks that need to report results later
//
// Example:
//
//	func (t *SpawnTool) ExecuteAsync(ctx context.Context, args map[string]any, cb AsyncCallback) *ToolResult {
//	    go func() {
//	        result := t.runSubagent(ctx, args)
//	        if cb != nil { cb(ctx, result) }
//	    }()
//	    return AsyncResult("Subagent spawned, will report back")
//	}
type AsyncExecutor interface {
	Tool
	// ExecuteAsync runs the tool asynchronously. The callback cb will be
	// invoked (possibly from another goroutine) when the async operation
	// completes. The registry always calls ExecuteAsync with a non-nil cb,
	// substituting a no-op callback when the caller did not provide one.
	ExecuteAsync(ctx context.Context, args map[string]any, cb AsyncCallback) *ToolResult
}

func ToolToSchema(tool Tool) map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        tool.Name(),
			"description": tool.Description(),
			"parameters":  tool.Parameters(),
		},
	}
}
