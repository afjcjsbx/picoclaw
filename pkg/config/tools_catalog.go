package config

import "fmt"

const mcpDiscoveryConfigKey = "mcp.discovery.enabled"

// ToolSpec describes a built-in tool surface exposed by the runtime and the
// Web UI. Keep this catalog as the single source of truth for tool names,
// config switches, categories and descriptions; runtime registration and the
// HTTP API both read from it.
type ToolSpec struct {
	Name        string
	Description string
	Category    string
	// ConfigKey is the key used by ToolsConfig. Empty means Name.
	ConfigKey string
	// Discovery marks the stable tool-discovery bridge tools. They share the
	// MCP discovery switch and are registered or removed together.
	Discovery bool
	// ReadOnly marks tools that have no independent config switch, either
	// because they follow runtime state or because another switch owns them.
	// The UI must not offer a toggle for them.
	ReadOnly bool
}

// Key returns the config key for the tool.
func (s ToolSpec) Key() string {
	if s.ConfigKey != "" {
		return s.ConfigKey
	}
	return s.Name
}

// ToolCatalog returns the built-in tool catalog.
//
// The returned slice is shared and must be treated as read-only.
func ToolCatalog() []ToolSpec {
	return toolCatalog
}

// findToolSpec resolves a tool name or config key through the catalog. It keeps
// the tool -> switch mapping in one place so a new bridge tool does not need a
// new case in every switch.
func findToolSpec(name string) (ToolSpec, bool) {
	for _, spec := range toolCatalog {
		if spec.Name == name || spec.Key() == name {
			return spec, true
		}
	}
	return ToolSpec{}, false
}

