package agent

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/afjcjsbx/picoclaw/pkg/textutil"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// finalizeSubTurnOutcome is idempotent: the cleanup defer and the top-level
// defer both call it, so early returns and panics still produce a full outcome.
func finalizeSubTurnOutcome(
	outcome *tools.SubTurnOutcome,
	start time.Time,
	childID string,
	err error,
	finalStatus TurnEndStatus,
	childTS *turnState,
) {
	if outcome == nil {
		return
	}
	outcome.Duration = time.Since(start)
	if outcome.ChildID == "" {
		outcome.ChildID = childID
	}
	if outcome.Status == "" {
		outcome.Status, outcome.Reason = classifySubTurnOutcome(err, finalStatus, childTS)
	}
	if childTS != nil && errors.Is(err, context.DeadlineExceeded) {
		childTS.markTimedOut("deadline_exceeded")
	}
	if childTS != nil {
		if phase, age, reason, timedOut := childTS.timeoutDetails(); timedOut {
			outcome.Status = tools.SubTurnStatusTimeout
			outcome.TimeoutPhase = phase
			outcome.LastEventAge = age
			if reason != "" {
				outcome.Reason = reason
			}
		}
	}
}

func classifySubTurnOutcome(err error, finalStatus TurnEndStatus, childTS *turnState) (string, string) {
	if childTS != nil {
		if _, _, reason, timedOut := childTS.timeoutDetails(); timedOut {
			return tools.SubTurnStatusTimeout, reason
		}
	}
	if err != nil {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return tools.SubTurnStatusTimeout, "deadline_exceeded"
		case errors.Is(err, context.Canceled):
			return tools.SubTurnStatusCanceled, "canceled"
		case errors.Is(err, ErrDepthLimitExceeded):
			return tools.SubTurnStatusFailed, "depth_limit"
		case errors.Is(err, ErrConcurrencyTimeout):
			return tools.SubTurnStatusFailed, "concurrency_timeout"
		default:
			return tools.SubTurnStatusFailed, err.Error()
		}
	}
	switch finalStatus {
	case TurnEndStatusAborted:
		return tools.SubTurnStatusCanceled, "aborted"
	case TurnEndStatusError:
		return tools.SubTurnStatusFailed, "turn_error"
	default:
		return tools.SubTurnStatusCompleted, ""
	}
}

func startSubTurnInactivityWatchdog(
	ctx context.Context,
	ts *turnState,
	timeout time.Duration,
	cancel context.CancelFunc,
) {
	interval := timeout / 4
	if interval < 100*time.Millisecond {
		interval = 100 * time.Millisecond
	}
	if interval > 5*time.Second {
		interval = 5 * time.Second
	}

	ticker := time.NewTicker(interval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if ts.lastActivityAge() >= timeout {
					ts.markTimedOut("inactivity")
					cancel()
					return
				}
			}
		}
	}()
}

// spillSubTurnResult bounds one child result. Async results are injected as
// prompt messages, so the generic tool-result spill does not see them; this is
// the only place that keeps a subagent from flooding the parent context.
func spillSubTurnResult(
	workspace, childID string,
	result *toolshared.ToolResult,
	outcome *tools.SubTurnOutcome,
) {
	if result == nil || strings.TrimSpace(result.ForLLM) == "" {
		return
	}
	total := utf8.RuneCountInString(result.ForLLM)
	if outcome != nil {
		outcome.ResultLen = total
	}
	if total <= subTurnInlineResultRunes {
		return
	}

	if outcome != nil {
		outcome.Truncated = true
	}

	var (
		path              string
		artifactTruncated bool
		err               error
	)
	if strings.TrimSpace(workspace) != "" {
		path, artifactTruncated, err = toolshared.PersistTextArtifactWindow(
			filepath.Join(workspace, ".artifacts", "subagent"),
			toolshared.SanitizeIdentifierComponent(childID)+"_*.txt",
			result.ForLLM,
			subTurnArtifactMaxRunes,
			"SUBTURN",
		)
	}

	preview := boundSubTurnText(result.ForLLM, subTurnInlineResultRunes)
	if err != nil || path == "" {
		result.ForLLM = fmt.Sprintf(
			"WARNING: subagent output was truncated (%d chars) and the full output could not be saved.\n\n%s",
			total, preview,
		)
	} else {
		if outcome != nil {
			outcome.SpillPath = path
		}
		result.ArtifactTags = append(result.ArtifactTags, "[file:"+path+"]")
		note := fmt.Sprintf(
			"WARNING: subagent output is %d chars; showing a bounded preview. "+
				"Full output: %s (use read_file to page it).",
			total, path,
		)
		if artifactTruncated {
			note = fmt.Sprintf(
				"WARNING: subagent output is %d chars; the artifact itself is capped and was truncated. "+
					"Full output: %s (use read_file to page it).",
				total, path,
			)
		}
		result.ForLLM = note + "\n\n" + preview
	}
	if result.ForUser != "" {
		result.ForUser = boundSubTurnText(result.ForUser, 1000)
	}
}

func boundSubTurnText(text string, maxRunes int) string {
	total := utf8.RuneCountInString(text)
	if total <= maxRunes {
		return text
	}
	head, tail := textutil.HeadTailBudgets(maxRunes)
	headEnd, tailStart := textutil.HeadTailOffsets(text, head, tail)
	return text[:headEnd] +
		textutil.HeadTailNotice("SUBTURN OUTPUT", total-maxRunes, total) +
		text[tailStart:]
}

func previewSubTurnText(text string, maxRunes int) string {
	if utf8.RuneCountInString(text) <= maxRunes {
		return text
	}
	return textutil.RunePrefix(text, maxRunes-1) + "…"
}
