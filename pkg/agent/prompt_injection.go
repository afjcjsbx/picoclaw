package agent

import (
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/security"
)

// wrapHookContext wraps external content supplied by a hook or plugin in the
// configured boundary. Local process hooks remain trusted host configuration;
// this is for external data they inject into the model context.
func wrapHookContext(
	cfg *config.Config,
	content string,
	source security.ExternalContentSource,
	taskName string,
) string {
	return wrapHookContextForSession(cfg, "", content, source, taskName)
}

// wrapHookContextForSession scopes the stable boundary id to the session.
func wrapHookContextForSession(
	cfg *config.Config,
	sessionKey, content string,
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
	if security.IsWrappedExternalContent(content, sessionKey) {
		return content
	}
	content, hits := security.WrapConfiguredExternalContent(content, security.WrapPolicy{
		Enabled:          true,
		Source:           source,
		TaskName:         taskName,
		IncludeWarning:   true,
		MaxChars:         pi.MaxWrappedChars,
		DetectSuspicious: pi.LogSuspicious,
		SessionKey:       sessionKey,
	})
	if len(hits) > 0 {
		logger.WarnCF(
			"security",
			"suspicious pattern in hook content",
			map[string]any{"source": source, "task": taskName, "patterns": hits},
		)
	}
	return content
}
