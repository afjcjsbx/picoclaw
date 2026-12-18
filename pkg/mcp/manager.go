//go:build !no_mcp

package mcp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/isolation"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

// mcpMaxConcurrentConnect bounds how many MCP servers are started at the same
// time during initialization. Each server is a separate child process (often a
// Node or Python runtime), so connecting every configured server at once can
// spike memory and CPU on constrained devices. All enabled servers are still
// connected; only the startup burst is bounded.
const mcpMaxConcurrentConnect = 4

// defaultMCPCloseTimeout bounds the whole manager shutdown (waiting for
// in-flight calls, closing sessions, and joining observers). Without it a
// single unresponsive MCP server could block gateway shutdown or config reload
// indefinitely.
const defaultMCPCloseTimeout = 10 * time.Second

// loadEnvFile loads environment variables from a file in .env format
// Each line should be in the format: KEY=value
// Lines starting with # are comments
// Empty lines are ignored
func loadEnvFile(path string) (map[string]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("failed to open env file: %w", err)
	}
	defer file.Close()

	envVars := make(map[string]string)
	scanner := bufio.NewScanner(file)
	lineNum := 0

	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())

		// Skip empty lines and comments
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		// Parse KEY=value
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("invalid format at line %d: %s", lineNum, line)
		}

		key := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])

		if key == "" {
			return nil, fmt.Errorf("invalid format at line %d: empty key", lineNum)
		}

		// Remove surrounding quotes if present
		if len(value) >= 2 {
			if (value[0] == '"' && value[len(value)-1] == '"') ||
				(value[0] == '\'' && value[len(value)-1] == '\'') {
				value = value[1 : len(value)-1]
			}
		}

		envVars[key] = value
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading env file: %w", err)
	}

	return envVars, nil
}

func allowedMCPParentEnv(key string) bool {
	return isolation.IsParentEnvAllowed(key)
}

func inheritedMCPEnv(environ []string, inheritAll bool) map[string]string {
	env := make(map[string]string)
	for _, entry := range environ {
		if idx := strings.IndexByte(entry, '='); idx > 0 {
			key := entry[:idx]
			if inheritAll || allowedMCPParentEnv(key) {
				env[key] = entry[idx+1:]
			}
		}
	}
	return env
}

// ServerConnection represents a connection to an MCP server
type ServerConnection struct {
	plugin      bool // Plugin calls are never automatically replayed after disconnect.
	cancel      context.CancelFunc
	forceClose  func() error // kills a stdio child when a graceful close exceeds the deadline
	Config      config.MCPServerConfig
	Session     *mcp.ClientSession
	Tools       []*mcp.Tool
	reconnectMu sync.Mutex

	// Lazy stdio servers only (see lazy.go). A nil Session marks a placeholder
	// whose process is not running.
	inflight atomic.Int32 // calls using this connection; park never swaps it while > 0
	idle     *time.Timer  // stops the process after idleFor without a call
	idleFor  time.Duration

	idleMu      sync.Mutex // guards re-arming idle against stopIdle
	idleStopped bool       // set once the connection was replaced or closed
}

// Manager manages multiple MCP server connections
type Manager struct {
	servers       map[string]*ServerConnection
	statuses      map[string]ServerStatus
	runtimeEvents runtimeevents.Bus
	mu            sync.RWMutex
	closed        atomic.Bool    // set once by Close; read without the mutex to fail closed
	wg            sync.WaitGroup // tracks in-flight CallTool calls
	watchWG       sync.WaitGroup // tracks session disconnect observers and cache writes
	// reconnectMu serializes manual reconnects so two dashboard clicks cannot
	// dial the same server at once. It is separate from mu because dialing can
	// block for a long time and must not hold the registry lock.
	reconnectMu sync.Mutex
	// lazyDir is the tool-schema cache directory; empty keeps every server eager.
	lazyDir string
	// callTimeout is the default per-call timeout for native MCP tools, stored
	// as a duration in nanoseconds. Zero means use the config default.
	callTimeout atomic.Int64
}

var connectServerFunc = connectServer

// ManagerOption configures an MCP manager.
type ManagerOption func(*Manager)

// WithRuntimeEvents injects the runtime event bus used for MCP observations.
func WithRuntimeEvents(eventBus runtimeevents.Bus) ManagerOption {
	return func(m *Manager) {
		m.runtimeEvents = eventBus
	}
}

// WithCallTimeout overrides the default per-call timeout for native MCP tool
// calls. A non-positive duration keeps the default; per-server
// call_timeout_seconds still takes precedence.
func WithCallTimeout(timeout time.Duration) ManagerOption {
	return func(m *Manager) {
		if timeout > 0 {
			m.callTimeout.Store(int64(timeout))
		}
	}
}

