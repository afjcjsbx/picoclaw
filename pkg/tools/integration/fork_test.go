package integrationtools

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	a2achannel "github.com/afjcjsbx/picoclaw/pkg/channels/a2a"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/fork"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// TestForkHelperProcess is not a real test: when spawned with
// GO_WANT_FORK_HELPER=1 it serves a minimal A2A echo agent using the fork
// child environment contract, then blocks until the parent kills it.
func TestForkHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_FORK_HELPER") != "1" {
		return
	}
	opts, ok, err := fork.ChildOptionsFromEnv()
	if err != nil || !ok {
		os.Exit(2)
	}
	b := bus.NewMessageBus()
	ch, err := a2achannel.New(&config.Channel{}, &config.A2ASettings{
		Host:   "127.0.0.1",
		Port:   opts.A2APort,
		Name:   opts.Name,
		Tokens: config.SimpleSecureStrings(opts.Token),
	}, b)
	if err != nil {
		os.Exit(3)
	}
	if err := ch.Start(context.Background()); err != nil {
		os.Exit(4)
	}
	go func() {
		for m := range b.InboundChan() {
			if m.Content == "/stop" {
				continue
			}
			_, _ = ch.Send(context.Background(), bus.OutboundMessage{
				ChatID:  m.ChatID,
				Content: "echo: " + m.Content,
				Context: bus.InboundContext{Raw: map[string]string{"outbound_kind": "final"}},
			})
		}
	}()
	select {}
}

func forkTestManager(t *testing.T) *fork.Manager {
	t.Helper()
	home := t.TempDir()
	mgr := fork.NewManager(fork.Config{
		HomePath:     home,
		ConfigPath:   filepath.Join(home, "config.json"),
		ReadyTimeout: 10 * time.Second,
		KillGrace:    2 * time.Second,
		ExtraEnv:     []string{"GO_WANT_FORK_HELPER=1"},
		Command: func(opts fork.ChildOptions) (*exec.Cmd, error) {
			return exec.Command(os.Args[0], "-test.run=^TestForkHelperProcess$"), nil
		},
	})
	t.Cleanup(func() { _ = mgr.Close(context.Background()) })
	return mgr
}

func TestForkKillToolsWithA2AControl(t *testing.T) {
	mgr := forkTestManager(t)
	hub := NewA2AHub(nil)
	tools := map[string]toolshared.Tool{}
	for _, tool := range hub.Tools() {
		tools[tool.Name()] = tool
	}
	forkTool := NewForkTool(mgr, hub)
	killTool := NewKillTool(mgr, hub)
	ctx := context.Background()

	// Two independent children can be forked and controlled via A2A.
	for _, name := range []string{"worker-a", "worker-b"} {
		res := forkTool.Execute(ctx, map[string]any{"name": name})
		require.False(t, res.IsError, res.ForLLM)
		assert.Contains(t, res.ForLLM, "agent="+name)
		assert.Contains(t, res.ForLLM, "child_id=")
	}

	children := mgr.List()
	require.Len(t, children, 2)
	assert.NotEqual(t, children[0].PID, children[1].PID)
	assert.NotEqual(t, children[0].A2APort, children[1].A2APort)

	// The dynamic peers are reachable through the regular a2a_* tools.
	res := tools["a2a_discover"].Execute(ctx, map[string]any{"agent": "worker-a"})
	require.False(t, res.IsError, res.ForLLM)
	assert.Contains(t, res.ForLLM, "worker-a")

	res = tools["a2a_call"].Execute(ctx, map[string]any{"agent": "worker-a", "message": "hello"})
	require.False(t, res.IsError, res.ForLLM)
	assert.Contains(t, res.ForLLM, "state=completed")
	assert.Contains(t, res.ForLLM, "echo: hello")

	res = tools["a2a_call"].Execute(ctx, map[string]any{"agent": "worker-b", "message": "second"})
	require.False(t, res.IsError, res.ForLLM)
	assert.Contains(t, res.ForLLM, "echo: second")

	// Duplicate names and invalid names are rejected without leaking children.
	res = forkTool.Execute(ctx, map[string]any{"name": "worker-a"})
	assert.True(t, res.IsError)
	res = forkTool.Execute(ctx, map[string]any{"name": "bad name!"})
	assert.True(t, res.IsError)
	assert.Len(t, mgr.List(), 2)

	// kill stops the process and unregisters the A2A peer.
	victim := children[0]
	res = killTool.Execute(ctx, map[string]any{"child_id": victim.ID})
	require.False(t, res.IsError, res.ForLLM)
	assert.Contains(t, res.ForLLM, "Killed")
	assert.False(t, fork.ProcessAlive(victim.PID), "child process should be terminated")

	res = tools["a2a_call"].Execute(ctx, map[string]any{"agent": victim.Name, "message": "again"})
	assert.True(t, res.IsError, "killed child must no longer be an A2A peer")

	res = killTool.Execute(ctx, map[string]any{"child_id": victim.ID})
	assert.True(t, res.IsError, "killing an unknown child must fail")

	// The second child keeps working until explicitly killed.
	res = tools["a2a_call"].Execute(ctx, map[string]any{"agent": "worker-b", "message": "still here"})
	require.False(t, res.IsError, res.ForLLM)
	assert.Contains(t, res.ForLLM, "echo: still here")

	survivor := children[1]
	res = killTool.Execute(ctx, map[string]any{"child_id": survivor.ID})
	require.False(t, res.IsError, res.ForLLM)
	assert.Empty(t, mgr.List())
}

