package agent

import (
	"fmt"
	"slices"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// WithConfiguredChannels injects a summary of enabled channel_list entries into
// the per-request runtime context. Only the channel name, type and
// outbound_targets alias names are exposed; allow_from IDs, destination chat
// IDs and channel settings (tokens, endpoints, proxies) are never rendered.
func (cb *ContextBuilder) WithConfiguredChannels(channels config.ChannelsConfig) *ContextBuilder {
	cb.configuredChannels = formatConfiguredChannels(channels)
	return cb
}

func formatConfiguredChannels(channels config.ChannelsConfig) string {
	type channelEntry struct {
		name    string
		typ     string
		targets []string
	}

	entries := make([]channelEntry, 0, len(channels))
	for name, ch := range channels {
		if ch == nil || !ch.Enabled {
			continue
		}
		typ := strings.TrimSpace(ch.Type)
		if typ == "" {
			typ = name
		}
		targets := make([]string, 0, len(ch.OutboundTargets))
		for alias := range ch.OutboundTargets {
			if trimmed := strings.TrimSpace(alias); trimmed != "" {
				targets = append(targets, trimmed)
			}
		}
		slices.Sort(targets)
		targets = slices.Compact(targets)
		entries = append(entries, channelEntry{name: name, typ: typ, targets: targets})
	}
	if len(entries) == 0 {
		return ""
	}
	slices.SortFunc(entries, func(a, b channelEntry) int {
		return strings.Compare(a.name, b.name)
	})

	var sb strings.Builder
	sb.WriteString("## Configured Channels\n")
	sb.WriteString("Enabled outbound channels. Use the channel name as the `channel` argument; " +
		"`targets` lists destination aliases accepted as `chat_id`:")
	for _, entry := range entries {
		fmt.Fprintf(&sb, "\n- %s (type: %s", entry.name, entry.typ)
		if len(entry.targets) > 0 {
			fmt.Fprintf(&sb, "; targets: %s", strings.Join(entry.targets, ", "))
		}
		sb.WriteString(")")
	}
	return sb.String()
}
