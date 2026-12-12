package gateway

import (
	"context"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sipeed/picoclaw/pkg/config"
)

func TestGatewayReloadLoopCancelsRunningReloadOnSignal(t *testing.T) {
	t.Parallel()

	signals := make(chan os.Signal, 1)
	configChanges := make(chan *config.Config, 1)
	manualReloads := make(chan struct{})
	var reloading atomic.Bool

	started := make(chan struct{})
	canceled := make(chan struct{})
	loop := &gatewayReloadLoop{
		signals:       signals,
		configChanges: configChanges,
		manualReloads: manualReloads,
		reloading:     &reloading,
		reload: func(ctx context.Context, _ *config.Config) error {
			close(started)
			<-ctx.Done()
			close(canceled)
			return ctx.Err()
		},
	}

	done := make(chan struct{})
	go func() {
		loop.run(context.Background())
		close(done)
	}()

	configChanges <- &config.Config{}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("reload did not start")
	}

	signals <- syscall.SIGTERM
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("reload loop did not return after SIGTERM")
	}

	select {
	case <-canceled:
	default:
		t.Fatal("running reload context was not canceled before shutdown")
	}
	if reloading.Load() {
		t.Fatal("reloading flag was not cleared")
	}
}

func TestGatewayReloadLoopSkipsWatcherReloadWhileOneIsRunning(t *testing.T) {
	t.Parallel()

	signals := make(chan os.Signal, 1)
	configChanges := make(chan *config.Config, 1)
	manualReloads := make(chan struct{})
	var reloading atomic.Bool

	release := make(chan struct{})
	started := make(chan struct{}, 2)
	var calls atomic.Int32
	loop := &gatewayReloadLoop{
		signals:       signals,
		configChanges: configChanges,
		manualReloads: manualReloads,
		reloading:     &reloading,
		reload: func(context.Context, *config.Config) error {
			calls.Add(1)
			started <- struct{}{}
			<-release
			return nil
		},
	}

	done := make(chan struct{})
	go func() {
		loop.run(context.Background())
		close(done)
	}()

	configChanges <- &config.Config{}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first reload did not start")
	}

	configChanges <- &config.Config{}
	select {
	case <-started:
		t.Fatal("second watcher reload started while the first was still running")
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	deadline := time.Now().Add(time.Second)
	for reloading.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if calls.Load() != 1 {
		t.Fatalf("reload calls = %d, want 1", calls.Load())
	}

	signals <- syscall.SIGTERM
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("reload loop did not return after SIGTERM")
	}
}

func TestGatewayReloadLoopStartsManualReloadWithoutRecheckingFlag(t *testing.T) {
	t.Parallel()

	signals := make(chan os.Signal, 1)
	configChanges := make(chan *config.Config)
	manualReloads := make(chan struct{}, 1)
	var reloading atomic.Bool
	// reloadTrigger owns the flag for manual reloads.
	reloading.Store(true)

	called := make(chan struct{})
	loop := &gatewayReloadLoop{
		signals:       signals,
		configChanges: configChanges,
		manualReloads: manualReloads,
		reloading:     &reloading,
		reload: func(_ context.Context, cfg *config.Config) error {
			if cfg != nil {
				t.Errorf("manual reload received non-nil config")
			}
			close(called)
			return nil
		},
	}

	done := make(chan struct{})
	go func() {
		loop.run(context.Background())
		close(done)
	}()

	manualReloads <- struct{}{}
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("manual reload did not start")
	}

	deadline := time.Now().Add(time.Second)
	for reloading.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	signals <- syscall.SIGTERM
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("reload loop did not return after SIGTERM")
	}
}