// ApplyCallTimeouts updates the per-call timeout settings for live
// connections without redialing them. It is used when a config reload keeps
// existing MCP connections.
func (m *Manager) ApplyCallTimeouts(mcpCfg config.MCPConfig) {
	if m == nil {
		return
	}
	m.callTimeout.Store(int64(mcpCfg.GetCallTimeout()))
	m.mu.Lock()
	for name, conn := range m.servers {
		if conn == nil {
			continue
		}
		if cfg, ok := mcpCfg.Servers[name]; ok {
			conn.Config.CallTimeoutSeconds = cfg.CallTimeoutSeconds
		}
	}
	m.mu.Unlock()
}

// serverEventPayload describes MCP server connection events.
type serverEventPayload struct {
	Server    string `json:"server"`
	Type      string `json:"type,omitempty"`
	URL       string `json:"url,omitempty"`
	Command   string `json:"command,omitempty"`
	Tool      string `json:"tool,omitempty"`
	ToolCount int    `json:"tool_count,omitempty"`
	Error     string `json:"error,omitempty"`
}

// NewManager creates a new MCP manager
func NewManager(opts ...ManagerOption) *Manager {
	m := &Manager{
		servers:  make(map[string]*ServerConnection),
		statuses: make(map[string]ServerStatus),
	}
	m.callTimeout.Store(int64(time.Duration(config.DefaultMCPCallTimeoutSeconds) * time.Second))
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

// LoadFromMCPConfig loads MCP servers from MCP configuration and workspace path,
// taking the MCP section rather than the full Config.
func (m *Manager) LoadFromMCPConfig(
	ctx context.Context,
	mcpCfg config.MCPConfig,
	workspacePath string,
) error {
	m.ApplyCallTimeouts(mcpCfg)
	for name, serverCfg := range mcpCfg.Servers {
		m.setServerStatus(name, serverCfg, initialServerState(mcpCfg.Enabled, serverCfg), nil, nil)
	}
	if !mcpCfg.Enabled {
		logger.InfoCF("mcp", "MCP integration is disabled", nil)
		return nil
	}

	if len(mcpCfg.Servers) == 0 {
		logger.InfoCF("mcp", "No MCP servers configured", nil)
		return nil
	}

	logger.InfoCF("mcp", "Initializing MCP servers",
		map[string]any{
			"count": len(mcpCfg.Servers),
		})

	m.pruneToolCache(mcpCfg.Servers, workspacePath)

	var (
		wg      sync.WaitGroup
		success atomic.Int64
	)
	errs := make(chan error, len(mcpCfg.Servers))
	sem := make(chan struct{}, mcpMaxConcurrentConnect)
	enabledCount := 0

	for name, serverCfg := range mcpCfg.Servers {
		if !serverCfg.Enabled {
			logger.DebugCF("mcp", "Skipping disabled server",
				map[string]any{
					"server": name,
				})
			continue
		}

		enabledCount++
		wg.Add(1)
		go func(name string, serverCfg config.MCPServerConfig, workspace string) {
			defer wg.Done()

			// Bound the number of servers starting concurrently so a large
			// configuration does not spawn all child processes at once. Honor
			// cancellation while waiting for a slot: an interrupted reload must
			// not keep starting new servers after SIGTERM.
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				errs <- ctx.Err()
				return
			}
			defer func() { <-sem }()

			// Resolve relative envFile paths relative to workspace
			if serverCfg.EnvFile != "" && !filepath.IsAbs(serverCfg.EnvFile) {
				if workspace == "" {
					err := fmt.Errorf(
						"workspace path is empty while resolving relative envFile %q for server %s",
						serverCfg.EnvFile,
						name,
					)
					logger.ErrorCF("mcp", "Invalid MCP server configuration",
						map[string]any{
							"server":   name,
							"env_file": serverCfg.EnvFile,
							"error":    err.Error(),
						})
					m.setServerStatus(name, serverCfg, ConnectionError, err, nil)
					errs <- err
					return
				}
				serverCfg.EnvFile = absEnvFile(serverCfg.EnvFile, workspace)
			}

			lazy := m.lazyEnabled(serverCfg)
			if lazy && m.installFromCache(name, serverCfg) {
				success.Add(1)
				return
			}

			if err := m.ConnectServer(ctx, name, serverCfg); err != nil {
				logger.ErrorCF("mcp", "Failed to connect to MCP server",
					map[string]any{
						"server": name,
						"error":  err.Error(),
					})
				errs <- fmt.Errorf("failed to connect to server %s: %w", name, err)
				return
			}
			if lazy {
				// Cache miss: this dial only discovered the tools. Release the
				// process until the first call, but only once the cache holds them:
				// otherwise every start would spawn and stop it again, worse than
				// eager. The idle timer still stops it after idle_timeout_seconds.
				if conn, ok := m.GetServer(name); ok {
					if len(m.loadToolCache(name, serverCfg)) > 0 {
						m.park(name, conn)
					} else {
						logger.WarnCF("mcp", "MCP tool cache is unavailable; keeping the lazy server running",
							map[string]any{"server": name})
					}
				}
			}
			success.Add(1)
		}(name, serverCfg, workspacePath)
	}

	wg.Wait()
	close(errs)

	// Collect errors
	var allErrors []error
	for err := range errs {
		allErrors = append(allErrors, err)
	}

	// Count only the servers connected by this call: pre-existing connections
	// from an earlier load must not mask a fully failed reload.
	connectedCount := int(success.Load())

	// If all enabled servers failed to connect, return aggregated error
	if enabledCount > 0 && connectedCount == 0 {
		logger.ErrorCF("mcp", "All MCP servers failed to connect",
			map[string]any{
				"failed": len(allErrors),
				"total":  enabledCount,
			})
		return errors.Join(allErrors...)
	}

	if len(allErrors) > 0 {
		logger.WarnCF("mcp", "Some MCP servers failed to connect",
			map[string]any{
				"failed":    len(allErrors),
				"connected": connectedCount,
				"total":     enabledCount,
			})
		// Don't fail completely if some servers successfully connected
	}

	logger.InfoCF("mcp", "MCP server initialization complete",
		map[string]any{
			"connected": connectedCount,
			"total":     enabledCount,
		})

	return nil
}

