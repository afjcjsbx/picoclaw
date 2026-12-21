package channels

import (
	"reflect"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// compareChannelConfigs returns the channels that must be added (started) and
// removed (stopped) when transitioning from old to new channel configuration.
// channelConfigEqual calls GetDecoded on each side so that SecureString's
// private resolved/raw fields are populated and visible to reflect.DeepEqual.
// A channel whose only change is a secret (token, password) is therefore
// correctly detected and restarted.
func compareChannelConfigs(old, news config.ChannelsConfig) (added, removed []string) {
	for key, bc := range news {
		if !bc.Enabled {
			continue
		}
		oldBC, exists := old[key]
		if !exists || !oldBC.Enabled {
			added = append(added, key)
			continue
		}
		if !channelConfigEqual(oldBC, bc) {
			removed = append(removed, key)
			added = append(added, key)
		}
	}
	for key, bc := range old {
		if !bc.Enabled {
			continue
		}
		newBC, exists := news[key]
		if !exists || !newBC.Enabled {
			removed = append(removed, key)
		}
	}
	return added, removed
}

// channelConfigEqual reports whether two channel configs are equivalent.
// It populates the decoded (extend) field on each before comparing so that
// SecureString secrets (stored in private fields) are included in the diff.
func channelConfigEqual(a, b *config.Channel) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	_, _ = a.GetDecoded()
	_, _ = b.GetDecoded()
	return reflect.DeepEqual(a, b)
}

func toChannelConfig(cfg *config.Config, list []string) (*config.ChannelsConfig, error) {
	result := make(config.ChannelsConfig)
	for _, name := range list {
		bc, ok := cfg.Channels[name]
		if !ok || !bc.Enabled {
			continue
		}
		result[name] = bc
	}
	return &result, nil
}
