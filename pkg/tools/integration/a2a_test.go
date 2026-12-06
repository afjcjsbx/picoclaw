package integrationtools

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sipeed/picoclaw/pkg/a2a"
	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels"
	a2achannel "github.com/sipeed/picoclaw/pkg/channels/a2a"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/gatewayipc"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

// startRemote runs a real inbound A2A channel whose "agent" echoes the request.
func startRemote(t *testing.T, token string) string { return startGated(t, token, nil) }

// startGated is startRemote whose agent holds every answer until gate is closed.
func startGated(t *testing.T, token string, gate <-chan struct{}) string {
	t.Helper()
	home := t.TempDir()
	listener, err := gatewayipc.Listen(home)
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	b := bus.NewMessageBus()
	t.Cleanup(b.Close)
	cfg := &config.A2ASettings{}
	if token != "" {
		cfg.Tokens = config.SimpleSecureStrings(token)
	}
	ch, err := a2achannel.New(&config.Channel{}, cfg, b)
	require.NoError(t, err)
	manager, err := channels.NewManager(&config.Config{}, b, nil)
	require.NoError(t, err)
	const channelName = config.ChannelA2A
	manager.RegisterChannel(channelName, ch)
	manager.SetupIPCServer(listener, nil)
	ctx := t.Context()
	require.NoError(t, manager.StartAll(ctx))
	t.Cleanup(func() { _ = manager.StopAll(context.Background()) })

	// The tool connects to an ordinary HTTP ingress, which forwards the A2A
	// protocol and the client identity to the real channel over private IPC.
	ipcOrigin, err := url.Parse(gatewayipc.BaseURL)
	require.NoError(t, err)
	transport := gatewayipc.Transport(home)
	t.Cleanup(transport.CloseIdleConnections)
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(ipcOrigin)
			r.Out.Host = r.In.Host
			peer, _, _ := net.SplitHostPort(r.In.RemoteAddr)
			r.Out.Header.Set(channels.SharedRemoteIPHeader, peer)
			r.Out.Header.Set(channels.SharedChannelHeader, channelName)
			r.Out.Header.Del(gatewayipc.LocalWorkbenchHeader)
		},
	}
	ingress := http.NewServeMux()
	ingress.Handle(http.MethodGet+" "+a2a.WellKnownPath, proxy)
	ingress.Handle(http.MethodPost+" "+a2a.RPCPath, proxy)
	public := httptest.NewServer(ingress)
	t.Cleanup(public.Close)

	go func() {
		for m := range b.InboundChan() {
			if m.Content == "/stop" {
				continue
			}
			if gate != nil {
				select {
				case <-gate:
				case <-ctx.Done():
					return
				}
			}
			_, _ = ch.Send(ctx, bus.OutboundMessage{
				ChatID: m.ChatID, Content: "echo: " + m.Content,
				Context: bus.InboundContext{Raw: map[string]string{"outbound_kind": "final"}},
			})
		}
	}()
	return public.URL
}

func a2aTools(t *testing.T, agents config.A2AAgents) map[string]toolshared.Tool {
	t.Helper()
	out := map[string]toolshared.Tool{}
	for _, tool := range NewA2ATools(agents) {
		out[tool.Name()] = tool
	}
	return out
}

func TestA2AToolsAgainstRealChannel(t *testing.T) {
	url := startRemote(t, "s3cret")
	var tok config.SecureString
	tok.Set("s3cret")
	tools := a2aTools(t, config.A2AAgents{
		"researcher": {
			URL:          url,
			Auth:         config.A2AAuthConfig{Type: "bearer", Token: tok},
			Capabilities: []string{"research"},
		},
		"nokey": {URL: url}, // same server, no token: must be refused
	})
	require.Len(t, tools, 4)
	ctx := context.Background()

	res := tools["a2a_discover"].Execute(ctx, map[string]any{"agent": "researcher"})
	assert.False(t, res.IsError, res.ForLLM)
	assert.Contains(t, res.ForLLM, "PicoClaw")
	assert.Contains(t, res.ForLLM, "skill assistant")
	assert.Contains(t, res.ForLLM, "configured capabilities: research")

	res = tools["a2a_call"].Execute(ctx, map[string]any{"agent": "researcher", "message": "hello"})
	require.False(t, res.IsError, res.ForLLM)
	assert.Contains(t, res.ForLLM, "state=completed")
	assert.Contains(t, res.ForLLM, "echo: hello")

	res = tools["a2a_call"].Execute(ctx, map[string]any{"agent": "nokey", "message": "hello"})
	assert.True(t, res.IsError, "missing token must fail, not hang")

	res = tools["a2a_call"].Execute(ctx, map[string]any{"agent": "ghost", "message": "x"})
	assert.True(t, res.IsError)
	assert.Contains(t, res.ForLLM, "researcher")
}