// ConnectServer connects to a single MCP server
func (m *Manager) ConnectServer(
	ctx context.Context,
	name string,
	cfg config.MCPServerConfig,
) error {
	m.setServerStatus(name, cfg, ConnectionConnecting, nil, nil)
	m.publishServerEvent(runtimeevents.KindMCPServerConnecting, name, cfg, 0, nil)
	conn, err := connectServerFunc(ctx, name, cfg)
	if err != nil {
		m.setServerStatus(name, cfg, ConnectionError, err, nil)
		m.publishServerEvent(runtimeevents.KindMCPServerFailed, name, cfg, 0, err)
		return err
	}

	m.mu.Lock()
	if m.closed.Load() {
		m.mu.Unlock()
		if conn.Session != nil {
			_ = conn.Session.Close()
		}
		err := fmt.Errorf("manager is closed")
		m.setServerStatus(name, cfg, ConnectionError, err, nil)
		m.publishServerEvent(runtimeevents.KindMCPServerFailed, name, cfg, 0, err)
		return err
	}
	replaced := m.replaceConnection(name, conn)
	m.setServerStatusLocked(name, cfg, ConnectionConnected, nil, conn.Tools)
	m.watchWG.Add(1)
	m.mu.Unlock()

	// Closing the replaced session can block on the network (a streamable
	// session sends a DELETE on close), so it must never run under m.mu.
	closeReplacedConnection(replaced)
	m.saveToolCache(name, conn)

	// Publish observations after releasing the manager lock: the event bus must
	// never run while the connection registry is locked.
	for _, tool := range conn.Tools {
		toolName := ""
		if tool != nil {
			toolName = tool.Name
		}
		m.publishToolDiscovered(name, cfg, toolName)
	}
	m.publishServerEvent(runtimeevents.KindMCPServerConnected, name, cfg, len(conn.Tools), nil)
	go m.watchServerConnection(name, conn)
	return nil
}

// replaceConnection stores conn under name and returns the connection it
// replaced, if any. Callers must hold m.mu and must hand the returned
// connection to closeReplacedConnection after releasing the lock.
func (m *Manager) replaceConnection(name string, conn *ServerConnection) *ServerConnection {
	previous := m.servers[name]
	m.servers[name] = conn
	if conn.Session != nil && conn.Config.IdleTimeoutSeconds > 0 && m.lazyEnabled(conn.Config) {
		conn.idleFor = idleDuration(conn.Config.IdleTimeoutSeconds)
		conn.idle = time.AfterFunc(conn.idleFor, func() { m.park(name, conn) })
	}
	return previous
}

// closeReplacedConnection releases a connection that was swapped out of the
// registry. Session.Close can block on the network, so callers must not hold
// m.mu. A close error only matters for the connection being replaced; the
// current one is unaffected, so it is not reported.
func closeReplacedConnection(conn *ServerConnection) {
	if conn == nil {
		return
	}
	conn.stopIdle()
	if conn.cancel != nil {
		conn.cancel()
	}
	if conn.Session != nil {
		_ = conn.Session.Close()
	}
}

