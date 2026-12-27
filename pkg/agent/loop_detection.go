package agent

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/maphash"
	"slices"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// resultSeed keys the cheap hash of tool results; the history never outlives the process.
var resultSeed = maphash.MakeSeed()

type loopStatus uint8

const (
	loopStatusNone loopStatus = iota
	loopStatusWarning
	loopStatusCritical
)

const (
	loopCycleMinPeriod = 2
	loopCycleMaxPeriod = 4
	// Two repetitions of the longest tracked period are enough to prove a cycle.
	loopCycleHistoryLength = 2 * loopCycleMaxPeriod
	// A repeated multi-call pattern is a loop after two full repetitions.
	loopCycleWarningRepetitions = 2
)

// hashToolCall hashes the exact semantic tool call. encoding/json emits map
// keys in a stable order, so equivalent argument maps hash identically without
// discarding meaningful values such as page numbers, paths, timestamps, or IDs.
func hashToolCall(toolName string, args map[string]any) uint64 {
	payload, err := json.Marshal(struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}{Name: toolName, Arguments: args})
	if err != nil {
		// Tool arguments originate from JSON. This fallback only protects custom
		// in-process tools that supply a value unsupported by encoding/json.
		payload = []byte(toolName)
	}
	sum := sha256.Sum256(payload)
	return binary.BigEndian.Uint64(sum[:8])
}

// loopCapRefusal counts a call that is about to run against its per-turn cap
// and returns the refusal to hand the model once the cap is reached, "" while
// the call may run. Refused calls do not count.
func (ts *turnState) loopCapRefusal(toolName string) string {
	if ts == nil || !ts.loopDetectionConfig.Enabled {
		return ""
	}
	cfg := ts.loopDetectionConfig
	var used *int
	var limit int
	var what string
	switch toolName {
	case "web_search":
		used, limit, what = &ts.loopWebSearches, cfg.MaxWebSearches, "web searches"
	case "spawn":
		used, limit, what = &ts.loopSubagents, cfg.MaxSubagents, "subagents"
	default:
		return ""
	}
	if limit <= 0 {
		return ""
	}
	if *used >= limit {
		return fmt.Sprintf(
			"Blocked %s: this turn already ran %d %s, the per-turn limit. "+
				"This looks like a runaway loop. Work with the results you already have and answer the user.",
			toolName, *used, what,
		)
	}
	*used++
	return ""
}

// recordToolFailure counts consecutive failed calls of one tool whatever their
// arguments: retrying with tweaked arguments never repeats a call exactly, so
// recordToolCall cannot see it. A success or a failure of another tool restarts
// the run. Warning is emitted once, when the repeat threshold is first reached.
// ponytail: only the latest run is tracked, so two tools failing in turn go
// unnoticed; keep a per-tool counter if that pattern shows up.
func (ts *turnState) recordToolFailure(toolName string, failed bool) (loopStatus, int) {
	if ts == nil || !ts.loopDetectionConfig.Enabled {
		return loopStatusNone, 0
	}
	if !failed {
		ts.loopFailureTool, ts.loopFailureCount = "", 0
		return loopStatusNone, 0
	}
	if toolName != ts.loopFailureTool {
		ts.loopFailureTool, ts.loopFailureCount = toolName, 0
	}
	ts.loopFailureCount++

	cfg := ts.loopDetectionConfig.Normalized()
	switch count := ts.loopFailureCount; {
	case count >= cfg.FailureCriticalThreshold:
		return loopStatusCritical, count
	case count == cfg.FailureRepeatThreshold:
		return loopStatusWarning, count
	default:
		return loopStatusNone, count
	}
}

// deniedToolCriticalThreshold is the number of denials of one tool in a single
// turn that stops the turn. A denial is a decision the model cannot overturn by
// retrying, so unlike a failing tool it gets one chance to adapt.
const deniedToolCriticalThreshold = 2

// recordToolDenial counts denied calls per tool for the turn. Counts survive
// other tools' successes: an approval or policy that rejected a tool once is
// unlikely to allow the same tool later in the same turn, and a retry can
// re-prompt the user. A successful call of the same tool clears its count.
func (ts *turnState) recordToolDenial(toolName string) (loopStatus, int) {
	if ts == nil || !ts.loopDetectionConfig.Enabled {
		return loopStatusNone, 0
	}
	if ts.deniedToolCounts == nil {
		ts.deniedToolCounts = make(map[string]int, 1)
	}
	count := ts.deniedToolCounts[toolName] + 1
	ts.deniedToolCounts[toolName] = count
	if count >= deniedToolCriticalThreshold {
		return loopStatusCritical, count
	}
	return loopStatusNone, count
}

// clearToolDenial forgets a tool's denial count after the same tool succeeds.
func (ts *turnState) clearToolDenial(toolName string) {
	if ts == nil || ts.deniedToolCounts == nil {
		return
	}
	delete(ts.deniedToolCounts, toolName)
}

// loopExempt reports whether a tool may repeat an identical call: pollers
// (spawn_status, anything ending in _poll, plus exempt_tools) wait on a state
// that has not changed yet, which is not a loop.
func loopExempt(cfg config.LoopDetectionConfig, toolName string) bool {
	return toolName == "spawn_status" || strings.HasSuffix(toolName, "_poll") ||
		slices.Contains(cfg.ExemptTools, toolName)
}

