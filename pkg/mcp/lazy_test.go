package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sipeed/picoclaw/pkg/config"
	runtimeevents "github.com/sipeed/picoclaw/pkg/events"
)

func lazyTestConfig(idleSeconds int) config.MCPServerConfig {
	return config.MCPServerConfig{
		Enabled:            true,
		Command:            "picoclaw-lazy-test-never-started",
		Lazy:               true,
		IdleTimeoutSeconds: idleSeconds,
	}
}

func lazyTestMCPConfig(cfg config.MCPServerConfig) config.MCPConfig {
	return config.MCPConfig{
		ToolConfig: config.ToolConfig{Enabled: true},
		Servers:    map[string]config.MCPServerConfig{"lazy": cfg},
	}
}

// lazyDialer replaces connectServerFunc with scripted connections and records
// every dial and the moment each transport is closed.
type lazyDialer struct {
	mu     sync.Mutex
	closed []chan struct{}
	err    error
	gate   chan struct{} // when set, dial blocks until it is closed
	onDial func(n int)
}

func (d *lazyDialer) install(t *testing.T) {
	t.Helper()
	original := connectServerFunc
	t.Cleanup(func() { connectServerFunc = original })
	connectServerFunc = func(_ context.Context, _ string, cfg config.MCPServerConfig) (*ServerConnection, error) {
		d.mu.Lock()
		d.closed = append(d.closed, make(chan struct{}))
		n := len(d.closed)
		closed, err, gate, onDial := d.closed[n-1], d.err, d.gate, d.onDial
		d.mu.Unlock()

		if gate != nil {
			<-gate
		}
		if onDial != nil {
			onDial(n)
		}
		if err != nil {
			return nil, err
		}
		conn, transport, connErr := newScriptedServerConnection(
			"session",
			&sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "ok"}}},
			nil,
		)
		if connErr != nil {
			return nil, connErr
		}
		transport.onClose = func() { close(closed) }
		conn.Config = cfg
		return conn, nil
	}
}

func (d *lazyDialer) dials() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.closed)
}

func (d *lazyDialer) waitClosed(t *testing.T, n int) {
	t.Helper()
	d.mu.Lock()
	ch := d.closed[n-1]
	d.mu.Unlock()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("transport #%d was not closed", n)
	}
}

func lazyStatus(t *testing.T, m *Manager) ConnectionState {
	t.Helper()
	return m.GetServerStatuses()["lazy"].State
}