func (m *Manager) watchServerConnection(name string, conn *ServerConnection) {
	defer m.watchWG.Done()
	if conn == nil || conn.Session == nil {
		return
	}
	err := conn.Session.Wait()
	m.mu.Lock()
	current, ok := m.servers[name]
	if !ok || current != conn {
		m.mu.Unlock()
		return
	}
	if m.lazyEnabled(conn.Config) && !m.closed.Load() {
		// The process ended on its own (a crash or OOM kill; park swaps conn out
		// before closing it, so it never lands here). Leave a placeholder so the
		// next call starts the server cleanly instead of failing on a dead
		// session and reporting the call's outcome as uncertain.
		replaced := m.setIdleLocked(name, conn.Config, conn.Tools)
		m.setServerStatusLocked(name, conn.Config, ConnectionIdle, err, conn.Tools)
		m.mu.Unlock()
		closeReplacedConnection(replaced)
		logger.WarnCF("mcp", "Lazy MCP server process ended; it restarts on the next call",
			map[string]any{"server": name})
		if err != nil {
			m.publishServerEvent(runtimeevents.KindMCPServerFailed, name, conn.Config, len(conn.Tools), err)
		}
		m.publishServerEvent(runtimeevents.KindMCPServerIdle, name, conn.Config, len(conn.Tools), nil)
		return
	}
	state := ConnectionDisconnected
	if err != nil && !m.closed.Load() {
		state = ConnectionError
	}
	m.setServerStatusLocked(name, conn.Config, state, err, conn.Tools)
	m.mu.Unlock()
	if err != nil && !m.closed.Load() {
		m.publishServerEvent(runtimeevents.KindMCPServerFailed, name, conn.Config, len(conn.Tools), err)
	}
}

func connectServer(
	ctx context.Context,
	name string,
	cfg config.MCPServerConfig,
) (*ServerConnection, error) {
	var handler auth.OAuthHandler
	if cfg.OAuth != nil {
		if err := validateOAuthConfig(cfg); err != nil {
			return nil, err
		}
		handler = newStoredOAuthHandler(name, cfg)
	}
	return connectServerWithOAuth(ctx, name, cfg, handler)
}

func connectServerWithOAuth(
	ctx context.Context,
	name string,
	cfg config.MCPServerConfig,
	handler auth.OAuthHandler,
) (*ServerConnection, error) {
	logger.InfoCF("mcp", "Connecting to MCP server",
		map[string]any{
			"server":     name,
			"command":    cfg.Command,
			"args_count": len(cfg.Args),
		})

	transportType := config.EffectiveMCPTransportType(cfg)
	if transportType == "" {
		return nil, fmt.Errorf("either URL or command must be provided")
	}

	var transport mcp.Transport
	var forceClose func() error
	switch transportType {
	case "sse", "http":
		var err error
		transport, err = buildHTTPTransport(name, cfg, transportType, handler, nativeHTTPTransport)
		if err != nil {
			return nil, err
		}
	case "stdio":
		var err error
		transport, err = buildNativeStdioTransport(ctx, name, cfg)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf(
			"unsupported transport type %q (supported: stdio, sse, http)",
			transportType,
		)
	}

	if fc, ok := transport.(interface{ ForceClose() error }); ok {
		forceClose = fc.ForceClose
	}

	dialed, err := dialServer(ctx, "picoclaw", transport, name)
	if err != nil {
		// A canceled or failed handshake can leave a stdio child behind; kill
		// it before returning so failed reloads do not leak MCP processes.
		if forceClose != nil {
			_ = forceClose()
		}
		return nil, fmt.Errorf("failed to connect: %w", err)
	}

	// Get server info
	initResult := dialed.Session.InitializeResult()
	logger.InfoCF("mcp", "Connected to MCP server",
		map[string]any{
			"server":        name,
			"serverName":    initResult.ServerInfo.Name,
			"serverVersion": initResult.ServerInfo.Version,
			"protocol":      initResult.ProtocolVersion,
		})

	return &ServerConnection{
		Config:     cfg,
		Session:    dialed.Session,
		Tools:      dialed.Tools,
		forceClose: forceClose,
	}, nil
}

// GetServers returns all connected servers
func (m *Manager) GetServers() map[string]*ServerConnection {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make(map[string]*ServerConnection, len(m.servers))
	for k, v := range m.servers {
		result[k] = v
	}
	return result
}

// GetServer returns a specific server connection
func (m *Manager) GetServer(name string) (*ServerConnection, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	conn, ok := m.servers[name]
	return conn, ok
}

