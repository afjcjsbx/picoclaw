package seahorse

import (
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/security"
)

func wrapRetrievedContent(raw string, pi config.PromptInjectionConfig, toolName string) string {
	wrapped, hits := security.WrapConfiguredExternalContent(raw, security.WrapPolicy{
		Enabled:          pi.Enabled && pi.WrapRecall,
		Source:           security.SourceSeahorse,
		IncludeWarning:   true,
		MaxChars:         pi.MaxWrappedChars,
		DetectSuspicious: pi.LogSuspicious,
	})
	if len(hits) > 0 {
		logger.WarnCF("security", "suspicious pattern in seahorse content", map[string]any{
			"source": "seahorse", "tool": toolName, "patterns": hits,
		})
	}
	return wrapped
}