// toolCatalog mirrors the built-in tool families documented in
// docs/tools/README.md. Runtime-only tools (mcp_*, plugin_*) are discovered
// dynamically and are not part of this static catalog.
var toolCatalog = []ToolSpec{
	{
		Name:        "read_file",
		Category:    "filesystem",
		Description: "Read file content from the workspace or explicitly allowed paths.",
	},
	{
		Name:        "write_file",
		Category:    "filesystem",
		Description: "Create or overwrite files within the writable workspace scope.",
	},
	{
		Name:        "list_dir",
		Category:    "filesystem",
		Description: "Inspect directories and enumerate files available to the agent.",
	},
	{Name: "search_files", Category: "filesystem", Description: "Find files and content matches inside the workspace."},
	{
		Name:        "edit_file",
		Category:    "filesystem",
		Description: "Apply targeted edits to existing files without rewriting everything.",
	},
	{Name: "append_file", Category: "filesystem", Description: "Append content to the end of an existing file."},
	{
		Name:        "delete_file",
		Category:    "filesystem",
		Description: "Move a single regular file within the writable workspace scope to the workspace trash.",
	},
	{Name: "exec", Category: "filesystem", Description: "Run shell commands inside the configured workspace sandbox."},
	{
		Name:        "cron",
		Category:    "automation",
		Description: "Schedule one-time or recurring reminders, jobs, and shell commands.",
	},
	{
		Name:        "web_search",
		ConfigKey:   "web",
		Category:    "web",
		Description: "Search the web using the configured providers.",
	},
	{Name: "web_fetch", Category: "web", Description: "Fetch and summarize the contents of a webpage."},
	{
		Name:        "message",
		Category:    "communication",
		Description: "Send a follow-up message back to the active user or chat.",
	},
	{
		Name:        "reaction",
		Category:    "communication",
		Description: "React to a message on channels that support reactions.",
	},
	{
		Name:        "send_file",
		Category:    "communication",
		Description: "Send an outbound file or media attachment to the active chat.",
	},
	{Name: "load_image", Category: "media", Description: "Load a local image so the model can inspect its contents."},
	{
		Name:        "load_video",
		Category:    "media",
		Description: "Analyze a video from a URL or local file with a video-capable model.",
	},
	{
		Name:        "send_tts",
		Category:    "media",
		Description: "Synthesize a spoken audio reply and send it to the active chat.",
	},
	{
		Name:        "image_generate",
		Category:    "media",
		Description: "Generate an image from a text prompt and send it to the chat.",
	},
	{Name: "find_skills", Category: "skills", Description: "Search external skill registries for installable skills."},
	{
		Name:        "install_skill",
		Category:    "skills",
		Description: "Install a skill into the current workspace from a registry.",
	},
	{
		Name:        "fork",
		Category:    "agents",
		Description: "Spawn a new PicoClaw gateway process configured identically and controllable over A2A.",
	},
	{
		Name:        "kill",
		Category:    "agents",
		Description: "Stop a PicoClaw child process previously spawned with the fork tool.",
	},
	{
		Name:        "spawn",
		Category:    "agents",
		Description: "Launch one or more background subagents for long-running or delegated work.",
	},
	{
		Name:        "subagent",
		Category:    "agents",
		Description: "Subagent runtime switch required by spawn; there is no separate subagent tool.",
	},
	{Name: "todo", Category: "agents", Description: "Track a session-local plan for multi-step work."},
	{
		Name:        "spawn_status",
		Category:    "agents",
		Description: "List, stop or steer the subagents running in this conversation.",
	},
	{
		Name:        "self",
		Category:    "introspection",
		Description: "Read the effective configuration and let the model switch this session's model.",
	},
	{
		Name:        "memory",
		ConfigKey:   "memory",
		Category:    "memory",
		Description: "Read and update long-term memory and user profile files.",
	},
	{
		Name:        "short_grep",
		ConfigKey:   "context_manager",
		Category:    "memory",
		Description: "Search compressed session history when the seahorse context manager is active.",
		ReadOnly:    true,
	},
	{
		Name:        "short_expand",
		ConfigKey:   "context_manager",
		Category:    "memory",
		Description: "Expand matches from compressed session history when the seahorse context manager is active.",
		ReadOnly:    true,
	},
	{
		Name:     "session_search",
		Category: "memory",
		Description: "Search and read past sessions (session_search, session_history) " +
			"when the legacy context manager is active. Default visibility is chat; " +
			"channel and agent expose other users' chats.",
	},
	{Name: "i2c", Category: "hardware", Description: "Interact with I2C hardware devices exposed on the host."},
	{Name: "spi", Category: "hardware", Description: "Interact with SPI hardware devices exposed on the host."},
	{Name: "serial", Category: "hardware", Description: "Interact with serial ports exposed on the host."},
	{
		Name:        "tool_search",
		ConfigKey:   mcpDiscoveryConfigKey,
		Category:    "discovery",
		Discovery:   true,
		Description: "Discover hidden MCP tools by natural-language search when tool discovery is enabled.",
	},
	{
		Name:        "tool_describe",
		ConfigKey:   mcpDiscoveryConfigKey,
		Category:    "discovery",
		Discovery:   true,
		Description: "Load the parameter schema of a deferred MCP tool before invoking it.",
		ReadOnly:    true,
	},
	{
		Name:        "tool_call",
		ConfigKey:   mcpDiscoveryConfigKey,
		Category:    "discovery",
		Discovery:   true,
		Description: "Invoke a deferred MCP tool discovered with tool_search when tool discovery is enabled.",
		ReadOnly:    true,
	},
}

// IsToolEnabled reports whether a tool config switch is enabled. Unknown names
// default to enabled, matching the historical fail-open behavior for tools
// registered by plugins and MCP servers.
func (t *ToolsConfig) IsToolEnabled(name string) bool {
	if flag := t.toolEnabledFlag(name); flag != nil {
		return *flag
	}
	return true
}