// callTimeoutFor returns the effective per-call timeout for conn. Plugin
// servers have their own call_timeout_ms guard and keep it unless the server
// config sets an explicit per-server timeout.
func (m *Manager) callTimeoutFor(conn *ServerConnection) time.Duration {
	if conn == nil {
		return 0
	}
	if timeout := conn.Config.GetCallTimeout(); timeout > 0 {
		return timeout
	}
	if conn.plugin {
		return 0
	}
	if timeout := time.Duration(m.callTimeout.Load()); timeout > 0 {
		return timeout
	}
	return time.Duration(config.DefaultMCPCallTimeoutSeconds) * time.Second
}

// callToolError wraps a timeout that belongs to the per-call guard (not a
// caller cancellation or deadline) so callers can detect context.DeadlineExceeded
// and see which call exceeded its budget.
func callToolError(
	parent, callCtx context.Context,
	serverName, toolName string,
	timeout time.Duration,
	err error,
) error {
	if err == nil || timeout <= 0 {
		return err
	}
	if parent.Err() == nil && errors.Is(callCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf(
			"MCP tool %s on server %s timed out after %s: %w",
			toolName,
			serverName,
			timeout,
			context.DeadlineExceeded,
		)
	}
	return err
}

// CallTool calls a tool on a specific server
func (m *Manager) CallTool(
	ctx context.Context,
	serverName, toolName string,
	arguments map[string]any,
) (*mcp.CallToolResult, error) {
	// Check if closed before acquiring lock (fast path)
	if m.closed.Load() {
		return nil, fmt.Errorf("manager is closed")
	}

	var timeout time.Duration
	m.mu.RLock()
	// Double-check after acquiring lock to prevent TOCTOU race
	if m.closed.Load() {
		m.mu.RUnlock()
		return nil, fmt.Errorf("manager is closed")
	}
	conn, ok := m.servers[serverName]
	if ok {
		timeout = m.callTimeoutFor(conn)
		m.wg.Add(1) // Add to WaitGroup while holding the lock
		// Pin under the same lock park uses to swap, so a call can never lose
		// its connection to an idle stop between lookup and use.
		conn.inflight.Add(1)
	}
	m.mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("server %s not found", serverName)
	}
	defer m.wg.Done()
	// conn is reassigned on lazy start or reconnect; the call always holds
	// exactly one pin, on the current conn.
	defer func() { conn.release() }()

	callCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	// A nil Session is a lazy placeholder: start the server on first use.
	var err error
	if conn, err = m.ensureStarted(callCtx, serverName, conn); err != nil {
		return nil, callToolError(ctx, callCtx, serverName, toolName, timeout, err)
	}

	params := &mcp.CallToolParams{
		Name:      toolName,
		Arguments: arguments,
	}
	replaySafe := mcpToolIsReadOnly(conn, toolName)

	result, err := conn.Session.CallTool(callCtx, params)
	if err != nil {
		if !conn.plugin && shouldReconnectCallError(err, conn.Config) {
			logger.WarnCF("mcp", "MCP server session was lost during tool call, reconnecting",
				map[string]any{
					"server": serverName,
					"tool":   toolName,
					"replay": replaySafe,
					"error":  err.Error(),
				})

			reconnectedConn, reconnectErr := m.reconnectServer(callCtx, serverName, conn)
			if reconnectErr != nil {
				return nil, callToolError(
					ctx, callCtx, serverName, toolName, timeout,
					fmt.Errorf("failed to recover lost MCP session: %w", reconnectErr),
				)
			}
			if !replaySafe {
				reconnectedConn.release()
				return nil, fmt.Errorf(
					"%w: server %s reconnected; check whether the previous call took effect before retrying",
					errCallOutcomeUncertain,
					serverName,
				)
			}

			conn.release()
			var startErr error
			if conn, startErr = m.ensureStarted(callCtx, serverName, reconnectedConn); startErr != nil {
				return nil, callToolError(
					ctx, callCtx, serverName, toolName, timeout,
					fmt.Errorf("failed to call tool: %w", startErr),
				)
			}
			result, err = conn.Session.CallTool(callCtx, params)
			if err == nil {
				return result, nil
			}
		}

		err = callToolError(ctx, callCtx, serverName, toolName, timeout, err)
		return nil, fmt.Errorf("failed to call tool: %w", err)
	}

	return result, nil
}