func TestToolCacheRoundTrip(t *testing.T) {
	m := NewManager(WithLazyServers(t.TempDir()))
	cfg := lazyTestConfig(0)

	// Decode the way the SDK does for tools/list, so the cached shape is the
	// live shape.
	var live []*sdkmcp.Tool
	raw := `[{"name":"read","description":"d","inputSchema":{"type":"object"},` +
		`"annotations":{"readOnlyHint":true},"_meta":{}}]`
	if err := json.Unmarshal([]byte(raw), &live); err != nil {
		t.Fatal(err)
	}
	if got := m.loadToolCache("lazy", cfg); got != nil {
		t.Fatalf("cache hit before any write: %v", got)
	}

	m.saveToolCache("lazy", &ServerConnection{Config: cfg, Tools: live})
	got := m.loadToolCache("lazy", cfg)
	if len(got) != 1 || got[0].Name != "read" {
		t.Fatalf("loadToolCache = %#v", got)
	}
	if _, ok := got[0].InputSchema.(map[string]any); !ok {
		t.Fatalf("InputSchema = %T, want map[string]any", got[0].InputSchema)
	}
	if !mcpToolIsReadOnly(&ServerConnection{Tools: got}, "read") {
		t.Fatal("ReadOnlyHint lost in the cache round trip")
	}

	path := m.toolCachePath("lazy", cfg)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	m.saveToolCache("lazy", &ServerConnection{Config: cfg, Tools: live})
	if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(old) {
		t.Fatalf("unchanged tools rewrote the cache file (err=%v)", err)
	}

	changed := cfg
	changed.Args = []string{"--other"}
	if m.toolCachePath("lazy", changed) == path {
		t.Fatal("cache key ignores args")
	}

	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if m.loadToolCache("lazy", cfg) != nil {
		t.Fatal("corrupt cache file must be a miss")
	}
	if err := os.WriteFile(path, []byte("[null]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if m.loadToolCache("lazy", cfg) != nil {
		t.Fatal("cache with a null tool must be a miss")
	}
}

func TestIdleDurationClampsInsteadOfOverflowing(t *testing.T) {
	if got := idleDuration(90); got != 90*time.Second {
		t.Fatalf("idleDuration(90) = %v", got)
	}
	// math.MaxInt seconds overflows a Duration on 64-bit builds.
	if got := idleDuration(math.MaxInt); got <= 24*time.Hour*365 {
		t.Fatalf("idleDuration(MaxInt) = %v, want a huge positive timeout", got)
	}
}

// A server that lists its tools in a different order on each start has not
// changed; rewriting the cache would wear flash for nothing.
func TestToolCacheIgnoresToolOrder(t *testing.T) {
	m := NewManager(WithLazyServers(t.TempDir()))
	cfg := lazyTestConfig(0)
	a := &sdkmcp.Tool{Name: "a", InputSchema: map[string]any{"type": "object"}}
	b := &sdkmcp.Tool{Name: "b", InputSchema: map[string]any{"type": "object"}}

	m.saveToolCache("lazy", &ServerConnection{Config: cfg, Tools: []*sdkmcp.Tool{b, a}})
	path := m.toolCachePath("lazy", cfg)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	m.saveToolCache("lazy", &ServerConnection{Config: cfg, Tools: []*sdkmcp.Tool{a, b}})
	if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(old) {
		t.Fatalf("reordered tools rewrote the cache file (err=%v)", err)
	}
	if got := m.loadToolCache("lazy", cfg); len(got) != 2 || got[0].Name != "a" {
		t.Fatalf("cached tools = %#v, want sorted by name", got)
	}
}

// The cache write after a start on the call path happens in the background and
// is joined by Close.
func TestCallToolRefreshesToolCacheInBackground(t *testing.T) {
	d := &lazyDialer{}
	d.install(t)
	dir := t.TempDir()
	cfg := lazyTestConfig(0)
	m := NewManager(WithLazyServers(dir))
	m.saveToolCache("lazy", &ServerConnection{
		Config: cfg,
		Tools:  []*sdkmcp.Tool{{Name: "old", InputSchema: map[string]any{"type": "object"}}},
	})
	if err := m.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(cfg), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CallTool(context.Background(), "lazy", "echo", nil); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil { // joins the background write
		t.Fatal(err)
	}
	if got := m.loadToolCache("lazy", cfg); len(got) != 1 || got[0].Name != "echo" {
		t.Fatalf("cache after start = %#v, want the live tool list", got)
	}
}

// Cache files of removed servers and of servers whose process-defining config
// changed (a rotated API key in env) must not pile up on flash.
func TestLoadFromMCPConfigPrunesStaleToolCaches(t *testing.T) {
	dir := t.TempDir()
	cfg := lazyTestConfig(0)
	tools := []*sdkmcp.Tool{{Name: "echo", InputSchema: map[string]any{"type": "object"}}}
	seed := NewManager(WithLazyServers(dir))
	seed.saveToolCache("lazy", &ServerConnection{Config: cfg, Tools: tools})
	current := seed.toolCachePath("lazy", cfg)

	rotated := cfg
	rotated.Env = map[string]string{"API_KEY": "old"}
	seed.saveToolCache("lazy", &ServerConnection{Config: rotated, Tools: tools})
	removed := seed.toolCachePath("lazy", rotated)
	if removed == current {
		t.Fatal("env does not change the cache key")
	}
	seed.saveToolCache("gone", &ServerConnection{Config: cfg, Tools: tools})
	gone := seed.toolCachePath("gone", cfg)

	unrelated := filepath.Join(dir, "notes.json") // not a cache file name
	if err := os.WriteFile(unrelated, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	m := NewManager(WithLazyServers(dir))
	if err := m.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(cfg), ""); err != nil {
		t.Fatal(err)
	}
	for path, wantKept := range map[string]bool{current: true, unrelated: true, removed: false, gone: false} {
		_, err := os.Stat(path)
		if kept := err == nil; kept != wantKept {
			t.Fatalf("%s kept = %v, want %v", filepath.Base(path), kept, wantKept)
		}
	}
}

func TestLoadFromMCPConfigLazyServesFromCacheWithoutDialing(t *testing.T) {
	dir := t.TempDir()
	cfg := lazyTestConfig(0)
	seed := NewManager(WithLazyServers(dir))
	seed.saveToolCache("lazy", &ServerConnection{
		Config: cfg,
		Tools:  []*sdkmcp.Tool{{Name: "echo", InputSchema: map[string]any{"type": "object"}}},
	})

	original := connectServerFunc
	t.Cleanup(func() { connectServerFunc = original })
	connectServerFunc = func(context.Context, string, config.MCPServerConfig) (*ServerConnection, error) {
		t.Fatal("lazy server with a cache must not be dialed at startup")
		return nil, nil
	}

	m := NewManager(WithLazyServers(dir))
	if err := m.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(cfg), ""); err != nil {
		t.Fatalf("LoadFromMCPConfig() = %v", err)
	}
	conn, ok := m.GetServer("lazy")
	if !ok || conn.Session != nil || len(conn.Tools) != 1 {
		t.Fatalf("placeholder = %#v, ok=%v", conn, ok)
	}
	if got := lazyStatus(t, m); got != ConnectionIdle {
		t.Fatalf("status = %q, want idle", got)
	}

	// Without the option the same config is eager: lazy is ignored.
	connectServerFunc = original
	d := &lazyDialer{}
	d.install(t)
	eager := NewManager()
	if err := eager.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(cfg), ""); err != nil {
		t.Fatal(err)
	}
	if d.dials() != 1 || lazyStatus(t, eager) != ConnectionConnected {
		t.Fatalf("eager manager: dials=%d status=%q", d.dials(), lazyStatus(t, eager))
	}
}