// SetToolEnabled toggles a tool and enables the tools it depends on.
func (t *ToolsConfig) SetToolEnabled(name string, enabled bool) error {
	if spec, ok := findToolSpec(name); ok && spec.Discovery {
		if spec.ReadOnly {
			return fmt.Errorf("tool %q cannot be updated", name)
		}
		t.MCP.Discovery.Enabled = enabled
		if enabled {
			t.MCP.Enabled = true
		}
		return nil
	}

	flag := t.toolEnabledFlag(name)
	if flag == nil {
		return fmt.Errorf("tool %q cannot be updated", name)
	}
	*flag = enabled
	if !enabled {
		return nil
	}

	switch name {
	case "find_skills", "install_skill":
		t.Skills.Enabled = true
	case "spawn":
		t.Subagent.Enabled = true
	case "spawn_status":
		t.Spawn.Enabled = true
		t.Subagent.Enabled = true
	case "subagent":
		if !t.Spawn.Enabled && !t.SpawnStatus.Enabled {
			t.Spawn.Enabled = true
		}
	}
	return nil
}

// SetToolEnabled toggles a built-in tool, including tools whose switch lives
// outside ToolsConfig (currently memory).
func (c *Config) SetToolEnabled(name string, enabled bool) error {
	if c == nil {
		return fmt.Errorf("config is nil")
	}
	switch name {
	case "memory":
		c.Agents.Defaults.Memory.Enabled = enabled
		return nil
	case "short_grep", "short_expand":
		return fmt.Errorf("tool %q cannot be updated", name)
	default:
		return c.Tools.SetToolEnabled(name, enabled)
	}
}

// toolEnabledFlag returns the Enabled flag for a tool, or nil when the tool has
// no ToolsConfig switch. The Web UI uses the catalog for names that live
// outside ToolsConfig (memory, delegate, context-manager tools).
func (t *ToolsConfig) toolEnabledFlag(name string) *bool {
	if spec, ok := findToolSpec(name); ok {
		if spec.Discovery {
			return &t.MCP.Discovery.Enabled
		}
		name = spec.Key()
	}
	switch name {
	case "append_file":
		return &t.AppendFile.Enabled
	case "cron":
		return &t.Cron.Enabled
	case "delete_file":
		return &t.DeleteFile.Enabled
	case "edit_file":
		return &t.EditFile.Enabled
	case "exec":
		return &t.Exec.Enabled
	case "find_skills":
		return &t.FindSkills.Enabled
	case "fork":
		return &t.Fork.Enabled
	case "i2c":
		return &t.I2C.Enabled
	case "image_generate":
		return &t.ImageGenerate.Enabled
	case "install_skill":
		return &t.InstallSkill.Enabled
	case "kill":
		return &t.Kill.Enabled
	case "list_dir":
		return &t.ListDir.Enabled
	case "load_image":
		return &t.LoadImage.Enabled
	case "load_video":
		return &t.LoadVideo.Enabled
	case "mcp":
		return &t.MCP.Enabled
	case "media_cleanup":
		return &t.MediaCleanup.Enabled
	case "message":
		return &t.Message.Enabled
	case "reaction":
		return &t.Reaction.Enabled
	case "read_file":
		return &t.ReadFile.Enabled
	case "search_files":
		return &t.SearchFiles.Enabled
	case "self":
		return &t.Self.Enabled
	case "send_file":
		return &t.SendFile.Enabled
	case "send_tts":
		return &t.SendTTS.Enabled
	case "session_search", "session_history":
		return &t.SessionSearch.Enabled
	case "serial":
		return &t.Serial.Enabled
	case "skills":
		return &t.Skills.Enabled
	case "spawn":
		return &t.Spawn.Enabled
	case "spawn_status":
		return &t.SpawnStatus.Enabled
	case "spi":
		return &t.SPI.Enabled
	case "subagent":
		return &t.Subagent.Enabled
	case "todo":
		return &t.Todo.Enabled
	case "web", "web_search":
		return &t.Web.Enabled
	case "web_fetch":
		return &t.WebFetch.Enabled
	case "write_file":
		return &t.WriteFile.Enabled
	default:
		return nil
	}
}