// listServerTools lists the tools exposed by a session. A single listing error
// is logged and skipped so one bad tool does not hide the rest, but a server
// that yields no tools and at least one error has failed to list, and the
// caller must not report it as connected with an empty toolset.
func listServerTools(
	ctx context.Context,
	name string,
	session *mcp.ClientSession,
	initResult *mcp.InitializeResult,
) ([]*mcp.Tool, error) {
	if initResult.Capabilities.Tools == nil {
		return nil, nil
	}

	var (
		tools      []*mcp.Tool
		firstErr   error
		listErrors int
	)
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			listErrors++
			if firstErr == nil {
				firstErr = err
			}
			logger.WarnCF("mcp", "Error listing tool",
				map[string]any{
					"server": name,
					"error":  err.Error(),
				})
			continue
		}
		tools = append(tools, tool)
	}

	if len(tools) == 0 && firstErr != nil {
		return nil, fmt.Errorf("failed to list tools from MCP server %s: %w", name, firstErr)
	}

	logger.InfoCF("mcp", "Listed tools from MCP server",
		map[string]any{
			"server":    name,
			"toolCount": len(tools),
			"errors":    listErrors,
		})

	return tools, nil
}

// errCallOutcomeUncertain reports that a tool call lost its session and the
// manager reconnected without replaying the call. The tool may or may not have
// completed on the server before the session was lost.
var errCallOutcomeUncertain = errors.New("MCP tool call outcome uncertain after session loss")

// mcpSessionGateCode is the JSON-RPC code used by the TypeScript MCP SDK
// streamable-HTTP example when a request carries a session ID the server no
// longer knows.
const mcpSessionGateCode = -32000

func shouldReconnectCallError(err error, cfg config.MCPServerConfig) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	// A terminal transport error permanently poisons the streamable session
	// (go-sdk#683): every later call fails with ErrConnectionClosed until a
	// fresh session is dialed.
	if errors.Is(err, mcp.ErrConnectionClosed) || strings.Contains(msg, mcp.ErrConnectionClosed.Error()) {
		return true
	}
	if errors.Is(err, mcp.ErrSessionMissing) || strings.Contains(msg, mcp.ErrSessionMissing.Error()) {
		return true
	}

	// The remaining cases are HTTP status heuristics: a stdio server cannot
	// answer with an HTTP 400/404.
	switch config.EffectiveMCPTransportType(cfg) {
	case "http", "sse":
	default:
		return false
	}

	var rpcErr *jsonrpc.Error
	hasRPCError := errors.As(err, &rpcErr) && rpcErr != nil

	// GitHub answers an expired Mcp-Session-Id with HTTP 400 and the plain-text
	// body "invalid session". The SDK cannot decode that body, so it surfaces only
	// "Bad Request" and marks the connection terminal. Reconnect so the next
	// attempt negotiates a fresh session. A JSON-RPC 400 is usually a per-call
	// rejection and must not trigger a reconnect unless it is the session gate.
	if strings.HasSuffix(msg, ": "+strings.ToLower(http.StatusText(http.StatusBadRequest))) {
		if !hasRPCError {
			// No structured error survived: this is either the plain-text body
			// GitHub sends for an expired session, or a JSON-RPC rejection whose
			// type was lost in wrapping. Only the latter mentions a transport
			// rejection, and then only a session-related one is recoverable.
			if strings.Contains(msg, "rejected by transport:") {
				return strings.Contains(msg, "session")
			}
			return true
		}
		return rpcErr.Code == mcpSessionGateCode && isMCPSessionGateMessage(rpcErr.Message)
	}

	// Servers answering a stale Mcp-Session-Id with HTTP 404 plus a JSON-RPC error
	// body make the SDK return "<rpc error>: rejected by transport: Not Found"
	// instead of ErrSessionMissing, and keep the dead session bound to the connection.
	return strings.HasSuffix(msg, "rejected by transport: "+strings.ToLower(http.StatusText(http.StatusNotFound)))
}

// isMCPSessionGateMessage matches the two lost-session answers produced by the
// TypeScript MCP SDK's streamable-HTTP example. The match is intentionally
// exact: a per-call error that merely quotes these words must not reconnect.
func isMCPSessionGateMessage(message string) bool {
	message = strings.TrimSpace(message)
	return strings.EqualFold(message, "Bad Request: No valid session ID provided") ||
		strings.EqualFold(message, "Bad Request: Server not initialized")
}

// mcpToolIsReadOnly reports whether the server advertised the tool as
// read-only. Tools without annotations are treated as write-capable: replaying
// them after a lost session could execute the action twice.
func mcpToolIsReadOnly(conn *ServerConnection, toolName string) bool {
	if conn == nil {
		return false
	}
	for _, tool := range conn.Tools {
		if tool != nil && tool.Name == toolName {
			return tool.Annotations != nil && tool.Annotations.ReadOnlyHint
		}
	}
	return false
}

