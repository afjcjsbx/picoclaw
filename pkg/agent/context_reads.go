// PicoClaw - Ultra-lightweight personal AI agent

package agent

// readHistoryForgetter is implemented by the read_file tools, which remember
// recent reads to stop a model from repeating one.
type readHistoryForgetter interface {
	ForgetReads(sessionKey string)
}

// forgetSeenReads drops the read_file repeat state of a session. Call it
// wherever the session's earlier tool results may have left the model's
// context (compaction, eviction, trimming, /clear): the "unchanged, use the
// earlier result" answer is only true while that result is still visible, and
// forgetting too much only allows one more read.
func forgetSeenReads(agent *AgentInstance, sessionKey string) {
	if agent == nil || agent.Tools == nil {
		return
	}
	if tool, ok := agent.Tools.Get("read_file"); ok {
		if forgetter, ok := tool.(readHistoryForgetter); ok {
			forgetter.ForgetReads(sessionKey)
		}
	}
}