func TestLoadFromMCPConfigLazyCacheMissDiscoversOnceThenParks(t *testing.T) {
	d := &lazyDialer{}
	d.install(t)
	dir := t.TempDir()
	cfg := lazyTestConfig(0)

	m := NewManager(WithLazyServers(dir))
	if err := m.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(cfg), ""); err != nil {
		t.Fatal(err)
	}
	if d.dials() != 1 {
		t.Fatalf("dials = %d, want 1", d.dials())
	}
	d.waitClosed(t, 1)
	conn, _ := m.GetServer("lazy")
	if conn.Session != nil || lazyStatus(t, m) != ConnectionIdle {
		t.Fatalf("not parked: session=%v status=%q", conn.Session, lazyStatus(t, m))
	}
	if entries, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(entries) != 1 {
		t.Fatalf("cache files = %v, want 1", entries)
	}
}

// Without a cache the next start would need another discovery dial, so parking
// would only add a spawn and a stop to every start.
func TestLoadFromMCPConfigLazyKeepsServerRunningWhenCacheCannotBeWritten(t *testing.T) {
	d := &lazyDialer{}
	d.install(t)
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m := NewManager(WithLazyServers(filepath.Join(blocker, "mcp"))) // cannot be created under a file
	t.Cleanup(func() { _ = m.Close() })

	if err := m.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(lazyTestConfig(0)), ""); err != nil {
		t.Fatal(err)
	}
	conn, _ := m.GetServer("lazy")
	if conn.Session == nil || lazyStatus(t, m) != ConnectionConnected {
		t.Fatalf("server was parked without a cache: session=%v status=%q", conn.Session, lazyStatus(t, m))
	}
}

