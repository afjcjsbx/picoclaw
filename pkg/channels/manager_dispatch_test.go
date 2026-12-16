// PicoClaw - Ultra-lightweight personal AI agent
// Inspired by and based on nanobot: https://github.com/HKUDS/nanobot
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package channels

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
)

type dispatchTestChannel struct {
	mockChannel
	sendMessageFn func(ctx context.Context, msg bus.OutboundMessage) ([]string, error)
	sendMediaFn   func(ctx context.Context, msg bus.OutboundMediaMessage) ([]string, error)
}

func (c *dispatchTestChannel) Send(ctx context.Context, msg bus.OutboundMessage) ([]string, error) {
	if c.sendMessageFn != nil {
		return c.sendMessageFn(ctx, msg)
	}
	return nil, nil
}

func (c *dispatchTestChannel) SendMedia(ctx context.Context, msg bus.OutboundMediaMessage) ([]string, error) {
	if c.sendMediaFn != nil {
		return c.sendMediaFn(ctx, msg)
	}
	return nil, nil
}

func addStartedDispatchTestWorker(
	t *testing.T,
	m *Manager,
	ctx context.Context,
	name string,
	ch Channel,
	pendingLimit int,
) *channelWorker {
	t.Helper()

	w := newChannelWorker(ctx, name, ch, name)
	w.pendingOutbound = newPendingQueue[bus.OutboundMessage](pendingLimit)
	w.pendingMedia = newPendingQueue[bus.OutboundMediaMessage](pendingLimit)
	w.limiter = rate.NewLimiter(rate.Inf, 1)

	m.channels[name] = ch
	m.workers[name] = w
	m.startWorker(ctx, name, w)
	return w
}

func stopDispatchTestWorker(t *testing.T, w *channelWorker) {
	t.Helper()
	w.shutdown()
	w.pumpWG.Wait()

	for _, wait := range []chan struct{}{w.done, w.mediaDone} {
		select {
		case <-wait:
		case <-time.After(2 * time.Second):
			t.Fatal("worker goroutine did not stop")
		}
	}
}

func publishOutboundTest(t *testing.T, m *Manager, msg bus.OutboundMessage) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := m.bus.PublishOutbound(ctx, testOutboundMessage(msg)); err != nil {
		t.Fatalf("PublishOutbound() error = %v", err)
	}
}

func publishOutboundMediaTest(t *testing.T, m *Manager, msg bus.OutboundMediaMessage) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := m.bus.PublishOutboundMedia(ctx, testOutboundMediaMessage(msg)); err != nil {
		t.Fatalf("PublishOutboundMedia() error = %v", err)
	}
}

