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
	"unicode"
	"unicode/utf8"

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
	if utf8.RuneCountInString(command) > maxExecApprovalCommandRunes {
		return "", false
	}
	return formatExecApprovalQuoted(command), true
}

const maxExecApprovalFindings = 16

// Marks for characters that must not be shown literally in a review prompt.
const (
	approvalMarkInvisible uint8 = iota + 1
	approvalMarkBidi
	approvalMarkControl
	approvalMarkHomoglyph
)

type execApprovalFinding struct {
	r         rune
	mark      uint8
	lookalike rune
}

// formatExecApprovalQuoted returns command double-quoted for review. Invisible,
// bidi, control and confusable characters are written as Unicode escapes and
// summarized after the command by code point. Literal backslashes are escaped
// first, so typed text such as `\u202e` is distinguishable from a hidden rune.
func formatExecApprovalQuoted(command string) string {
	var b strings.Builder
	b.Grow(len(command) + 2)
	b.WriteByte('"')

	var findings [maxExecApprovalFindings]execApprovalFinding
	count := 0
	full := false

	for i := 0; i < len(command); {
		r, size := utf8.DecodeRuneInString(command[i:])
		if isExecApprovalTokenBoundary(r) {
			writeExecApprovalQuotedRune(&b, r)
			i += size
			continue
		}

		// Find the end of the word first so a lookalike is caught even when
		// the ASCII characters that make it blend in come later.
		end, ascii, foreign := i, false, false
		for end < len(command) {
			tr, ts := utf8.DecodeRuneInString(command[end:])
			if isExecApprovalTokenBoundary(tr) {
				break
			}
			if tr < utf8.RuneSelf {
				ascii = ascii || (tr >= 'a' && tr <= 'z') || (tr >= 'A' && tr <= 'Z') || (tr >= '0' && tr <= '9')
			} else if isExecApprovalConfusableScript(tr) {
				foreign = true
			}
			end += ts
		}
		mixed := ascii && foreign

		for i < end {
			r, size = utf8.DecodeRuneInString(command[i:])
			mark, lookalike := classifyExecApprovalRune(r, mixed)
			if mark == 0 {
				writeExecApprovalQuotedRune(&b, r)
			} else {
				if !execApprovalFindingSeen(findings[:count], r) {
					if count < len(findings) {
						findings[count] = execApprovalFinding{r: r, mark: mark, lookalike: lookalike}
						count++
					} else {
						full = true
					}
				}
				writeExecApprovalUnicodeEscape(&b, r)
			}
			i += size
		}
	}

	b.WriteByte('"')
	if count > 0 {
		b.WriteString("\nWarning: highlighted invisible or confusable characters: ")
		for i := 0; i < count; i++ {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "U+%04X %s", findings[i].r, findings[i].description())
		}
		if full {
			b.WriteString(", ...")
		}
	}
	return b.String()
}

func execApprovalFindingSeen(findings []execApprovalFinding, r rune) bool {
	for i := range findings {
		if findings[i].r == r {
			return true
		}
	}
	return false
}

func classifyExecApprovalRune(r rune, mixedScript bool) (uint8, rune) {
	switch {
	case isExecApprovalBidiControl(r):
		return approvalMarkBidi, 0
	case isExecApprovalVariationSelector(r), r == 0x2028, r == 0x2029, isExecApprovalInvisibleRune(r):
		return approvalMarkInvisible, 0
	case unicode.Is(unicode.Cc, r) && r != '\n' && r != '\r' && r != '\t':
		return approvalMarkControl, 0
	}
	if lookalike, ok := execApprovalLookalike(r); ok {
		return approvalMarkHomoglyph, lookalike
	}
	if mixedScript && isExecApprovalConfusableScript(r) {
		return approvalMarkHomoglyph, 0
	}
	return 0, 0
}

func isExecApprovalBidiControl(r rune) bool {
	return r == 0x061C || r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069)
}

func isExecApprovalVariationSelector(r rune) bool {
	return (r >= 0xFE00 && r <= 0xFE0F) || (r >= 0xE0100 && r <= 0xE01EF) ||
		(r >= 0x180B && r <= 0x180D) || r == 0x180F
}

func isExecApprovalInvisibleRune(r rune) bool {
	if unicode.Is(unicode.Cf, r) || (r >= 0xE0000 && r <= 0xE007F) {
		return true
	}
	switch r {
	case 0x034F, 0x115F, 0x1160, 0x17B4, 0x17B5, 0x2800, 0x3164, 0xFFA0:
		return true
	}
	return false
}

// execApprovalConfusables maps non-ASCII letters that look like ASCII to the
// ASCII character they imitate, stored as adjacent rune pairs in a constant
// to avoid a map or heap allocation on memory-constrained devices.
const execApprovalConfusables = "\u0430a\u0410A\u0435e\u0415E\u043Eo\u041EO" +
	"\u0440p\u0420P\u0441c\u0421C\u0445x\u0425X\u0443y\u0423Y" +
	"\u043Ak\u041AK\u043Cm\u041CM\u0412B\u041DH\u0422T" +
	"\u0456i\u0406I\u0458j\u0408J\u0455s\u0405S" +
	"\u03BFo\u039FO\u03B1a\u0391A\u03BDv\u03C1p\u03A1P" +
	"\u03C4t\u03A4T\u03B9i\u0399I\u03BAk\u039AK\u03C7x\u03A7X" +
	"\u0392B\u0395E\u0396Z\u0397H\u039CM\u039DN\u03A5Y\u03F2c\u03F9C"