func TestKillToolAlreadyExitedChild(t *testing.T) {
	home := t.TempDir()
	mgr := fork.NewManager(fork.Config{
		HomePath:     home,
		ConfigPath:   filepath.Join(home, "config.json"),
		ReadyTimeout: 5 * time.Second,
		KillGrace:    2 * time.Second,
		ExtraEnv:     []string{"GO_WANT_FORK_HELPER=1"},
		Command: func(opts fork.ChildOptions) (*exec.Cmd, error) {
			return exec.Command(os.Args[0], "-test.run=^TestForkHelperProcess$"), nil
		},
	})
	t.Cleanup(func() { _ = mgr.Close(context.Background()) })

	hub := NewA2AHub(nil)
	forkTool := NewForkTool(mgr, hub)
	killTool := NewKillTool(mgr, hub)
	res := forkTool.Execute(context.Background(), map[string]any{"name": "doomed"})
	require.False(t, res.IsError, res.ForLLM)

	child := mgr.List()[0]
	require.NoError(t, syscallKill(child.PID))
	require.Eventually(t, func() bool { return !fork.ProcessAlive(child.PID) }, 3*time.Second, 20*time.Millisecond)

	res = killTool.Execute(context.Background(), map[string]any{"child_id": child.ID})
	require.False(t, res.IsError, res.ForLLM)
	assert.Contains(t, res.ForLLM, "already exited")
}

func TestForkSpawnFailureIncludesLogsAndCleansUp(t *testing.T) {
	home := t.TempDir()
	mgr := fork.NewManager(fork.Config{
		HomePath:     home,
		ConfigPath:   filepath.Join(home, "config.json"),
		ReadyTimeout: 3 * time.Second,
		KillGrace:    time.Second,
		Command: func(opts fork.ChildOptions) (*exec.Cmd, error) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestForkHelperProcess$")
			return cmd, nil
		},
		ExtraEnv: []string{"GO_WANT_FORK_HELPER=0"},
	})
	hub := NewA2AHub(nil)
	forkTool := NewForkTool(mgr, hub)

	res := forkTool.Execute(context.Background(), map[string]any{"name": "broken"})
	require.True(t, res.IsError)
	assert.Contains(t, res.ForLLM, "fork failed")
	assert.Contains(t, res.ForLLM, "exited before")
	assert.Empty(t, mgr.List())
	// The failed child's runtime directory is removed.
	entries, err := os.ReadDir(filepath.Join(home, "forks"))
	if err == nil {
		assert.Empty(t, entries)
	}
}

func TestForkToolRequiresManager(t *testing.T) {
	tool := NewForkTool(nil, nil)
	res := tool.Execute(context.Background(), map[string]any{})
	assert.True(t, res.IsError)
	assert.True(t, strings.Contains(res.ForLLM, "not configured"))
	kill := NewKillTool(nil, nil)
	assert.True(t, kill.Execute(context.Background(), map[string]any{"child_id": "x"}).IsError)
}

// syscallKill is a tiny test helper to stop the helper child abruptly.
func syscallKill(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	err = p.Kill()
	if err != nil && errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}
