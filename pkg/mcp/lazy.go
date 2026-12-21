//go:build !no_mcp

package mcp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/fileutil"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

// Lazy stdio servers keep no process until their first tool call. The tool
// list the model needs up front comes from a small JSON file per server; a
// server without a cache is started once to discover its tools and then
// released. A lazy server is a ServerConnection with a nil Session in
// Manager.servers, so registration, status and dashboards see it as usual and
// CallTool starts it through reconnectServer.

// idleTimeoutUnit scales idle_timeout_seconds; tests shrink it.
var idleTimeoutUnit = time.Second

// idleDuration converts idle_timeout_seconds. A value too large for a Duration
// is clamped, not wrapped: a wrapped negative timer would fire at once and stop
// the server after every call.
func idleDuration(seconds int) time.Duration {
	n := int64(seconds)
	if limit := int64(math.MaxInt64 / idleTimeoutUnit); n > limit {
		n = limit
	}
	return time.Duration(n) * idleTimeoutUnit
}

// WithLazyServers lets servers with lazy:true defer their process start. Only
// the agent's manager passes it, so CLI probes and plugins stay eager.
func WithLazyServers(cacheDir string) ManagerOption {
	return func(m *Manager) { m.lazyDir = cacheDir }
}

func (m *Manager) lazyEnabled(cfg config.MCPServerConfig) bool {
	return m.lazyDir != "" && cfg.Lazy && config.EffectiveMCPTransportType(cfg) == "stdio"
}

