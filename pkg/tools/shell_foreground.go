package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/isolation"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
	"github.com/afjcjsbx/picoclaw/pkg/tools/shellguard"
)

// cwdProbeDir is where the probe file lives. Under isolation the host temp dir
// is not mounted in the sandbox; only the redirected scratch dir ($TMPDIR of
// the child) is, so the probe must go there. "" means the default temp dir.
func cwdProbeDir() string {
	if !isolation.CurrentConfig().Enabled {
		return ""
	}
	root, err := isolation.ResolveInstanceRoot()
	if err != nil {
		return ""
	}
	return isolation.ResolveUserEnv(root).Tmp
}

// cwdProbeFile receives the final working directory from a wrapped foreground
// command. A temp file keeps the probe out of stdout, so output truncation,
// exit-status parsing and artifact tests see exactly the command's output.
func newCwdProbeFile() (string, error) {
	file, err := os.CreateTemp(cwdProbeDir(), "picoclaw-cwd-*.txt")
	if err != nil {
		return "", err
	}
	path := file.Name()
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// readObservedCwd reads the probe file written by the wrapper. A missing or
// empty file means the command exited through exec/exit or was killed before
// the probe ran; the previous remembered cwd then stays in place.
func readObservedCwd(probePath string) string {
	if probePath == "" {
		return ""
	}
	data, err := os.ReadFile(probePath)
	if err != nil {
		return ""
	}
	cwd := strings.TrimSpace(string(data))
	if cwd == "" || len(cwd) > 4096 {
		return ""
	}
	return cwd
}

// execRunMeta is the model-facing status header for a foreground exec run.
// The header stays outside the output body so shell output is not JSON-escaped.
type execRunMeta struct {
	ExitCode     *int   `json:"exitCode"`
	TimedOut     bool   `json:"timedOut"`
	Truncated    bool   `json:"truncated"`
	TotalBytes   int64  `json:"totalBytes,omitempty"`
	OmittedBytes int64  `json:"omittedBytes,omitempty"`
	ArtifactPath string `json:"artifactPath,omitempty"`
	DurationMs   int64  `json:"durationMs"`
	Error        string `json:"error,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	ExitNote     string `json:"exitNote,omitempty"`
}

const execRunMetaPrefix = "[exec] "

// execNoOutputText is the placeholder shown when a foreground command
// succeeded without producing output.
const execNoOutputText = "(no output)"

func formatExecRunMeta(meta execRunMeta) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(meta); err != nil {
		return execRunMetaPrefix + "{}"
	}
	return execRunMetaPrefix + strings.TrimSuffix(buf.String(), "\n")
}

func newExecResult(
	forLLM string,
	forUser string,
	isError bool,
	err error,
	artifactPath string,
	spillCapped bool,
) *toolshared.ToolResult {
	result := &toolshared.ToolResult{
		ForLLM:  forLLM,
		ForUser: forUser,
		IsError: isError,
		Err:     err,
		// Foreground output is always bounded by boundedOutput, and the metadata
		// header adds a small fixed overhead. Mark the result as already reduced
		// so the generic spill does not persist header+preview as a new oversized
		// result when the body lands just under the inline cap.
		LargeResultSpilled: true,
	}
	if artifactPath != "" {
		result.ArtifactTags = append(result.ArtifactTags, "[file:"+artifactPath+"]")
	}
	if spillCapped {
		note := fmt.Sprintf(
			"\n\n[Full output artifact capped at %s bytes]",
			formatCount64(maxOutputSpillBytes),
		)
		result.ForLLM += note
		result.ForUser += note
	}
	return result
}

// foregroundOutputChars is the size of the inline output window of a
// foreground run.
func (t *ExecTool) foregroundOutputChars(ctx context.Context) int {
	maxOutputChars := t.maxOutputChars
	if maxOutputChars <= 0 {
		maxOutputChars = config.DefaultExecMaxOutputChars
	}
	// The inline view also respects the active model's tool-result budget. The
	// artifact keeps the full stream, so a smaller in-memory window does not
	// lose the omitted middle.
	maxInline := t.maxInlineResultChars
	if limit, ok := toolshared.ToolResultBudgetFromContext(ctx); ok {
		maxInline = limit
	}
	if maxInline > 0 && maxInline < maxOutputChars {
		maxOutputChars = maxInline
	}
	return maxOutputChars
}

func (t *ExecTool) runSync(
	ctx context.Context,
	command, cwd string,
	timeout time.Duration,
	analysis shellguard.Analysis,
	cb toolshared.AsyncCallback,
	notify bool,
) *toolshared.ToolResult {
	start := time.Now()
	// timeout == 0 means no timeout
	var cmdCtx context.Context
	var cancel context.CancelFunc
	if timeout > 0 {
		cmdCtx, cancel = context.WithTimeout(ctx, timeout)
	} else {
		cmdCtx, cancel = context.WithCancel(ctx)
	}
	defer cancel()

	probePath, probeErr := newCwdProbeFile()
	if probeErr != nil {
		probePath = ""
	}
	// A detached command still writes the probe when it ends, so the file
	// outlives this call and its exit goroutine removes it.
	detached := false
	defer func() {
		if !detached {
			_ = os.Remove(probePath)
		}
	}()
	shellCommandText, observeCwd := wrapCommandForCwd(command, probePath)
	cmd, err := t.newShellCmd(shellCommandText, cwd, t.runEnv(timeout))
	if err != nil {
		return toolshared.ErrorResult(err.Error())
	}

	collector := newBoundedOutput(t.foregroundOutputChars(ctx), t.outputSpillDir())
	if streamer := toolshared.ToolOutputStreamerFromContext(ctx); streamer != nil {
		// The streamer polls the same bounded window the final result uses, so
		// a UI can follow a long command without a second output buffer.
		// LiveView does not finalize rune accounting, so polling it while the
		// command runs cannot change the final truncation counts.
		streamer(collector.LiveView)
	}
	sink := &foregroundSink{collector: collector}
	run, err := startForeground(cmd, sink)
	if err != nil {
		return toolshared.ErrorResult(err.Error())
	}
	// A queued user message moves the command to a background session instead
	// of making the model wait for it. Callers that consume the output in the
	// same call turn background promotion off, and with it this.
	var steer <-chan struct{}
	if t.foregroundCap > 0 {
		steer = toolshared.SteerSignal(ctx)
	}
	interrupted, moved, waitErr := run.wait(cmdCtx, steer)
	if moved {
		detached = true
		return t.detachForeground(ctx, run, sink, command, probePath, cb, notify)
	}
	run.drain()

	view := collector.Render()
	output := view.Text
	artifactPath := collector.SpillPath()
	spillCapped := collector.SpillCapped()
	_ = collector.Close()

	observedCwd := ""
	if observeCwd {
		observedCwd = readObservedCwd(probePath)
	}

	// Keep the raw stdout/stderr intact for the model and put the structured
	// status in a one-line header instead. Wrapping the output in JSON would
	// escape every newline, tab and quote, which makes diffs, logs and source
	// snippets harder to read and costs context.
	outcome := classifyRun(waitErr, interrupted, cmdCtx.Err(), output, timeout)
	forUser := outcome.forUser
	if output == "" {
		output = execNoOutputText
	}
	if forUser == "" {
		forUser = execNoOutputText
	}

	if observedCwd != "" && t.acceptObservedCwd(observedCwd) {
		t.rememberCwd(ctx, observedCwd)
	}

	exitNote := ""
	if outcome.exitCode != nil {
		exitNote = informativeExitNote(command, analysis, *outcome.exitCode)
	}
	meta := execRunMeta{
		ExitCode:     outcome.exitCode,
		TimedOut:     outcome.timedOut,
		Truncated:    view.Truncated,
		TotalBytes:   view.TotalBytes,
		OmittedBytes: view.OmittedBytes,
		ArtifactPath: artifactPath,
		DurationMs:   time.Since(start).Milliseconds(),
		Error:        outcome.errorMessage,
		Cwd:          observedCwd,
		ExitNote:     exitNote,
	}
	forLLM := formatExecRunMeta(meta) + "\n" + output
	if view.Truncated {
		forLLM += "\n\n" + execTruncatedGuidance(artifactPath)
	}
	if outcome.timedOut {
		// A timeout is the moment we know the command outlived a foreground
		// call, so point the model at tracked sessions instead of letting it
		// guess from the exit status alone.
		forLLM += "\n\n" + timeoutBackgroundGuidance
	}

	res := newExecResult(forLLM, forUser, outcome.err != nil, outcome.err, artifactPath, spillCapped)
	if toolshared.PortableProfileCaptureEnabled(ctx) && outcome.exitCode != nil {
		captured := output
		if captured == execNoOutputText {
			captured = ""
		}
		res.PortableProfile = &toolshared.PortableProfile{
			Shell: &toolshared.ShellProfileResult{
				Output:   captured,
				ExitCode: *outcome.exitCode,
			},
		}
	}
	return res
}

// execTruncatedGuidance points the model at the saved artifact instead of
// encouraging it to re-run an output-heavy command and burn context again.
func execTruncatedGuidance(artifactPath string) string {
	if artifactPath != "" {
		return "[Output truncated: inspect the saved artifact with read_file (offset/length) " +
			"or search_files instead of re-running the command.]"
	}
	return "[Output truncated: use a narrower command or redirect output to a file and " +
		"inspect it with read_file or search_files instead of re-running the command.]"
}

// foregroundRun is a started foreground command whose merged output is being
// collected.
type foregroundRun struct {
	cmd      *exec.Cmd
	reader   *os.File
	done     chan error    // result of cmd.Wait
	readDone chan struct{} // closed once the output pipe is drained
}

// startForeground starts cmd with stdout and stderr on one pipe, so the result
// preserves the order in which the child wrote them and a large stderr stream
// cannot block a separate pipe reader. The pipe is drained into collector.
func startForeground(cmd *exec.Cmd, collector io.Writer) (*foregroundRun, error) {
	outputReader, outputWriter, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("failed to create output pipe: %w", err)
	}
	cmd.Stdout = outputWriter
	cmd.Stderr = outputWriter

	// Route shell execution through the shared isolation entry point so exec tool
	// subprocesses receive the same isolation policy as other integrations.
	if err := isolation.Start(cmd); err != nil {
		_ = outputWriter.Close()
		_ = outputReader.Close()
		return nil, fmt.Errorf("failed to start command: %w", err)
	}

	// The child inherited its own copy of the write end. Release the parent's
	// copy so the reader observes EOF when the child exits.
	_ = outputWriter.Close()

	run := &foregroundRun{
		cmd:      cmd,
		reader:   outputReader,
		done:     make(chan error, 1),
		readDone: make(chan struct{}),
	}
	go func() {
		defer close(run.readDone)
		// Strip ANSI sequences while draining so the in-memory window, the
		// spilled artifact and the truncation budget all see visible text.
		_, _ = io.Copy(collector, &ansiReader{src: outputReader})
		_ = outputReader.Close()
	}()
	go func() {
		defer recoverGoroutine("cmd.Wait", func(recovered any) {
			run.done <- fmt.Errorf("panic in cmd.Wait: %v", recovered)
		})
		err := cmd.Wait()
		isolation.Release(cmd)
		run.done <- err
	}()
	return run, nil
}

// wait blocks until the command exits or ctx ends. When ctx ends first, the
// whole process tree is terminated and interrupted is true. When steer fires
// first and the command is still running, it is left running and moved is true;
// the caller owns the process from then on. A nil steer never fires.
func (r *foregroundRun) wait(
	ctx context.Context,
	steer <-chan struct{},
) (interrupted, moved bool, err error) {
	select {
	case err = <-r.done:
		return false, false, err
	case <-steer:
		select {
		case err = <-r.done:
			return false, false, err
		default:
			return false, true, nil
		}
	case <-ctx.Done():
	}
	_ = terminateProcessTree(r.cmd)
	select {
	case err = <-r.done:
	case <-time.After(2 * time.Second):
		if r.cmd.Process != nil {
			_ = r.cmd.Process.Kill()
		}
		err = <-r.done
	}
	return true, false, err
}

// foregroundSink receives a foreground command's output. Once the command is
// moved to a session it hands the stream over, so the pipe reader started for
// the call keeps feeding the session after the call returned.
type foregroundSink struct {
	mu        sync.Mutex
	collector *boundedOutput
	session   *ProcessSession
}

func (s *foregroundSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session != nil {
		s.session.appendOutput(p)
		return len(p), nil
	}
	return s.collector.Write(p)
}

// adopt seeds session with what the collector holds and sends all later output
// to it. artifact is the collector's artifact path when the seed is a
// truncated view of the stream.
func (s *foregroundSink) adopt(session *ProcessSession) (artifact string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	view := s.collector.Render()
	session.appendOutput([]byte(view.Text))
	if view.Truncated {
		artifact = s.collector.SpillPath()
	}
	_ = s.collector.Close()
	s.session = session
	return artifact
}

// detachForeground turns a running foreground command into a tracked session
// so the call can return while the process keeps running. The model gets the
// session id and, when the call can notify, the exit follows as a message.
func (t *ExecTool) detachForeground(
	ctx context.Context,
	run *foregroundRun,
	sink *foregroundSink,
	command, probePath string,
	cb toolshared.AsyncCallback,
	notify bool,
) *toolshared.ToolResult {
	session := t.newBackgroundSession(ctx, command, false)
	session.PID = run.cmd.Process.Pid
	session.movedFromForeground = true
	t.sessionManager.AttachStore(session)
	artifact := sink.adopt(session)
	t.sessionManager.Add(session)
	if ctx.Err() != nil {
		// /stop can pass the session scan before the session is registered.
		// The turn context is already canceled then, so stop it here.
		_ = session.Kill()
	}

	go func() {
		defer recoverGoroutine("detached cmd.Wait", func(any) { session.finish(-1) })
		<-run.done
		run.drain()
		if probePath != "" {
			_ = os.Remove(probePath)
		}
		session.finish(processExitCode(run.cmd.ProcessState))
	}()

	note := "The command was still running when a user message arrived, so it was moved to a " +
		"background session. Its output so far is in the session."
	if artifact != "" {
		note += " The part before the move was truncated; the full text is at " + artifact + "."
	}
	note = t.installCompletion(session, note, notify, cb)
	return backgroundStartedResult(session.ID, note, fmt.Sprintf("Session %s moved to background", session.ID))
}

// drain waits for the merged output stream to end. A surviving grandchild can
// keep the write end open after the direct child exits, so the wait is bounded
// instead of hanging the tool call.
func (r *foregroundRun) drain() {
	select {
	case <-r.readDone:
	case <-time.After(2 * time.Second):
		_ = r.reader.Close()
		<-r.readDone
	}
}

// runOutcome is how a foreground run ended, as reported to the model and user.
type runOutcome struct {
	exitCode     *int
	timedOut     bool
	errorMessage string
	forUser      string
	err          error
}

// classifyRun maps the end of a foreground command to its outcome. interrupted
// reports that the context ended before the command did; ctxErr says why.
func classifyRun(
	waitErr error,
	interrupted bool,
	ctxErr error,
	output string,
	timeout time.Duration,
) runOutcome {
	outcome := runOutcome{forUser: output, err: waitErr}

	switch {
	case interrupted && errors.Is(ctxErr, context.DeadlineExceeded):
		outcome.timedOut = true
		outcome.errorMessage = fmt.Sprintf("command timed out after %v", timeout)
		outcome.forUser = fmt.Sprintf("Command timed out after %v", timeout)
		if output != "" {
			outcome.forUser += "\n\nPartial output before timeout:\n" + output
		}
		if waitErr != nil {
			outcome.err = fmt.Errorf("command timeout: %w", waitErr)
		} else {
			outcome.err = fmt.Errorf("command timed out after %v", timeout)
		}
	case interrupted && errors.Is(ctxErr, context.Canceled):
		outcome.errorMessage = "command canceled"
		outcome.forUser = output + "\n\n[Command canceled]"
		if waitErr != nil {
			outcome.err = fmt.Errorf("command canceled: %w", waitErr)
		} else {
			outcome.err = errors.New("command canceled")
		}
	case waitErr == nil:
		code := 0
		outcome.exitCode = &code
	default:
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			outcome.errorMessage = waitErr.Error()
			outcome.forUser = output + fmt.Sprintf("\n\n[Command failed: %v]", waitErr)
			break
		}
		if code := exitErr.ExitCode(); code >= 0 {
			outcome.exitCode = &code
			outcome.forUser = output + fmt.Sprintf("\n\n[Command exited with code %d]", code)
		} else {
			// A process killed by a signal has no meaningful exit status.
			// Surface the wait error instead of a synthetic -1.
			outcome.errorMessage = exitErr.Error()
			outcome.forUser = output + "\n\n[Command exited with code -1] (killed by signal)"
		}
	}
	return outcome
}