// detachedDialContext returns a context canceled with ctx that carries none of
// ctx's values. The SDK keeps the dial context for the life of the session, so
// dialing with a tool call's context would pin that turn's values (tool context,
// channel, session) for as long as the process runs. Call the returned func once
// the dial returns to drop the link to ctx.
func detachedDialContext(ctx context.Context) (context.Context, func()) {
	dial, cancel := context.WithCancel(context.Background())
	stop := context.AfterFunc(ctx, cancel)
	return dial, func() { stop() }
}

// ensureStarted turns conn into a live connection, starting a lazy server when
// conn is its placeholder. The caller holds one pin and always keeps exactly one:
// the returned connection carries it, also on error, so the caller releases it
// once. The bound covers another caller's start being idle-stopped before we see
// it.
func (m *Manager) ensureStarted(
	ctx context.Context,
	serverName string,
	conn *ServerConnection,
) (*ServerConnection, error) {
	for i := 0; conn.Session == nil; i++ {
		if i == 2 {
			return conn, fmt.Errorf("MCP server %s did not start", serverName)
		}
		next, err := m.reconnectServer(ctx, serverName, conn)
		if err != nil {
			return conn, fmt.Errorf("failed to start MCP server %s: %w", serverName, err)
		}
		conn.release()
		conn = next
	}
	return conn, nil
}

// reconnectServer redials serverName and returns the connection that replaced
// staleConn. The caller must hold a pin on staleConn, which keeps an idle stop
// from swapping it out mid-dial (the status would stay "connecting" for a
// connection nobody owns). The returned connection is pinned for the caller too,
// under m.mu, so an idle stop cannot close it before the caller uses it; the
// caller drops that pin with release.
func (m *Manager) reconnectServer(
	ctx context.Context,
	serverName string,
	staleConn *ServerConnection,
) (*ServerConnection, error) {
	if staleConn == nil {
		return nil, fmt.Errorf("server %s not found", serverName)
	}

	staleConn.reconnectMu.Lock()
	defer staleConn.reconnectMu.Unlock()

	if m.closed.Load() {
		return nil, fmt.Errorf("manager is closed")
	}

	m.mu.RLock()
	currentConn, ok := m.servers[serverName]
	if ok && currentConn != staleConn {
		currentConn.inflight.Add(1)
	}
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("server %s not found", serverName)
	}
	if currentConn != staleConn {
		return currentConn, nil
	}

	m.setServerStatus(serverName, staleConn.Config, ConnectionConnecting, nil, staleConn.Tools)
	m.publishServerEvent(runtimeevents.KindMCPServerConnecting, serverName, staleConn.Config, len(staleConn.Tools), nil)
	dialCtx, linked := detachedDialContext(ctx)
	freshConn, err := connectServerFunc(dialCtx, serverName, staleConn.Config)
	linked()
	if err != nil {
		m.setServerStatus(serverName, staleConn.Config, ConnectionError, err, staleConn.Tools)
		m.publishServerEvent(runtimeevents.KindMCPServerFailed, serverName, staleConn.Config, len(staleConn.Tools), err)
		return nil, err
	}

	m.mu.Lock()
	if m.closed.Load() {
		m.mu.Unlock()
		_ = freshConn.Session.Close()
		return nil, fmt.Errorf("manager is closed")
	}

	currentConn, ok = m.servers[serverName]
	if !ok {
		m.mu.Unlock()
		_ = freshConn.Session.Close()
		return nil, fmt.Errorf("server %s not found", serverName)
	}

	if currentConn == staleConn {
		freshConn.inflight.Add(1) // before replaceConnection arms the idle timer
		replaced := m.replaceConnection(serverName, freshConn)
		m.setServerStatusLocked(serverName, freshConn.Config, ConnectionConnected, nil, freshConn.Tools)
		m.watchWG.Add(1)
		saveCache := m.lazyEnabled(freshConn.Config)
		if saveCache {
			m.watchWG.Add(1)
		}
		m.mu.Unlock()
		m.publishServerEvent(
			runtimeevents.KindMCPServerConnected,
			serverName,
			freshConn.Config,
			len(freshConn.Tools),
			nil,
		)
		go m.watchServerConnection(serverName, freshConn)
		closeReplacedConnection(replaced)
		if saveCache {
			// The caller is waiting to use freshConn; the cache file is not needed
			// until the next start.
			go func() {
				defer m.watchWG.Done()
				m.saveToolCache(serverName, freshConn)
			}()
		}
		return freshConn, nil
	}

	currentConn.inflight.Add(1)
	m.mu.Unlock()
	_ = freshConn.Session.Close()
	return currentConn, nil
}

// IsClosed reports whether Close has started. It is safe to call on nil.
func (m *Manager) IsClosed() bool {
	return m != nil && m.closed.Load()
}

