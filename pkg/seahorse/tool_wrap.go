package seahorse

import (
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/security"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// markRetrievedContent marks a raw seahorse retrieval result for wrapping at
// provider projection time.
func markRetrievedContent(
	result *toolshared.ToolResult,
	raw string,
	pi config.PromptInjectionConfig,
	toolName string,
) *toolshared.ToolResult {
	if result == nil || !pi.Enabled || !pi.WrapRecall {
		return result
	}
	if pi.LogSuspicious {
		if hits := security.DetectSuspiciousPatterns(raw); len(hits) > 0 {
			logger.WarnCF("security", "suspicious pattern in seahorse content", map[string]any{
				"source": "seahorse", "tool": toolName, "patterns": hits,
			})
		}
	}
	return result.MarkExternalContent(security.SourceSeahorse, security.TrustUntrusted, true)
}
