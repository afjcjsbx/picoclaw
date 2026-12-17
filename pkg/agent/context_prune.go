// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT

package agent

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

const (
	// prunedToolResult replaces bulky tool outputs outside the protected tail
	// when they could not be archived.
	prunedToolResult = "[Old tool output cleared to save context space]"
	// archivedToolResultPrefix starts the stub that replaces an archived tool
	// output; it also marks a result as already evicted.
	archivedToolResultPrefix = "[Old tool output archived at "
	// duplicateToolResultPrefix starts the stub that replaces an older copy of
	// an identical tool result; it also marks the row as already pruned.
	duplicateToolResultPrefix = "[Duplicate tool output - "
	// duplicateToolResultShort is the fallback when the path-bearing duplicate
	// stub would not be shorter than the output it replaces.
	duplicateToolResultShort = "[Duplicate tool output - same content as a newer result]"
	minToolResultChars       = 200
)

// isEvictedToolResult reports whether content is a stub left by pruning.
func isEvictedToolResult(content string) bool {
	return content == prunedToolResult ||
		strings.HasPrefix(content, archivedToolResultPrefix) ||
		strings.HasPrefix(content, duplicateToolResultPrefix)
}

// resultLen is len(content) without trailing budget notices, so a notice alone
// never makes a short result bulky enough to be pruned.
func resultLen(content string) int {
	n := len(content)
	for _, notice := range [...]string{budgetNoticePrefix, runBudgetNotice} {
		if i := strings.LastIndex(content, "\n\n"+notice); i >= 0 {
			n = min(n, i)
		}
	}
	return n
}

// pruneToolResultsInRange evicts tool outputs longer than minToolResultChars
// that sit in history[start:end], in place: each is archived under workspace and
// replaced by a per-tool stub pointing at the file. Media-carrying results are
// kept. It also collapses older identical outputs into a back-reference stub and
// compacts oversized tool-call arguments, so pruning is lossless: the model can
// still recover the original text from the archive. It reports whether anything
// changed.
// pruneToolResultsInRange is the range variant (formerly pruneToolResultsBefore was the
// whole-range alias for history[0:end]).
// Dedupe targets are limited to the range being archived, so a copy still in
// the protected tail is never used as a recovery target.
func pruneToolResultsInRange(
	history []providers.Message,
	start, end int,
	workspace string,
) bool {
	start, end = clampHistoryRange(history, start, end)
	if start >= end {
		return false
	}

	// Only an archived copy is a durable dedupe target. A copy still in the
	// protected tail has no archive of its own and may be summarized away later,
	// leaving an older back-reference with nothing to point at.
	dedupeTargets := make(map[[sha256.Size]byte]dedupeTarget)

	pruned := false
	for i := end - 1; i >= start; i-- {
		msg := &history[i]
		if !isPruneCandidate(*msg) {
			continue
		}
		call := toolCallInfoForResult(history, i)
		if sourceBackedTool(call.name) {
			msg.Content = sourceToolStub(call, msg.Content)
			pruned = true
			continue
		}
		sum := sha256.Sum256([]byte(msg.Content))
		if target, ok := dedupeTargets[sum]; ok {
			stub := duplicateToolResultStub(target, call.name)
			if len(stub) >= resultLen(msg.Content) {
				stub = duplicateToolResultShort
			}
			msg.Content = stub
			pruned = true
			continue
		}

		stub, archivePath := archiveToolResult(workspace, call.name, call.args, msg.Content)
		msg.Content = stub
		dedupeTargets[sum] = dedupeTarget{
			callID:      msg.ToolCallID,
			toolName:    call.name,
			archivePath: archivePath,
		}
		pruned = true
	}

	if truncateToolCallArgumentsInRange(history, start, end, workspace) {
		pruned = true
	}
	return pruned
}

