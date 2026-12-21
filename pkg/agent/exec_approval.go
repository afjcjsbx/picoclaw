package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/constants"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
)

const (
	// execApprovalTokenBytes is the entropy of an approval token. The hex form
	// is twice as long and is what the user replies with.
	execApprovalTokenBytes = 16
	// maxExecApprovalCommandRunes bounds the command shown in a prompt. A
	// longer unknown command cannot be reviewed safely in chat, so it is
	// denied instead of showing a truncated view the user might approve.
	maxExecApprovalCommandRunes = 12000
)

// execUnknownCommandApprovalHook asks the originating user to approve a
// command the AST risk classifier cannot resolve. It is mounted by every
// AgentLoop and reads the current config on each call, so a hot reload applies
// without remounting the hook.
type execUnknownCommandApprovalHook struct {
	agent *AgentLoop
}

type pendingExecApproval struct {
	origin   bus.InboundContext
	decision chan bool
	expires  time.Time
}

// ApprovalTimeout implements approvalTimeoutOverrider: a person needs longer
// than the generic hook deadline to read a prompt and reply. It follows the
// current config, so a hot reload applies to the next request.
func (h *execUnknownCommandApprovalHook) ApprovalTimeout() time.Duration {
	if h == nil || h.agent == nil {
		return 0
	}
	cfg := h.agent.GetConfig()
	if cfg == nil {
		return 0
	}
	return time.Duration(cfg.Tools.Exec.GetApprovalTimeoutSeconds()) * time.Second
}

// ApproveTool implements ToolApprover. Known commands and non-run actions pass
// through untouched; only an unknown exec run reaches the interactive gate.
func (h *execUnknownCommandApprovalHook) ApproveTool(
	ctx context.Context,
	req *ToolApprovalRequest,
) (ApprovalDecision, error) {
	if h == nil || h.agent == nil || req == nil {
		return ApprovalDecision{Approved: true}, nil
	}
	if req.Tool != "exec" {
		return ApprovalDecision{Approved: true}, nil
	}
	action, _ := req.Arguments["action"].(string)
	if action != "" && action != "run" {
		return ApprovalDecision{Approved: true}, nil
	}
	command, _ := req.Arguments["command"].(string)
	command = strings.TrimSpace(command)
	if command == "" {
		return ApprovalDecision{Approved: true}, nil
	}

	cfg := h.agent.GetConfig()
	if cfg == nil {
		return ApprovalDecision{Reason: "configuration is unavailable"}, nil
	}
	policy := cfg.Tools.Exec.GetUnknownCommandPolicy()
	if policy == config.ExecUnknownCommandAllow {
		return ApprovalDecision{Approved: true}, nil
	}

	assessment, active := tools.AssessExecCommand(command, cfg)
	if !active || !assessment.Unknown {
		return ApprovalDecision{Approved: true}, nil
	}
	// A rejected or pattern-denied command is blocked by the exec guard itself,
	// which returns the precise error. Asking here would prompt for a command
	// that cannot run.
	if assessment.Reject || assessment.Denied {
		return ApprovalDecision{Approved: true}, nil
	}
	if policy == config.ExecUnknownCommandBlock {
		return ApprovalDecision{
			Reason: "unknown commands are blocked by tools.exec.unknown_command_policy",
		}, nil
	}

	return h.ask(ctx, req, command, assessment.Reason)
}

