package channels

import (
	"context"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

const reloadTestChannel = "reload_unit_channel"

func newReloadTestConfig(t *testing.T, settings string, enabled bool) *config.Config {
	t.Helper()
	return newReloadTestConfigForType(t, reloadTestChannel, settings, enabled)
}

func newReloadTestConfigForType(t *testing.T, typeName, settings string, enabled bool) *config.Config {
	t.Helper()
	cfg := config.DefaultConfig()
	bc := &config.Channel{Enabled: enabled, Type: typeName}
	bc.SetName(reloadTestChannel)
	if settings != "" {
		bc.Settings = config.RawNode(settings)
	}
	cfg.Channels = config.ChannelsConfig{reloadTestChannel: bc}
	return cfg
}

// newUnstartedReloadTestManager builds a manager that has not been started, so
// it has no lifecycle context yet.
func newUnstartedReloadTestManager(t *testing.T, cfg *config.Config) *Manager {
	t.Helper()
	RegisterFactory(reloadTestChannel, func(
		_ string, _ string, _ *config.Config, _ *bus.MessageBus,
	) (Channel, error) {
		return &mockChannel{}, nil
	})

	m, err := NewManager(cfg, bus.NewMessageBus(), nil)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	m.mux = newDynamicServeMux()
	return m
}

func newReloadTestManager(t *testing.T, cfg *config.Config) *Manager {
	t.Helper()
	m := newUnstartedReloadTestManager(t, cfg)
	if err := m.StartAll(context.Background()); err != nil {
		t.Fatalf("StartAll() error = %v", err)
	}
	return m
}

func workerFor(t *testing.T, m *Manager, name string) *channelWorker {
	t.Helper()
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.workers[name]
}

func channelPresent(m *Manager, name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.channels[name]
	return ok
}

// eventually polls cond until it holds or the deadline passes. Retiring a
// channel finishes with a map update that happens after the worker's done
// channel closes, so tests must not assume it is visible at that point.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitWorkerRetired blocks until the reload cleanup goroutine has finished
// draining the given worker (its done channel is closed).
func waitWorkerRetired(t *testing.T, w *channelWorker) {
	t.Helper()
	if w == nil {
		return
	}
	select {
	case <-w.done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for retired worker goroutine to stop")
	}
}

// A reload that changes an existing channel's settings restarts that channel
// under the same name. The replacement must keep a working worker.
func TestReload_ChangedChannelKeepsWorker(t *testing.T) {
	m := newReloadTestManager(t, newReloadTestConfig(t, `{"v":1}`, true))

	oldWorker := workerFor(t, m, reloadTestChannel)
	if oldWorker == nil {
		t.Fatal("expected a worker after StartAll")
	}

	if err := m.Reload(context.Background(), newReloadTestConfig(t, `{"v":2}`, true)); err != nil {
		t.Fatalf("Reload() error = %v", err)
	}
	waitWorkerRetired(t, oldWorker)

	newWorker := workerFor(t, m, reloadTestChannel)
	if newWorker == nil {
		t.Fatal("channel lost its worker after a config-changing reload")
	}
	if newWorker == oldWorker {
		t.Fatal("worker was not replaced after a config-changing reload")
	}
	if !channelPresent(m, reloadTestChannel) {
		t.Fatal("channel missing after a config-changing reload")
	}

	if err := m.SendMessage(context.Background(), bus.OutboundMessage{
		Context: bus.InboundContext{Channel: reloadTestChannel},
		ChatID:  "1",
		Content: "hello",
	}); err != nil {
		t.Fatalf("SendMessage() after reload error = %v", err)
	}
}

// A reload that removes a channel must tear down both the channel and its worker.
func TestReload_RemovedChannelCleansUp(t *testing.T) {
	m := newReloadTestManager(t, newReloadTestConfig(t, `{"v":1}`, true))

	oldWorker := workerFor(t, m, reloadTestChannel)
	if oldWorker == nil {
		t.Fatal("expected a worker after StartAll")
	}

	if err := m.Reload(context.Background(), newReloadTestConfig(t, `{"v":1}`, false)); err != nil {
		t.Fatalf("Reload() error = %v", err)
	}
	waitWorkerRetired(t, oldWorker)

	eventually(t, "channel removal after a reload disabling it", func() bool {
		return !channelPresent(m, reloadTestChannel)
	})
	eventually(t, "worker removal after a reload disabling its channel", func() bool {
		return workerFor(t, m, reloadTestChannel) == nil
	})
}

// Draining a retired worker can take as long as its send retries. It must not
// hold m.mu meanwhile, or the outbound dispatchers (which take m.mu.RLock for
// every message) stall for every other channel.
func TestRetireChannelInstance_DoesNotHoldLockWhileDraining(t *testing.T) {
	m := newReloadTestManager(t, newReloadTestConfig(t, `{"v":1}`, true))

	slow := &channelWorker{
		done:      make(chan struct{}),
		mediaDone: make(chan struct{}),
		stop:      make(chan struct{}),
	}
	retired := make(chan struct{})
	go func() {
		defer close(retired)
		m.retireChannelInstance("slow_channel", nil, slow)
	}()

	// shutdown() closes stop right before the drain wait, so once stop is closed
	// the retire goroutine is blocked waiting for the worker to drain.
	select {
	case <-slow.stop:
	case <-time.After(2 * time.Second):
		t.Fatal("retireChannelInstance did not start draining the worker")
	}

	// The worker is still draining: the manager lock must be free.
	locked := make(chan struct{})
	go func() {
		m.mu.RLock()
		m.mu.RUnlock()
		close(locked)
	}()
	select {
	case <-locked:
	case <-time.After(2 * time.Second):
		t.Fatal("retireChannelInstance holds m.mu while waiting for the worker to drain")
	}

	select {
	case <-retired:
		t.Fatal("retireChannelInstance returned before the worker finished draining")
	default:
	}

	close(slow.done)
	close(slow.mediaDone)
	select {
	case <-retired:
	case <-time.After(2 * time.Second):
		t.Fatal("retireChannelInstance did not return after the worker drained")
	}
}

// A worker whose Send never returns must not keep retirement blocked forever:
// the drain deadline cancels the worker and releases the cleanup goroutine.
func TestRetireChannelInstance_BoundsDrainWait(t *testing.T) {
	previous := channelDrainTimeout
	channelDrainTimeout = 50 * time.Millisecond
	t.Cleanup(func() { channelDrainTimeout = previous })

	m := newTestManager()
	canceled := make(chan struct{})
	slow := &channelWorker{
		done:      make(chan struct{}),
		mediaDone: make(chan struct{}),
		stop:      make(chan struct{}),
		cancel:    func() { close(canceled) },
	}
	m.workers["slow_channel"] = slow

	retired := make(chan struct{})
	go func() {
		defer close(retired)
		m.retireChannelInstance("slow_channel", nil, slow)
	}()

	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("retirement did not cancel a worker that exceeded the drain deadline")
	}
	select {
	case <-retired:
	case <-time.After(2 * time.Second):
		t.Fatal("retirement did not return after the drain deadline")
	}
	if workerFor(t, m, "slow_channel") != nil {
		t.Fatal("retired worker was not removed from the manager")
	}
}

