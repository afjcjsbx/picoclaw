//go:build !no_mcp

// Package plugins hosts Agent Plugins packages without loading native code
// into the PicoClaw process. PicoClaw supports Agent Plugins 1.0.0 and 1.1.0:
// portable capabilities are skills, MCP servers, hooks, assets, and extensions.
package plugins

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/skills"
)

const (
	SpecVersion100 = "1.0.0"
	SpecVersion110 = "1.1.0"

	ManifestSchema100 = "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json"
	ManifestSchema110 = "https://agent-plugins.org/schemas/1.1.0/plugin.schema.json"
	MCPSchema100      = "https://agent-plugins.org/schemas/1.0.0/mcp.schema.json"
	MCPSchema110      = "https://agent-plugins.org/schemas/1.1.0/mcp.schema.json"
	HooksSchema110    = "https://agent-plugins.org/schemas/1.1.0/hooks.schema.json"

	// ManifestSchema and MCPSchema identify the current published Agent Plugins
	// release used for newly generated packages and test fixtures. The older
	// 1.0.0 identifiers remain supported on load.
	ManifestSchema     = ManifestSchema110
	MCPSchema          = MCPSchema110
	HooksSchema        = HooksSchema110
	ExtensionNamespace = "com.afjcjsbx.picoclaw"
)

type PluginManifest struct {
	Schema            string                     `json:"$schema"`
	Name              string                     `json:"name"`
	DisplayName       string                     `json:"displayName,omitempty"`
	Version           string                     `json:"version,omitempty"`
	Description       string                     `json:"description,omitempty"`
	Author            *Author                    `json:"author,omitempty"`
	Homepage          string                     `json:"homepage,omitempty"`
	Repository        string                     `json:"repository,omitempty"`
	License           string                     `json:"license,omitempty"`
	PrivacyPolicyURL  string                     `json:"privacyPolicyUrl,omitempty"`
	TermsOfServiceURL string                     `json:"termsOfServiceUrl,omitempty"`
	Keywords          []string                   `json:"keywords,omitempty"`
	Extensions        map[string]json.RawMessage `json:"extensions,omitempty"`
}

// PresentationName returns the human-readable name a client should present:
// displayName when it is non-empty (and not only whitespace), otherwise name.
func (m PluginManifest) PresentationName() string {
	if trimmed := strings.TrimSpace(m.DisplayName); trimmed != "" {
		return m.DisplayName
	}
	return m.Name
}

// schemaVersion extracts the Agent Plugins release from a canonical schema
// identifier of the given kind ("plugin", "mcp", "hooks").
func schemaVersion(schema, kind string) (string, bool) {
	for _, version := range []string{SpecVersion100, SpecVersion110} {
		if schema == "https://agent-plugins.org/schemas/"+version+"/"+kind+".schema.json" {
			return version, true
		}
	}
	return "", false
}

// PluginSchemaVersion reports the Agent Plugins release targeted by a plugin
// manifest $schema identifier.
func PluginSchemaVersion(schema string) (string, bool) {
	return schemaVersion(schema, "plugin")
}

func hooksSchemaForVersion(version string) (string, bool) {
	if version == SpecVersion110 {
		return HooksSchema110, true
	}
	return "", false
}

type Author struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
	URL   string `json:"url,omitempty"`
}

type State string

const (
	Discovered State = "discovered"
	Loading    State = "loading"
	Ready      State = "ready"
	Degraded   State = "degraded"
	Failed     State = "failed"
	Closed     State = "closed"
)

type Diagnostic struct {
	Plugin    string `json:"plugin"`
	Component string `json:"component"`
	Message   string `json:"message"`
}

type Status struct {
	ID          string       `json:"id"`
	Root        string       `json:"root"`
	Name        string       `json:"name,omitempty"`
	State       State        `json:"state"`
	Diagnostics []Diagnostic `json:"diagnostics,omitempty"`
}

// PluginContext is host-owned. No global configuration or message bus is exposed.
type PluginContext struct {
	Context     context.Context
	ID          string
	Root        string
	DataDir     string
	Logger      *slog.Logger
	Config      map[string]string
	AllowHooks  bool
	InitTimeout time.Duration
	CallTimeout time.Duration
}

type Plugin interface {
	Manifest() PluginManifest
	Initialize(context PluginContext) error
	Close() error
}

// Capabilities is an immutable snapshot passed to the host after discovery.
type Capabilities struct {
	ID     string
	Root   string
	Entry  config.PluginEntryConfig
	Tools  []*PluginTool
	Skills []skills.PluginSkill
	Hooks  []Hook
	// PortableHooks are the Agent Plugins hooks.json handlers for this package.
	PortableHooks []PortableHook
	// Icon is the absolute path to a usable portable plugin icon, if any.
	Icon string
	// HasResources reports bundled, readable resources (valid skills or a
	// references directory) so the host can expose the resource tool even when
	// no skill is loaded.
	HasResources bool
}

type Hook struct {
	Name      string
	Command   []string
	Dir       string
	Env       []string
	Observe   []string
	Intercept []string
	FailOpen  bool
	Config    map[string]string
	MCP       *MCPHookAction
}

// MCPHookAction maps declared PicoClaw hook events to a tool on the plugin's
// MCP server. Result selects how the tool output affects the active hook.
type MCPHookAction struct {
	Server    string         `json:"server"`
	Tool      string         `json:"tool"`
	Arguments map[string]any `json:"arguments,omitempty"`
	Result    string         `json:"result,omitempty"`
}