// ask delivers an approval prompt to the originating user and waits for the
// matching reply. Every failure path denies the command: an unattended or
// unreachable user must not silently approve an unclassifiable command.
func (h *execUnknownCommandApprovalHook) ask(
	ctx context.Context,
	req *ToolApprovalRequest,
	command, reason string,
) (ApprovalDecision, error) {
	al := h.agent
	if !al.running.Load() {
		return ApprovalDecision{
			Reason: "unknown command requires approval, but no interactive user is available",
		}, nil
	}
	if al.channelManager == nil {
		return ApprovalDecision{
			Reason: "unknown command requires approval, but no channel is available",
		}, nil
	}
	if req.Context == nil || req.Context.Inbound == nil {
		return ApprovalDecision{
			Reason: "unknown command requires approval, but the request has no origin",
		}, nil
	}

	origin := *req.Context.Inbound
	if origin.Channel == "" || origin.ChatID == "" || origin.SenderID == "" ||
		origin.Channel == "system" || isAutomatedExecSender(origin.SenderID) {
		return ApprovalDecision{
			Reason: "unknown command requires approval, but no interactive user is available",
		}, nil
	}

	cfg := al.GetConfig()
	if cfg != nil && !cfg.Tools.Exec.AllowRemote && !constants.IsInternalChannel(origin.Channel) {
		// The exec tool rejects remote runs before executing them, so there is
		// nothing for the user to approve.
		return ApprovalDecision{Approved: true}, nil
	}

	channel, ok := al.channelManager.GetChannel(origin.Channel)
	if !ok || !channel.IsRunning() {
		return ApprovalDecision{
			Reason: "unknown command requires approval, but its channel is not running",
		}, nil
	}

	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(defaultHookApprovalTimeout)
	}

	display, ok := formatExecApprovalCommand(command)
	if !ok {
		return ApprovalDecision{
			Reason: "unknown command is too long to display for approval; shorten it or set unknown_command_policy to allow",
		}, nil
	}

	var nonce [execApprovalTokenBytes]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return ApprovalDecision{Reason: "could not create an approval token"}, err
	}
	token := hex.EncodeToString(nonce[:])

	pending := &pendingExecApproval{
		origin:   origin,
		decision: make(chan bool, 1),
		expires:  deadline,
	}
	al.pendingExecApprovals.Store(token, pending)
	defer al.pendingExecApprovals.Delete(token)

	remaining := time.Until(deadline)
	if remaining < 0 {
		remaining = 0
	}
	reasonLine := ""
	if reason != "" {
		reasonLine = fmt.Sprintf("Reason: %s\n", reason)
	}
	message := fmt.Sprintf(
		"Approval required for an unknown exec command.\n"+
			"Reply \"approve\" to run it or \"deny\" to cancel. "+
			"If more than one request is pending, reply \"approve %s\" or \"deny %s\" instead. "+
			"This request expires in %s.\n\n%sCommand: %s",
		token, token, remaining.Round(time.Second), reasonLine, display,
	)
	outboundCtx := outboundContextFromInbound(
		req.Context.Inbound,
		origin.Channel,
		origin.ChatID,
		origin.MessageID,
	)
	if outboundCtx.Raw == nil {
		outboundCtx.Raw = make(map[string]string, 5)
	}
	outboundCtx.Raw[metadataKeyMessageKind] = messageKindApproval
	outboundCtx.Raw[metadataKeyApprovalToken] = token
	outboundCtx.Raw[metadataKeyApprovalCommand] = display
	outboundCtx.Raw[metadataKeyApprovalExpires] = strconv.FormatInt(deadline.UnixMilli(), 10)
	if reason != "" {
		outboundCtx.Raw[metadataKeyApprovalReason] = reason
	}

	sendCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := al.channelManager.SendMessage(sendCtx, bus.OutboundMessage{
		Context:    outboundCtx,
		AgentID:    req.Meta.AgentID,
		SessionKey: req.Meta.SessionKey,
		Content:    message,
	})
	cancel()
	if err != nil {
		logger.WarnCF("agent", "Failed to deliver unknown-command approval prompt", map[string]any{
			"agent_id": req.Meta.AgentID,
			"channel":  origin.Channel,
			"error":    err.Error(),
		})
		return ApprovalDecision{Reason: "could not deliver the approval request"}, nil
	}

	logger.InfoCF("agent", "Unknown-command approval requested", map[string]any{
		"agent_id": req.Meta.AgentID,
		"channel":  origin.Channel,
		"chat_id":  origin.ChatID,
	})

	select {
	case approved := <-pending.decision:
		return execApprovalDecision(approved), nil
	case <-ctx.Done():
		// Prefer a decision that arrived at the deadline over the timeout.
		select {
		case approved := <-pending.decision:
			return execApprovalDecision(approved), nil
		default:
		}
		al.sendExecApprovalReply(
			ctx,
			origin,
			fmt.Sprintf("Approval request %s expired; the command was denied.", token),
		)
		return ApprovalDecision{Reason: "approval expired or was canceled"}, nil
	}
}

