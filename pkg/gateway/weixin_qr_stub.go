//go:build custom_channels && !channel_weixin

package gateway

import "github.com/sipeed/picoclaw/pkg/health"

func registerWeixinQR(*health.Server, string, bool) {}
