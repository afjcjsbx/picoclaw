package toolshared

import (
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/security"
)

// MarkExternalContent records that ForLLM is untrusted external content from
// source. It leaves ForLLM raw: the agent persists the raw text plus this
// metadata and wraps it only when projecting the message to the model provider.
func (tr *ToolResult) MarkExternalContent(
	source security.ExternalContentSource,
	trust security.TrustLevel,
	includeWarning bool,
) *ToolResult {
	if tr == nil {
		return nil
	}
	tr.ExternalContent = &providers.ExternalContent{
		Source:         string(source),
		Trust:          string(trust),
		IncludeWarning: includeWarning,
	}
	return tr
}