func TestDispatchOutbound_IsolatesSaturatedChannel(t *testing.T) {
	eventBus := runtimeevents.NewBus()
	defer func() {
		if err := eventBus.Close(); err != nil {
			t.Errorf("eventBus.Close() error = %v", err)
		}
	}()
	_, failedEvents, err := eventBus.Channel().OfKind(
		runtimeevents.KindChannelMessageOutboundFailed,
	).SubscribeChan(t.Context(), runtimeevents.SubscribeOptions{
		Name:   "dispatch-drop-test",
		Buffer: 32,
	})
	if err != nil {
		t.Fatalf("SubscribeChan() error = %v", err)
	}

	m := newTestManager()
	m.runtimeEvents = eventBus
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() { close(releaseSlow) })
	}

	slowCh := &dispatchTestChannel{
		sendMessageFn: func(context.Context, bus.OutboundMessage) ([]string, error) {
			select {
			case <-slowStarted:
			default:
				close(slowStarted)
			}
			<-releaseSlow
			return nil, nil
		},
	}
	healthyReceived := make(chan string, 1)
	healthyCh := &dispatchTestChannel{
		sendMessageFn: func(_ context.Context, msg bus.OutboundMessage) ([]string, error) {
			healthyReceived <- msg.Content
			return nil, nil
		},
	}

	slowW := addStartedDispatchTestWorker(t, m, ctx, "slow", slowCh, 2)
	healthyW := addStartedDispatchTestWorker(t, m, ctx, "healthy", healthyCh, 2)
	defer func() {
		release()
		cancel()
		stopDispatchTestWorker(t, slowW)
		stopDispatchTestWorker(t, healthyW)
	}()

	dispatchDone := make(chan struct{})
	go func() {
		defer close(dispatchDone)
		m.dispatchOutbound(ctx)
	}()

	publishOutboundTest(t, m, bus.OutboundMessage{Channel: "slow", ChatID: "1", Content: "blocker"})
	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("slow channel worker did not start sending")
	}

	// Fill the worker queue (16), the per-channel pending queue (2), and
	// overflow the destination so the dispatcher must drop instead of block.
	for i := range 25 {
		publishOutboundTest(t, m, bus.OutboundMessage{
			Channel: "slow",
			ChatID:  "1",
			Content: "slow-" + string(rune('a'+i%26)),
		})
	}

	publishOutboundTest(t, m, bus.OutboundMessage{Channel: "healthy", ChatID: "2", Content: "healthy"})
	select {
	case got := <-healthyReceived:
		if got != "healthy" {
			t.Fatalf("healthy channel received %q, want %q", got, "healthy")
		}
	case <-time.After(time.Second):
		t.Fatal("healthy channel was delayed behind saturated channel")
	}

	select {
	case evt := <-failedEvents:
		if evt.Kind != runtimeevents.KindChannelMessageOutboundFailed {
			t.Fatalf("drop event kind = %q", evt.Kind)
		}
		errText, _ := evt.Attrs["error"].(string)
		if !strings.Contains(errText, errPendingQueueFull.Error()) {
			t.Fatalf("drop event error = %q, want queue full", errText)
		}
		if evt.Attrs["reason"] != "queue_full" {
			t.Fatalf("drop event reason = %v, want queue_full", evt.Attrs["reason"])
		}
		if _, ok := evt.Attrs["retries"]; ok {
			t.Fatalf("drop event should not include retries: %#v", evt.Attrs)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected a dropped-message runtime event")
	}
}

func TestDispatchOutboundMedia_IsolatesSaturatedChannel(t *testing.T) {
	eventBus := runtimeevents.NewBus()
	defer func() {
		if err := eventBus.Close(); err != nil {
			t.Errorf("eventBus.Close() error = %v", err)
		}
	}()
	_, failedEvents, err := eventBus.Channel().OfKind(
		runtimeevents.KindChannelMessageOutboundFailed,
	).SubscribeChan(t.Context(), runtimeevents.SubscribeOptions{
		Name:   "dispatch-media-drop-test",
		Buffer: 32,
	})
	if err != nil {
		t.Fatalf("SubscribeChan() error = %v", err)
	}

	m := newTestManager()
	m.runtimeEvents = eventBus
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() { close(releaseSlow) })
	}

	slowCh := &dispatchTestChannel{
		sendMediaFn: func(context.Context, bus.OutboundMediaMessage) ([]string, error) {
			select {
			case <-slowStarted:
			default:
				close(slowStarted)
			}
			<-releaseSlow
			return nil, nil
		},
	}
	healthyReceived := make(chan string, 1)
	healthyCh := &dispatchTestChannel{
		sendMediaFn: func(_ context.Context, msg bus.OutboundMediaMessage) ([]string, error) {
			healthyReceived <- msg.Parts[0].Ref
			return nil, nil
		},
	}

	slowW := addStartedDispatchTestWorker(t, m, ctx, "slow", slowCh, 2)
	healthyW := addStartedDispatchTestWorker(t, m, ctx, "healthy", healthyCh, 2)
	defer func() {
		release()
		cancel()
		stopDispatchTestWorker(t, slowW)
		stopDispatchTestWorker(t, healthyW)
	}()

	go m.dispatchOutboundMedia(ctx)

	publishOutboundMediaTest(t, m, bus.OutboundMediaMessage{
		Channel: "slow",
		ChatID:  "1",
		Parts:   []bus.MediaPart{{Ref: "media://blocker"}},
	})
	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("slow media worker did not start sending")
	}

	for i := range 25 {
		publishOutboundMediaTest(t, m, bus.OutboundMediaMessage{
			Channel: "slow",
			ChatID:  "1",
			Parts:   []bus.MediaPart{{Ref: "media://slow-" + string(rune('a'+i%26))}},
		})
	}

	publishOutboundMediaTest(t, m, bus.OutboundMediaMessage{
		Channel: "healthy",
		ChatID:  "2",
		Parts:   []bus.MediaPart{{Ref: "media://healthy"}},
	})
	select {
	case got := <-healthyReceived:
		if got != "media://healthy" {
			t.Fatalf("healthy channel received %q, want %q", got, "media://healthy")
		}
	case <-time.After(time.Second):
		t.Fatal("healthy media channel was delayed behind saturated channel")
	}

	select {
	case evt := <-failedEvents:
		errText, _ := evt.Attrs["error"].(string)
		if !strings.Contains(errText, errPendingQueueFull.Error()) {
			t.Fatalf("media drop event error = %q, want queue full", errText)
		}
		if evt.Attrs["reason"] != "queue_full" {
			t.Fatalf("media drop event reason = %v, want queue_full", evt.Attrs["reason"])
		}
		if media, _ := evt.Attrs["media"].(bool); !media {
			t.Fatalf("media drop event media attr = %v, want true", evt.Attrs["media"])
		}
		if _, ok := evt.Attrs["retries"]; ok {
			t.Fatalf("media drop event should not include retries: %#v", evt.Attrs)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected a dropped media runtime event")
	}
}

