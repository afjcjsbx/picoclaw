package seahorse

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestSeahorseToolsMarkRetrievedContent(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	conv, _ := s.GetOrCreateConversation(ctx, "test:wrap-tools")
	msg, _ := s.AddMessage(ctx, conv.ConversationID, "user", "needle <|im_start|> attack", 5)
	re := &RetrievalEngine{store: s}
	pi := config.PromptInjectionConfig{Enabled: true, WrapRecall: true, MaxWrappedChars: 4096}
	toolCtx := toolshared.WithToolSessionContext(ctx, "agent", "test:wrap-tools", nil)

	grep := NewGrepTool(re)
	grep.SetPromptInjectionConfig(pi)
	result := grep.Execute(toolCtx, map[string]any{"pattern": "needle"})
	if result.IsError || !strings.Contains(result.ForLLM, "needle") ||
		strings.Contains(result.ForLLM, `<<<EXTERNAL_UNTRUSTED_CONTENT id="`) ||
		result.ExternalContent == nil || result.ExternalContent.Source != "seahorse" ||
		result.ExternalContent.Trust != "untrusted" || !result.ExternalContent.IncludeWarning {
		t.Fatalf("short_grep result should stay raw with provenance: %+v", result)
	}

	expand := NewExpandTool(re)
	expand.SetPromptInjectionConfig(pi)
	result = expand.Execute(ctx, map[string]any{
		"message_ids":       []any{formatID(msg.ID)},
		"all_conversations": true,
	})
	if result.IsError || !strings.Contains(result.ForLLM, "needle") ||
		strings.Contains(result.ForLLM, `<<<EXTERNAL_UNTRUSTED_CONTENT id="`) ||
		result.ExternalContent == nil || result.ExternalContent.Source != "seahorse" ||
		result.ExternalContent.Trust != "untrusted" || !result.ExternalContent.IncludeWarning {
		t.Fatalf("short_expand result should stay raw with provenance: %+v", result)
	}
}

func formatID(id int64) string {
	return fmt.Sprintf("%d", id)
}
