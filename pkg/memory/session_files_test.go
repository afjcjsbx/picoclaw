package memory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/usage"
)

func TestReadSessionMetaFillsMissingTimes(t *testing.T) {
	dir := t.TempDir()
	sessionKey := "agent:main:test"
	base := filepath.Join(dir, SessionFileBase(sessionKey))

	line, err := json.Marshal(providers.Message{Role: "user", Content: "hello"})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	if err = os.WriteFile(base+".jsonl", append(line, '\n'), 0o644); err != nil {
		t.Fatalf("WriteFile(jsonl) error = %v", err)
	}
	modified := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err = os.Chtimes(base+".jsonl", modified, modified); err != nil {
		t.Fatalf("Chtimes() error = %v", err)
	}

	meta, hasMeta, err := ReadSessionMeta(dir, sessionKey)
	if err != nil {
		t.Fatalf("ReadSessionMeta() error = %v", err)
	}
	if hasMeta {
		t.Fatal("hasMeta = true, want false for a session without metadata")
	}
	if !meta.CreatedAt.Equal(modified) || !meta.UpdatedAt.Equal(modified) {
		t.Fatalf(
			"timestamps = %v/%v, want %v",
			meta.CreatedAt, meta.UpdatedAt, modified,
		)
	}

	metaData, err := json.Marshal(SessionMeta{Key: sessionKey})
	if err != nil {
		t.Fatalf("Marshal(meta) error = %v", err)
	}
	if err = os.WriteFile(base+".meta.json", metaData, 0o644); err != nil {
		t.Fatalf("WriteFile(meta) error = %v", err)
	}

	meta, hasMeta, err = ReadSessionMeta(dir, sessionKey)
	if err != nil {
		t.Fatalf("ReadSessionMeta() error = %v", err)
	}
	if !hasMeta {
		t.Fatal("hasMeta = false, want true")
	}
	if !meta.CreatedAt.Equal(modified) || !meta.UpdatedAt.Equal(modified) {
		t.Fatalf(
			"timestamps = %v/%v, want %v",
			meta.CreatedAt, meta.UpdatedAt, modified,
		)
	}
}

func TestReadSessionMessagesFoundSkipAndFilter(t *testing.T) {
	dir := t.TempDir()
	sessionKey := "messages"
	base := filepath.Join(dir, SessionFileBase(sessionKey))

	msgs, found, err := ReadSessionMessages(dir, sessionKey, 0)
	if err != nil || found || len(msgs) != 0 {
		t.Fatalf("missing session = %v/%v/%v, want empty and not found", msgs, found, err)
	}

	if err = os.WriteFile(base+".jsonl", nil, 0o644); err != nil {
		t.Fatalf("WriteFile(empty) error = %v", err)
	}
	msgs, found, err = ReadSessionMessages(dir, sessionKey, 0)
	if err != nil || !found || len(msgs) != 0 {
		t.Fatalf("cleared session = %v/%v/%v, want empty and found", msgs, found, err)
	}

	lines := []string{
		`{"role":"user","content":"skip me"}`,
		`{"role":"assistant","content":"keep me"}`,
		`{"role":"assistant","reasoning_content":"drop me"}`,
		`{bad json`,
		`{"role":"user","content":"tail"}`,
	}
	content := ""
	for _, line := range lines {
		content += line + "\n"
	}
	if err = os.WriteFile(base+".jsonl", []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	msgs, found, err = ReadSessionMessages(dir, sessionKey, 1)
	if err != nil || !found {
		t.Fatalf("ReadSessionMessages() = found %v, err %v", found, err)
	}
	if len(msgs) != 2 || msgs[0].Content != "keep me" || msgs[1].Content != "tail" {
		t.Fatalf("messages = %v, want [keep me tail]", msgs)
	}
}

func TestSessionUsageForReadsCountersAndFallsBackToFile(t *testing.T) {
	dir := t.TempDir()
	sessionKey := "usage"
	base := filepath.Join(dir, SessionFileBase(sessionKey))

	if summary, err := SessionUsageFor(dir, sessionKey); err != nil || summary.Turns != 0 {
		t.Fatalf("missing session usage = %v/%v, want zero", summary, err)
	}

	msgs := []providers.Message{
		{
			Role: "assistant", ModelName: "model-a",
			Usage: &providers.UsageInfo{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
		},
	}
	var content string
	for _, msg := range msgs {
		line, err := json.Marshal(msg)
		if err != nil {
			t.Fatalf("Marshal(message) error = %v", err)
		}
		content += string(line) + "\n"
	}
	if err := os.WriteFile(base+".jsonl", []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	summary, err := SessionUsageFor(dir, sessionKey)
	if err != nil {
		t.Fatalf("SessionUsageFor() error = %v", err)
	}
	if summary.Turns != 1 || summary.TotalTokens != 15 {
		t.Fatalf("summary = %+v, want 1 turn and 15 tokens", summary)
	}

	tracked := usage.Summary{}
	tracked.AddMessage("model-b", providers.UsageInfo{
		PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2,
	})
	metaData, err := json.Marshal(SessionMeta{
		Key: sessionKey, UsageTracked: true, Usage: &tracked,
	})
	if err != nil {
		t.Fatalf("Marshal(meta) error = %v", err)
	}
	if err = os.WriteFile(base+".meta.json", metaData, 0o644); err != nil {
		t.Fatalf("WriteFile(meta) error = %v", err)
	}

	summary, err = SessionUsageFor(dir, sessionKey)
	if err != nil {
		t.Fatalf("SessionUsageFor() error = %v", err)
	}
	if summary.Turns != 1 || summary.TotalTokens != 2 {
		t.Fatalf("summary = %+v, want the tracked counters", summary)
	}

	if err = os.Remove(base + ".jsonl"); err != nil {
		t.Fatalf("Remove(jsonl) error = %v", err)
	}
	summary, err = SessionUsageFor(dir, sessionKey)
	if err != nil {
		t.Fatalf("SessionUsageFor() error = %v", err)
	}
	if summary.Turns != 1 || summary.TotalTokens != 2 {
		t.Fatalf("summary = %+v, want the tracked counters without a JSONL file", summary)
	}
}