func TestDispatchOutbound_PreservesPerChannelOrderWithPendingQueue(t *testing.T) {
	m := newTestManager()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started := make(chan struct{})
	release := make(chan struct{})
	var first sync.Once
	var mu sync.Mutex
	var received []string
	allReceived := make(chan struct{})

	ch := &dispatchTestChannel{
		sendMessageFn: func(_ context.Context, msg bus.OutboundMessage) ([]string, error) {
			first.Do(func() {
				close(started)
				<-release
			})
			mu.Lock()
			received = append(received, msg.Content)
			if len(received) == 10 {
				close(allReceived)
			}
			mu.Unlock()
			return nil, nil
		},
	}

	w := addStartedDispatchTestWorker(t, m, ctx, "ordered", ch, 16)
	defer func() {
		cancel()
		w.shutdown()
		w.pumpWG.Wait()
	}()

	go m.dispatchOutbound(ctx)

	publishOutboundTest(t, m, bus.OutboundMessage{Channel: "ordered", ChatID: "1", Content: "m0"})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("ordered channel worker did not start sending")
	}

	for i := 1; i < 10; i++ {
		publishOutboundTest(t, m, bus.OutboundMessage{
			Channel: "ordered",
			ChatID:  "1",
			Content: "m" + string(rune('0'+i)),
		})
	}
	close(release)

	select {
	case <-allReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ordered messages")
	}

	mu.Lock()
	defer mu.Unlock()
	for i, got := range received {
		want := "m" + string(rune('0'+i))
		if got != want {
			t.Fatalf("received[%d] = %q, want %q (order = %v)", i, got, want, received)
		}
	}
}

