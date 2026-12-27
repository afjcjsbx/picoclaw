package agent

import (
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/security"
)

func cloneExternalContent(ext *providers.ExternalContent) *providers.ExternalContent {
	if ext == nil {
		return nil
	}
	cloned := *ext
	return &cloned
}

func externalContentWrapEnabled(pi config.PromptInjectionConfig, source string) bool {
	if !pi.Enabled {
		// Persisted read_file artifacts carry no configured source flag and
		// were always wrapped when read; keep that protection unconditional.
		return source == ""
	}
	switch security.ExternalContentSource(source) {
	case security.SourceChannelMessage:
		return pi.WrapUntrustedChannels
	case security.SourceWebSearch, security.SourceWebFetch:
		return pi.WrapWeb
	case security.SourceAPI:
		return pi.WrapMCPResults
	case security.SourceA2A:
		return pi.WrapA2A
	case security.SourceRecall:
		return pi.WrapRecall
	case security.SourceMemory, security.SourceSummary, security.SourceSeahorse:
		return pi.WrapRecall
	case security.SourceHook, security.SourcePluginHook:
		return pi.WrapHookContext
	default:
		return true
	}
}

// projectExternalMessage wraps one raw message carrying persisted external
// content provenance. It returns a copy with the boundary applied and clears
// the metadata so the projected slice is never wrapped a second time.
func projectExternalMessage(
	msg providers.Message,
	pi config.PromptInjectionConfig,
	sessionKey string,
) providers.Message {
	ext := msg.ExternalContent
	if ext == nil {
		return msg
	}
	if security.IsWrappedExternalContent(msg.Content, sessionKey) {
		msg.ExternalContent = nil
		return msg
	}
	if !externalContentWrapEnabled(pi, ext.Source) {
		msg.ExternalContent = nil
		return msg
	}
	wrapped, _ := security.WrapConfiguredExternalContent(msg.Content, security.WrapPolicy{
		Enabled:        true,
		Source:         security.ExternalContentSource(ext.Source),
		Sender:         ext.Sender,
		TaskName:       ext.TaskName,
		Trust:          security.TrustLevel(ext.Trust),
		IncludeWarning: ext.IncludeWarning,
		MaxChars:       pi.MaxWrappedChars,
		SessionKey:     sessionKey,
	})
	msg.Content = wrapped
	msg.ExternalContent = nil
	return msg
}

// projectMessagesForProvider applies prompt-injection boundaries only to the
// provider request projection while keeping raw content in agent state and
// session history.
func projectMessagesForProvider(
	messages []providers.Message,
	pi config.PromptInjectionConfig,
	sessionKey string,
) []providers.Message {
	if len(messages) == 0 {
		return messages
	}
	projected := make([]providers.Message, len(messages))
	for i, msg := range messages {
		projected[i] = projectExternalMessage(msg, pi, sessionKey)
	}
	return projected
}
