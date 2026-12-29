package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/memory"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/session"
)

// benchmarkSessionKey is the explicit session key used inside each isolated
// benchmark workspace. It is the canonical main-session key for the implicit
// "main" agent, so the agent can resolve its owning scope metadata.
func benchmarkSessionKey() string {
	return session.BuildMainSessionKey("main")
}

// conversationMessages converts dataset turns into the provider messages that
// are written to the canonical JSONL session store. The agent loop's startup
// bootstrap then reconciles them into Seahorse: roles and CreatedAt timestamps
// are preserved, and Seahorse derives each Message.TokenCount through
// tokenizer.EstimateMessageTokens (via the agent's provider-aware estimator).
func conversationMessages(conv *Conversation) []providers.Message {
	msgs := make([]providers.Message, 0, len(conv.Turns))
	for _, t := range conv.Turns {
		content := t.Text
		if t.Speaker != "" {
			content = t.Speaker + ": " + t.Text
		}
		if t.DateLabel != "" {
			content = "[Session date: " + t.DateLabel + "]\n" + content
		}
		role := t.Role
		if role == "" {
			role = "user"
		}
		var createdAt *time.Time
		if !t.CreatedAt.IsZero() {
			c := t.CreatedAt
			createdAt = &c
		}
		msgs = append(msgs, providers.Message{
			Role:      role,
			Content:   content,
			CreatedAt: createdAt,
		})
	}
	return msgs
}

// seedSessionHistory writes the conversation into <workspace>/sessions as the
// canonical JSONL history. It also records the session scope metadata so the
// agent loop resolves the default "main" agent for the explicit session key.
func seedSessionHistory(workspace string, conv *Conversation) (string, error) {
	if err := os.MkdirAll(filepath.Join(workspace, "sessions"), 0o755); err != nil {
		return "", fmt.Errorf("create sessions dir: %w", err)
	}
	store, err := memory.NewJSONLStore(
		filepath.Join(workspace, "sessions"),
		memory.WithDurableWrites(false),
	)
	if err != nil {
		return "", fmt.Errorf("create session store: %w", err)
	}
	backend := session.NewJSONLBackend(store)
	sessionKey := benchmarkSessionKey()
	scope := &session.SessionScope{
		Version: session.ScopeVersionV1,
		AgentID: "main",
		Channel: "cli",
	}
	backend.EnsureSessionMetadata(sessionKey, scope, nil)
	if err := backend.SetHistory(context.Background(), sessionKey, conversationMessages(conv)); err != nil {
		_ = store.Close()
		return "", fmt.Errorf("seed session history: %w", err)
	}
	if err := backend.Save(context.Background(), sessionKey); err != nil {
		_ = store.Close()
		return "", fmt.Errorf("save seeded session: %w", err)
	}
	if err := backend.Close(); err != nil {
		return "", fmt.Errorf("close seeded session store: %w", err)
	}
	return sessionKey, nil
}

// copyDir recursively copies src into dst. It is used to give every question
// its own writable workspace (JSONL session + prepared Seahorse database) while
// reusing the expensive compaction work done once per conversation.
func copyDir(src, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		sp := filepath.Join(src, entry.Name())
		dp := filepath.Join(dst, entry.Name())
		if entry.IsDir() {
			if err := copyDir(sp, dp); err != nil {
				return err
			}
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		if err := copyFile(sp, dp); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