func TestCallToolStartsLazyServerOnFirstCall(t *testing.T) {
	gate := make(chan struct{})
	d := &lazyDialer{}
	d.install(t)
	cfg := lazyTestConfig(0)
	m := NewManager(WithLazyServers(t.TempDir()))
	if err := m.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(cfg), ""); err != nil {
		t.Fatal(err)
	}
	placeholder, _ := m.GetServer("lazy")
	d.mu.Lock()
	d.gate = gate
	d.mu.Unlock()

	const callers = 3
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := m.CallTool(context.Background(), "lazy", "echo", nil)
			errs <- err
		}()
	}
	// Release only after every caller holds the placeholder.
	deadline := time.Now().Add(5 * time.Second)
	for placeholder.inflight.Load() < callers && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("CallTool() = %v", err)
		}
	}
	if d.dials() != 2 { // discovery + one start for all callers
		t.Fatalf("dials = %d, want 2", d.dials())
	}
	if got := lazyStatus(t, m); got != ConnectionConnected {
		t.Fatalf("status = %q, want connected", got)
	}
}

func TestCallToolLazyStartFailureKeepsPlaceholder(t *testing.T) {
	d := &lazyDialer{}
	d.install(t)
	m := NewManager(WithLazyServers(t.TempDir()))
	if err := m.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(lazyTestConfig(0)), ""); err != nil {
		t.Fatal(err)
	}

	d.mu.Lock()
	d.err = errors.New("spawn failed")
	d.mu.Unlock()
	if _, err := m.CallTool(context.Background(), "lazy", "echo", nil); err == nil {
		t.Fatal("CallTool() succeeded with a failing server")
	}
	if got := lazyStatus(t, m); got != ConnectionError {
		t.Fatalf("status = %q, want error", got)
	}

	d.mu.Lock()
	d.err = nil
	d.mu.Unlock()
	if _, err := m.CallTool(context.Background(), "lazy", "echo", nil); err != nil {
		t.Fatalf("retry CallTool() = %v", err)
	}
	if d.dials() != 3 {
		t.Fatalf("dials = %d, want 3", d.dials())
	}
}

func TestLazyServerParksAfterIdleTimeout(t *testing.T) {
	originalUnit := idleTimeoutUnit
	idleTimeoutUnit = time.Millisecond
	t.Cleanup(func() { idleTimeoutUnit = originalUnit })

	d := &lazyDialer{}
	d.install(t)
	m := NewManager(WithLazyServers(t.TempDir()))
	if err := m.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(lazyTestConfig(50)), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CallTool(context.Background(), "lazy", "echo", nil); err != nil {
		t.Fatal(err)
	}
	d.waitClosed(t, 2) // the started process stops by itself

	deadline := time.Now().Add(5 * time.Second)
	for lazyStatus(t, m) != ConnectionIdle && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	conn, _ := m.GetServer("lazy")
	if conn.Session != nil || lazyStatus(t, m) != ConnectionIdle {
		t.Fatalf("not parked: status=%q", lazyStatus(t, m))
	}
	if _, err := m.CallTool(context.Background(), "lazy", "echo", nil); err != nil {
		t.Fatalf("call after park = %v", err)
	}
	if d.dials() != 3 {
		t.Fatalf("dials = %d, want 3", d.dials())
	}
}

