//go:build no_mcp

package api

import "github.com/afjcjsbx/picoclaw/pkg/config"

// Plugins are excluded by the no_mcp tag, so there are no plugin skills.

func pluginSkillItems(*config.Config) []skillSupportItem { return nil }

func pluginSkillBody(*config.Config, skillSupportItem) (string, bool) { return "", false }