func TestShutdownReportsDroppedPendingMessages(t *testing.T) {
	eventBus := runtimeevents.NewBus()
	defer func() {
		if err := eventBus.Close(); err != nil {
			t.Errorf("eventBus.Close() error = %v", err)
		}
	}()
	_, failedEvents, err := eventBus.Channel().OfKind(
		runtimeevents.KindChannelMessageOutboundFailed,
	).SubscribeChan(t.Context(), runtimeevents.SubscribeOptions{
		Name:   "shutdown-drop-test",
		Buffer: 8,
	})
	if err != nil {
		t.Fatalf("SubscribeChan() error = %v", err)
	}

	m := newTestManager()
	m.runtimeEvents = eventBus
	ctx, cancel := context.WithCancel(context.Background())
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseWorker := func() {
		releaseOnce.Do(func() { close(release) })
	}

	messageStarted := make(chan struct{}, 1)
	mediaStarted := make(chan struct{}, 1)
	ch := &dispatchTestChannel{
		sendMessageFn: func(context.Context, bus.OutboundMessage) ([]string, error) {
			select {
			case messageStarted <- struct{}{}:
			default:
			}
			<-release
			return nil, nil
		},
		sendMediaFn: func(context.Context, bus.OutboundMediaMessage) ([]string, error) {
			select {
			case mediaStarted <- struct{}{}:
			default:
			}
			<-release
			return nil, nil
		},
	}

	w := addStartedDispatchTestWorker(t, m, ctx, "closing", ch, 4)
	defer func() {
		cancel()
		releaseWorker()
		stopDispatchTestWorker(t, w)
	}()

	if err := w.pendingOutbound.push(testOutboundMessage(bus.OutboundMessage{
		Channel: "closing",
		ChatID:  "1",
		Content: "blocker",
	})); err != nil {
		t.Fatalf("pending outbound push() error = %v", err)
	}
	select {
	case <-messageStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("outbound worker did not start sending")
	}
	if err := w.pendingMedia.push(testOutboundMediaMessage(bus.OutboundMediaMessage{
		Channel: "closing",
		ChatID:  "1",
		Parts:   []bus.MediaPart{{Ref: "media://blocker"}},
	})); err != nil {
		t.Fatalf("pending media push() error = %v", err)
	}
	select {
	case <-mediaStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("media worker did not start sending")
	}

	// Fill both worker queues so the pumps stay blocked on handoff.
	for range defaultChannelQueueSize {
		w.queue <- testOutboundMessage(bus.OutboundMessage{
			Channel: "closing",
			ChatID:  "1",
			Content: "queued",
		})
		w.mediaQueue <- testOutboundMediaMessage(bus.OutboundMediaMessage{
			Channel: "closing",
			ChatID:  "1",
			Parts:   []bus.MediaPart{{Ref: "media://queued"}},
		})
	}
	for _, content := range []string{"pending-1", "pending-2"} {
		if err := w.pendingOutbound.push(testOutboundMessage(bus.OutboundMessage{
			Channel: "closing",
			ChatID:  "1",
			Content: content,
		})); err != nil {
			t.Fatalf("pending outbound push() error = %v", err)
		}
	}
	if err := w.pendingMedia.push(testOutboundMediaMessage(bus.OutboundMediaMessage{
		Channel: "closing",
		ChatID:  "1",
		Parts:   []bus.MediaPart{{Ref: "media://pending"}},
	})); err != nil {
		t.Fatalf("pending media push() error = %v", err)
	}

	w.shutdown()
	w.pumpWG.Wait()

	gotOutbound := 0
	gotMedia := 0
	for range 3 {
		select {
		case evt := <-failedEvents:
			errText, _ := evt.Attrs["error"].(string)
			if !strings.Contains(errText, errPendingQueueClosed.Error()) {
				t.Fatalf("drop event error = %q, want worker stopping", errText)
			}
			if evt.Attrs["reason"] != "worker_stopping" {
				t.Fatalf("drop event reason = %v, want worker_stopping", evt.Attrs["reason"])
			}
			if media, _ := evt.Attrs["media"].(bool); media {
				gotMedia++
			} else {
				gotOutbound++
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for discarded-message runtime events")
		}
	}
	if gotOutbound != 2 || gotMedia != 1 {
		t.Fatalf("discard events = (outbound=%d, media=%d), want (2, 1)", gotOutbound, gotMedia)
	}
}

func TestWorkerPumpsExitOnShutdown(t *testing.T) {
	ch := &dispatchTestChannel{}
	ctx := context.Background()
	w := newChannelWorker(ctx, "pump-test", ch, "pump-test")

	w.startPumps(ctx)

	if err := w.pendingOutbound.push(testOutboundMessage(bus.OutboundMessage{
		Channel: "pump-test",
		ChatID:  "1",
		Content: "queued",
	})); err != nil {
		t.Fatalf("push() error = %v", err)
	}

	w.shutdown()
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.pumpWG.Wait()
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("worker pumps did not exit after shutdown")
	}

	if err := w.pendingOutbound.push(bus.OutboundMessage{}); !errors.Is(err, errPendingQueueClosed) {
		t.Fatalf("push after shutdown error = %v, want errPendingQueueClosed", err)
	}
	if err := w.pendingMedia.push(bus.OutboundMediaMessage{}); !errors.Is(err, errPendingQueueClosed) {
		t.Fatalf("media push after shutdown error = %v, want errPendingQueueClosed", err)
	}
}