func execApprovalDecision(approved bool) ApprovalDecision {
	if approved {
		return ApprovalDecision{Approved: true}
	}
	return ApprovalDecision{Reason: "user denied the unknown command"}
}

func isAutomatedExecSender(senderID string) bool {
	switch strings.ToLower(strings.TrimSpace(senderID)) {
	case "cron", "heartbeat", "system":
		return true
	default:
		return false
	}
}

func formatExecApprovalCommand(command string) (string, bool) {
	if len([]rune(command)) > maxExecApprovalCommandRunes {
		return "", false
	}
	return fmt.Sprintf("%q", command), true
}

type parsedApprovalReply struct {
	action    string
	token     string
	payload   string
	shortForm bool
}

func normalizeApprovalAction(token string) string {
	action := strings.ToLower(strings.TrimSpace(token))
	action = strings.TrimPrefix(action, "/")
	if action == "approve" || action == "deny" {
		return action
	}
	return ""
}

func validApprovalToken(token string) bool {
	if len(token) != execApprovalTokenBytes*2 {
		return false
	}
	decoded, err := hex.DecodeString(token)
	return err == nil && len(decoded) == execApprovalTokenBytes
}

// parseApprovalReply recognizes both the classic exec approval formats
// ("approve <token>", a leading @mention, or the bare short form) and MCP
// elicitation answers, which may carry field=value lines or a JSON object
// alongside the approve/deny token line.
func parseApprovalReply(content string) (parsedApprovalReply, bool) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return parsedApprovalReply{}, false
	}
	lines := strings.Split(trimmed, "\n")
	foundLine := -1
	foundActionIdx := -1
	action, token := "", ""
	for i := len(lines) - 1; i >= 0; i-- {
		fields := strings.Fields(strings.TrimSpace(lines[i]))
		for j := 0; j+1 < len(fields); j++ {
			candidate := normalizeApprovalAction(fields[j])
			if candidate == "" {
				continue
			}
			candidateToken := strings.ToLower(strings.TrimSpace(fields[j+1]))
			if validApprovalToken(candidateToken) {
				action, token = candidate, candidateToken
				foundLine, foundActionIdx = i, j
				break
			}
		}
		if foundLine >= 0 {
			break
		}
	}
	if foundLine >= 0 {
		payloadLines := make([]string, 0, len(lines))
		for i, line := range lines {
			if i == foundLine {
				continue
			}
			if line = strings.TrimSpace(line); line != "" {
				payloadLines = append(payloadLines, line)
			}
		}
		fields := strings.Fields(strings.TrimSpace(lines[foundLine]))
		extras := make([]string, 0, len(fields))
		for j, field := range fields {
			if j == foundActionIdx || j == foundActionIdx+1 {
				continue
			}
			if j < foundActionIdx && strings.HasPrefix(field, "@") {
				continue
			}
			extras = append(extras, field)
		}
		if len(extras) > 0 {
			payloadLines = append(payloadLines, strings.Join(extras, " "))
		}
		return parsedApprovalReply{
			action:  action,
			token:   token,
			payload: strings.Join(payloadLines, "\n"),
		}, true
	}

	fields := strings.Fields(trimmed)
	if len(fields) == 1 {
		if short := normalizeApprovalAction(fields[0]); short != "" {
			return parsedApprovalReply{action: short, shortForm: true}, true
		}
	}
	return parsedApprovalReply{}, false
}

