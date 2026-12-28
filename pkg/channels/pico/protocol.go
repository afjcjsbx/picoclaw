package pico

import (
	"strings"
	"time"
)

// Protocol message types.
const (
	// TypeMessageSend is sent from client to server.
	TypeMessageSend = "message.send"
	TypeMediaSend   = "media.send"
	TypePing        = "ping"

	// TypeMessageCreate is sent from server to client.
	TypeMessageCreate   = "message.create"
	TypeMessageUpdate   = "message.update"
	TypeMessageDelete   = "message.delete"
	TypeMediaCreate     = "media.create"
	TypeTypingStart     = "typing.start"
	TypeTypingStop      = "typing.stop"
	TypeSessionActivity = "session.activity"
	// TypeSessionCompaction is an ephemeral per-session UI state update. The
	// payload carries PayloadKeyCompactionPhase as a channels.CompactionState
	// value ("running", "completed", or "idle").
	TypeSessionCompaction = "session.compaction"
	// TypeContextUsage is an ephemeral per-session UI state update carrying a
	// "context_usage" snapshot so clients can refresh the context ring while a
	// turn is still running.
	TypeContextUsage = "context.usage"
	TypeError        = "error"
	TypePong         = "pong"

	PayloadKeyContent     = "content"
	PayloadKeyThought     = "thought"
	PayloadKeyKind        = "kind"
	PayloadKeyPlaceholder = "placeholder"
	PayloadKeyToolCalls   = "tool_calls"
	PayloadKeyToolCallID  = "tool_call_id"
	PayloadKeyModelName   = "model_name"
	PayloadKeyUsage       = "usage"
	PayloadKeyEvent       = "event"
	PayloadKeyFinal       = "final"
	PayloadKeyApproval    = "approval"
	// PayloadKeyModelFailover carries the structured model failover details
	// (failed candidates, reasons, and the fallback that answered).
	PayloadKeyModelFailover = "model_failover"
	// PayloadKeyError carries the structured turn failure classification
	// (code, request_id, retryable) on a MessageKindError message.create frame.
	PayloadKeyError = "error"
	// PayloadKeyStartedAt is the epoch-millisecond start time of an active
	// typing/turn, replayed to clients that connect mid-turn.
	PayloadKeyStartedAt = "started_at"
	// PayloadKeyCompactionPhase is the channels.CompactionState value on
	// TypeSessionCompaction.
	PayloadKeyCompactionPhase = "phase"

	MessageKindThought   = "thought"
	MessageKindToolCalls = "tool_calls"
	// MessageKindToolResult is the final result of a tool call. A running
	// foreground exec may also send throttled snapshots with the same
	// tool_call_id; clients replace the call output in place.
	MessageKindToolResult   = "tool_result"
	MessageKindToolFeedback = "tool_feedback"
	MessageKindApproval     = "approval"
	// MessageKindApprovalNotice reports the outcome of an approval reply. It is
	// UI-only: the notice belongs to the interrupted turn's activity and must
	// not be treated as a final assistant reply.
	MessageKindApprovalNotice = "approval_notice"
	// MessageKindModelFailover reports a model candidate that failed and the
	// fallback that answered instead. It is a UI-only activity card.
	MessageKindModelFailover = "model_failover"
	// MessageKindError marks a failed turn as a final assistant message. The
	// content is a safe user-facing notice and the payload error carries the
	// structured classification and request correlation.
	MessageKindError = "error"

	ApprovalKeyToken     = "token"
	ApprovalKeyCommand   = "command"
	ApprovalKeyReason    = "reason"
	ApprovalKeyExpiresAt = "expires_at"
)

// PicoMessage is the wire format for all Pico Protocol messages.
type PicoMessage struct {
	Type      string         `json:"type"`
	ID        string         `json:"id,omitempty"`
	SessionID string         `json:"session_id,omitempty"`
	Timestamp int64          `json:"timestamp,omitempty"`
	Payload   map[string]any `json:"payload,omitempty"`
}

// newMessage creates a PicoMessage with the given type and payload.
func newMessage(msgType string, payload map[string]any) PicoMessage {
	return PicoMessage{
		Type:      msgType,
		Timestamp: time.Now().UnixMilli(),
		Payload:   payload,
	}
}

func isThoughtPayload(payload map[string]any) bool {
	kind, _ := payload[PayloadKeyKind].(string)
	if strings.EqualFold(strings.TrimSpace(kind), MessageKindThought) {
		return true
	}

	// Keep pico_client inbound-compatible with legacy servers that still send
	// the pre-kind boolean thought marker.
	thought, _ := payload[PayloadKeyThought].(bool)
	return thought
}

// isToolCardPayload reports whether payload is a UI-only tool activity card
// rather than a message from the remote user.
func isToolCardPayload(payload map[string]any) bool {
	kind, _ := payload[PayloadKeyKind].(string)
	switch {
	case strings.EqualFold(strings.TrimSpace(kind), MessageKindToolCalls),
		strings.EqualFold(strings.TrimSpace(kind), MessageKindToolResult),
		strings.EqualFold(strings.TrimSpace(kind), MessageKindToolFeedback):
		return true
	default:
		return false
	}
}

// isErrorMessagePayload reports whether payload is a failed-turn notice rather
// than a message from the remote user.
func isErrorMessagePayload(payload map[string]any) bool {
	kind, _ := payload[PayloadKeyKind].(string)
	return strings.EqualFold(strings.TrimSpace(kind), MessageKindError)
}

func newErrorWithPayload(code, message string, extra map[string]any) PicoMessage {
	payload := map[string]any{
		"code":    code,
		"message": message,
	}
	for key, value := range extra {
		payload[key] = value
	}
	return newMessage(TypeError, payload)
}

// newError creates an error PicoMessage.
func newError(code, message string) PicoMessage {
	return newErrorWithPayload(code, message, nil)
}