// A call that outlives a manual reconnect finishes after closeReplacedConnection
// stopped the old timer; it must not revive it.
func TestTouchIdleDoesNotReviveStoppedTimer(t *testing.T) {
	d := &lazyDialer{}
	d.install(t)
	m := NewManager(WithLazyServers(t.TempDir()))
	if err := m.ConnectServer(context.Background(), "lazy", lazyTestConfig(3600)); err != nil {
		t.Fatal(err)
	}
	conn, _ := m.GetServer("lazy")
	if conn.idle == nil {
		t.Fatal("live lazy connection has no idle timer")
	}

	closeReplacedConnection(conn)
	conn.touchIdle()
	if conn.idle.Stop() {
		t.Fatal("touchIdle re-armed the timer of a replaced connection")
	}
}

// Subscribers see a lazy server leave the connected state, so their view of
// liveness matches the dashboard's idle state.
func TestParkPublishesIdleEvent(t *testing.T) {
	d := &lazyDialer{}
	d.install(t)
	eventBus := runtimeevents.NewBus()
	defer func() { _ = eventBus.Close() }()
	_, eventsCh, err := eventBus.Channel().OfKind(runtimeevents.KindMCPServerIdle).
		SubscribeChan(t.Context(), runtimeevents.SubscribeOptions{Name: "mcp-idle", Buffer: 2})
	if err != nil {
		t.Fatal(err)
	}

	m := NewManager(WithLazyServers(t.TempDir()), WithRuntimeEvents(eventBus))
	if err := m.ConnectServer(context.Background(), "lazy", lazyTestConfig(0)); err != nil {
		t.Fatal(err)
	}
	conn, _ := m.GetServer("lazy")
	m.park("lazy", conn)

	idle := receiveMCPRuntimeEvent(t, eventsCh)
	if idle.Kind != runtimeevents.KindMCPServerIdle || idle.Source.Name != "lazy" ||
		idle.Severity != runtimeevents.SeverityInfo || idle.Attrs["tool_count"] != 1 {
		t.Fatalf("idle event = %+v", idle)
	}
}

// A lazy process that dies while idle must leave a placeholder behind, so the
// next call starts a fresh one instead of failing on the dead session.
func TestLazyServerCrashLeavesPlaceholder(t *testing.T) {
	d := &lazyDialer{}
	d.install(t)
	m := NewManager(WithLazyServers(t.TempDir()))
	t.Cleanup(func() { _ = m.Close() })
	if err := m.ConnectServer(context.Background(), "lazy", lazyTestConfig(0)); err != nil {
		t.Fatal(err)
	}
	live, _ := m.GetServer("lazy")
	_ = live.Session.Close() // the process ends without going through park

	deadline := time.Now().Add(5 * time.Second)
	for lazyStatus(t, m) != ConnectionIdle && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	conn, _ := m.GetServer("lazy")
	if lazyStatus(t, m) != ConnectionIdle || conn.Session != nil || len(conn.Tools) == 0 {
		t.Fatalf("not a placeholder: status=%q session=%v", lazyStatus(t, m), conn.Session)
	}
	if _, err := m.CallTool(context.Background(), "lazy", "echo", nil); err != nil {
		t.Fatalf("CallTool() after crash = %v", err)
	}
	if d.dials() != 2 {
		t.Fatalf("dials = %d, want 2", d.dials())
	}
}

// A reconnect holds a pin without being a call, so nothing re-arms the timer
// when it fails; the refused park has to.
func TestParkRearmsTimerWhileConnectionIsPinned(t *testing.T) {
	originalUnit := idleTimeoutUnit
	idleTimeoutUnit = 5 * time.Millisecond
	t.Cleanup(func() { idleTimeoutUnit = originalUnit })

	d := &lazyDialer{}
	d.install(t)
	m := NewManager(WithLazyServers(t.TempDir()))
	if err := m.ConnectServer(context.Background(), "lazy", lazyTestConfig(1)); err != nil {
		t.Fatal(err)
	}
	conn, _ := m.GetServer("lazy")

	conn.inflight.Add(1)
	time.Sleep(40 * time.Millisecond) // several timer periods, every park refused
	if current, _ := m.GetServer("lazy"); current != conn {
		t.Fatal("park stopped a pinned server")
	}
	conn.inflight.Add(-1) // pin dropped, no call finished, nothing touches the timer
	d.waitClosed(t, 1)
}

