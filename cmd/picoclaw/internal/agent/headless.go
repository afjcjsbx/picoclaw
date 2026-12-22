package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/cmd/picoclaw/internal"
	"github.com/afjcjsbx/picoclaw/pkg/agent"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
)

const (
	outputFormatText       = "text"
	outputFormatJSON       = "json"
	outputFormatStreamJSON = "stream-json"

	maxHeadlessInputBytes = 4 * 1024 * 1024
	headlessResultType    = "result"
)

type runOptions struct {
	message      string
	input        string
	sessionKey   string
	model        string
	outputFormat string
	maxTurns     int
	noSession    bool
	debug        bool
}

func normalizeOutputFormat(format string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(format))
	if normalized == "" {
		return outputFormatText, nil
	}
	switch normalized {
	case outputFormatText, outputFormatJSON, outputFormatStreamJSON:
		return normalized, nil
	default:
		return "", fmt.Errorf("unsupported output format %q (use text, json, or stream-json)", format)
	}
}

func isMachineOutputFormat(format string) bool {
	return format == outputFormatJSON || format == outputFormatStreamJSON
}

func resolveHeadlessMessage(message, inputPath string, in io.Reader) (string, error) {
	if message != "" && inputPath != "" {
		return "", fmt.Errorf("--message and --input cannot be used together")
	}
	if message != "" {
		return message, nil
	}
	if inputPath == "" {
		return "", nil
	}

	var (
		data []byte
		err  error
	)
	if inputPath == "-" {
		if in == nil {
			in = os.Stdin
		}
		data, err = io.ReadAll(io.LimitReader(in, maxHeadlessInputBytes+1))
	} else {
		file, openErr := os.Open(inputPath)
		if openErr != nil {
			return "", fmt.Errorf("read input %q: %w", inputPath, openErr)
		}
		defer file.Close()
		data, err = io.ReadAll(io.LimitReader(file, maxHeadlessInputBytes+1))
	}
	if err != nil {
		return "", fmt.Errorf("read input: %w", err)
	}
	if len(data) > maxHeadlessInputBytes {
		return "", fmt.Errorf("input exceeds %d bytes", maxHeadlessInputBytes)
	}
	content := string(data)
	if strings.TrimSpace(content) == "" {
		return "", fmt.Errorf("input is empty")
	}
	return content, nil
}

type headlessResult struct {
	Type       string `json:"type"`
	Status     string `json:"status"`
	Result     string `json:"result,omitempty"`
	Error      string `json:"error,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	Model      string `json:"model,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}

type headlessEventLine struct {
	Type string `json:"type"`
	runtimeevents.Event
}

type headlessWriter struct {
	mu     sync.Mutex
	format string
	enc    *json.Encoder
}

func newHeadlessWriter(out io.Writer, format string) *headlessWriter {
	if out == nil {
		out = io.Discard
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	return &headlessWriter{format: format, enc: enc}
}

func (w *headlessWriter) writeEvent(evt runtimeevents.Event) error {
	if w == nil || w.format != outputFormatStreamJSON {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.enc.Encode(headlessEventLine{Type: "event", Event: evt})
}

func (w *headlessWriter) writeResult(result headlessResult) error {
	if w == nil {
		return nil
	}
	result.Type = headlessResultType
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.enc.Encode(result)
}

func subscribeHeadlessEvents(
	ctx context.Context,
	bus runtimeevents.Bus,
	writer *headlessWriter,
) (runtimeevents.Subscription, error) {
	if bus == nil || writer == nil {
		return nil, nil
	}
	return bus.Channel().Subscribe(ctx, runtimeevents.SubscribeOptions{
		Name:         "cli-headless-output",
		Buffer:       256,
		Concurrency:  runtimeevents.Locked,
		Backpressure: runtimeevents.DropNewest,
		PanicPolicy:  runtimeevents.RecoverAndLog,
	}, func(_ context.Context, evt runtimeevents.Event) error {
		return writer.writeEvent(evt)
	})
}

func closeHeadlessSubscription(sub runtimeevents.Subscription) {
	if sub == nil {
		return
	}
	_ = sub.Close()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-sub.Done():
	case <-timer.C:
	}
}

func runHeadless(
	ctx context.Context,
	loop *agent.AgentLoop,
	message, sessionKey, model, format string,
	out io.Writer,
) error {
	writer := newHeadlessWriter(out, format)
	started := time.Now()

	var (
		sub        runtimeevents.Subscription
		subErr     error
		processErr error
		response   string
	)
	if format == outputFormatStreamJSON {
		sub, subErr = subscribeHeadlessEvents(ctx, loop.RuntimeEventBus(), writer)
		if subErr != nil {
			return fmt.Errorf("subscribe runtime events: %w", subErr)
		}
	}
	response, processErr = loop.ProcessDirect(ctx, message, sessionKey)
	closeHeadlessSubscription(sub)

	if format == outputFormatText {
		if processErr != nil {
			return fmt.Errorf("error processing message: %w", processErr)
		}
		fmt.Fprintf(out, "\n%s %s\n", internal.Logo, response)
		return nil
	}

	result := headlessResult{
		Type:       headlessResultType,
		Status:     "completed",
		Result:     response,
		SessionID:  sessionKey,
		Model:      model,
		DurationMS: time.Since(started).Milliseconds(),
	}
	if processErr != nil {
		result.Status = "error"
		result.Result = ""
		result.Error = processErr.Error()
	}
	writeErr := writer.writeResult(result)
	if processErr != nil {
		return fmt.Errorf("error processing message: %w", processErr)
	}
	if writeErr != nil {
		return fmt.Errorf("write output: %w", writeErr)
	}
	return nil
}
