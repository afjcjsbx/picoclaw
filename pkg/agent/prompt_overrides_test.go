package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

func writePromptFile(t *testing.T, home, name, content string) string {
	t.Helper()
	dir := filepath.Join(home, "prompts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBuildSummaryPromptUsesOverrideWithVariables(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PICOCLAW_HOME", home)
	t.Setenv("HOME", t.TempDir())
	writePromptFile(
		t, home, "compaction.md",
		"CUSTOM SUMMARY\\n{{existing_summary}}\\n{{conversation}}\\nFOCUS:{{focus}}",
	)

	got := buildSummaryPrompt("OLD", "user: hi", "tests")
	for _, want := range []string{"CUSTOM SUMMARY", "OLD", "user: hi", "FOCUS:tests"} {
		if !strings.Contains(got, want) {
			t.Fatalf("summary prompt missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, summaryPromptInstructions) {
		t.Fatalf("override should replace built-in instructions:\n%s", got)
	}
}

func TestSubagentGuidanceUsesOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PICOCLAW_HOME", home)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PICOCLAW_BUILTIN_SKILLS", t.TempDir())
	writePromptFile(t, home, "subagent_guidance.md", "Use {{spawn_tool}} for parallel work.")

	cb := NewContextBuilder(t.TempDir()).WithSubagentGuidance()
	messages := cb.BuildMessagesFromPrompt(PromptBuildRequest{CurrentMessage: "hello"})
	if !strings.Contains(messages[0].Content, "Use spawn for parallel work.") {
		t.Fatalf("system prompt missing overridden subagent guidance:\n%s", messages[0].Content)
	}
	if strings.Contains(messages[0].Content, "## Subagent orchestration") {
		t.Fatalf("built-in subagent guidance should be replaced:\n%s", messages[0].Content)
	}
}

func TestToolDiscoveryUsesOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PICOCLAW_HOME", home)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PICOCLAW_BUILTIN_SKILLS", t.TempDir())
	writePromptFile(t, home, "tool_discovery.md", "Use {{tool_search}} then {{tool_describe}} then {{tool_call}}.")

	cb := NewContextBuilder(t.TempDir()).WithToolDiscovery(true)
	messages := cb.BuildMessagesFromPrompt(PromptBuildRequest{CurrentMessage: "hello"})
	if !strings.Contains(messages[0].Content, "Use tool_search then tool_describe then tool_call.") {
		t.Fatalf("system prompt missing overridden tool discovery rule:\n%s", messages[0].Content)
	}
}

func TestGuardrailsInjectedPerTurnAndCachedByMtime(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PICOCLAW_HOME", home)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PICOCLAW_BUILTIN_SKILLS", t.TempDir())

	path := filepath.Join(home, "guardrails.md")
	if err := os.WriteFile(path, []byte("Guardrail ALPHA version."), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	originalTime := info.ModTime()

	cb := NewContextBuilder(t.TempDir())
	staticBefore := cb.BuildSystemPromptWithCache()

	messages := cb.BuildMessagesFromPrompt(PromptBuildRequest{
		CurrentMessage: "hello",
		SessionKey:     "s1",
	})
	if !strings.Contains(messages[0].Content, "Guardrail ALPHA version.") {
		t.Fatalf("system prompt missing guardrails:\n%s", messages[0].Content)
	}
	var guardPart *providers.ContentBlock
	for i := range messages[0].SystemParts {
		if messages[0].SystemParts[i].PromptSource == string(PromptSourceGuardrails) {
			guardPart = &messages[0].SystemParts[i]
			break
		}
	}
	if guardPart == nil {
		t.Fatal("guardrails prompt part missing")
	}
	if guardPart.CacheControl != nil {
		t.Fatalf("guardrails part must stay outside the cache breakpoint: %#v", guardPart.CacheControl)
	}

	// Same mtime rewrite keeps the cached guardrails content.
	if err := os.WriteFile(path, []byte("Guardrail BRAVO version."), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, originalTime, originalTime); err != nil {
		t.Fatal(err)
	}
	messages = cb.BuildMessagesFromPrompt(PromptBuildRequest{CurrentMessage: "next", SessionKey: "s1"})
	if !strings.Contains(messages[0].Content, "Guardrail ALPHA version.") ||
		strings.Contains(messages[0].Content, "Guardrail BRAVO version.") {
		t.Fatalf("same-mtime rewrite should use cached guardrails:\n%s", messages[0].Content)
	}

	// A new mtime takes effect on the next turn and leaves the cached static
	// prompt untouched so provider prompt caching keeps the same prefix.
	newTime := originalTime.Add(2 * time.Second)
	if err := os.Chtimes(path, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	messages = cb.BuildMessagesFromPrompt(PromptBuildRequest{CurrentMessage: "next", SessionKey: "s1"})
	if !strings.Contains(messages[0].Content, "Guardrail BRAVO version.") {
		t.Fatalf("updated guardrails missing:\n%s", messages[0].Content)
	}
	staticAfter := cb.BuildSystemPromptWithCache()
	if staticBefore != staticAfter {
		t.Fatal("guardrails changes must not invalidate the cached static system prompt")
	}
	if strings.Contains(staticAfter, "guardrails") {
		t.Fatal("guardrails must not be baked into the static system prompt")
	}
}