func TestParkRespectsInflightAndClose(t *testing.T) {
	d := &lazyDialer{}
	d.install(t)
	cfg := lazyTestConfig(0)
	m := NewManager(WithLazyServers(t.TempDir()))
	if err := m.ConnectServer(context.Background(), "lazy", cfg); err != nil {
		t.Fatal(err)
	}
	conn, _ := m.GetServer("lazy")

	conn.inflight.Add(1)
	m.park("lazy", conn)
	if current, _ := m.GetServer("lazy"); current != conn || conn.Session == nil {
		t.Fatal("park stopped a server with a call in flight")
	}
	conn.inflight.Add(-1)
	m.park("lazy", conn)
	if current, _ := m.GetServer("lazy"); current == conn || current.Session != nil {
		t.Fatal("park did not stop the idle server")
	}

	if err := m.ConnectServer(context.Background(), "lazy", cfg); err != nil {
		t.Fatal(err)
	}
	live, _ := m.GetServer("lazy")
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m.park("lazy", live)
	if got := lazyStatus(t, m); got == ConnectionIdle {
		t.Fatal("park changed status after Close")
	}
}

func TestCallToolRetriesWhenPlaceholderIsReplacedDuringStart(t *testing.T) {
	d := &lazyDialer{}
	d.install(t)
	cfg := lazyTestConfig(0)
	m := NewManager(WithLazyServers(t.TempDir()))
	if err := m.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(cfg), ""); err != nil {
		t.Fatal(err)
	}
	placeholder, _ := m.GetServer("lazy")

	// While the first start dials, an idle stop installs a newer placeholder:
	// reconnectServer then hands CallTool a placeholder, not a live session.
	d.mu.Lock()
	d.onDial = func(n int) {
		if n != 2 {
			return
		}
		m.mu.Lock()
		m.servers["lazy"] = &ServerConnection{Config: cfg, Tools: placeholder.Tools}
		m.mu.Unlock()
	}
	d.mu.Unlock()

	if _, err := m.CallTool(context.Background(), "lazy", "echo", nil); err != nil {
		t.Fatalf("CallTool() = %v", err)
	}
	if d.dials() != 3 {
		t.Fatalf("dials = %d, want 3", d.dials())
	}
}

// Concurrent calls against a server whose idle timer fires constantly must all
// succeed: none may lose its connection to an idle stop mid-handoff.
func TestLazyConcurrentCallsSurviveAggressiveIdleStop(t *testing.T) {
	originalUnit := idleTimeoutUnit
	idleTimeoutUnit = 100 * time.Microsecond
	t.Cleanup(func() { idleTimeoutUnit = originalUnit })

	d := &lazyDialer{}
	d.install(t)
	m := NewManager(WithLazyServers(t.TempDir()))
	t.Cleanup(func() { _ = m.Close() })
	if err := m.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(lazyTestConfig(1)), ""); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				if _, err := m.CallTool(context.Background(), "lazy", "echo", nil); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("CallTool() = %v", err)
	}
}

// An idle stop that fires right after reconnectServer returns must not close the
// connection the caller is about to use.
func TestReconnectServerReturnsPinnedConnection(t *testing.T) {
	d := &lazyDialer{}
	d.install(t)
	m := NewManager(WithLazyServers(t.TempDir()))
	if err := m.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(lazyTestConfig(0)), ""); err != nil {
		t.Fatal(err)
	}
	placeholder, _ := m.GetServer("lazy")
	placeholder.inflight.Add(1)

	started, err := m.reconnectServer(context.Background(), "lazy", placeholder)
	if err != nil {
		t.Fatal(err)
	}
	m.park("lazy", started) // the idle timer firing in the handoff window
	if current, _ := m.GetServer("lazy"); current != started || started.Session == nil {
		t.Fatal("idle stop closed a connection reconnectServer had just handed out")
	}

	// A caller that lost the race to another start gets that connection pinned too.
	other, err := m.reconnectServer(context.Background(), "lazy", placeholder)
	if err != nil {
		t.Fatal(err)
	}
	if other != started || started.inflight.Load() != 2 {
		t.Fatalf("other = %p (want %p), inflight = %d (want 2)", other, started, started.inflight.Load())
	}
	other.release()
	started.release()
	placeholder.release()
}

