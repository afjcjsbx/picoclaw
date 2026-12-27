package agent

import (
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/security"
)

// wrapHookContext wraps external content supplied by a hook or plugin in the
// configured nonce-marked boundary. Local process hooks remain trusted host
// configuration; this is for external data they inject into the model context.
func wrapHookContext(
	cfg *config.Config,
	content string,
	source security.ExternalContentSource,
	taskName string,
) string {
	if cfg == nil {
		return content
	}
	pi := cfg.Tools.PromptInjection
	if !pi.Enabled || !pi.WrapHookContext {
		return content
	}
	if pi.LogSuspicious {
		if hits := security.DetectSuspiciousPatterns(content); len(hits) > 0 {
			logger.WarnCF(
				"security",
				"suspicious pattern in hook content",
				map[string]any{"source": source, "task": taskName, "patterns": hits},
			)
		}
	}
	content = security.TruncateSanitizedExternalContent(content, pi.MaxWrappedChars)
	return security.WrapSanitizedExternalContent(content, security.WrapOptions{
		Source: source, TaskName: taskName, IncludeWarning: true,
	})
}