// Close closes all server connections. The whole shutdown is bounded by
// defaultMCPCloseTimeout so one unresponsive server cannot block the caller.
func (m *Manager) Close() error {
	return m.CloseWithTimeout(defaultMCPCloseTimeout)
}

// CloseWithContext closes all server connections, aborting the wait as soon as
// ctx is canceled (for example when SIGTERM interrupts a config reload).
func (m *Manager) CloseWithContext(ctx context.Context) error {
	return m.close(ctx, defaultMCPCloseTimeout)
}

// CloseWithTimeout closes all server connections within timeout.
func (m *Manager) CloseWithTimeout(timeout time.Duration) error {
	return m.close(context.Background(), timeout)
}

func (m *Manager) close(parent context.Context, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = defaultMCPCloseTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	// Set closed=true while holding the same lock CallTool holds across its
	// closed check and wg.Add. This guarantees that once the swap returns, no
	// CallTool can still be between the check and the Add, so waiting for the
	// group actually covers every in-flight call. Clearing the registry and
	// marking statuses here also makes diagnostics reflect the shutdown
	// immediately, even if a session close hangs.
	m.mu.Lock()
	if m.closed.Swap(true) {
		m.mu.Unlock()
		return nil // already closed
	}
	servers := m.servers
	m.servers = make(map[string]*ServerConnection)
	for name, status := range m.statuses {
		if status.State != ConnectionDisabled {
			status.State = ConnectionDisconnected
			status.Error = ""
			m.statuses[name] = status
		}
	}
	m.mu.Unlock()

	logger.InfoCF("mcp", "Closing all MCP server connections",
		map[string]any{
			"count": len(servers),
		})

	// In-flight tool calls must finish before their sessions are closed, but a
	// stuck call must not pin the shutdown forever.
	if !waitGroupWithin(ctx, &m.wg) {
		logger.WarnCF("mcp", "Timed out waiting for in-flight MCP calls; closing sessions anyway",
			map[string]any{"timeout": timeout.String()})
	}

	type closeResult struct {
		name string
		conn *ServerConnection
		err  error
	}

	results := make(chan closeResult, len(servers))
	closing := 0
	for name, conn := range servers {
		if conn == nil {
			continue
		}
		conn.stopIdle()
		if conn.cancel != nil {
			conn.cancel()
		}
		if conn.Session == nil {
			continue
		}
		closing++
		go func(name string, conn *ServerConnection) {
			results <- closeResult{name: name, conn: conn, err: conn.Session.Close()}
		}(name, conn)
	}

	var errs []error
	remaining := closing
	for remaining > 0 {
		select {
		case res := <-results:
			remaining--
			if res.err == nil {
				continue
			}
			// Plugin shutdown cancels process lifetime before joining sessions.
			// A terminated child is expected here, not a new component failure.
			var exitErr *exec.ExitError
			if res.conn != nil && res.conn.plugin &&
				(errors.As(res.err, &exitErr) || errors.Is(res.err, os.ErrClosed) || errors.Is(res.err, context.Canceled)) {
				continue
			}
			logger.ErrorCF("mcp", "Failed to close server connection",
				map[string]any{
					"server": res.name,
					"error":  res.err.Error(),
				})
			errs = append(errs, fmt.Errorf("server %s: %w", res.name, res.err))
		case <-ctx.Done():
			logger.WarnCF("mcp", "Timed out closing MCP server connections",
				map[string]any{
					"remaining": remaining,
					"timeout":   timeout.String(),
					"cause":     ctx.Err().Error(),
				})
			// Graceful close did not finish for every server: kill the stdio
			// children that are still around so they do not outlive the
			// gateway or accumulate across reloads.
			for _, conn := range servers {
				if conn != nil && conn.forceClose != nil {
					if err := conn.forceClose(); err != nil && !errors.Is(err, os.ErrProcessDone) {
						logger.WarnCF("mcp", "Failed to force-close MCP server process",
							map[string]any{"error": err.Error()})
					}
				}
			}
			errs = append(errs, fmt.Errorf("closing %d server(s): %w", remaining, ctx.Err()))
			remaining = 0
		}
	}

	if !waitGroupWithin(ctx, &m.watchWG) {
		logger.WarnCF("mcp", "Timed out waiting for MCP session observers to stop",
			map[string]any{"timeout": timeout.String()})
	}

	if len(errs) > 0 {
		return fmt.Errorf("failed to close %d server(s): %w", len(errs), errors.Join(errs...))
	}

	return nil
}

// waitGroupWithin waits for wg but gives up when ctx is done. The goroutine
// waiting on wg is harmless: wg is never reused after Close.
func waitGroupWithin(ctx context.Context, wg *sync.WaitGroup) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}