func TestA2AToolsSkipBadConfigAndAbsentWithoutAgents(t *testing.T) {
	assert.Nil(t, NewA2ATools(nil))
	assert.Nil(t, NewA2ATools(config.A2AAgents{
		"a": {URL: "ftp://x"},
		"b": {URL: "http://x", Auth: config.A2AAuthConfig{Type: "oauth"}},
	}))
}

func fieldAfter(s, key string) string {
	_, rest, ok := strings.Cut(s, key)
	if !ok {
		return ""
	}
	return strings.Fields(rest)[0]
}

func startAsync(
	t *testing.T,
	tools map[string]toolshared.Tool,
	msg string,
) (*toolshared.ToolResult, <-chan *toolshared.ToolResult) {
	t.Helper()
	done := make(chan *toolshared.ToolResult, 1)
	res := tools["a2a_call"].(toolshared.AsyncExecutor).ExecuteAsync(context.Background(),
		map[string]any{"agent": "r", "message": msg, "async": true},
		func(_ context.Context, r *toolshared.ToolResult) { done <- r })
	require.False(t, res.IsError, res.ForLLM)
	require.True(t, res.Async, "async call must return an AsyncResult")
	return res, done
}

func TestA2AAsyncCallPollAndCallback(t *testing.T) {
	gate := make(chan struct{})
	tools := a2aTools(t, config.A2AAgents{"r": {URL: startGated(t, "", gate)}})
	ctx := context.Background()

	res, done := startAsync(t, tools, "slow job")
	id := fieldAfter(res.ForLLM, "task_id=")
	require.NotEmpty(t, id)

	res = tools["a2a_poll"].Execute(ctx, map[string]any{"agent": "r", "task_id": id})
	assert.False(t, res.IsError, res.ForLLM)
	assert.Contains(t, res.ForLLM, "state=working")
	assert.Contains(t, res.ForLLM, "(still running)")

	close(gate) // unblock the gated server so the task completes

	select { // the async watcher reported on its own
	case r := <-done:
		assert.False(t, r.IsError, r.ForLLM)
		assert.Contains(t, r.ForLLM, "echo: slow job")
	case <-time.After(3 * time.Second):
		t.Fatal("async completion never reached the callback")
	}
	res = tools["a2a_poll"].Execute(ctx, map[string]any{"agent": "r", "task_id": id})
	assert.Contains(t, res.ForLLM, "state=completed")
	assert.NotContains(t, res.ForLLM, "(still running)")
}

func TestA2ACancelStopsAsyncTask(t *testing.T) {
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	tools := a2aTools(t, config.A2AAgents{"r": {URL: startGated(t, "", gate)}})
	ctx := context.Background()

	res, done := startAsync(t, tools, "never answered")
	id := fieldAfter(res.ForLLM, "task_id=")

	res = tools["a2a_cancel"].Execute(ctx, map[string]any{"agent": "r", "task_id": id})
	assert.False(t, res.IsError, res.ForLLM)
	assert.Contains(t, res.ForLLM, "state=canceled")

	select {
	case r := <-done:
		assert.True(t, r.IsError, "a canceled task is reported as not completed")
		assert.Contains(t, r.ForLLM, "state=canceled")
	case <-time.After(3 * time.Second):
		t.Fatal("watcher did not notice the cancellation")
	}
	res = tools["a2a_cancel"].Execute(ctx, map[string]any{"agent": "r", "task_id": id})
	assert.True(t, res.IsError, "second cancel: task already finished")
}

func TestA2APollAndCancelValidateArgs(t *testing.T) {
	tools := a2aTools(t, config.A2AAgents{"r": {URL: startRemote(t, "")}})
	ctx := context.Background()

	assert.True(t, tools["a2a_poll"].Execute(ctx, map[string]any{"agent": "r"}).IsError)
	assert.True(t, tools["a2a_cancel"].Execute(ctx, map[string]any{"agent": "r", "task_id": "nope"}).IsError)
}

func TestA2AAsyncSlotsAreBounded(t *testing.T) {
	tools := a2aTools(t, config.A2AAgents{"r": {URL: startRemote(t, "")}})
	h := tools["a2a_call"].(*a2aCallTool).h
	for range a2aMaxWatch { // every watcher slot busy
		h.watch <- struct{}{}
	}
	res := tools["a2a_call"].(toolshared.AsyncExecutor).ExecuteAsync(
		context.Background(),
		map[string]any{
			"agent":   "r",
			"message": "one too many",
			"async":   true,
		},
		func(context.Context, *toolshared.ToolResult) {},
	)
	assert.True(t, res.IsError)
	assert.Contains(t, res.ForLLM, "too many async")
	<-h.watch // a freed slot is usable again
	_, done := startAsync(t, tools, "fits")
	assert.NotNil(t, done)
}
