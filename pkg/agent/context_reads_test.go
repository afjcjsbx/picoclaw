package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/tools"
	fstools "github.com/afjcjsbx/picoclaw/pkg/tools/fs"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// TestForgetSeenReadsLetsTheModelReadAgain pins the fix for a model that is told
// to re-run read_file after its old result was evicted or compacted and then
// gets an "unchanged, use the earlier result" stub for content it cannot see.
func TestForgetSeenReadsLetsTheModelReadAgain(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(path, []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := tools.NewToolRegistry()
	reg.Register(fstools.NewReadFileAutoTool(
		dir, false, fstools.MaxReadFileSize,
		fstools.DefaultReadFileMaxLines, fstools.DefaultReadFileMaxLineLength,
	))
	agent := &AgentInstance{Tools: reg}
	ctx := toolshared.WithToolSessionContext(context.Background(), "main", "session-a", nil)
	args := map[string]any{"path": path}

	reg.ExecuteWithContext(ctx, "read_file", args, "", "", nil)
	stub := reg.ExecuteWithContext(ctx, "read_file", args, "", "", nil)
	if !strings.Contains(stub.ForLLM, "unchanged") {
		t.Fatalf("repeat = %q, want the unchanged stub", stub.ForLLM)
	}

	forgetSeenReads(agent, "session-a")

	if got := reg.ExecuteWithContext(ctx, "read_file", args, "", "", nil); !strings.Contains(got.ForLLM, "alpha") {
		t.Fatalf("read after the context shrank = %q, want the content", got.ForLLM)
	}
}

func TestForgetSeenReadsToleratesMissingTool(t *testing.T) {
	forgetSeenReads(nil, "session-a")
	forgetSeenReads(&AgentInstance{}, "session-a")
	forgetSeenReads(&AgentInstance{Tools: tools.NewToolRegistry()}, "session-a")
}
