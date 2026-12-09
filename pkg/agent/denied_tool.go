package agent

import "strings"

// Denial hints name the change that would let the blocked action succeed, so
// the model reports a concrete unblock step instead of retrying the call or
// asking the user generically.
const (
	profileDeniedHint  = "ask the user to change the active turn profile so it allows this tool, or continue with a tool it allows"
	hookDeniedHint     = "ask the user to change the hook policy or the arguments it rejected"
	approvalDeniedHint = "ask the user to approve the request, or change the policy that denied it"
	loopCapDeniedHint  = "use the results already gathered or continue in a new turn"
)

// deniedToolNotice is appended to a denied tool result. A denial is a decision
// for the turn, not a transient failure: retrying the same action cannot
// succeed and a second approval attempt can re-prompt the user. The model
// should finish the work it is still allowed to do, then name the blocker.
func deniedToolNotice(toolName, hint string) string {
	var b strings.Builder
	b.WriteString("\n\n[Denied] This call was denied and will not succeed if retried in this turn. Do not call `")
	b.WriteString(toolName)
	b.WriteString("` again for this action. Finish the remaining authorized work, then tell the user what would unblock it")
	if hint != "" {
		b.WriteString(": ")
		b.WriteString(hint)
	}
	b.WriteString(".")
	return b.String()
}