// pruneToolResultsToBudget evicts the oldest bulky tool outputs in
// history[start:end] until history[start:measureEnd] fits budget. measureEnd can
// extend past end so the unprunable active-turn messages counted in the tail
// are still accounted for. It stops as soon as the measured range fits, so
// newer tail results survive when an older one is enough.
func pruneToolResultsToBudget(
	history []providers.Message,
	start, end, measureEnd int,
	workspace string,
	provider providers.LLMProvider,
	budget int,
) bool {
	if budget <= 0 {
		return false
	}
	start, end = clampHistoryRange(history, start, end)
	start, measureEnd = clampHistoryRange(history, start, measureEnd)
	if start >= end {
		return false
	}

	tokens := estimateRangeTokens(history, start, measureEnd, provider)
	if tokens <= budget {
		return false
	}

	pruned := false
	for i := start; i < end && tokens > budget; i++ {
		if !isPruneCandidate(history[i]) {
			continue
		}
		call := toolCallInfoForResult(history, i)
		before := estimateMessageTokensForProvider(provider, history[i])
		if sourceBackedTool(call.name) {
			history[i].Content = sourceToolStub(call, history[i].Content)
		} else {
			history[i].Content, _ = archiveToolResult(workspace, call.name, call.args, history[i].Content)
		}
		after := estimateMessageTokensForProvider(provider, history[i])
		tokens -= before - after
		pruned = true
	}
	return pruned
}

func isPruneCandidate(msg providers.Message) bool {
	return msg.Role == "tool" &&
		resultLen(msg.Content) > minToolResultChars &&
		len(msg.Media) == 0 &&
		len(msg.Attachments) == 0 &&
		!isEvictedToolResult(msg.Content)
}

// sourceBackedTool reports whether a tool result can be recovered from its
// source instead of an eviction archive. read_file and search_files format
// their output with line numbers, so archiving it would persist a numbered copy;
// a stub that names the file or search is smaller and keeps the artifact
// directory free of presentation text. session_search and session_history are
// source-backed too: their output is a copy of private transcripts that the
// session files already hold, so it is not archived to disk a second time.
func sourceBackedTool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "read_file", "search_files", "session_search", "session_history":
		return true
	default:
		return false
	}
}

// sourceToolStub replaces an evicted source-backed result with a pointer to the
// call that produced it. It falls back to prunedToolResult when the path-bearing
// stub would not be shorter than the output it replaces.
func sourceToolStub(call toolCallInfo, content string) string {
	details := toolResultDetails(call.name, call.args, content)
	hint := "re-run the tool if needed"
	switch strings.ToLower(strings.TrimSpace(call.name)) {
	case "read_file":
		hint = "re-read the file if needed"
	case "search_files":
		hint = "re-run the search if needed"
	}
	stub := "[Old tool output cleared; " + hint + "]"
	if details != "" {
		stub = "[Old " + details + "; " + hint + "]"
	}
	if len(stub) >= resultLen(content) {
		return prunedToolResult
	}
	return stub
}

type toolCallInfo struct {
	name string
	args string
}

// toolCallInfoForResult finds the assistant call that owns the tool result at
// index. The search is positional, not a global call-id map: some providers
// reuse ids such as "call_0" across turns, and a map would attribute an old
// result to the newest call with the same id.
func toolCallInfoForResult(history []providers.Message, index int) toolCallInfo {
	if index <= 0 || index >= len(history) {
		return toolCallInfo{}
	}
	callID := history[index].ToolCallID
	if callID == "" {
		return toolCallInfo{}
	}
	for i := index - 1; i >= 0; i-- {
		msg := history[i]
		if msg.Role == "user" {
			break
		}
		if msg.Role != "assistant" {
			continue
		}
		for _, tc := range msg.ToolCalls {
			if tc.ID == callID {
				return toolCallInfoFromCall(tc)
			}
		}
	}
	return toolCallInfo{}
}

func toolCallInfoFromCall(tc providers.ToolCall) toolCallInfo {
	info := toolCallInfo{}
	if tc.Function != nil {
		info.name = tc.Function.Name
		info.args = tc.Function.Arguments
	}
	if info.name == "" {
		info.name = tc.Name
	}
	if info.args == "" && len(tc.Arguments) > 0 {
		if encoded, err := json.Marshal(tc.Arguments); err == nil {
			info.args = string(encoded)
		}
	}
	return info
}

type dedupeTarget struct {
	callID      string
	toolName    string
	archivePath string
}

func duplicateToolResultStub(target dedupeTarget, fallbackName string) string {
	if target.archivePath == "" {
		return prunedToolResult
	}
	name := target.toolName
	if name == "" {
		name = fallbackName
	}
	label := "tool"
	if name != "" {
		label = name
	}
	call := ""
	if target.callID != "" {
		call = " (call " + target.callID + ")"
	}
	return fmt.Sprintf(
		"%ssame content as the archived %s result%s at %s; read_file it, or re-run the tool]",
		duplicateToolResultPrefix,
		label,
		call,
		target.archivePath,
	)
}
