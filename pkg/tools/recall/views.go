package recalltools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/sipeed/picoclaw/pkg/memory"
	"github.com/sipeed/picoclaw/pkg/textutil"
)

// rowTextRunes bounds the command or path shown for one activity row.
const rowTextRunes = 300

// fileOps maps the file tools to the operation shown in view=files.
var fileOps = map[string]string{
	"read_file":   "read",
	"write_file":  "write",
	"edit_file":   "edit",
	"append_file": "append",
}

// row is one tool call of an activity view.
type row struct {
	ord       int
	row       int        // 0-based position among the kept rows of this message
	at        *time.Time // when the assistant issued the call
	label     string     // exec: status; files: operation
	text      string     // exec: command; files: path (clipped for display)
	matchText string     // full command or path for match filtering
	out       string     // exec output, only with include_tools
}

type callArgs struct {
	Command string `json:"command"`
	Action  string `json:"action"`
	Path    string `json:"path"`
}

// readActivity streams a session and collects the exec or file calls of the
// view. A call is held until the next user or assistant message, so the
// results that follow it can set its status before it is filtered and paged:
// failures_only needs the status of a row before the row is kept.
func (s *store) readActivity(ctx context.Context, se session, a histArgs) readResult {
	r := readResult{p: newPager(a.limit, a.from, a.row, a.before, a.beforeRow, a.beforeSet)}
	if a.from < 0 && !a.beforeSet {
		if info, err := os.Stat(s.path(se)); err == nil && info.Size() > maxScanBytes {
			r.stop = errSessionTooLarge
			return r
		}
	}
	exec := a.view == "exec"
	budget := int64(maxScanBytes)
	var group []*row
	byID := map[string]*row{}
	finished := false

	flush := func() bool {
		rowIdx := 0
		for _, w := range group {
			if !a.keep(w) {
				continue
			}
			w.row = rowIdx
			if r.p.add(entry{ord: w.ord, row: w.row, text: w.format(exec)}) {
				finished = true
				break
			}
			rowIdx++
		}
		group = group[:0]
		clear(byID)
		return finished
	}

	_, err := memory.EachSessionLine(s.path(se), se.skip, func(i int, line []byte) bool {
		r.lines = i + 1
		if r.stop = scanGuard(ctx, i, len(line), &budget); r.stop != nil {
			return false
		}
		// Only exec results are read, and only while a call waits for one.
		isTool := bytes.HasPrefix(line, toolLinePrefix)
		if a.beforeSet && i > a.before {
			return false
		}
		if (a.from >= 0 && i < a.from) || len(line) > maxDecodeBytes || (isTool && (!exec || len(byID) == 0)) {
			return true
		}
		var m message
		if json.Unmarshal(line, &m) != nil {
			return true
		}
		if m.Role == "tool" {
			if w := byID[m.ToolCallID]; w != nil {
				w.setResult(m.Content, a)
			}
			return true
		}
		if flush() {
			return false
		}
		if m.Role == "assistant" {
			group = appendRows(group, byID, i, m, exec)
		}
		return true
	})
	if err != nil {
		r.stop = err
	}
	if !finished {
		flush()
	}
	return r
}

// appendRows adds a row for each exec command (or file call) of m.
func appendRows(group []*row, byID map[string]*row, ord int, m message, exec bool) []*row {
	for _, c := range m.ToolCalls {
		var args callArgs
		w := &row{ord: ord, at: m.CreatedAt}
		if exec {
			if c.Function.Name != "exec" || json.Unmarshal([]byte(c.Function.Arguments), &args) != nil {
				continue
			}
			// Only the run action starts a command; poll, read, kill, … do not.
			if args.Command == "" || (args.Action != "" && args.Action != "run") {
				continue
			}
			w.label, w.text = "unknown", clip(args.Command, rowTextRunes)
			w.matchText = args.Command
			byID[c.ID] = w
		} else {
			op, ok := fileOps[c.Function.Name]
			if !ok || json.Unmarshal([]byte(c.Function.Arguments), &args) != nil || args.Path == "" {
				continue
			}
			w.label, w.text = op, clip(args.Path, rowTextRunes)
			w.matchText = args.Path
		}
		group = append(group, w)
	}
	return group
}

// setResult reads the exit status from the structured header exec writes as
// the first line of a foreground result ("[exec] {...}"). The status is never
// inferred from the output text: without that header (background run, evicted
// or stubbed result) it stays "unknown".
func (w *row) setResult(content string, a histArgs) {
	body := content
	if header, rest, _ := strings.Cut(content, "\n"); strings.HasPrefix(header, "[exec] ") {
		var meta struct {
			ExitCode *int `json:"exitCode"`
			TimedOut bool `json:"timedOut"`
		}
		if json.Unmarshal([]byte(strings.TrimPrefix(header, "[exec] ")), &meta) == nil {
			body = rest
			switch {
			case meta.TimedOut:
				w.label = "timeout"
			case meta.ExitCode != nil && *meta.ExitCode == 0:
				w.label = "ok"
			case meta.ExitCode != nil:
				w.label = fmt.Sprintf("failed(exit %d)", *meta.ExitCode)
			default:
				w.label = "failed"
			}
		}
	}
	if a.includeTools {
		w.out = clip(body, a.maxChars)
	}
}

// keep applies failures_only and match.
func (a histArgs) keep(w *row) bool {
	if a.failuresOnly && w.label != "timeout" && !strings.HasPrefix(w.label, "failed") {
		return false
	}
	if a.match == "" {
		return true
	}
	text := w.matchText
	if text == "" {
		text = w.text
	}
	return textutil.IndexFold(textutil.Normalize(text), a.match, a.matchLower) >= 0
}

func (w *row) format(exec bool) string {
	width := 6
	if exec {
		width = 14
	}
	s := fmt.Sprintf("#%d %s %-*s %s", w.ord, stamp(w.at), width, w.label, indentContinuation(w.text))
	if w.out != "" {
		s += "\n    " + indentContinuation(w.out)
	}
	return s
}