func execApprovalLookalike(r rune) (rune, bool) {
	switch {
	case r >= 0xFF01 && r <= 0xFF5E:
		return r - 0xFEE0, true
	case r >= 0x1D400 && r <= 0x1D7FF:
		return 0, true
	case r == 0x3000 || r == 0x00A0:
		return ' ', true
	}
	for i := 0; i < len(execApprovalConfusables); {
		from, fn := utf8.DecodeRuneInString(execApprovalConfusables[i:])
		to, tn := utf8.DecodeRuneInString(execApprovalConfusables[i+fn:])
		if from == r {
			return to, true
		}
		i += fn + tn
	}
	return 0, false
}

func isExecApprovalConfusableScript(r rune) bool {
	return unicode.In(r, unicode.Cyrillic, unicode.Greek, unicode.Armenian, unicode.Cherokee)
}

func isExecApprovalTokenBoundary(r rune) bool {
	if r >= utf8.RuneSelf {
		return false
	}
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f' ||
		r == ';' || r == '|' || r == '&' || r == '<' || r == '>' || r == '(' || r == ')'
}

func writeExecApprovalQuotedRune(b *strings.Builder, r rune) {
	switch r {
	case '"':
		b.WriteString(`\"`)
	case '\\':
		b.WriteString(`\\`)
	case '\n':
		b.WriteString(`\n`)
	case '\r':
		b.WriteString(`\r`)
	case '\t':
		b.WriteString(`\t`)
	default:
		if unicode.IsPrint(r) {
			b.WriteRune(r)
		} else {
			writeExecApprovalUnicodeEscape(b, r)
		}
	}
}

func writeExecApprovalUnicodeEscape(b *strings.Builder, r rune) {
	const hex = "0123456789abcdef"
	u := uint32(r)
	if u > 0xFFFF {
		b.WriteString(`\U`)
		for shift := 28; shift >= 0; shift -= 4 {
			b.WriteByte(hex[(u>>uint(shift))&0xF])
		}
		return
	}
	b.WriteString(`\u`)
	for shift := 12; shift >= 0; shift -= 4 {
		b.WriteByte(hex[(u>>uint(shift))&0xF])
	}
}

func (f execApprovalFinding) description() string {
	switch f.mark {
	case approvalMarkBidi:
		return "(invisible bidi control)"
	case approvalMarkInvisible:
		return "(invisible character)"
	case approvalMarkControl:
		return "(control character)"
	}
	script := execApprovalScriptName(f.r)
	if f.lookalike != 0 {
		if script != "" {
			return fmt.Sprintf("(homoglyph of '%c', %s)", f.lookalike, script)
		}
		return fmt.Sprintf("(homoglyph of '%c')", f.lookalike)
	}
	if script != "" {
		return fmt.Sprintf("(homoglyph, %s)", script)
	}
	return "(homoglyph)"
}

func execApprovalScriptName(r rune) string {
	switch {
	case (r >= 0xFF01 && r <= 0xFF5E) || r == 0x3000:
		return "fullwidth"
	case r >= 0x1D400 && r <= 0x1D7FF:
		return "mathematical alphanumeric"
	case unicode.In(r, unicode.Cyrillic):
		return "Cyrillic"
	case unicode.In(r, unicode.Greek):
		return "Greek"
	case unicode.In(r, unicode.Armenian):
		return "Armenian"
	case unicode.In(r, unicode.Cherokee):
		return "Cherokee"
	}
	return ""
}

// tryHandleExecApproval consumes approval replies before they can enter
// steering or the LLM, including while the original turn is blocked in the
// approval hook. It reports whether the message was an approval reply.
func (al *AgentLoop) tryHandleExecApproval(ctx context.Context, msg bus.InboundMessage) bool {
	msg = bus.NormalizeInboundMessage(msg)
	parts := strings.Fields(strings.TrimSpace(msg.Content))
	if len(parts) == 0 {
		return false
	}
	// Channel group triggers may leave a leading @mention in the text, so match
	// the trailing pair instead of requiring exactly two words. A lone word is
	// the short form, which avoids retyping the token on a phone.
	action, token := strings.ToLower(parts[0]), ""
	if len(parts) > 1 {
		action, token = strings.ToLower(parts[len(parts)-2]), strings.ToLower(parts[len(parts)-1])
	}
	if action != "approve" && action != "deny" && action != "/approve" && action != "/deny" {
		return false
	}
	if token == "" {
		// The short form answers the only live request addressed to this user.
		// With none it is ordinary chat; with several the user must pick one.
		var pending int
		token, pending = al.soleExecApprovalToken(msg.Context)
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
	}
	if len(token) != execApprovalTokenBytes*2 {
		return false
	}
	if decoded, err := hex.DecodeString(token); err != nil || len(decoded) != execApprovalTokenBytes {
		return false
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
				approved := action == "approve" || action == "/approve"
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

// soleExecApprovalToken returns the token of a live request addressed to
// requester and how many such requests exist. The token is only meaningful when
// the count is exactly one.
func (al *AgentLoop) soleExecApprovalToken(requester bus.InboundContext) (string, int) {
	var token string
	var count int
	now := time.Now()
	al.pendingExecApprovals.Range(func(key, value any) bool {
		pending, _ := value.(*pendingExecApproval)
		if pending != nil && now.Before(pending.expires) && sameExecRequester(pending.origin, requester) {
			token, _ = key.(string)
			count++
		}
		return true
	})
	return token, count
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
