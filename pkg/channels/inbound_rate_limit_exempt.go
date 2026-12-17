package channels

import (
	"encoding/hex"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/commands"
)

// execApprovalTokenHexLen is the hex length of an exec approval token
// (execApprovalTokenBytes * 2 in pkg/agent).
const execApprovalTokenHexLen = 32

// inboundRateLimitExempt reports whether content is a control-plane message
// that must reach the agent even when its sender is over the inbound limit.
//
// Only the token form of exec approval replies is exempt. The bare
// "approve"/"deny" short form is ordinary chat when no request is pending, so
// exempting it would let a sender bypass the limit by repeating it.
func inboundRateLimitExempt(content string) bool {
	return isStopCommand(content) || isTokenExecApprovalReply(content)
}

// isStopCommand matches /stop (and !stop, /stop@bot) using the same command
// parser as the agent.
func isStopCommand(content string) bool {
	name, ok := commands.CommandName(content)
	return ok && name == "stop"
}

// isTokenExecApprovalReply mirrors the token form accepted by
// AgentLoop.tryHandleExecApproval: approve/deny (with an optional slash and an
// optional leading @mention) followed by a 32-character hex token. MCP
// elicitation replies may carry field=value or JSON lines around that pair, so
// the pair can appear anywhere in the message.
func isTokenExecApprovalReply(content string) bool {
	parts := strings.Fields(strings.TrimSpace(content))
	if len(parts) < 2 {
		return false
	}
	for i := 0; i+1 < len(parts); i++ {
		action := strings.ToLower(parts[i])
		action = strings.TrimPrefix(action, "/")
		if action != "approve" && action != "deny" {
			continue
		}
		token := strings.ToLower(parts[i+1])
		if len(token) != execApprovalTokenHexLen {
			continue
		}
		if _, err := hex.DecodeString(token); err == nil {
			return true
		}
	}
	return false
}