// recordToolCall adds a call to the bounded history and reports a transition.
// A call is the tool, its arguments and its result: repeating it for a new
// result (re-reading a file after an edit) is progress, not a loop. Every
// occurrence of the same call in the window counts, so interleaving other tools
// does not hide a loop.
// Warning is emitted once, when the repeat threshold is first reached.
// ponytail: output that embeds a timestamp or duration never repeats, so such a
// call is only caught by recordToolFailure; normalize the result if that bites.
func (ts *turnState) recordToolCall(toolName string, args map[string]any, result string) (loopStatus, int) {
	if ts == nil || !ts.loopDetectionConfig.Enabled {
		return loopStatusNone, 0
	}
	if loopExempt(ts.loopDetectionConfig, toolName) {
		// Polling the same task can return a new status without changing arguments.
		ts.loopDetectionHistory = ts.loopDetectionHistory[:0]
		ts.loopDetectionNext = 0
		ts.loopCycleHistory = ts.loopCycleHistory[:0]
		ts.loopCycleRuns = [loopCycleMaxPeriod + 1]int{}
		return loopStatusNone, 0
	}

	cfg := ts.loopDetectionConfig.Normalized()
	h := hashToolCall(toolName, args) ^ maphash.String(resultSeed, result)
	if len(ts.loopDetectionHistory) < cfg.WindowSize {
		ts.loopDetectionHistory = append(ts.loopDetectionHistory, h)
		if len(ts.loopDetectionHistory) == cfg.WindowSize {
			ts.loopDetectionNext = 0
		}
	} else {
		ts.loopDetectionHistory[ts.loopDetectionNext] = h
		ts.loopDetectionNext = (ts.loopDetectionNext + 1) % cfg.WindowSize
	}

	count := 0
	for _, entry := range ts.loopDetectionHistory {
		if entry == h {
			count++
		}
	}

	frequencyStatus := loopStatusNone
	switch {
	case count >= cfg.CriticalThreshold:
		frequencyStatus = loopStatusCritical
	case count == cfg.RepeatThreshold:
		frequencyStatus = loopStatusWarning
	}
	if cycleStatus, cycleCount := ts.recordLoopCycle(h, cfg); cycleStatus > frequencyStatus {
		return cycleStatus, cycleCount
	}
	return frequencyStatus, count
}

// recordLoopCycle detects repeating blocks of two to four calls (A-B-A-B,
// A-B-C-A-B-C, A-B-C-D-A-B-C-D). The cycle history is kept independently of
// the sliding window, so a period-4 pattern can still reach criticalThreshold
// repetitions even when a window of 20 calls cannot hold six copies of each
// call. The pattern is matched on the same call hash as repeated calls, so a
// cycle whose results keep changing remains progress.
func (ts *turnState) recordLoopCycle(h uint64, cfg config.LoopDetectionConfig) (loopStatus, int) {
	ts.loopCycleHistory = append(ts.loopCycleHistory, h)
	if len(ts.loopCycleHistory) > loopCycleHistoryLength {
		copy(ts.loopCycleHistory, ts.loopCycleHistory[len(ts.loopCycleHistory)-loopCycleHistoryLength:])
		ts.loopCycleHistory = ts.loopCycleHistory[:loopCycleHistoryLength]
	}

	matchedPeriod := 0
	history := ts.loopCycleHistory
	for period := loopCycleMinPeriod; period <= loopCycleMaxPeriod; period++ {
		if len(history) < 2*period {
			continue
		}
		tail := history[len(history)-2*period:]
		if loopAllEqual(tail) {
			// Period 1 is handled by the frequency counter.
			continue
		}
		if loopRepeatsWithPeriod(tail, period) {
			matchedPeriod = period
			break
		}
	}

	if matchedPeriod == 0 {
		ts.loopCycleRuns = [loopCycleMaxPeriod + 1]int{}
		return loopStatusNone, 0
	}
	for period := loopCycleMinPeriod; period <= loopCycleMaxPeriod; period++ {
		if period != matchedPeriod {
			ts.loopCycleRuns[period] = 0
		}
	}
	if ts.loopCycleRuns[matchedPeriod] == 0 {
		ts.loopCycleRuns[matchedPeriod] = 2 * matchedPeriod
	} else {
		ts.loopCycleRuns[matchedPeriod]++
	}

	run := ts.loopCycleRuns[matchedPeriod]
	repetitions := run / matchedPeriod
	switch {
	case repetitions >= cfg.CriticalThreshold:
		return loopStatusCritical, repetitions
	case repetitions == loopCycleWarningRepetitions && run%matchedPeriod == 0:
		return loopStatusWarning, repetitions
	default:
		return loopStatusNone, 0
	}
}

func loopRepeatsWithPeriod(tail []uint64, period int) bool {
	for i := 0; i < period; i++ {
		if tail[i] != tail[i+period] {
			return false
		}
	}
	return true
}

func loopAllEqual(hashes []uint64) bool {
	for i := 1; i < len(hashes); i++ {
		if hashes[i] != hashes[0] {
			return false
		}
	}
	return true
}