// tryHandleExecApproval consumes approval replies before they can enter
// steering or the LLM, including while the original turn is blocked in the
// approval hook. It reports whether the message was an approval reply.
func (al *AgentLoop) tryHandleExecApproval(ctx context.Context, msg bus.InboundMessage) bool {
	msg = bus.NormalizeInboundMessage(msg)
	reply, ok := parseApprovalReply(msg.Content)
	if !ok {
		return false
	}
	action, token := reply.action, reply.token
	if reply.shortForm {
		// The short form answers the only live request addressed to this user.
		// With none it is ordinary chat; with several the user must pick one.
		var kindIsElicitation bool
		var pending int
		token, kindIsElicitation, pending = al.solePendingApprovalToken(msg.Context)
		if pending == 0 {
			return false
		}
		if pending > 1 {
			al.sendExecApprovalReply(
				ctx,
				msg.Context,
				fmt.Sprintf(
					"%d approvals are pending; reply \"%s <token>\" with the token from the request.",
					pending, action,
				),
			)
			return true
		}
		if kindIsElicitation {
			handled, response := al.handleMCPElicitationReply(ctx, msg.Context, token, action, "")
			if handled {
				al.sendExecApprovalReply(ctx, msg.Context, response)
				return true
			}
		}
	}
	if len(token) != execApprovalTokenBytes*2 {
		return false
	}
	if decoded, err := hex.DecodeString(token); err != nil || len(decoded) != execApprovalTokenBytes {
		return false
	}

	if value, found := al.pendingMCPElicitations.Load(token); found {
		pending, _ := value.(*pendingMCPElicitation)
		if pending == nil {
			al.pendingMCPElicitations.Delete(token)
			al.sendExecApprovalReply(ctx, msg.Context, "No pending approval for that token.")
			return true
		}
		handled, response := al.handleMCPElicitationReply(ctx, msg.Context, token, action, reply.payload)
		if handled {
			al.sendExecApprovalReply(ctx, msg.Context, response)
			return true
		}
	}

	response := "No pending approval for that token."
	if value, ok := al.pendingExecApprovals.Load(token); ok {
		pending, _ := value.(*pendingExecApproval)
		if pending == nil {
			al.pendingExecApprovals.Delete(token)
			return true
		}
		incoming := msg.Context
		origin := pending.origin
		unexpired := time.Now().Before(pending.expires)
		switch {
		case !unexpired:
			response = "That approval request has expired."
		case !sameExecRequester(origin, incoming):
			response = "Only the requesting user can answer this approval."
		default:
			if _, loaded := al.pendingExecApprovals.LoadAndDelete(token); loaded {
				approved := action == "approve"
				pending.decision <- approved
				response = "Approval response received."
				logger.InfoCF("agent", "Unknown-command approval answered", map[string]any{
					"channel":  origin.Channel,
					"chat_id":  origin.ChatID,
					"approved": approved,
				})
			}
		}
	}

	al.sendExecApprovalReply(ctx, msg.Context, response)
	return true
}

// solePendingApprovalToken returns the token and kind of the only live request
// addressed to requester across exec and MCP elicitation requests.
func (al *AgentLoop) solePendingApprovalToken(requester bus.InboundContext) (string, bool, int) {
	var token string
	var elicitation bool
	var count int
	now := time.Now()
	al.pendingExecApprovals.Range(func(key, value any) bool {
		pending, _ := value.(*pendingExecApproval)
		if pending != nil && now.Before(pending.expires) && sameExecRequester(pending.origin, requester) {
			token, _ = key.(string)
			elicitation = false
			count++
		}
		return true
	})
	al.pendingMCPElicitations.Range(func(key, value any) bool {
		pending, _ := value.(*pendingMCPElicitation)
		if pending != nil && now.Before(pending.expires) && sameExecRequester(pending.origin, requester) {
			token, _ = key.(string)
			elicitation = true
			count++
		}
		return true
	})
	return token, elicitation, count
}

// sameExecRequester reports whether both contexts identify the same user in the
// same conversation.
func sameExecRequester(a, b bus.InboundContext) bool {
	return a.Channel == b.Channel &&
		a.Account == b.Account &&
		a.ChatID == b.ChatID &&
		a.TopicID == b.TopicID &&
		a.SpaceID == b.SpaceID &&
		a.SenderID == b.SenderID
}

// sendExecApprovalReply delivers a short operational reply to the requester
// without letting it enter the LLM conversation.
func (al *AgentLoop) sendExecApprovalReply(ctx context.Context, origin bus.InboundContext, content string) {
	if strings.TrimSpace(content) == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	outboundCtx := origin
	outboundCtx.Raw = maps.Clone(origin.Raw)
	if outboundCtx.Raw == nil {
		outboundCtx.Raw = make(map[string]string, 1)
	}
	outboundCtx.Raw[metadataKeyMessageKind] = messageKindApprovalNotice

	msg := bus.OutboundMessage{Context: outboundCtx, Content: content}
	if al.channelManager != nil {
		if err := al.channelManager.SendMessage(sendCtx, msg); err == nil {
			return
		}
	}
	if al.bus != nil {
		_ = al.bus.PublishOutbound(sendCtx, msg)
	}
}