// ProcessIdentity is the part of a stdio server's config that decides which
// process runs. The tool cache key and the agent's reload signature both embed
// it, so a new process-defining field is added in one place.
type ProcessIdentity struct {
	Command    string            `json:"command,omitempty"`
	Args       []string          `json:"args,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	EnvFile    string            `json:"env_file,omitempty"`
	InheritEnv bool              `json:"inherit_env,omitempty"`
}

// ProcessIdentityOf extracts cfg's process-defining fields.
func ProcessIdentityOf(cfg config.MCPServerConfig) ProcessIdentity {
	return ProcessIdentity{
		Command:    cfg.Command,
		Args:       cfg.Args,
		Env:        cfg.Env,
		EnvFile:    cfg.EnvFile,
		InheritEnv: cfg.InheritEnv,
	}
}

// toolCachePath keys the cache by everything that changes which process runs.
func (m *Manager) toolCachePath(name string, cfg config.MCPServerConfig) string {
	raw, _ := json.Marshal(struct {
		Name string `json:"name"`
		ProcessIdentity
	}{name, ProcessIdentityOf(cfg)})
	sum := sha256.Sum256(raw)
	return filepath.Join(m.lazyDir, hex.EncodeToString(sum[:])+".json")
}

// pruneToolCache removes cache files no configured lazy server maps to any more:
// removed servers, and servers whose command, args or env changed (a rotated API
// key in env gives a new key). Only files named like a cache file are touched.
func (m *Manager) pruneToolCache(servers map[string]config.MCPServerConfig, workspace string) {
	if m.lazyDir == "" {
		return
	}
	keep := make(map[string]struct{}, len(servers))
	for name, cfg := range servers {
		if m.lazyEnabled(cfg) {
			cfg.EnvFile = absEnvFile(cfg.EnvFile, workspace)
			keep[filepath.Base(m.toolCachePath(name, cfg))] = struct{}{}
		}
	}
	entries, err := os.ReadDir(m.lazyDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		file := entry.Name()
		if _, ok := keep[file]; ok || entry.IsDir() || !isToolCacheFile(file) {
			continue
		}
		if err := os.Remove(filepath.Join(m.lazyDir, file)); err == nil {
			logger.DebugCF("mcp", "Removed stale MCP tool cache", map[string]any{"file": file})
		}
	}
}

// isToolCacheFile matches "<sha256 hex>.json", the names toolCachePath produces.
func isToolCacheFile(file string) bool {
	stem, ok := strings.CutSuffix(file, ".json")
	if !ok || len(stem) != hex.EncodedLen(sha256.Size) {
		return false
	}
	_, err := hex.DecodeString(stem)
	return err == nil
}

// absEnvFile anchors a relative env_file at the workspace.
func absEnvFile(envFile, workspace string) string {
	if envFile == "" || filepath.IsAbs(envFile) || workspace == "" {
		return envFile
	}
	return filepath.Join(workspace, envFile)
}

// toolCacheFile is the on-disk metadata snapshot for a lazy server. Version 2
// stores prompts and the resources capability alongside the tools. Files from
// older builds containing a bare tool array are still accepted.
type toolCacheFile struct {
	Version            int           `json:"version"`
	Tools              []*mcp.Tool   `json:"tools"`
	Prompts            []*mcp.Prompt `json:"prompts,omitempty"`
	ResourcesSupported bool          `json:"resources_supported,omitempty"`
}

const toolCacheVersion = 2

func validCachedTools(tools []*mcp.Tool) bool {
	if len(tools) == 0 {
		return false
	}
	for _, tool := range tools {
		if tool == nil {
			return false
		}
	}
	return true
}

func (m *Manager) loadServerCache(name string, cfg config.MCPServerConfig) *toolCacheFile {
	data, err := os.ReadFile(m.toolCachePath(name, cfg))
	if err != nil {
		return nil
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '[' {
		var tools []*mcp.Tool
		if json.Unmarshal(trimmed, &tools) != nil || !validCachedTools(tools) {
			return nil
		}
		return &toolCacheFile{Version: 1, Tools: tools}
	}
	var cache toolCacheFile
	if json.Unmarshal(trimmed, &cache) != nil || !validCachedTools(cache.Tools) {
		return nil
	}
	for _, prompt := range cache.Prompts {
		if prompt == nil {
			return nil
		}
	}
	return &cache
}

// loadToolCache returns nil on a missing, corrupt or empty cache.
func (m *Manager) loadToolCache(name string, cfg config.MCPServerConfig) []*mcp.Tool {
	cache := m.loadServerCache(name, cfg)
	if cache == nil {
		return nil
	}
	return cache.Tools
}

// saveToolCache refreshes the cache after a real dial. It only writes when the
// bytes change, so steady state costs no flash writes. Tools and prompts are
// stored sorted by name: a server that lists them in map order would otherwise
// rewrite the file on every start.
func (m *Manager) saveToolCache(name string, conn *ServerConnection) {
	if !m.lazyEnabled(conn.Config) || len(conn.Tools) == 0 {
		return
	}
	tools := slices.Clone(conn.Tools)
	slices.SortStableFunc(tools, func(a, b *mcp.Tool) int {
		if a == nil || b == nil {
			return 0
		}
		return strings.Compare(a.Name, b.Name)
	})
	var prompts []*mcp.Prompt
	if len(conn.Prompts) > 0 {
		prompts = slices.Clone(conn.Prompts)
		slices.SortStableFunc(prompts, func(a, b *mcp.Prompt) int {
			if a == nil || b == nil {
				return 0
			}
			return strings.Compare(a.Name, b.Name)
		})
	}
	cache := toolCacheFile{
		Version:            toolCacheVersion,
		Tools:              tools,
		Prompts:            prompts,
		ResourcesSupported: conn.ResourcesSupported,
	}
	data, err := json.Marshal(cache)
	if err != nil {
		return
	}
	path := m.toolCachePath(name, conn.Config)
	previous, readErr := os.ReadFile(path)
	if readErr == nil && bytes.Equal(previous, data) {
		return
	}
	if err := fileutil.WriteFileAtomicNoSync(path, data, 0o600); err != nil {
		logger.WarnCF("mcp", "Failed to write MCP tool cache",
			map[string]any{"server": name, "error": err.Error()})
		return
	}
	if readErr == nil {
		logger.InfoCF("mcp", "MCP server tool list changed; restart to refresh the registered tools",
			map[string]any{"server": name})
	}
}

// installFromCache registers a lazy server without starting it. It reports
// false on a cache miss so the caller discovers the tools with a real dial.
func (m *Manager) installFromCache(name string, cfg config.MCPServerConfig) bool {
	cache := m.loadServerCache(name, cfg)
	if cache == nil || len(cache.Tools) == 0 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed.Load() {
		return false
	}
	m.setIdleLocked(name, cfg, cache.Tools, cache.Prompts, cache.ResourcesSupported)
	logger.InfoCF("mcp", "MCP server registered lazily from tool cache",
		map[string]any{"server": name, "tool_count": len(cache.Tools)})
	return true
}

// setIdleLocked installs a placeholder with no process. Callers hold m.mu and
// pass the returned connection to closeReplacedConnection after unlocking.
func (m *Manager) setIdleLocked(
	name string,
	cfg config.MCPServerConfig,
	tools []*mcp.Tool,
	prompts []*mcp.Prompt,
	resourcesSupported bool,
) *ServerConnection {
	replaced := m.replaceConnection(name, &ServerConnection{
		Config:             cfg,
		Tools:              tools,
		Prompts:            prompts,
		ResourcesSupported: resourcesSupported,
	})
	m.setServerStatusLocked(name, cfg, ConnectionIdle, nil, tools)
	return replaced
}

// park stops conn's process and leaves a placeholder behind. It does nothing
// while a call uses conn or once conn is no longer the registered one. A pin
// that is not a call (a failed reconnect) never re-arms the countdown on its
// own, so a refused park arms it again.
func (m *Manager) park(name string, conn *ServerConnection) {
	if conn.Session == nil {
		return
	}
	m.mu.Lock()
	if m.closed.Load() || m.servers[name] != conn {
		m.mu.Unlock()
		return
	}
	if conn.inflight.Load() > 0 {
		m.mu.Unlock()
		conn.touchIdle()
		return
	}
	replaced := m.setIdleLocked(name, conn.Config, conn.Tools, conn.Prompts, conn.ResourcesSupported)
	m.mu.Unlock()
	closeReplacedConnection(replaced)
	logger.InfoCF("mcp", "Stopped idle MCP server; it restarts on the next call",
		map[string]any{"server": name})
	m.publishServerEvent(runtimeevents.KindMCPServerIdle, name, conn.Config, len(conn.Tools), nil)
}

// touchIdle restarts the idle countdown after a call. A connection that was
// replaced or closed stays stopped: a call finishing late must not re-arm its
// timer, which would keep the dead connection and the Manager reachable.
func (c *ServerConnection) touchIdle() {
	c.idleMu.Lock()
	defer c.idleMu.Unlock()
	if c.idle != nil && !c.idleStopped {
		c.idle.Reset(c.idleFor)
	}
}

func (c *ServerConnection) stopIdle() {
	c.idleMu.Lock()
	defer c.idleMu.Unlock()
	c.idleStopped = true
	if c.idle != nil {
		c.idle.Stop()
	}
}

// release drops a pin taken for a call or reconnect and restarts the idle
// countdown.
func (c *ServerConnection) release() {
	c.inflight.Add(-1)
	c.touchIdle()
}
