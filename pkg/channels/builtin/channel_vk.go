//go:build custom_channels && channel_vk

package builtin

// VK is deprecated and excluded from the default build. The channel_vk tag
// keeps the driver available for existing users until it is removed.
import (
	_ "github.com/afjcjsbx/picoclaw/pkg/channels/vk"
)
