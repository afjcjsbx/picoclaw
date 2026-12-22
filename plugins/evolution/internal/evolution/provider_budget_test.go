package evolution_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/afjcjsbx/picoclaw/plugins/evolution/internal/evolution"
)

type budgetProvider struct {
	mu           sync.Mutex
	calls        int
	lastMessages []evolution.Message
	started      chan struct{}
	release      chan struct{}
	startOnce    sync.Once
}

func (p *budgetProvider) Chat(
	_ context.Context,
	messages []evolution.Message,
	_ string,
	_ float64,
) (string, error) {
	p.mu.Lock()
	p.calls++
	p.lastMessages = append([]evolution.Message(nil), messages...)
	p.mu.Unlock()
	if p.started != nil {
		p.startOnce.Do(func() { close(p.started) })
	}
	if p.release != nil {
		<-p.release
	}
	return `{"ok":true}`, nil
}

func (p *budgetProvider) GetDefaultModel() string { return "test-model" }

func (p *budgetProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func TestBoundedProvider_TruncatesLargeInput(t *testing.T) {
	inner := &budgetProvider{}
	provider := evolution.NewBoundedProvider(inner, evolution.Config{
		MaxInputChars: 80,
		SkipWhenBusy:  false,
	})

	_, err := provider.Chat(context.Background(), []evolution.Message{
		{Role: "system", Content: "short system prompt"},
		{Role: "user", Content: strings.Repeat("x", 400)},
	}, "test-model", 0)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if len(inner.lastMessages) != 2 {
		t.Fatalf("messages = %d", len(inner.lastMessages))
	}
	user := inner.lastMessages[1].Content
	if len(user) > 80 {
		t.Fatalf("user prompt length = %d, want <= 80", len(user))
	}
	if !strings.Contains(user, "truncated") {
		t.Fatalf("user prompt missing truncation marker: %q", user)
	}
}

func TestBoundedProvider_EnforcesRunBudget(t *testing.T) {
	inner := &budgetProvider{}
	provider := evolution.NewBoundedProvider(inner, evolution.Config{SkipWhenBusy: false})
	ctx := evolution.WithLLMRunBudget(context.Background(), 2)

	for i := 0; i < 2; i++ {
		if _, err := provider.Chat(
			ctx,
			[]evolution.Message{{Role: "user", Content: "hi"}},
			"m",
			0,
		); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if _, err := provider.Chat(
		ctx,
		[]evolution.Message{{Role: "user", Content: "hi"}},
		"m",
		0,
	); !errors.Is(err, evolution.ErrLLMBudgetExhausted) {
		t.Fatalf("third call error = %v, want ErrLLMBudgetExhausted", err)
	}
	if got := inner.callCount(); got != 2 {
		t.Fatalf("inner calls = %d, want 2", got)
	}
}

func TestBoundedProvider_UnlimitedWithoutBudget(t *testing.T) {
	inner := &budgetProvider{}
	provider := evolution.NewBoundedProvider(inner, evolution.Config{SkipWhenBusy: false})
	for i := 0; i < 5; i++ {
		if _, err := provider.Chat(
			context.Background(),
			[]evolution.Message{{Role: "user", Content: "hi"}},
			"m",
			0,
		); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if got := inner.callCount(); got != 5 {
		t.Fatalf("inner calls = %d, want 5", got)
	}
}

func TestBoundedProvider_SkipsWhileBusy(t *testing.T) {
	inner := &budgetProvider{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	provider := evolution.NewBoundedProvider(inner, evolution.Config{SkipWhenBusy: true})

	firstDone := make(chan error, 1)
	go func() {
		_, err := provider.Chat(
			context.Background(),
			[]evolution.Message{{Role: "user", Content: "first"}},
			"m",
			0,
		)
		firstDone <- err
	}()
	<-inner.started

	if _, err := provider.Chat(
		context.Background(),
		[]evolution.Message{{Role: "user", Content: "second"}},
		"m",
		0,
	); !errors.Is(err, evolution.ErrLLMBusy) {
		t.Fatalf("second call error = %v, want ErrLLMBusy", err)
	}

	close(inner.release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first call: %v", err)
	}
}
