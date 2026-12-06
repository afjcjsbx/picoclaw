package plugins

import (
	"fmt"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/plugins/packageinfo"
)

// ResolveOAuthServer returns the same plugin MCP endpoint used at runtime, for
// the explicit `picoclaw mcp login <plugin>:<server>` command.
func ResolveOAuthServer(
	cfg config.PluginsConfig,
	workspace, pluginID, serverName string,
) (config.MCPServerConfig, error) {
	items, _ := packageinfo.Discover(cfg, workspace)
	for _, item := range items {
		if item.ID != pluginID {
			continue
		}
		if item.Err != nil {
			return config.MCPServerConfig{}, item.Err
		}
		oauth, enabled := item.Entry.MCPOAuth[serverName]
		if !enabled {
			return config.MCPServerConfig{}, fmt.Errorf(
				"plugin MCP server %q has no OAuth configuration",
				pluginID+":"+serverName,
			)
		}
		var spec ServerSpec
		raw, overridden := item.Entry.MCPOverrides[serverName]
		if overridden {
			var err error
			spec, err = parseServerOverride(raw)
			if err != nil {
				return config.MCPServerConfig{}, err
			}
		} else {
			data, err := ReadPackageFile(item.Root, "mcp.json")
			if err != nil {
				return config.MCPServerConfig{}, err
			}
			servers, _, err := ParseMCP(data)
			if err != nil {
				return config.MCPServerConfig{}, err
			}
			var ok bool
			spec, ok = servers[serverName]
			if !ok {
				return config.MCPServerConfig{}, fmt.Errorf("plugin MCP server %q not found", pluginID+":"+serverName)
			}
		}
		server, _, _, err := spec.RuntimeConfig(item.Root, "")
		if err != nil {
			return config.MCPServerConfig{}, err
		}
		if _, bearerFile := item.Entry.MCPBearerTokenFiles[serverName]; bearerFile {
			return config.MCPServerConfig{}, fmt.Errorf("plugin MCP OAuth cannot be combined with a bearer token file")
		}
		if overridden {
			if err := resolveMCPHeaderEnv(&server, false); err != nil {
				return config.MCPServerConfig{}, err
			}
		}
		server.OAuth = &oauth
		return server, nil
	}
	return config.MCPServerConfig{}, fmt.Errorf("plugin %q not found or disabled", pluginID)
}
