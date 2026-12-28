package seahorse

import (
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/security"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// wrapRetrievedContent wraps seahorse retrieval output before it enters the
// session history and model context.
func wrapRetrievedContent(
	result *toolshared.ToolResult,
	raw string,
	pi config.PromptInjectionConfig,
) *toolshared.ToolResult {
	if result == nil || !pi.Enabled {
		return result
	}
	result.ForLLM = security.WrapExternalContent(raw, security.WrapOptions{
		Enabled:  true,
		Source:   security.SourceSeahorse,
		MaxChars: pi.MaxWrappedChars,
	})
	return result
}
