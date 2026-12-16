//go:build !no_mcp && !windows

package mcp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// The real-process test probes liveness with signal 0, which Windows does not
// support, so it would pass there without verifying anything.

// TestLazyHelperServer is the stdio MCP server started by
// TestLazyStdioRealProcess (the test binary re-executes itself). It records its
// pid so the test can count spawns, and does nothing in a normal test run.
func TestLazyHelperServer(t *testing.T) {
	pidFile := os.Getenv("PICOCLAW_LAZY_HELPER_PIDFILE")
	if pidFile == "" {
		t.Skip("helper process only")
	}
	f, err := os.OpenFile(pidFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(f, os.Getpid())
	f.Close()

	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "helper", Version: "1"}, nil)
	sdkmcp.AddTool(server, &sdkmcp.Tool{Name: "echo"},
		func(context.Context, *sdkmcp.CallToolRequest, map[string]any) (*sdkmcp.CallToolResult, any, error) {
			return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "pong"}}}, nil, nil
		})
	_ = server.Run(context.Background(), &sdkmcp.StdioTransport{})
}

// TestLazyStdioRealProcess runs the lazy lifecycle against a real child:
// discovery spawns once and stops, a cached start spawns nothing, the first
// call spawns, and the idle timeout ends the process.
func TestLazyStdioRealProcess(t *testing.T) {
	originalUnit := idleTimeoutUnit
	idleTimeoutUnit = time.Millisecond
	t.Cleanup(func() { idleTimeoutUnit = originalUnit })

	pidFile := filepath.Join(t.TempDir(), "pids")
	exe, exeErr := os.Executable()
	if exeErr != nil {
		t.Fatal(exeErr)
	}
	cfg := config.MCPServerConfig{
		Enabled:            true,
		Command:            exe,
		Args:               []string{"-test.run=^TestLazyHelperServer$"},
		Env:                map[string]string{"PICOCLAW_LAZY_HELPER_PIDFILE": pidFile},
		Lazy:               true,
		IdleTimeoutSeconds: 300,
	}
	spawned := func() []string {
		data, _ := os.ReadFile(pidFile)
		return strings.Fields(string(data))
	}
	alive := func(pid string) bool {
		n, _ := strconv.Atoi(pid)
		proc, err := os.FindProcess(n)
		return err == nil && proc.Signal(syscall.Signal(0)) == nil
	}
	waitGone := func(pid string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for alive(pid) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if alive(pid) {
			t.Fatalf("process %s is still running", pid)
		}
	}

	cacheDir := t.TempDir()
	first := NewManager(WithLazyServers(cacheDir))
	if err := first.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(cfg), ""); err != nil {
		t.Fatalf("discovery: %v", err)
	}
	pids := spawned()
	if len(pids) != 1 {
		t.Fatalf("discovery spawned %v, want 1 process", pids)
	}
	waitGone(pids[0])
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second := NewManager(WithLazyServers(cacheDir))
	t.Cleanup(func() { _ = second.Close() })
	if err := second.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(cfg), ""); err != nil {
		t.Fatalf("cached start: %v", err)
	}
	if got := spawned(); len(got) != 1 {
		t.Fatalf("cached start spawned %v, want no new process", got)
	}

	result, err := second.CallTool(context.Background(), "lazy", "echo", nil)
	if err != nil {
		t.Fatalf("first call: %v", err)
	}
	if text, _ := result.Content[0].(*sdkmcp.TextContent); text == nil || text.Text != "pong" {
		t.Fatalf("result = %#v", result.Content)
	}
	pids = spawned()
	if len(pids) != 2 {
		t.Fatalf("first call spawned %v, want 2 in total", pids)
	}
	waitGone(pids[1]) // idle timeout (300ms) stops it
	if got := lazyStatus(t, second); got != ConnectionIdle {
		t.Fatalf("status after idle stop = %q", got)
	}
}
