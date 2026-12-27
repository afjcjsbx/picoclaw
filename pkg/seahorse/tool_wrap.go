package seahorse

import (
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/security"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// wrapRetrievedContent wraps seahorse retrieval output before it enters the
// session history and model context.
func wrapRetrievedContent(
	result *toolshared.ToolResult,
	raw string,
	pi config.PromptInjectionConfig,
	toolName string,
) *toolshared.ToolResult {
	if result == nil || !pi.Enabled || !pi.WrapRecall {
		return result
	}
	wrapped, hits := security.WrapConfiguredExternalContent(raw, security.WrapPolicy{
		Enabled:          true,
		Source:           security.SourceSeahorse,
		Trust:            security.TrustUntrusted,
		IncludeWarning:   true,
		MaxChars:         pi.MaxWrappedChars,
		DetectSuspicious: pi.LogSuspicious,
	})
	result.ForLLM = wrapped
	if len(hits) > 0 {
		logger.WarnCF("security", "suspicious pattern in seahorse content", map[string]any{
			"source": "seahorse", "tool": toolName, "patterns": hits,
		})
	}
	return result
}