func TestReconnectServerStartsIdleServer(t *testing.T) {
	d := &lazyDialer{}
	d.install(t)
	m := NewManager(WithLazyServers(t.TempDir()))
	if err := m.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(lazyTestConfig(0)), ""); err != nil {
		t.Fatal(err)
	}
	if err := m.ReconnectServer(context.Background(), "lazy"); err != nil {
		t.Fatalf("ReconnectServer() = %v", err)
	}
	conn, _ := m.GetServer("lazy")
	if conn.Session == nil || lazyStatus(t, m) != ConnectionConnected || len(conn.Tools) == 0 {
		t.Fatalf("not started: session=%v status=%q", conn.Session, lazyStatus(t, m))
	}
}

// The dial context lives as long as the session. It must not carry the starting
// call's values, but a canceled call still has to abort the dial.
func TestLazyStartDialsWithDetachedContext(t *testing.T) {
	d := &lazyDialer{}
	d.install(t)
	m := NewManager(WithLazyServers(t.TempDir()))
	if err := m.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(lazyTestConfig(0)), ""); err != nil {
		t.Fatal(err)
	}

	type turnKey struct{}
	callCtx, cancelCall := context.WithCancel(context.WithValue(context.Background(), turnKey{}, "turn"))
	defer cancelCall()
	inner := connectServerFunc
	var (
		leaked   any
		canceled bool
	)
	connectServerFunc = func(ctx context.Context, name string, cfg config.MCPServerConfig) (*ServerConnection, error) {
		leaked = ctx.Value(turnKey{})
		cancelCall()
		select {
		case <-ctx.Done():
			canceled = true
		case <-time.After(5 * time.Second):
		}
		return inner(context.Background(), name, cfg)
	}

	placeholder, _ := m.GetServer("lazy")
	placeholder.inflight.Add(1)
	if _, err := m.reconnectServer(callCtx, "lazy", placeholder); err != nil {
		t.Fatal(err)
	}
	if leaked != nil {
		t.Fatalf("dial context carries the call's values: %v", leaked)
	}
	if !canceled {
		t.Fatal("canceling the call did not cancel the dial context")
	}
}

// A manual reconnect that finds the server idle-stopped again after its redial
// must start it, not report success with a placeholder left behind.
func TestReconnectServerRestartsWhenPlaceholderIsReplacedDuringStart(t *testing.T) {
	d := &lazyDialer{}
	d.install(t)
	cfg := lazyTestConfig(0)
	m := NewManager(WithLazyServers(t.TempDir()))
	if err := m.LoadFromMCPConfig(context.Background(), lazyTestMCPConfig(cfg), ""); err != nil {
		t.Fatal(err)
	}
	placeholder, _ := m.GetServer("lazy")

	d.mu.Lock()
	d.onDial = func(n int) {
		if n != 2 {
			return
		}
		m.mu.Lock()
		m.servers["lazy"] = &ServerConnection{Config: cfg, Tools: placeholder.Tools}
		m.mu.Unlock()
	}
	d.mu.Unlock()

	if err := m.ReconnectServer(context.Background(), "lazy"); err != nil {
		t.Fatalf("ReconnectServer() = %v", err)
	}
	if conn, _ := m.GetServer("lazy"); conn.Session == nil {
		t.Fatal("ReconnectServer returned with the server still idle")
	}
}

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