// When the manager has no lifecycle context (never started, or after StopAll),
// a reload creates one. It must not be derived from the caller's context: for a
// reload triggered over HTTP that context ends with the request and would take
// every new worker down with it.
func TestReload_LifecycleContextOutlivesCallerContext(t *testing.T) {
	m := newUnstartedReloadTestManager(t, newReloadTestConfig(t, `{"v":1}`, true))

	callerCtx, cancel := context.WithCancel(context.Background())
	if err := m.Reload(callerCtx, newReloadTestConfig(t, `{"v":2}`, true)); err != nil {
		t.Fatalf("Reload() error = %v", err)
	}
	t.Cleanup(func() { _ = m.StopAll(context.Background()) })

	worker := workerFor(t, m, reloadTestChannel)
	if worker == nil {
		t.Fatal("expected a worker after Reload")
	}

	cancel()
	select {
	case <-worker.done:
		t.Fatal("worker stopped when the Reload caller's context was canceled")
	case <-time.After(200 * time.Millisecond):
	}
}

// A reload that does not touch the channel must keep the very same worker.
func TestReload_UnchangedChannelKeepsSameWorker(t *testing.T) {
	m := newReloadTestManager(t, newReloadTestConfig(t, `{"v":1}`, true))

	oldWorker := workerFor(t, m, reloadTestChannel)
	if oldWorker == nil {
		t.Fatal("expected a worker after StartAll")
	}

	if err := m.Reload(context.Background(), newReloadTestConfig(t, `{"v":1}`, true)); err != nil {
		t.Fatalf("Reload() error = %v", err)
	}

	// Retiring happens asynchronously after Reload returns and there is no event
	// to wait for when nothing is retired, so give a wrongly scheduled
	// retirement a window to show up. This can only hide a bug, never flake.
	select {
	case <-oldWorker.done:
		t.Fatal("unchanged channel worker was retired by a reload")
	case <-time.After(100 * time.Millisecond):
	}

	if got := workerFor(t, m, reloadTestChannel); got != oldWorker {
		t.Fatalf("unchanged channel worker was replaced: got %p want %p", got, oldWorker)
	}
}

// An enabled channel that fails its readiness check never reaches m.channels:
// initChannels skips it. A reload that changes that channel must skip it too
// instead of dereferencing a nil Channel and panicking the gateway.
func TestReload_EnabledUnreadyChannelDoesNotPanic(t *testing.T) {
	m := newReloadTestManager(t, newReloadTestConfig(t, `{"v":1}`, true))
	t.Cleanup(func() { _ = m.StopAll(context.Background()) })

	cfg := newReloadTestConfig(t, `{"v":2}`, true)
	cfg.Channels["telegram"] = &config.Channel{
		Enabled:  true,
		Type:     config.ChannelTelegram,
		Settings: config.RawNode(`{"base_url":"https://telegram.invalid"}`),
	}

	if err := m.Reload(context.Background(), cfg); err != nil {
		t.Fatalf("Reload() error = %v", err)
	}
	if channelPresent(m, "telegram") {
		t.Fatal("unready telegram channel should not be registered")
	}
}

