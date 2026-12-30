//go:build !no_seahorse && !mipsle && !netbsd && !(freebsd && arm)

package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/agent"
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/seahorse"
	"github.com/afjcjsbx/picoclaw/pkg/tokenizer"
)

func TestSeedSessionHistoryAndSeahorseBootstrap(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	t1 := time.Date(2023, 5, 8, 13, 56, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	conv := &Conversation{
		ID: "conv-test",
		Turns: []Turn{
			{
				Role:      "user",
				Speaker:   "Caroline",
				Text:      "Hello there",
				CreatedAt: t1,
				DateLabel: "1:56 pm on 8 May, 2023",
			},
			{Role: "assistant", Speaker: "Melanie", Text: "Hi!", CreatedAt: t2},
		},
		Questions: []Question{{ID: "q1", Text: "Hi?", GoldAnswer: "Hi!"}},
	}

	sessionKey, err := seedSessionHistory(workspace, conv)
	if err != nil {
		t.Fatalf("seedSessionHistory: %v", err)
	}
	if sessionKey == "" {
		t.Fatal("empty session key")
	}

	opts := evalOptions{
		budget:    4000,
		maxTokens: 512,
		answer:    LLMClientOptions{Model: "test-model", BaseURL: "http://127.0.0.1:1/v1", APIKey: "k"},
	}
	cfg := buildBenchConfig(workspace, modeSeahorse, opts)
	prov := &fakeProvider{resp: &providers.LLMResponse{Content: "ok"}}
	al := agent.NewAgentLoop(cfg, bus.NewMessageBus(), prov)
	al.Close()

	dbPath := filepath.Join(workspace, "sessions", "seahorse.db")
	engine, err := seahorse.NewEngine(seahorse.Config{DBPath: dbPath}, nil)
	if err != nil {
		t.Fatalf("reopen seahorse: %v", err)
	}
	defer engine.Close()

	store := engine.GetRetrieval().Store()
	row, err := store.GetConversationBySessionKey(ctx, sessionKey)
	if err != nil || row == nil {
		t.Fatalf("conversation lookup: row=%v err=%v", row, err)
	}
	msgs, err := store.GetMessages(ctx, row.ConversationID, 10, 0)
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("got %d messages, want 2", len(msgs))
	}
	if msgs[0].Role != "user" || msgs[1].Role != "assistant" {
		t.Errorf("roles = %q/%q, want user/assistant", msgs[0].Role, msgs[1].Role)
	}
	want0 := "[Session date: 1:56 pm on 8 May, 2023]\nCaroline: Hello there"
	if msgs[0].Content != want0 {
		t.Errorf("content[0] = %q, want %q", msgs[0].Content, want0)
	}
	if !msgs[0].CreatedAt.Equal(t1) {
		t.Errorf("CreatedAt[0] = %v, want %v", msgs[0].CreatedAt, t1)
	}
	if !msgs[1].CreatedAt.Equal(t2) {
		t.Errorf("CreatedAt[1] = %v, want %v", msgs[1].CreatedAt, t2)
	}
	for i, msg := range msgs {
		wantTokens := tokenizer.EstimateMessageTokensWithOptions(
			providers.Message{Role: msg.Role, Content: msg.Content},
			tokenizer.EstimateOptions{IncludeReasoning: true},
		)
		if msg.TokenCount != wantTokens {
			t.Errorf("msg[%d] TokenCount = %d, want %d (tokenizer estimate)", i, msg.TokenCount, wantTokens)
		}
		if msg.TokenCount == 0 {
			t.Errorf("msg[%d] TokenCount = 0", i)
		}
	}
}
