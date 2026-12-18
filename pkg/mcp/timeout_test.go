//go:build !no_mcp

package mcp

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func newHungTestConnection(t *testing.T, name string, cfg config.MCPServerConfig) (*ServerConnection, *atomic.Int32) {
	t.Helper()

	var hangCalls atomic.Int32
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "timeout-test-server", Version: "1.0.0"}, nil)
	sdkmcp.AddTool(server, &sdkmcp.Tool{
		Name:        "hang",
		Description: "blocks until its context is canceled",
	}, func(ctx context.Context, _ *sdkmcp.CallToolRequest, _ map[string]any) (*sdkmcp.CallToolResult, any, error) {
		hangCalls.Add(1)
		<-ctx.Done()
		return nil, nil, ctx.Err()
	})
	sdkmcp.AddTool(server, &sdkmcp.Tool{
		Name:        "echo",
		Description: "returns ok",
	}, func(context.Context, *sdkmcp.CallToolRequest, map[string]any) (*sdkmcp.CallToolResult, any, error) {
		return &sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "ok"}},
		}, nil, nil
	})

	serverTransport, clientTransport := sdkmcp.NewInMemoryTransports()
	ctx := t.Context()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })

	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "picoclaw-timeout-test", Version: "1.0.0"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}

	if cfg.Type == "" {
		cfg.Type = "http"
	}
	if cfg.URL == "" {
		cfg.URL = "https://example.invalid/mcp"
	}
	cfg.Enabled = true
	return &ServerConnection{
		Config:  cfg,
		Session: clientSession,
		Tools: []*sdkmcp.Tool{
			{Name: "hang", Description: "blocks until its context is canceled"},
			{Name: "echo", Description: "returns ok"},
		},
	}, &hangCalls
}

func TestCallTool_PerCallTimeoutCancelsHungCall(t *testing.T) {
	conn, hangCalls := newHungTestConnection(t, "hung", config.MCPServerConfig{})
	mgr := NewManager(WithCallTimeout(80 * time.Millisecond))
	mgr.servers["hung"] = conn
	t.Cleanup(func() { _ = mgr.Close() })

	start := time.Now()
	result, err := mgr.CallTool(context.Background(), "hung", "hang", nil)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("CallTool() error = nil, want timeout")
	}
	if result != nil {
		t.Fatalf("CallTool() result = %#v, want nil", result)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CallTool() error = %v, want context.DeadlineExceeded", err)
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("CallTool() error = %q, want a timeout explanation", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("CallTool() took %v, want the 80ms per-call timeout to bound it", elapsed)
	}
	if got := hangCalls.Load(); got == 0 {
		t.Fatal("hung tool was never invoked")
	}

	// The per-call timeout must not poison the live session: a later call works.
	echoCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	echoResult, err := mgr.CallTool(echoCtx, "hung", "echo", nil)
	if err != nil {
		t.Fatalf("CallTool(echo) after timeout error = %v", err)
	}
	if echoResult == nil || len(echoResult.Content) != 1 {
		t.Fatalf("CallTool(echo) result = %#v, want one text item", echoResult)
	}
}

func TestCallTool_PerServerTimeoutOverridesGlobal(t *testing.T) {
	conn, _ := newHungTestConnection(t, "hung", config.MCPServerConfig{
		CallTimeoutSeconds: 1,
	})
	mgr := NewManager(WithCallTimeout(5 * time.Second))
	mgr.servers["hung"] = conn
	t.Cleanup(func() { _ = mgr.Close() })

	start := time.Now()
	_, err := mgr.CallTool(context.Background(), "hung", "hang", nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CallTool() error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("CallTool() took %v, want the 1s per-server timeout to win over the 5s global one", elapsed)
	}
}

func TestCallTool_GlobalConfigTimeoutApplies(t *testing.T) {
	conn, _ := newHungTestConnection(t, "hung", config.MCPServerConfig{})
	mgr := NewManager()
	mgr.servers["hung"] = conn
	mgr.ApplyCallTimeouts(config.MCPConfig{CallTimeoutSeconds: 1})
	t.Cleanup(func() { _ = mgr.Close() })

	start := time.Now()
	_, err := mgr.CallTool(context.Background(), "hung", "hang", nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CallTool() error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("CallTool() took %v, want the configured 1s timeout", elapsed)
	}
}

func TestCallTool_CallerCancellationIsNotReportedAsTimeout(t *testing.T) {
	conn, hangCalls := newHungTestConnection(t, "hung", config.MCPServerConfig{})
	mgr := NewManager(WithCallTimeout(5 * time.Second))
	mgr.servers["hung"] = conn
	t.Cleanup(func() { _ = mgr.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := mgr.CallTool(ctx, "hung", "hang", nil)
		done <- err
	}()

	deadline := time.After(2 * time.Second)
	for hangCalls.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("hung tool did not start")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("CallTool() error = nil, want caller cancellation")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("CallTool() error = %v, want context.Canceled", err)
		}
		if strings.Contains(err.Error(), "timed out") {
			t.Fatalf("CallTool() error = %q, want caller cancellation, not a timeout", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CallTool() did not observe caller cancellation")
	}
}
