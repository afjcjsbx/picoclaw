package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/afjcjsbx/picoclaw/pkg/agent"
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

type headlessTestProvider struct {
	content string
	err     error
}

func (p *headlessTestProvider) Chat(
	context.Context,
	[]providers.Message,
	[]providers.ToolDefinition,
	string,
	map[string]any,
) (*providers.LLMResponse, error) {
	if p.err != nil {
		return nil, p.err
	}
	return &providers.LLMResponse{Content: p.content}, nil
}

func (p *headlessTestProvider) GetDefaultModel() string { return "headless-test" }

func newHeadlessTestLoop(t *testing.T, provider providers.LLMProvider) *agent.AgentLoop {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	cfg.Agents.Defaults.ModelName = "headless-test"
	cfg.Agents.Defaults.MaxToolIterations = 4
	cfg.EphemeralSessions = true
	loop := agent.NewAgentLoop(cfg, bus.NewMessageBus(), provider)
	t.Cleanup(loop.Close)
	return loop
}

func TestNormalizeOutputFormat(t *testing.T) {
	for input, want := range map[string]string{
		"":            outputFormatText,
		"text":        outputFormatText,
		" JSON ":      outputFormatJSON,
		"stream-json": outputFormatStreamJSON,
	} {
		got, err := normalizeOutputFormat(input)
		require.NoError(t, err, input)
		assert.Equal(t, want, got, input)
	}
	_, err := normalizeOutputFormat("xml")
	require.Error(t, err)
}

func TestResolveHeadlessMessageInputs(t *testing.T) {
	msg, err := resolveHeadlessMessage("hello", "", nil)
	require.NoError(t, err)
	assert.Equal(t, "hello", msg)

	_, err = resolveHeadlessMessage("hello", "file", nil)
	require.Error(t, err)

	path := filepath.Join(t.TempDir(), "prompt.txt")
	require.NoError(t, os.WriteFile(path, []byte("from file\n"), 0o600))
	msg, err = resolveHeadlessMessage("", path, nil)
	require.NoError(t, err)
	assert.Equal(t, "from file\n", msg)

	msg, err = resolveHeadlessMessage("", "-", strings.NewReader("from stdin"))
	require.NoError(t, err)
	assert.Equal(t, "from stdin", msg)

	_, err = resolveHeadlessMessage("", "-", strings.NewReader("   \n"))
	require.Error(t, err)

	_, err = resolveHeadlessMessage("", filepath.Join(t.TempDir(), "missing"), nil)
	require.Error(t, err)
}

func TestRunHeadlessJSONOutput(t *testing.T) {
	loop := newHeadlessTestLoop(t, &headlessTestProvider{content: "hello json"})
	var out bytes.Buffer
	err := runHeadless(
		context.Background(), loop, "hi", "cli:test", "headless-test", outputFormatJSON, &out,
	)
	require.NoError(t, err)

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Len(t, lines, 1)
	var result headlessResult
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &result))
	assert.Equal(t, headlessResultType, result.Type)
	assert.Equal(t, "completed", result.Status)
	assert.Equal(t, "hello json", result.Result)
	assert.Equal(t, "cli:test", result.SessionID)
	assert.Equal(t, "headless-test", result.Model)
}

func TestRunHeadlessStreamJSONWritesRuntimeEventsAndResult(t *testing.T) {
	loop := newHeadlessTestLoop(t, &headlessTestProvider{content: "hello stream"})
	var out bytes.Buffer
	err := runHeadless(
		context.Background(), loop, "hi", "cli:stream", "headless-test", outputFormatStreamJSON, &out,
	)
	require.NoError(t, err)

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.GreaterOrEqual(t, len(lines), 2)

	sawEvent := false
	var result headlessResult
	for _, line := range lines {
		var raw map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &raw), line)
		switch raw["type"] {
		case "event":
			sawEvent = true
			assert.NotEmpty(t, raw["kind"])
		case headlessResultType:
			require.NoError(t, json.Unmarshal([]byte(line), &result))
		}
	}
	assert.True(t, sawEvent, "stream-json must emit runtime event lines")
	assert.Equal(t, "hello stream", result.Result)
	assert.Equal(t, "cli:stream", result.SessionID)
}

func TestRunHeadlessErrorJSONIsMachineReadable(t *testing.T) {
	loop := newHeadlessTestLoop(t, &headlessTestProvider{err: os.ErrDeadlineExceeded})
	var out bytes.Buffer
	err := runHeadless(
		context.Background(), loop, "hi", "cli:error", "headless-test", outputFormatJSON, &out,
	)
	require.Error(t, err)

	var result headlessResult
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(out.Bytes()), &result))
	assert.Equal(t, "error", result.Status)
	assert.NotEmpty(t, result.Error)
}