// A reload must reuse the manager lifecycle context so StopAll keeps owning
// every goroutine it may need to cancel; replacing it would orphan the previous
// cancel func on each reload.
func TestReload_ReusesLifecycleContext(t *testing.T) {
	m := newReloadTestManager(t, newReloadTestConfig(t, `{"v":1}`, true))

	m.mu.RLock()
	beforeCtx := m.dispatchCtx
	beforeTask := m.dispatchTask
	m.mu.RUnlock()
	if beforeCtx == nil || beforeTask == nil {
		t.Fatal("expected a lifecycle context after StartAll")
	}
	oldWorker := workerFor(t, m, reloadTestChannel)

	if err := m.Reload(context.Background(), newReloadTestConfig(t, `{"v":2}`, true)); err != nil {
		t.Fatalf("Reload() error = %v", err)
	}
	// Only Reload writes the lifecycle fields; waiting for the old worker to be
	// retired just lets the cleanup goroutine finish before the test ends.
	waitWorkerRetired(t, oldWorker)

	m.mu.RLock()
	afterCtx := m.dispatchCtx
	afterTask := m.dispatchTask
	m.mu.RUnlock()
	if afterCtx != beforeCtx {
		t.Fatal("reload replaced the lifecycle context")
	}
	if afterTask != beforeTask {
		t.Fatal("reload replaced the lifecycle dispatch task")
	}
}

// A reload that removes a channel must call Stop without holding m.mu, or a
// slow channel shutdown stalls outbound routing for every other channel.
func TestReload_DoesNotHoldLockWhileStoppingRemovedChannel(t *testing.T) {
	const typeName = "reload_blocking_stop"

	stopStarted := make(chan struct{}, 1)
	releaseStop := make(chan struct{})
	RegisterFactory(typeName, func(
		_ string, _ string, _ *config.Config, _ *bus.MessageBus,
	) (Channel, error) {
		return &mockChannel{
			stopFn: func(ctx context.Context) error {
				select {
				case stopStarted <- struct{}{}:
				default:
				}
				select {
				case <-releaseStop:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			},
		}, nil
	})

	cfg := newReloadTestConfigForType(t, typeName, "", true)
	m, err := NewManager(cfg, bus.NewMessageBus(), nil)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	m.mux = newDynamicServeMux()
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = m.StopAll(stopCtx)
	})

	disabled := newReloadTestConfigForType(t, typeName, "", false)
	reloaded := make(chan error, 1)
	go func() { reloaded <- m.Reload(context.Background(), disabled) }()

	select {
	case <-stopStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("Reload did not stop the removed channel")
	}

	locked := make(chan struct{})
	go func() {
		m.mu.RLock()
		m.mu.RUnlock()
		close(locked)
	}()
	select {
	case <-locked:
	case <-time.After(2 * time.Second):
		close(releaseStop)
		t.Fatal("Reload holds m.mu while stopping a removed channel")
	}

	close(releaseStop)
	select {
	case err := <-reloaded:
		if err != nil {
			t.Fatalf("Reload() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Reload did not return after the channel stopped")
	}
}

// A reload that adds a channel must call Start without holding m.mu, for the
// same reason as Stop: a slow handshake must not freeze the other channels.
func TestReload_DoesNotHoldLockWhileStartingAddedChannel(t *testing.T) {
	const typeName = "reload_blocking_start"

	startStarted := make(chan struct{}, 1)
	releaseStart := make(chan struct{})
	RegisterFactory(typeName, func(
		_ string, _ string, _ *config.Config, _ *bus.MessageBus,
	) (Channel, error) {
		return &mockChannel{
			startFn: func(ctx context.Context) error {
				select {
				case startStarted <- struct{}{}:
				default:
				}
				select {
				case <-releaseStart:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			},
		}, nil
	})

	disabled := newReloadTestConfigForType(t, typeName, "", false)
	m, err := NewManager(disabled, bus.NewMessageBus(), nil)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	m.mux = newDynamicServeMux()
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = m.StopAll(stopCtx)
	})

	enabled := newReloadTestConfigForType(t, typeName, "", true)
	reloaded := make(chan error, 1)
	go func() { reloaded <- m.Reload(context.Background(), enabled) }()

	select {
	case <-startStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("Reload did not start the added channel")
	}

	locked := make(chan struct{})
	go func() {
		m.mu.RLock()
		m.mu.RUnlock()
		close(locked)
	}()
	select {
	case <-locked:
	case <-time.After(2 * time.Second):
		close(releaseStart)
		t.Fatal("Reload holds m.mu while starting an added channel")
	}

	close(releaseStart)
	select {
	case err := <-reloaded:
		if err != nil {
			t.Fatalf("Reload() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Reload did not return after the channel started")
	}

	eventually(t, "worker for the added channel", func() bool {
		return workerFor(t, m, reloadTestChannel) != nil
	})
}
