package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/caarlos0/env/v11"
	"golang.org/x/net/http/httpguts"

	"github.com/afjcjsbx/picoclaw/pkg"
	"github.com/afjcjsbx/picoclaw/pkg/constants"
	"github.com/afjcjsbx/picoclaw/pkg/fileutil"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	providercommon "github.com/afjcjsbx/picoclaw/pkg/providers/common"
)

// rrCounter is a global counter for round-robin load balancing across models.
var rrCounter atomic.Uint64

// CurrentVersion is the latest config schema version
const CurrentVersion = 3

func init() {
	initChannel()
}

// Config is the current config structure with version support.
type Config struct {
	// Config schema version for migration.
	Version   int             `json:"version"             yaml:"-"`
	Isolation IsolationConfig `json:"isolation,omitempty" yaml:"-"`
	Agents    AgentsConfig    `json:"agents"              yaml:"-"`
	Session   SessionConfig   `json:"session,omitempty"   yaml:"-"`
	Evolution EvolutionConfig `json:"evolution,omitempty" yaml:"-"`
	Channels  ChannelsConfig  `json:"channel_list"        yaml:"channel_list"`
	ModelList SecureModelList `json:"model_list"          yaml:"model_list"` // New model-centric provider configuration
	Gateway   GatewayConfig   `json:"gateway"             yaml:"-"`
	Events    EventsConfig    `json:"events,omitempty"    yaml:"-"`
	Hooks     HooksConfig     `json:"hooks,omitempty"     yaml:"-"`
	Plugins   PluginsConfig   `json:"plugins,omitempty"   yaml:"-"`
	Tools     ToolsConfig     `json:"tools"               yaml:",inline"`
	Heartbeat HeartbeatConfig `json:"heartbeat"           yaml:"-"`
	Power     PowerConfig     `json:"power,omitzero"      yaml:"-"`
	Devices   DevicesConfig   `json:"devices"             yaml:"-"`
	Voice     VoiceConfig     `json:"voice"               yaml:"-"`
	// A2AAgents are remote A2A agents the a2a_* tools can call.
	A2AAgents A2AAgents `json:"a2a_agents,omitempty" yaml:"a2a_agents,omitempty"`
	// BuildInfo contains build-time version information
	BuildInfo BuildInfo `json:"build_info,omitempty" yaml:"-"`

	// EphemeralSessions is a runtime-only flag used by headless CLI runs
	// (--no-session). When true agents keep conversation state in memory and
	// no session or context-manager store is created or written to disk.
	EphemeralSessions bool `json:"-" yaml:"-"`

	// cache for sensitive values and compiled regex (computed once)
	sensitiveCache *SensitiveDataCache
}

type EvolutionConfig struct {
	Enabled         bool     `json:"enabled,omitempty"`
	Mode            string   `json:"mode,omitempty"`
	StateDir        string   `json:"state_dir,omitempty"`
	MinTaskCount    int      `json:"min_task_count,omitempty"`
	MinSuccessRatio float64  `json:"min_success_ratio,omitempty"`
	ColdPathTrigger string   `json:"cold_path_trigger,omitempty"`
	ColdPathTimes   []string `json:"cold_path_times,omitempty"`

	// Cadence for the after_turn trigger. The cold path waits for enough
	// turns or tool calls, then for the workspace to stay idle, and never
	// more often than IntervalHours. Zero disables a threshold.
	ReviewEveryTurns     int `json:"review_every_turns"`
	ReviewEveryToolCalls int `json:"review_every_tool_calls"`
	MinIdleMinutes       int `json:"min_idle_minutes"`
	IntervalHours        int `json:"interval_hours"`

	// Model optionally routes evolution clustering, judging, and drafting to a
	// cheaper auxiliary model. Empty uses the agent's default model.
	Model string `json:"model,omitempty"`
	// MaxInputChars bounds the characters sent to the provider per evolution
	// request. Zero disables the bound.
	MaxInputChars int `json:"max_input_chars"`
	// MaxCallsPerRun bounds LLM calls in one cold path. Zero disables the cap.
	MaxCallsPerRun int `json:"max_calls_per_run"`
	// SkipWhenBusy makes a cold path fall back to heuristics while another
	// cold path is already waiting on the provider.
	SkipWhenBusy bool `json:"skip_when_busy"`

	// Deprecated: use MinTaskCount.
	MinCaseCount int `json:"min_case_count,omitempty"`
	// Deprecated: use MinSuccessRatio.
	MinSuccessRate float64 `json:"min_success_rate,omitempty"`
}

func (c EvolutionConfig) MarshalJSON() ([]byte, error) {
	out := struct {
		Enabled         bool     `json:"enabled,omitempty"`
		Mode            string   `json:"mode,omitempty"`
		StateDir        string   `json:"state_dir,omitempty"`
		MinTaskCount    int      `json:"min_task_count,omitempty"`
		MinSuccessRatio float64  `json:"min_success_ratio,omitempty"`
		ColdPathTrigger string   `json:"cold_path_trigger,omitempty"`
		ColdPathTimes   []string `json:"cold_path_times,omitempty"`

		ReviewEveryTurns     int    `json:"review_every_turns"`
		ReviewEveryToolCalls int    `json:"review_every_tool_calls"`
		MinIdleMinutes       int    `json:"min_idle_minutes"`
		IntervalHours        int    `json:"interval_hours"`
		Model                string `json:"model,omitempty"`
		MaxInputChars        int    `json:"max_input_chars"`
		MaxCallsPerRun       int    `json:"max_calls_per_run"`
		SkipWhenBusy         bool   `json:"skip_when_busy"`
	}{
		Enabled:         c.Enabled,
		Mode:            c.Mode,
		StateDir:        c.StateDir,
		MinTaskCount:    c.EffectiveMinTaskCount(),
		MinSuccessRatio: c.EffectiveMinSuccessRatio(),
		ColdPathTrigger: strings.TrimSpace(c.ColdPathTrigger),
		ColdPathTimes:   c.EffectiveColdPathTimes(),

		ReviewEveryTurns:     c.EffectiveReviewEveryTurns(),
		ReviewEveryToolCalls: c.EffectiveReviewEveryToolCalls(),
		MinIdleMinutes:       c.EffectiveMinIdleMinutes(),
		IntervalHours:        c.EffectiveIntervalHours(),
		Model:                strings.TrimSpace(c.Model),
		MaxInputChars:        c.EffectiveMaxInputChars(),
		MaxCallsPerRun:       c.EffectiveMaxCallsPerRun(),
		SkipWhenBusy:         c.SkipWhenBusy,
	}
	if !out.Enabled {
		out.Mode = ""
		out.ColdPathTrigger = ""
		out.ColdPathTimes = nil
	}
	return json.Marshal(out)
}

func (c EvolutionConfig) EffectiveMode() string {
	if !c.Enabled {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(c.Mode)) {
	case "draft":
		return "draft"
	case "apply":
		return "apply"
	case "", "observe":
		return "observe"
	default:
		return "observe"
	}
}

func (c EvolutionConfig) RunsColdPathAutomatically() bool {
	return c.RunsColdPathAfterTurn() || c.RunsColdPathScheduled()
}

func (c EvolutionConfig) ColdPathTriggerMode() string {
	if c.EffectiveMode() != "draft" && c.EffectiveMode() != "apply" {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(c.ColdPathTrigger)) {
	case "", "after_turn":
		return "after_turn"
	case "scheduled":
		return "scheduled"
	case "manual", "none", "off":
		return "manual"
	default:
		return "after_turn"
	}
}

func (c EvolutionConfig) RunsColdPathAfterTurn() bool {
	return c.ColdPathTriggerMode() == "after_turn"
}

func (c EvolutionConfig) RunsColdPathScheduled() bool {
	return c.ColdPathTriggerMode() == "scheduled"
}

func (c EvolutionConfig) EffectiveMinTaskCount() int {
	if c.MinTaskCount > 0 {
		return c.MinTaskCount
	}
	if c.MinCaseCount > 0 {
		return c.MinCaseCount
	}
	return 2
}

func (c EvolutionConfig) EffectiveMinSuccessRatio() float64 {
	ratio := c.MinSuccessRatio
	if ratio <= 0 {
		ratio = c.MinSuccessRate
	}
	// The documented range is (0, 1]; anything else (including NaN) falls back
	// to the default instead of silently disabling pattern generation.
	if ratio > 0 && ratio <= 1 {
		return ratio
	}
	return 0.7
}

func (c EvolutionConfig) EffectiveReviewEveryTurns() int {
	return max(0, c.ReviewEveryTurns)
}

func (c EvolutionConfig) EffectiveReviewEveryToolCalls() int {
	return max(0, c.ReviewEveryToolCalls)
}

func (c EvolutionConfig) EffectiveMinIdleMinutes() int {
	return max(0, c.MinIdleMinutes)
}

func (c EvolutionConfig) EffectiveIntervalHours() int {
	return max(0, c.IntervalHours)
}

func (c EvolutionConfig) EffectiveMaxInputChars() int {
	return max(0, c.MaxInputChars)
}

func (c EvolutionConfig) EffectiveMaxCallsPerRun() int {
	return max(0, c.MaxCallsPerRun)
}

func (c EvolutionConfig) EffectiveColdPathTimes() []string {
	out := make([]string, 0, len(c.ColdPathTimes))
	for _, value := range c.ColdPathTimes {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		out = append(out, value)
	}
	return out
}

// Isolation backend names. "auto" selects the native backend for the current
// platform; the other values are explicit choices.
const (
	IsolationBackendAuto       = "auto"
	IsolationBackendBubblewrap = "bubblewrap"
	IsolationBackendSeatbelt   = "seatbelt"
	IsolationBackendWindows    = "windows"
	IsolationBackendDocker     = "docker"
)

// IsolationConfig controls subprocess isolation for commands started by PicoClaw.
// It is applied by the isolation package rather than by sandboxing the main process.
type IsolationConfig struct {
	Enabled     bool                  `json:"enabled,omitempty"`
	Backend     string                `json:"backend,omitempty"`
	ExposePaths []ExposePath          `json:"expose_paths,omitempty"`
	Docker      DockerIsolationConfig `json:"docker,omitempty"`
	// BlockNetwork keeps child processes off the host network. On Linux this
	// uses a network namespace; on the Docker backend it maps to --network none.
	// Default false (host network shared).
	BlockNetwork bool `json:"block_network,omitempty"`
}

// DockerIsolationConfig controls the Docker isolation backend. Every child
// process runs with docker run inside Image, which must provide the command,
// its runtime dependencies and a POSIX shell for the exec tool.
type DockerIsolationConfig struct {
	Image string `json:"image,omitempty"`
	// MCPImage is an optional Docker image override for MCP stdio servers.
	// Empty uses Image; a server entry can override it with isolation_image.
	MCPImage string `json:"mcp_image,omitempty"`
	// Host is an optional Docker daemon endpoint (DOCKER_HOST syntax, for
	// example ssh://user@host or tcp://host:2376). Empty uses Docker's normal
	// DOCKER_HOST / context / default endpoint resolution.
	Host string `json:"host,omitempty"`
	// RemoteRoot is the instance-root path on the Docker host when the daemon
	// runs on another machine with a shared filesystem at a different path.
	// Empty keeps the local path. Container targets keep the local paths.
	RemoteRoot string   `json:"remote_root,omitempty"`
	Network    string   `json:"network,omitempty"`
	User       string   `json:"user,omitempty"`
	Pull       string   `json:"pull,omitempty"`
	ExtraArgs  []string `json:"extra_args,omitempty"`
}

// EffectiveBackend normalizes the configured backend name. Unknown values are
// returned lowercased so preflight can report them instead of silently falling
// back to the platform default.
func (c IsolationConfig) EffectiveBackend() string {
	switch strings.ToLower(strings.TrimSpace(c.Backend)) {
	case "", IsolationBackendAuto, "native":
		return IsolationBackendAuto
	case IsolationBackendBubblewrap, "bwrap":
		return IsolationBackendBubblewrap
	case IsolationBackendSeatbelt, "sandbox-exec", "sandbox_exec":
		return IsolationBackendSeatbelt
	case IsolationBackendWindows, "restricted-token", "restricted_token":
		return IsolationBackendWindows
	case IsolationBackendDocker:
		return IsolationBackendDocker
	default:
		return strings.ToLower(strings.TrimSpace(c.Backend))
	}
}

// EffectiveDockerNetwork returns the container network mode. block_network
// forces none; otherwise an empty docker.network keeps Docker's default network.
func (c IsolationConfig) EffectiveDockerNetwork() string {
	if c.BlockNetwork {
		return "none"
	}
	return c.Docker.EffectiveNetwork()
}

// DockerNetworkEnabled reports whether containers can use networking.
func (c IsolationConfig) DockerNetworkEnabled() bool {
	return !strings.EqualFold(c.EffectiveDockerNetwork(), "none")
}

// EffectiveNetwork returns the docker --network value to use. An empty value
// keeps Docker's default network; "none" disables container networking.
func (c DockerIsolationConfig) EffectiveNetwork() string {
	value := strings.TrimSpace(c.Network)
	if strings.EqualFold(value, "none") {
		return "none"
	}
	return value
}

// EffectiveMCPImage returns the image for MCP stdio servers: mcp_image when
// set, otherwise the base image used by other isolated commands.
func (c DockerIsolationConfig) EffectiveMCPImage() string {
	if value := strings.TrimSpace(c.MCPImage); value != "" {
		return value
	}
	return strings.TrimSpace(c.Image)
}

// EffectivePull returns the docker --pull policy. Empty defaults to "missing".
func (c DockerIsolationConfig) EffectivePull() string {
	value := strings.ToLower(strings.TrimSpace(c.Pull))
	if value == "" {
		return "missing"
	}
	return value
}

// EffectiveHost returns the configured Docker daemon endpoint, if any.
func (c DockerIsolationConfig) EffectiveHost() string {
	return strings.TrimSpace(c.Host)
}

// EffectiveRemoteRoot returns the configured Docker-host instance-root path.
func (c DockerIsolationConfig) EffectiveRemoteRoot() string {
	return strings.TrimSpace(c.RemoteRoot)
}

// ExposePath describes a host path that should remain visible inside the isolated
// child-process environment. macOS Seatbelt supports same-path access, not remapping.
type ExposePath struct {
	Source string `json:"source"`
	Target string `json:"target,omitempty"`
	Mode   string `json:"mode"`
}

// FilterSensitiveData filters sensitive values from content before sending to LLM.
// This prevents the LLM from seeing its own credentials.
// Uses strings.Replacer for O(n+m) performance (computed once per SecurityConfig).
// Short content (below FilterMinLength) is returned unchanged for performance.
func (c *Config) FilterSensitiveData(content string) string {
	if c == nil {
		return content
	}
	// Check if filtering is enabled (default: true)
	if !c.Tools.IsFilterSensitiveDataEnabled() {
		return content
	}
	// Fast path: skip filtering for short content
	if len(content) < c.Tools.GetFilterMinLength() {
		return content
	}
	return c.SensitiveDataReplacer().Replace(content)
}

type HooksConfig struct {
	Enabled  bool               `json:"enabled"`
	Defaults HookDefaultsConfig `json:"defaults,omitempty"`
	// Deprecated: Builtins is a no-op; in-process hook factories are no longer
	// supported. The field is kept so existing configs that contain hooks.builtins
	// are still accepted rather than failing the unknown-field check.
	Builtins  map[string]BuiltinHookConfig `json:"builtins,omitempty"`
	Processes map[string]ProcessHookConfig `json:"processes,omitempty"`
}

type HookDefaultsConfig struct {
	ObserverTimeoutMS    int `json:"observer_timeout_ms,omitempty"`
	InterceptorTimeoutMS int `json:"interceptor_timeout_ms,omitempty"`
	ApprovalTimeoutMS    int `json:"approval_timeout_ms,omitempty"`
}

type BuiltinHookConfig struct {
	Enabled  bool            `json:"enabled"`
	Priority int             `json:"priority,omitempty"`
	Config   json.RawMessage `json:"config,omitempty"`
}

type ProcessHookConfig struct {
	Enabled   bool              `json:"enabled"`
	Priority  int               `json:"priority,omitempty"`
	Transport string            `json:"transport,omitempty"`
	Command   []string          `json:"command,omitempty"`
	Dir       string            `json:"dir,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Observe   []string          `json:"observe,omitempty"`
	Intercept []string          `json:"intercept,omitempty"`
	// FailOpen opts this process hook out of fail-closed before_tool /
	// before_llm handling. Default false denies tools or aborts turns when the
	// hook errors or times out.
	FailOpen bool `json:"fail_open,omitempty"`
}

// BuildInfo contains build-time version information
type BuildInfo struct {
	Version   string `json:"version"`
	GitCommit string `json:"git_commit"`
	BuildTime string `json:"build_time"`
	GoVersion string `json:"go_version"`
}

// MarshalJSON implements custom JSON marshaling for Config
// to omit providers section when empty and session when empty.
func (c *Config) MarshalJSON() ([]byte, error) {
	type Alias Config
	aux := &struct {
		Session *SessionConfig `json:"session,omitempty"`
		*Alias
	}{
		Alias: (*Alias)(c),
	}

	if len(c.Session.Dimensions) > 0 || len(c.Session.IdentityLinks) > 0 ||
		c.Session.DmScope != "" || !c.Session.Prune.IsZero() {
		sessionCfg := c.Session
		aux.Session = &sessionCfg
	}

	return json.Marshal(aux)
}

type AgentsConfig struct {
	Defaults AgentDefaults   `json:"defaults"`
	List     []AgentConfig   `json:"list,omitempty"`
	Dispatch *DispatchConfig `json:"dispatch,omitempty"`
}

// AgentModelConfig supports both string and structured model config.
// String format: "gpt-4" (just primary, no fallbacks)
// Object format: {"primary": "gpt-4", "fallbacks": ["claude-haiku"]}
type AgentModelConfig struct {
	Primary   string   `json:"primary,omitempty"`
	Fallbacks []string `json:"fallbacks,omitempty"`
}

func (m *AgentModelConfig) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		m.Primary = s
		m.Fallbacks = nil
		return nil
	}
	type raw struct {
		Primary   string   `json:"primary"`
		Fallbacks []string `json:"fallbacks"`
	}
	var r raw
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	m.Primary = r.Primary
	m.Fallbacks = r.Fallbacks
	return nil
}

func (m AgentModelConfig) MarshalJSON() ([]byte, error) {
	if len(m.Fallbacks) == 0 && m.Primary != "" {
		return json.Marshal(m.Primary)
	}
	type raw struct {
		Primary   string   `json:"primary,omitempty"`
		Fallbacks []string `json:"fallbacks,omitempty"`
	}
	return json.Marshal(raw{Primary: m.Primary, Fallbacks: m.Fallbacks})
}

type AgentConfig struct {
	ID        string            `json:"id"`
	Default   bool              `json:"default,omitempty"`
	Name      string            `json:"name,omitempty"`
	Workspace string            `json:"workspace,omitempty"`
	Model     *AgentModelConfig `json:"model,omitempty"`
	Skills    []string          `json:"skills,omitempty"`
	Subagents *SubagentsConfig  `json:"subagents,omitempty"`
}

type SubagentsConfig struct {
	AllowAgents []string          `json:"allow_agents,omitempty"`
	Model       *AgentModelConfig `json:"model,omitempty"`
}

type DispatchConfig struct {
	Rules []DispatchRule `json:"rules,omitempty"`
}

type DispatchRule struct {
	Name              string           `json:"name,omitempty"`
	Agent             string           `json:"agent"`
	When              DispatchSelector `json:"when"`
	SessionDimensions []string         `json:"session_dimensions,omitempty"`
}

type DispatchSelector struct {
	Channel   string `json:"channel,omitempty"`
	Account   string `json:"account,omitempty"`
	Space     string `json:"space,omitempty"`
	Chat      string `json:"chat,omitempty"`
	Topic     string `json:"topic,omitempty"`
	Sender    string `json:"sender,omitempty"`
	Mentioned *bool  `json:"mentioned,omitempty"`
}

type SessionConfig struct {
	Dimensions    []string            `json:"dimensions,omitempty"`
	IdentityLinks map[string][]string `json:"identity_links,omitempty"`
	DmScope       string              `json:"dm_scope,omitempty"`
	Prune         SessionPruneConfig  `json:"prune"`

	// DurableWrites controls whether session writes are fsynced before they
	// are acknowledged. When disabled, message appends and metadata updates
	// use atomic (temp + rename) writes without fsync: files stay consistent
	// after a crash, but the most recent writes may be lost on power
	// failure. Disabling it trades crash durability for lower latency and
	// less flash wear on constrained devices. Defaults to true.
	DurableWrites *bool `json:"durable_writes,omitempty" env:"PICOCLAW_SESSION_DURABLE_WRITES"`
}

// DurableWritesEnabled reports whether session writes must be fsynced.
// It defaults to true when session.durable_writes is unset.
func (s *SessionConfig) DurableWritesEnabled() bool {
	return s.DurableWrites == nil || *s.DurableWrites
}

// MarshalJSON omits the prune block while it is unconfigured, so saving the
// config does not litter it with an empty "prune" object (encoding/json's
// omitempty never omits a struct value).
func (s *SessionConfig) MarshalJSON() ([]byte, error) {
	type alias SessionConfig
	aux := struct {
		alias
		Prune *SessionPruneConfig `json:"prune,omitempty"`
	}{alias: alias(*s)}
	if !s.Prune.IsZero() {
		prune := s.Prune
		aux.Prune = &prune
	}
	return json.Marshal(aux)
}

// SessionPruneConfig controls automatic pruning of old chat sessions.
//
// The seahorse context manager bootstraps every session into SQLite on
// startup, so the cost of a gateway start grows with the number of sessions
// and the size of their history. Without pruning, a device can end up with
// hundreds of sessions and a large seahorse.db, making startup take minutes.
//
// Pruning is opt-in (Enabled=false by default) because it deletes data.
// A recommended, conservative configuration for a small device is:
//
//	"prune": {
//	  "enabled": true,
//	  "max_age_days": 30,
//	  "max_sessions": 100,
//	  "max_db_size_mb": 128,
//	  "check_interval_minutes": 60,
//	  "vacuum": true
//	}
//
// A threshold of 0 disables that specific check. Sessions are always deleted
// oldest-first by last activity, and the single most recently active session is
// never deleted, whatever the thresholds are. Sessions without a usable
// timestamp are never deleted either.
type SessionPruneConfig struct {
	// Enabled turns automatic session pruning on. Default false: nothing is
	// deleted unless the user opts in.
	Enabled bool `json:"enabled" env:"PICOCLAW_SESSION_PRUNE_ENABLED"`

	// MaxAgeDays deletes sessions whose last activity is older than this many
	// days. 0 disables age-based pruning.
	MaxAgeDays int `json:"max_age_days,omitempty" env:"PICOCLAW_SESSION_PRUNE_MAX_AGE_DAYS"`

	// MaxSessions keeps at most this many of the most recently active sessions.
	// 0 disables the session-count cap.
	MaxSessions int `json:"max_sessions,omitempty" env:"PICOCLAW_SESSION_PRUNE_MAX_SESSIONS"`

	// MaxDBSizeMB is a safety net: when the seahorse SQLite database exceeds
	// this size, the oldest remaining sessions are pruned (and the database is
	// vacuumed) until it fits. 0 disables the size guard.
	MaxDBSizeMB int `json:"max_db_size_mb,omitempty" env:"PICOCLAW_SESSION_PRUNE_MAX_DB_SIZE_MB"`

	// CheckIntervalMinutes is how often the background prune pass runs.
	// Defaults to 60 when 0.
	CheckIntervalMinutes int `json:"check_interval_minutes,omitempty" env:"PICOCLAW_SESSION_PRUNE_CHECK_INTERVAL_MINUTES"`

	// Vacuum gives freed space back to the filesystem (SQLite VACUUM, which
	// blocks writers while it runs) after a prune pass that deleted sessions.
	// A pass only vacuums when that returns a meaningful share of the file;
	// the database-size guard always vacuums because it needs the file to
	// shrink. Defaults to true when omitted.
	Vacuum *bool `json:"vacuum,omitempty" env:"PICOCLAW_SESSION_PRUNE_VACUUM"`
}

// IsZero reports whether no pruning option has been set.
func (p SessionPruneConfig) IsZero() bool {
	return p == SessionPruneConfig{}
}

// IsActive reports whether any pruning threshold would be enforced.
func (p SessionPruneConfig) IsActive() bool {
	return p.MaxAgeDays > 0 || p.MaxSessions > 0 || p.MaxDBSizeMB > 0
}

// VacuumEnabled reports whether pruned sessions should be followed by a
// SQLite VACUUM. Defaults to true when not explicitly configured.
func (p SessionPruneConfig) VacuumEnabled() bool {
	if p.Vacuum == nil {
		return true
	}
	return *p.Vacuum
}

// EffectiveCheckIntervalMinutes returns the configured interval or the default.
func (p SessionPruneConfig) EffectiveCheckIntervalMinutes() int {
	if p.CheckIntervalMinutes > 0 {
		return p.CheckIntervalMinutes
	}
	return 60
}

// ApplyDmScope translates the user-facing dm_scope value into the internal
// dimensions array that the routing layer consumes. It is a no-op when
// DmScope is empty or when Dimensions is already set (explicit Dimensions
// take precedence over the derived value).
func (s *SessionConfig) ApplyDmScope() {
	if s.DmScope == "" || len(s.Dimensions) > 0 {
		return
	}
	switch s.DmScope {
	case "per-channel-peer":
		s.Dimensions = []string{"chat", "sender"}
	case "per-channel":
		s.Dimensions = []string{"chat"}
	case "per-peer":
		s.Dimensions = []string{"sender"}
	case "global":
		s.Dimensions = nil
	}
}

// DeriveDmScope sets DmScope based on Dimensions when DmScope is empty.
// This handles legacy/fresh configs that only have explicit Dimensions
// without a corresponding DmScope value, ensuring the API response always
// includes a dm_scope that matches the actual runtime dimensions.
func (s *SessionConfig) DeriveDmScope() {
	if s.DmScope != "" || len(s.Dimensions) == 0 {
		return
	}
	switch {
	case slices.Equal(s.Dimensions, []string{"chat", "sender"}):
		s.DmScope = "per-channel-peer"
	case slices.Equal(s.Dimensions, []string{"chat"}):
		s.DmScope = "per-channel"
	case slices.Equal(s.Dimensions, []string{"sender"}):
		s.DmScope = "per-peer"
	}
	// Dimensions not matching any known scope mapping (custom array)
	// is fine — DmScope stays empty and the UI can handle it.
}

// RoutingConfig controls the intelligent model routing feature.
// When enabled, each incoming message is scored against structural features
// (message length, code blocks, tool call history, conversation depth, attachments).
// Messages scoring below Threshold are sent to LightModel; all others use the
// agent's primary model. This reduces cost and latency for simple tasks without
// requiring any keyword matching — all scoring is language-agnostic.
type RoutingConfig struct {
	Enabled    bool    `json:"enabled"`
	LightModel string  `json:"light_model"` // model_name from model_list to use for simple tasks
	Threshold  float64 `json:"threshold"`   // complexity score in [0,1]; score >= threshold → primary model

	// EscalationPromptTokens moves the rest of the turn to the primary model
	// after a light-model response reports more prompt tokens than this.
	// Zero uses the routing.Router default (32768).
	EscalationPromptTokens int `json:"escalation_prompt_tokens,omitempty"`
	// EscalationToolIterations moves the rest of the turn to the primary model
	// after this many consecutive light-model responses requested tools.
	// Zero uses the routing.Router default (3).
	EscalationToolIterations int `json:"escalation_tool_iterations,omitempty"`
}

// SubTurnConfig configures the SubTurn execution system.
type SubTurnConfig struct {
	MaxDepth              int `json:"max_depth"               env:"PICOCLAW_AGENTS_DEFAULTS_SUBTURN_MAX_DEPTH"`
	MaxConcurrent         int `json:"max_concurrent"          env:"PICOCLAW_AGENTS_DEFAULTS_SUBTURN_MAX_CONCURRENT"`
	DefaultTimeoutMinutes int `json:"default_timeout_minutes" env:"PICOCLAW_AGENTS_DEFAULTS_SUBTURN_DEFAULT_TIMEOUT_MINUTES"`
	DefaultTokenBudget    int `json:"default_token_budget"    env:"PICOCLAW_AGENTS_DEFAULTS_SUBTURN_DEFAULT_TOKEN_BUDGET"`
	ConcurrencyTimeoutSec int `json:"concurrency_timeout_sec" env:"PICOCLAW_AGENTS_DEFAULTS_SUBTURN_CONCURRENCY_TIMEOUT_SEC"`
}

// MemoryConfig bounds the persistent memory injected into the system prompt.
// Limits are counted in Unicode characters (Go runes), not bytes. A
// non-positive limit falls back to its default.
//
// The prompt carries a snapshot taken when a session starts: memory written
// mid-session reaches the file at once but shows up from the next session on,
// which keeps the provider prompt cache warm.
type MemoryConfig struct {
	// Enabled injects MEMORY.md into the prompt and registers the memory tool.
	// USER.md is injected either way.
	Enabled bool `json:"memory_enabled" env:"PICOCLAW_AGENTS_DEFAULTS_MEMORY_ENABLED"`
	// MemoryCharLimit caps MEMORY.md. The memory tool refuses writes past it.
	MemoryCharLimit int `json:"memory_char_limit" env:"PICOCLAW_AGENTS_DEFAULTS_MEMORY_CHAR_LIMIT"`
	// UserCharLimit caps USER.md, enforced like MemoryCharLimit.
	UserCharLimit int `json:"user_char_limit" env:"PICOCLAW_AGENTS_DEFAULTS_MEMORY_USER_CHAR_LIMIT"`
	// DailyNotesEnabled injects the recent daily notes (memory/YYYYMM/YYYYMMDD.md).
	DailyNotesEnabled bool `json:"daily_notes_enabled" env:"PICOCLAW_AGENTS_DEFAULTS_MEMORY_DAILY_NOTES_ENABLED"`
	// RecentDailyNotesCount is how many days of daily notes are injected.
	RecentDailyNotesCount int `json:"recent_daily_notes_count" env:"PICOCLAW_AGENTS_DEFAULTS_MEMORY_RECENT_DAILY_NOTES_COUNT"`
	// DailyNotesCharLimit caps each injected daily note; the newest lines win.
	DailyNotesCharLimit int `json:"daily_notes_char_limit" env:"PICOCLAW_AGENTS_DEFAULTS_MEMORY_DAILY_NOTES_CHAR_LIMIT"`
}

const (
	DefaultMemoryCharLimit       = 2200
	DefaultUserCharLimit         = 1375
	DefaultRecentDailyNotesCount = 3
	DefaultDailyNotesCharLimit   = 1000
)

func positiveOr(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

func (m MemoryConfig) GetMemoryCharLimit() int {
	return positiveOr(m.MemoryCharLimit, DefaultMemoryCharLimit)
}

func (m MemoryConfig) GetUserCharLimit() int {
	return positiveOr(m.UserCharLimit, DefaultUserCharLimit)
}

func (m MemoryConfig) GetRecentDailyNotesCount() int {
	return positiveOr(m.RecentDailyNotesCount, DefaultRecentDailyNotesCount)
}

func (m MemoryConfig) GetDailyNotesCharLimit() int {
	return positiveOr(m.DailyNotesCharLimit, DefaultDailyNotesCharLimit)
}

type ToolFeedbackConfig struct {
	Enabled          bool `json:"enabled"           env:"PICOCLAW_AGENTS_DEFAULTS_TOOL_FEEDBACK_ENABLED"`
	MaxArgsLength    int  `json:"max_args_length"   env:"PICOCLAW_AGENTS_DEFAULTS_TOOL_FEEDBACK_MAX_ARGS_LENGTH"`
	SeparateMessages bool `json:"separate_messages" env:"PICOCLAW_AGENTS_DEFAULTS_TOOL_FEEDBACK_SEPARATE_MESSAGES"`
}

const (
	DefaultLoopDetectionRepeatThreshold   = 3
	DefaultLoopDetectionCriticalThreshold = 6
	DefaultLoopDetectionWindowSize        = 20

	DefaultLoopDetectionFailureRepeatThreshold   = 3
	DefaultLoopDetectionFailureCriticalThreshold = 8

	DefaultLoopDetectionMaxWebSearches = 50
	DefaultLoopDetectionMaxSubagents   = 50

	// DefaultMaxToolBudgetWarningRatio is the share of max_tool_iterations after
	// which the model gets a one-time checkpoint notice.
	DefaultMaxToolBudgetWarningRatio = 0.75

	// DefaultRunBudgetWarningThreshold is the share of run_budget_seconds after
	// which the model gets a one-time wrap-up notice.
	DefaultRunBudgetWarningThreshold = 0.8
)

// LoopDetectionConfig controls detection of repeated identical tool calls
// (same arguments and same result) anywhere in the sliding window, and of one
// tool failing over and over, whatever its arguments. It also caps the web
// searches and subagent spawns of a single turn (0 disables a cap).
// It is enabled by default; set enabled to false to turn every check off.
type LoopDetectionConfig struct {
	Enabled                  bool `json:"enabled"                    env:"PICOCLAW_AGENTS_DEFAULTS_LOOP_DETECTION_ENABLED"`
	RepeatThreshold          int  `json:"repeat_threshold"           env:"PICOCLAW_AGENTS_DEFAULTS_LOOP_DETECTION_REPEAT_THRESHOLD"`
	CriticalThreshold        int  `json:"critical_threshold"         env:"PICOCLAW_AGENTS_DEFAULTS_LOOP_DETECTION_CRITICAL_THRESHOLD"`
	WindowSize               int  `json:"window_size"                env:"PICOCLAW_AGENTS_DEFAULTS_LOOP_DETECTION_WINDOW_SIZE"`
	FailureRepeatThreshold   int  `json:"failure_repeat_threshold"   env:"PICOCLAW_AGENTS_DEFAULTS_LOOP_DETECTION_FAILURE_REPEAT_THRESHOLD"`
	FailureCriticalThreshold int  `json:"failure_critical_threshold" env:"PICOCLAW_AGENTS_DEFAULTS_LOOP_DETECTION_FAILURE_CRITICAL_THRESHOLD"`
	MaxWebSearches           int  `json:"max_web_searches"           env:"PICOCLAW_AGENTS_DEFAULTS_LOOP_DETECTION_MAX_WEB_SEARCHES"`
	MaxSubagents             int  `json:"max_subagents"              env:"PICOCLAW_AGENTS_DEFAULTS_LOOP_DETECTION_MAX_SUBAGENTS"`
	// ExemptTools lists extra tools that legitimately repeat an identical call
	// (pollers); they add to the built-in spawn_status and *_poll exemptions.
	ExemptTools []string `json:"exempt_tools,omitempty"`
}

// ValidateBudgetWarningRatio checks the budget warning ratios
// (agents.defaults.max_tool_budget_warning_ratio and
// agents.defaults.run_budget_warning_threshold). Zero means unset (the default
// applies); anything else must lie strictly between 0 and 1.
func (c *Config) ValidateBudgetWarningRatio() error {
	if c == nil {
		return nil
	}
	d := &c.Agents.Defaults
	for _, f := range []struct {
		name string
		r    float64
	}{
		{"max_tool_budget_warning_ratio", d.MaxToolBudgetWarningRatio},
		{"run_budget_warning_threshold", d.RunBudgetWarningThreshold},
	} {
		if f.r != 0 && !(f.r > 0 && f.r < 1) { // also rejects NaN
			return fmt.Errorf("agents.defaults.%s %v must be strictly between 0 and 1", f.name, f.r)
		}
	}
	return nil
}

// ValidateTokenBudgets checks the daily token budgets in agents.defaults.
// Zero disables a budget; negative values are invalid.
func (c *Config) ValidateTokenBudgets() error {
	if c == nil {
		return nil
	}
	d := &c.Agents.Defaults
	for _, f := range []struct {
		name  string
		value int
	}{
		{"daily_session_token_budget", d.DailySessionTokenBudget},
		{"daily_sender_token_budget", d.DailySenderTokenBudget},
	} {
		if f.value < 0 {
			return fmt.Errorf("agents.defaults.%s must be >= 0", f.name)
		}
	}
	return nil
}

// Normalized returns a safe, internally consistent loop-detection config.
// Zero or invalid values fall back to defaults so programmatically constructed
// configs behave the same way as configs loaded from DefaultConfig.
func (c LoopDetectionConfig) Normalized() LoopDetectionConfig {
	if c.RepeatThreshold < 2 {
		c.RepeatThreshold = DefaultLoopDetectionRepeatThreshold
	}
	if c.CriticalThreshold <= c.RepeatThreshold {
		c.CriticalThreshold = DefaultLoopDetectionCriticalThreshold
		if c.CriticalThreshold <= c.RepeatThreshold {
			c.CriticalThreshold = c.RepeatThreshold + 1
		}
	}
	if c.WindowSize < c.CriticalThreshold {
		c.WindowSize = DefaultLoopDetectionWindowSize
		if c.WindowSize < c.CriticalThreshold {
			c.WindowSize = c.CriticalThreshold
		}
	}
	if c.FailureRepeatThreshold < 2 {
		c.FailureRepeatThreshold = DefaultLoopDetectionFailureRepeatThreshold
	}
	if c.FailureCriticalThreshold <= c.FailureRepeatThreshold {
		c.FailureCriticalThreshold = max(DefaultLoopDetectionFailureCriticalThreshold, c.FailureRepeatThreshold+1)
	}
	return c
}

type AgentDefaults struct {
	Workspace                 string          `json:"workspace"                       env:"PICOCLAW_AGENTS_DEFAULTS_WORKSPACE"`
	RestrictToWorkspace       bool            `json:"restrict_to_workspace"           env:"PICOCLAW_AGENTS_DEFAULTS_RESTRICT_TO_WORKSPACE"`
	AllowReadOutsideWorkspace bool            `json:"allow_read_outside_workspace"    env:"PICOCLAW_AGENTS_DEFAULTS_ALLOW_READ_OUTSIDE_WORKSPACE"`
	Provider                  string          `json:"provider"                        env:"PICOCLAW_AGENTS_DEFAULTS_PROVIDER"`
	ModelName                 string          `json:"model_name"                      env:"PICOCLAW_AGENTS_DEFAULTS_MODEL_NAME"`
	ModelFallbacks            []string        `json:"model_fallbacks,omitempty"`
	ImageModel                string          `json:"image_model,omitempty"           env:"PICOCLAW_AGENTS_DEFAULTS_IMAGE_MODEL"`
	ImageModelFallbacks       []string        `json:"image_model_fallbacks,omitempty"`
	Auxiliary                 AuxiliaryModels `json:"auxiliary,omitzero"`
	Goal                      GoalConfig      `json:"goal,omitzero"`
	MaxTokens                 int             `json:"max_tokens"                      env:"PICOCLAW_AGENTS_DEFAULTS_MAX_TOKENS"`
	ContextWindow             int             `json:"context_window,omitempty"        env:"PICOCLAW_AGENTS_DEFAULTS_CONTEXT_WINDOW"`
	Temperature               *float64        `json:"temperature,omitempty"           env:"PICOCLAW_AGENTS_DEFAULTS_TEMPERATURE"`
	MaxToolIterations         int             `json:"max_tool_iterations"             env:"PICOCLAW_AGENTS_DEFAULTS_MAX_TOOL_ITERATIONS"`
	MaxToolBudgetWarningRatio float64         `json:"max_tool_budget_warning_ratio"   env:"PICOCLAW_AGENTS_DEFAULTS_MAX_TOOL_BUDGET_WARNING_RATIO"`
	RunBudgetSeconds          int             `json:"run_budget_seconds"              env:"PICOCLAW_AGENTS_DEFAULTS_RUN_BUDGET_SECONDS"`
	RunBudgetWarningThreshold float64         `json:"run_budget_warning_threshold"    env:"PICOCLAW_AGENTS_DEFAULTS_RUN_BUDGET_WARNING_THRESHOLD"`
	// DailySessionTokenBudget caps the provider-reported tokens a single
	// session may spend per local calendar day. 0 disables the budget.
	DailySessionTokenBudget int `json:"daily_session_token_budget,omitempty" env:"PICOCLAW_AGENTS_DEFAULTS_DAILY_SESSION_TOKEN_BUDGET"`
	// DailySenderTokenBudget caps the provider-reported tokens a single
	// sender may spend per local calendar day across a channel. 0 disables it.
	DailySenderTokenBudget    int                 `json:"daily_sender_token_budget,omitempty"   env:"PICOCLAW_AGENTS_DEFAULTS_DAILY_SENDER_TOKEN_BUDGET"`
	SummarizeMessageThreshold int                 `json:"summarize_message_threshold,omitempty" env:"PICOCLAW_AGENTS_DEFAULTS_SUMMARIZE_MESSAGE_THRESHOLD"` // Deprecated: ignored; summarization is driven by SummarizeTokenPercent
	SummarizeTokenPercent     int                 `json:"summarize_token_percent"               env:"PICOCLAW_AGENTS_DEFAULTS_SUMMARIZE_TOKEN_PERCENT"`
	MaxMediaSize              int                 `json:"max_media_size,omitempty"              env:"PICOCLAW_AGENTS_DEFAULTS_MAX_MEDIA_SIZE"`
	MaxBootstrapChars         int                 `json:"max_bootstrap_chars,omitempty"         env:"PICOCLAW_AGENTS_DEFAULTS_MAX_BOOTSTRAP_CHARS"`       // Caps AGENT.md/AGENTS.md, SOUL.md and IDENTITY.md; USER.md uses Memory.UserCharLimit.
	MaxBootstrapTotalChars    int                 `json:"max_bootstrap_total_chars,omitempty"   env:"PICOCLAW_AGENTS_DEFAULTS_MAX_BOOTSTRAP_TOTAL_CHARS"` // Caps the rendered bootstrap block, headings included.
	VisionMaxImageDimension   int                 `json:"vision_max_image_dimension,omitempty"  env:"PICOCLAW_AGENTS_DEFAULTS_VISION_MAX_IMAGE_DIMENSION"`
	VisionJPEGQuality         int                 `json:"vision_jpeg_quality,omitempty"         env:"PICOCLAW_AGENTS_DEFAULTS_VISION_JPEG_QUALITY"`
	Routing                   *RoutingConfig      `json:"routing,omitempty"`
	SteeringMode              string              `json:"steering_mode,omitempty"               env:"PICOCLAW_AGENTS_DEFAULTS_STEERING_MODE"`           // "one-at-a-time" (default) or "all"
	MaxParallelTurns          int                 `json:"max_parallel_turns,omitempty"          env:"PICOCLAW_AGENTS_DEFAULTS_MAX_PARALLEL_TURNS"`      // Max concurrent turns (0 or 1 = sequential)
	MaxParallelToolCalls      int                 `json:"max_parallel_tool_calls,omitempty"     env:"PICOCLAW_AGENTS_DEFAULTS_MAX_PARALLEL_TOOL_CALLS"` // Max concurrent tool calls of one LLM response (0 or 1 = sequential)
	SubTurn                   SubTurnConfig       `json:"subturn"                                                                                          envPrefix:"PICOCLAW_AGENTS_DEFAULTS_SUBTURN_"`
	ToolFeedback              ToolFeedbackConfig  `json:"tool_feedback,omitempty"`
	LoopDetection             LoopDetectionConfig `json:"loop_detection,omitempty"`
	SplitOnMarker             bool                `json:"split_on_marker"                       env:"PICOCLAW_AGENTS_DEFAULTS_SPLIT_ON_MARKER"` // split messages on <|[SPLIT]|> marker
	ContextManager            string              `json:"context_manager,omitempty"             env:"PICOCLAW_AGENTS_DEFAULTS_CONTEXT_MANAGER"`
	ContextManagerConfig      json.RawMessage     `json:"context_manager_config,omitempty"      env:"PICOCLAW_AGENTS_DEFAULTS_CONTEXT_MANAGER_CONFIG"`
	TurnProfile               TurnProfileConfig   `json:"turn_profile,omitempty"`
	Memory                    MemoryConfig        `json:"memory,omitempty"`
	MaxLLMRetries             int                 `json:"max_llm_retries,omitempty"             env:"PICOCLAW_AGENTS_DEFAULTS_MAX_LLM_RETRIES"`
	LLMRetryBackoffSecs       int                 `json:"llm_retry_backoff_secs,omitempty"      env:"PICOCLAW_AGENTS_DEFAULTS_LLM_RETRY_BACKOFF_SECS"`
	// LLMRetryOnEmptyContent retries a successful response that carries no
	// assistant text and no tool calls instead of surfacing it as the final
	// answer. LLMRetryOnFinishReasons lists finish_reason values that are also
	// retried; the default "length" also covers the "truncated" spelling that
	// some provider paths use for the same condition. Both fields are always
	// serialized so an explicit false or empty list survives save and reload.
	LLMRetryOnEmptyContent  bool     `json:"llm_retry_on_empty_content"  env:"PICOCLAW_AGENTS_DEFAULTS_LLM_RETRY_ON_EMPTY_CONTENT"`
	LLMRetryOnFinishReasons []string `json:"llm_retry_on_finish_reasons" env:"PICOCLAW_AGENTS_DEFAULTS_LLM_RETRY_ON_FINISH_REASONS"`

	// Legacy context-manager head/tail protection.
	//
	// ProtectFirstN is the number of leading conversation messages kept verbatim
	// by legacy compaction, in addition to the system prompt. nil uses the
	// default (1); 0 disables head protection.
	ProtectFirstN *int `json:"protect_first_n,omitempty" env:"PICOCLAW_AGENTS_DEFAULTS_PROTECT_FIRST_N"`
	// ProtectLastN is the minimum number of trailing messages kept verbatim.
	// The token budget below can protect more. nil uses the default (4);
	// 0 disables the message-count floor.
	ProtectLastN *int `json:"protect_last_n,omitempty" env:"PICOCLAW_AGENTS_DEFAULTS_PROTECT_LAST_N"`
	// MinTailUserMessages is the minimum number of real user messages kept in
	// the unprotected tail. nil uses the default (1); 0 disables the guarantee.
	MinTailUserMessages *int `json:"min_tail_user_messages,omitempty" env:"PICOCLAW_AGENTS_DEFAULTS_MIN_TAIL_USER_MESSAGES"`
	// TailTokenBudget is the token budget used to walk the tail backwards from
	// the newest message. nil uses an automatic budget (10% of the usable
	// context window, clamped to 2,000-32,000 tokens); 0 disables the token
	// budget and leaves only the message-count/user-message floors.
	TailTokenBudget *int `json:"tail_token_budget,omitempty" env:"PICOCLAW_AGENTS_DEFAULTS_TAIL_TOKEN_BUDGET"`
	// PrepareCompaction prepares the next compaction summary in the background
	// once the prompt enters the band below summarize_token_percent. nil uses
	// the default (true); false makes every summary wait until an LLM call
	// actually needs it.
	PrepareCompaction *bool `json:"prepare_compaction,omitempty" env:"PICOCLAW_AGENTS_DEFAULTS_PREPARE_COMPACTION"`
}

// AuxiliaryModels sends background LLM work to a dedicated model_list entry
// instead of the agent's own model. Each slot holds a model_name; empty keeps
// the agent's own model. The entry's own settings (api_base, request_timeout,
// extra_body, thinking_level, max_tokens, ...) apply to that work.
type AuxiliaryModels struct {
	// Compaction summarizes old conversation history when the context is compacted.
	Compaction string `json:"compaction,omitempty"`
	// Vision handles turns that carry images. It takes precedence over
	// agents.defaults.image_model, which keeps working when this is empty.
	Vision string `json:"vision,omitempty"`
	// GoalJudge evaluates /goal progress. Empty uses the agent model.
	GoalJudge string `json:"goal_judge,omitempty"`
	// Subagent overrides the model used by SubTurns spawned by PicoClaw.
	// Empty keeps the base agent's own model.
	Subagent string `json:"subagent,omitempty"`
}

// GoalConfig controls the persistent /goal loop.
type GoalConfig struct {
	// Enabled defaults to true when unset.
	Enabled             *bool `json:"enabled,omitempty"`
	MaxTurns            int   `json:"max_turns,omitempty"`
	NotifyContinuations bool  `json:"notify_continuations,omitempty"`
}

func (g GoalConfig) GoalEnabled() bool {
	return g.Enabled == nil || *g.Enabled
}

// EffectiveMaxTurns is the per-goal turn budget: 250 unless set, at most 1000.
func (g GoalConfig) EffectiveMaxTurns() int {
	if g.MaxTurns <= 0 {
		return 250
	}
	return min(g.MaxTurns, 1000)
}

// GetImageModel returns the model that handles image turns: auxiliary.vision,
// else the legacy image_model.
func (d *AgentDefaults) GetImageModel() string {
	if v := strings.TrimSpace(d.Auxiliary.Vision); v != "" {
		return v
	}
	return d.ImageModel
}

const DefaultMaxMediaSize = 20 * 1024 * 1024 // 20 MB

func (d *AgentDefaults) GetMaxMediaSize() int {
	if d.MaxMediaSize > 0 {
		return d.MaxMediaSize
	}
	return DefaultMaxMediaSize
}

const (
	// DefaultMaxBootstrapChars caps each workspace bootstrap file (AGENT.md or
	// AGENTS.md, SOUL.md, IDENTITY.md) injected into the system prompt.
	DefaultMaxBootstrapChars = 20_000
	// DefaultMaxBootstrapTotalChars caps the rendered bootstrap block as a
	// whole, including section headings. A smaller per-file limit wins when it
	// keeps the block under this budget.
	DefaultMaxBootstrapTotalChars = 24_000
)

func (d *AgentDefaults) GetMaxBootstrapChars() int {
	return positiveOr(d.MaxBootstrapChars, DefaultMaxBootstrapChars)
}

func (d *AgentDefaults) GetMaxBootstrapTotalChars() int {
	return positiveOr(d.MaxBootstrapTotalChars, DefaultMaxBootstrapTotalChars)
}

const (
	// DefaultVisionMaxImageDimension is the longest edge, in pixels, that an
	// inline image is downscaled to before being base64-encoded for a vision
	// model. It matches the resolution most multimodal LLMs use internally,
	// so shrinking larger images does not lose information the model would
	// have seen anyway, while cutting the base64 payload (and its transient
	// heap footprint) by an order of magnitude for photos from modern cameras.
	DefaultVisionMaxImageDimension = 1568

	// DefaultVisionJPEGQuality is the JPEG quality used when an oversized
	// image is recompressed. 85 is visually high quality for LLM input.
	DefaultVisionJPEGQuality = 85
)

// GetVisionMaxImageDimension returns the configured longest-edge cap for inline
// images. When unset (0) the default cap is applied, so oversized images are
// downscaled out of the box. Set a negative value (e.g. -1) to disable
// downscaling and send images as-is (bounded only by GetMaxMediaSize).
func (d *AgentDefaults) GetVisionMaxImageDimension() int {
	switch {
	case d.VisionMaxImageDimension == 0:
		return DefaultVisionMaxImageDimension
	case d.VisionMaxImageDimension < 0:
		return 0
	default:
		return d.VisionMaxImageDimension
	}
}

// GetVisionJPEGQuality returns the JPEG quality for recompressed images,
// clamped to [1,100] with a default when unset.
func (d *AgentDefaults) GetVisionJPEGQuality() int {
	if d.VisionJPEGQuality <= 0 || d.VisionJPEGQuality > 100 {
		return DefaultVisionJPEGQuality
	}
	return d.VisionJPEGQuality
}

// GetToolFeedbackMaxArgsLength returns the max visible text length for tool argument previews.
func (d *AgentDefaults) GetToolFeedbackMaxArgsLength() int {
	if d.ToolFeedback.MaxArgsLength > 0 {
		return d.ToolFeedback.MaxArgsLength
	}
	return 300
}

// IsToolFeedbackEnabled returns true when tool feedback messages should be sent to the chat.
func (d *AgentDefaults) IsToolFeedbackEnabled() bool {
	return d.ToolFeedback.Enabled
}

// IsToolFeedbackSeparateMessagesEnabled returns true when each tool feedback
// update should be sent as its own chat message instead of editing a single
// in-place progress message.
func (d *AgentDefaults) IsToolFeedbackSeparateMessagesEnabled() bool {
	return d.ToolFeedback.SeparateMessages
}

// GetModelName returns the effective model name for the agent defaults.
// It prefers the new "model_name" field but falls back to "model" for backward compatibility.
func (d *AgentDefaults) GetModelName() string {
	return d.ModelName
}

// GroupTriggerConfig controls when the bot responds in group chats.
type GroupTriggerConfig struct {
	MentionOnly bool     `json:"mention_only,omitempty"`
	Prefixes    []string `json:"prefixes,omitempty"`
}

// TypingConfig controls typing indicator behavior (Phase 10).
type TypingConfig struct {
	Enabled bool `json:"enabled,omitempty"`
}

// PlaceholderConfig controls placeholder message behavior (Phase 10).
type PlaceholderConfig struct {
	Enabled bool                `json:"enabled"`
	Text    FlexibleStringSlice `json:"text,omitempty"`
}

// Defaults for the per-sender inbound rate limit. They apply when the limit is
// enabled but messages_per_minute or burst is omitted (zero).
const (
	DefaultInboundRateLimitPerMinute = 2
	DefaultInboundRateLimitBurst     = 2
)

// InboundRateLimitConfig limits how many messages a single sender may deliver
// to a channel instance per minute. Messages over the limit are dropped before
// they reach the agent.
type InboundRateLimitConfig struct {
	Enabled           bool `json:"enabled,omitempty"`
	MessagesPerMinute int  `json:"messages_per_minute,omitempty"`
	Burst             int  `json:"burst,omitempty"`
}

// Effective returns the rate and burst to apply. Omitted or zero values fall
// back to the package defaults.
func (c InboundRateLimitConfig) Effective() (perMinute, burst int) {
	perMinute = c.MessagesPerMinute
	if perMinute <= 0 {
		perMinute = DefaultInboundRateLimitPerMinute
	}
	burst = c.Burst
	if burst <= 0 {
		burst = DefaultInboundRateLimitBurst
	}
	return perMinute, burst
}

// IsZero reports whether the configuration is completely unset.
func (c InboundRateLimitConfig) IsZero() bool {
	return !c.Enabled && c.MessagesPerMinute == 0 && c.Burst == 0
}

// Validate rejects impossible rate limits. Zero values are valid and fall back
// to the defaults.
func (c InboundRateLimitConfig) Validate() error {
	if c.MessagesPerMinute < 0 {
		return fmt.Errorf("messages_per_minute must be >= 0")
	}
	if c.Burst < 0 {
		return fmt.Errorf("burst must be >= 0")
	}
	return nil
}

// GetRandomText returns a random placeholder text, or default if none set.
func (p *PlaceholderConfig) GetRandomText() string {
	if len(p.Text) == 0 {
		return "Thinking..."
	}
	if len(p.Text) == 1 {
		return p.Text[0]
	}
	idx := rand.Intn(len(p.Text))
	return p.Text[idx]
}

type StreamingConfig struct {
	Enabled         bool `json:"enabled,omitempty"`
	ThrottleSeconds int  `json:"throttle_seconds,omitempty"`
	MinGrowthChars  int  `json:"min_growth_chars,omitempty"`
}

func (c StreamingConfig) IsZero() bool {
	return !c.Enabled && c.ThrottleSeconds == 0 && c.MinGrowthChars == 0
}

func (c StreamingConfig) WithDefaults(throttleSeconds, minGrowthChars int) StreamingConfig {
	if c.Enabled {
		if c.ThrottleSeconds == 0 {
			c.ThrottleSeconds = throttleSeconds
		}
		if c.MinGrowthChars == 0 {
			c.MinGrowthChars = minGrowthChars
		}
	}
	return c
}

type WhatsAppSettings struct {
	BridgeURL        string `json:"bridge_url"         yaml:"-" env:"PICOCLAW_CHANNELS_WHATSAPP_BRIDGE_URL"`
	UseNative        bool   `json:"use_native"         yaml:"-" env:"PICOCLAW_CHANNELS_WHATSAPP_USE_NATIVE"`
	SessionStorePath string `json:"session_store_path" yaml:"-" env:"PICOCLAW_CHANNELS_WHATSAPP_SESSION_STORE_PATH"`
}

type TelegramReplyMode string

const (
	TelegramReplyModeAlways    TelegramReplyMode = "always"
	TelegramReplyModeGroupOnly TelegramReplyMode = "group_only"
	TelegramReplyModeNever     TelegramReplyMode = "never"
)

// Effective returns the normalized reply mode, defaulting to "always" when
// unset.
func (m TelegramReplyMode) Effective() TelegramReplyMode {
	mode := TelegramReplyMode(strings.ToLower(strings.TrimSpace(string(m))))
	if mode == "" {
		return TelegramReplyModeAlways
	}
	return mode
}

// Valid reports whether the normalized mode is one of the supported values.
func (m TelegramReplyMode) Valid() bool {
	switch m.Effective() {
	case TelegramReplyModeAlways, TelegramReplyModeGroupOnly, TelegramReplyModeNever:
		return true
	default:
		return false
	}
}

// AllowsReply reports whether the mode attaches a reply quote for a chat with
// the given direct/private status. Unsupported values fall back to the default
// "always" behavior.
func (m TelegramReplyMode) AllowsReply(isDirect bool) bool {
	switch m.Effective() {
	case TelegramReplyModeNever:
		return false
	case TelegramReplyModeGroupOnly:
		return !isDirect
	default:
		return true
	}
}

type TelegramSettings struct {
	Token             SecureString      `json:"token,omitzero"       yaml:"token,omitempty" env:"PICOCLAW_CHANNELS_TELEGRAM_TOKEN"`
	BaseURL           string            `json:"base_url"             yaml:"-"               env:"PICOCLAW_CHANNELS_TELEGRAM_BASE_URL"`
	Proxy             string            `json:"proxy"                yaml:"-"               env:"PICOCLAW_CHANNELS_TELEGRAM_PROXY"`
	Streaming         StreamingConfig   `json:"streaming,omitzero"   yaml:"-"`
	UseMarkdownV2     bool              `json:"use_markdown_v2"      yaml:"-"               env:"PICOCLAW_CHANNELS_TELEGRAM_USE_MARKDOWN_V2"`
	MediaGroupDelayMS int               `json:"media_group_delay_ms" yaml:"-"               env:"PICOCLAW_CHANNELS_TELEGRAM_MEDIA_GROUP_DELAY_MS"`
	ReplyMode         TelegramReplyMode `json:"reply_mode,omitempty" yaml:"-"               env:"PICOCLAW_CHANNELS_TELEGRAM_REPLY_MODE"`
}

// EffectiveReplyMode returns the normalized Telegram reply mode, defaulting to
// "always" when unset so existing configurations keep their behavior.
func (s TelegramSettings) EffectiveReplyMode() TelegramReplyMode {
	return s.ReplyMode.Effective()
}

type FeishuSettings struct {
	AppID               string              `json:"app_id"                      yaml:"-"                            env:"PICOCLAW_CHANNELS_FEISHU_APP_ID"`
	AppSecret           SecureString        `json:"app_secret,omitzero"         yaml:"app_secret,omitempty"         env:"PICOCLAW_CHANNELS_FEISHU_APP_SECRET"`
	EncryptKey          SecureString        `json:"encrypt_key,omitzero"        yaml:"encrypt_key,omitempty"        env:"PICOCLAW_CHANNELS_FEISHU_ENCRYPT_KEY"`
	VerificationToken   SecureString        `json:"verification_token,omitzero" yaml:"verification_token,omitempty" env:"PICOCLAW_CHANNELS_FEISHU_VERIFICATION_TOKEN"`
	RandomReactionEmoji FlexibleStringSlice `json:"random_reaction_emoji"       yaml:"-"                            env:"PICOCLAW_CHANNELS_FEISHU_RANDOM_REACTION_EMOJI"`
	IsLark              bool                `json:"is_lark"                     yaml:"-"                            env:"PICOCLAW_CHANNELS_FEISHU_IS_LARK"`
}

type DiscordSettings struct {
	Token            SecureString         `json:"token,omitzero"              yaml:"token,omitempty" env:"PICOCLAW_CHANNELS_DISCORD_TOKEN"`
	Proxy            string               `json:"proxy"                       yaml:"-"               env:"PICOCLAW_CHANNELS_DISCORD_PROXY"`
	AllowDM          *bool                `json:"allow_dm,omitempty"          yaml:"-"               env:"PICOCLAW_CHANNELS_DISCORD_ALLOW_DM"`
	AllowAttachments *bool                `json:"allow_attachments,omitempty" yaml:"-"               env:"PICOCLAW_CHANNELS_DISCORD_ALLOW_ATTACHMENTS"`
	ChannelIDs       FlexibleStringSlice  `json:"channel_ids,omitempty"       yaml:"-"               env:"PICOCLAW_CHANNELS_DISCORD_CHANNEL_IDS"`
	Events           DiscordEventSettings `json:"events,omitzero"             yaml:"-"`
}

// DiscordEventSettings selects which Discord server events are forwarded to
// the agent as system messages. Every event is disabled by default.
type DiscordEventSettings struct {
	// MemberJoin forwards new server members to the agent.
	MemberJoin bool `json:"member_join,omitempty" yaml:"-" env:"PICOCLAW_CHANNELS_DISCORD_EVENTS_JOIN"`
	// MemberLeave forwards members who left the server to the agent.
	MemberLeave bool `json:"member_leave,omitempty" yaml:"-" env:"PICOCLAW_CHANNELS_DISCORD_EVENTS_LEAVE"`
	// MessageUpdate forwards edited user messages to the agent.
	MessageUpdate bool `json:"message_update,omitempty" yaml:"-" env:"PICOCLAW_CHANNELS_DISCORD_EVENTS_UPDATE"`
	// MessageDelete forwards deleted user messages to the agent.
	MessageDelete bool `json:"message_delete,omitempty" yaml:"-" env:"PICOCLAW_CHANNELS_DISCORD_EVENTS_DELETE"`
	// MemberChannelID is the destination channel for member join/leave
	// notices. When empty, the guild system channel is used.
	MemberChannelID string `json:"member_channel_id,omitempty" yaml:"-" env:"PICOCLAW_CHANNELS_DISCORD_EVENTS_MEMBER_CHANNEL_ID"`
}

// MemberEventsEnabled reports whether any member lifecycle event is forwarded.
func (c DiscordEventSettings) MemberEventsEnabled() bool {
	return c.MemberJoin || c.MemberLeave
}

// MessageEventsEnabled reports whether any message lifecycle event is forwarded.
func (c DiscordEventSettings) MessageEventsEnabled() bool {
	return c.MessageUpdate || c.MessageDelete
}

// DMAllowed reports whether the Discord channel accepts direct messages.
// An unset value preserves the historical default of allowing DMs.
func (c DiscordSettings) DMAllowed() bool {
	return c.AllowDM == nil || *c.AllowDM
}

// AttachmentsAllowed reports whether inbound Discord attachments are processed.
// An unset value preserves the historical default of allowing attachments.
func (c DiscordSettings) AttachmentsAllowed() bool {
	return c.AllowAttachments == nil || *c.AllowAttachments
}

type MaixCamSettings struct {
	Host string `json:"host" yaml:"-" env:"PICOCLAW_CHANNELS_MAIXCAM_HOST"`
	Port int    `json:"port" yaml:"-" env:"PICOCLAW_CHANNELS_MAIXCAM_PORT"`
}

type QQSettings struct {
	AppID                string       `json:"app_id"                   yaml:"-"                    env:"PICOCLAW_CHANNELS_QQ_APP_ID"`
	AppSecret            SecureString `json:"app_secret,omitzero"      yaml:"app_secret,omitempty" env:"PICOCLAW_CHANNELS_QQ_APP_SECRET"`
	MaxMessageLength     int          `json:"max_message_length"       yaml:"-"                    env:"PICOCLAW_CHANNELS_QQ_MAX_MESSAGE_LENGTH"`
	MaxBase64FileSizeMiB int64        `json:"max_base64_file_size_mib" yaml:"-"                    env:"PICOCLAW_CHANNELS_QQ_MAX_BASE64_FILE_SIZE_MIB"`
	SendMarkdown         bool         `json:"send_markdown"            yaml:"-"                    env:"PICOCLAW_CHANNELS_QQ_SEND_MARKDOWN"`
}

type DingTalkSettings struct {
	ClientID     string       `json:"client_id"              yaml:"-"                       env:"PICOCLAW_CHANNELS_DINGTALK_CLIENT_ID"`
	ClientSecret SecureString `json:"client_secret,omitzero" yaml:"client_secret,omitempty" env:"PICOCLAW_CHANNELS_DINGTALK_CLIENT_SECRET"`
}

type SlackSettings struct {
	BotToken SecureString `json:"bot_token,omitzero" yaml:"bot_token,omitempty" env:"PICOCLAW_CHANNELS_SLACK_BOT_TOKEN"`
	AppToken SecureString `json:"app_token,omitzero" yaml:"app_token,omitempty" env:"PICOCLAW_CHANNELS_SLACK_APP_TOKEN"`
}

type MatrixSettings struct {
	Homeserver         string       `json:"homeserver"                     yaml:"-"                      env:"PICOCLAW_CHANNELS_MATRIX_HOMESERVER"`
	UserID             string       `json:"user_id"                        yaml:"-"                      env:"PICOCLAW_CHANNELS_MATRIX_USER_ID"`
	AccessToken        SecureString `json:"access_token,omitzero"          yaml:"access_token,omitempty" env:"PICOCLAW_CHANNELS_MATRIX_ACCESS_TOKEN"`
	DeviceID           string       `json:"device_id,omitempty"            yaml:"-"`
	JoinOnInvite       bool         `json:"join_on_invite"                 yaml:"-"`
	MessageFormat      string       `json:"message_format,omitempty"       yaml:"-"`
	CryptoDatabasePath string       `json:"crypto_database_path,omitempty" yaml:"-"`
	CryptoPassphrase   string       `json:"crypto_passphrase,omitempty"    yaml:"-"`
}

type DeltaChatSettings struct {
	Email          string `json:"email"                      yaml:"-" env:"PICOCLAW_CHANNELS_DELTACHAT_EMAIL"`
	DisplayName    string `json:"display_name,omitempty"     yaml:"-" env:"PICOCLAW_CHANNELS_DELTACHAT_DISPLAY_NAME"`
	AvatarImage    string `json:"avatar_image,omitempty"     yaml:"-" env:"PICOCLAW_CHANNELS_DELTACHAT_AVATAR_IMAGE"`
	DataDir        string `json:"data_dir,omitempty"         yaml:"-" env:"PICOCLAW_CHANNELS_DELTACHAT_DATA_DIR"`
	RPCServerPath  string `json:"rpc_server_path,omitempty"  yaml:"-" env:"PICOCLAW_CHANNELS_DELTACHAT_RPC_SERVER_PATH"`
	JoinInviteLink string `json:"join_invite_link,omitempty" yaml:"-" env:"PICOCLAW_CHANNELS_DELTACHAT_JOIN_INVITE_LINK"`
	ShowInviteLink bool   `json:"show_invite_link"           yaml:"-" env:"PICOCLAW_CHANNELS_DELTACHAT_SHOW_INVITE_LINK"`
	AllowCrosspost bool   `json:"allow_crosspost,omitempty"  yaml:"-" env:"PICOCLAW_CHANNELS_DELTACHAT_ALLOW_CROSSPOST"`
}

type LINESettings struct {
	ChannelSecret      SecureString `json:"channel_secret,omitzero"       yaml:"channel_secret,omitempty"       env:"PICOCLAW_CHANNELS_LINE_CHANNEL_SECRET"`
	ChannelAccessToken SecureString `json:"channel_access_token,omitzero" yaml:"channel_access_token,omitempty" env:"PICOCLAW_CHANNELS_LINE_CHANNEL_ACCESS_TOKEN"`
	WebhookHost        string       `json:"webhook_host"                  yaml:"-"                              env:"PICOCLAW_CHANNELS_LINE_WEBHOOK_HOST"`
	WebhookPort        int          `json:"webhook_port"                  yaml:"-"                              env:"PICOCLAW_CHANNELS_LINE_WEBHOOK_PORT"`
	WebhookPath        string       `json:"webhook_path"                  yaml:"-"                              env:"PICOCLAW_CHANNELS_LINE_WEBHOOK_PATH"`
}

type OneBotSettings struct {
	WSUrl             string       `json:"ws_url"                yaml:"-"                      env:"PICOCLAW_CHANNELS_ONEBOT_WS_URL"`
	AccessToken       SecureString `json:"access_token,omitzero" yaml:"access_token,omitempty" env:"PICOCLAW_CHANNELS_ONEBOT_ACCESS_TOKEN"`
	ReconnectInterval int          `json:"reconnect_interval"    yaml:"-"                      env:"PICOCLAW_CHANNELS_ONEBOT_RECONNECT_INTERVAL"`
}

type WeComGroupConfig struct {
	AllowFrom FlexibleStringSlice `json:"allow_from,omitempty"`
}

type WeComSettings struct {
	BotID               string          `json:"bot_id"                  yaml:"-"                env:"BOT_ID"`
	Secret              SecureString    `json:"secret,omitzero"         yaml:"secret,omitempty" env:"SECRET"`
	WebSocketURL        string          `json:"websocket_url,omitempty" yaml:"-"                env:"WEBSOCKET_URL"`
	SendThinkingMessage bool            `json:"send_thinking_message"   yaml:"-"                env:"SEND_THINKING_MESSAGE"`
	Streaming           StreamingConfig `json:"streaming,omitzero"      yaml:"-"`
}

func (c *WeComSettings) SetSecret(secret string) {
	c.Secret = *NewSecureString(secret)
}

type WeixinSettings struct {
	Token      SecureString `json:"token,omitzero"       yaml:"token,omitempty" env:"PICOCLAW_CHANNELS_WEIXIN_TOKEN"`
	AccountID  string       `json:"account_id,omitempty" yaml:"-"               env:"PICOCLAW_CHANNELS_WEIXIN_ACCOUNT_ID"`
	BaseURL    string       `json:"base_url"             yaml:"-"               env:"PICOCLAW_CHANNELS_WEIXIN_BASE_URL"`
	CDNBaseURL string       `json:"cdn_base_url"         yaml:"-"               env:"PICOCLAW_CHANNELS_WEIXIN_CDN_BASE_URL"`
	Proxy      string       `json:"proxy"                yaml:"-"               env:"PICOCLAW_CHANNELS_WEIXIN_PROXY"`
}

// SetToken sets the Weixin token and marks it as dirty for security saving
func (c *WeixinSettings) SetToken(token string) {
	c.Token = *NewSecureString(token)
}

type PicoSettings struct {
	Token           SecureString    `json:"token,omitzero"              yaml:"token,omitempty" env:"PICOCLAW_CHANNELS_PICO_TOKEN"`
	AllowTokenQuery bool            `json:"allow_token_query,omitempty" yaml:"-"`
	AllowOrigins    []string        `json:"allow_origins,omitempty"     yaml:"-"`
	Streaming       StreamingConfig `json:"streaming,omitzero"          yaml:"-"`
	PingInterval    int             `json:"ping_interval,omitempty"     yaml:"-"`
	ReadTimeout     int             `json:"read_timeout,omitempty"      yaml:"-"`
	MaxConnections  int             `json:"max_connections,omitempty"   yaml:"-"`
}

// SetToken sets the Pico token and marks it as dirty for security saving
func (c *PicoSettings) SetToken(token string) {
	c.Token = *NewSecureString(token)
}

type PicoClientSettings struct {
	URL          string       `json:"url"                     yaml:"-"               env:"PICOCLAW_CHANNELS_PICO_CLIENT_URL"`
	Token        SecureString `json:"token,omitzero"          yaml:"token,omitempty" env:"PICOCLAW_CHANNELS_PICO_CLIENT_TOKEN"`
	SessionID    string       `json:"session_id,omitempty"    yaml:"-"`
	PingInterval int          `json:"ping_interval,omitempty" yaml:"-"`
	ReadTimeout  int          `json:"read_timeout,omitempty"  yaml:"-"`
}

type IRCSettings struct {
	Server           string              `json:"server"                     yaml:"-"                           env:"PICOCLAW_CHANNELS_IRC_SERVER"`
	TLS              bool                `json:"tls"                        yaml:"-"                           env:"PICOCLAW_CHANNELS_IRC_TLS"`
	Nick             string              `json:"nick"                       yaml:"-"                           env:"PICOCLAW_CHANNELS_IRC_NICK"`
	User             string              `json:"user,omitempty"             yaml:"-"                           env:"PICOCLAW_CHANNELS_IRC_USER"`
	RealName         string              `json:"real_name,omitempty"        yaml:"-"`
	Password         SecureString        `json:"password,omitzero"          yaml:"password,omitempty"          env:"PICOCLAW_CHANNELS_IRC_PASSWORD"`
	NickServPassword SecureString        `json:"nickserv_password,omitzero" yaml:"nickserv_password,omitempty" env:"PICOCLAW_CHANNELS_IRC_NICKSERV_PASSWORD"`
	SASLUser         string              `json:"sasl_user"                  yaml:"-"                           env:"PICOCLAW_CHANNELS_IRC_SASL_USER"`
	SASLPassword     SecureString        `json:"sasl_password,omitzero"     yaml:"sasl_password,omitempty"     env:"PICOCLAW_CHANNELS_IRC_SASL_PASSWORD"`
	Channels         FlexibleStringSlice `json:"channels"                   yaml:"-"                           env:"PICOCLAW_CHANNELS_IRC_CHANNELS"`
	RequestCaps      FlexibleStringSlice `json:"request_caps,omitempty"     yaml:"-"`
}

type VKSettings struct {
	Token   SecureString `json:"token,omitzero" yaml:"token,omitempty" env:"PICOCLAW_CHANNELS_VK_TOKEN"`
	GroupID int          `json:"group_id"       yaml:"-"               env:"PICOCLAW_CHANNELS_VK_GROUP_ID"`
}

func (c *VKSettings) SetToken(token string) {
	c.Token = *NewSecureString(token)
}

// TeamsWebhookSettings configures the output-only Microsoft Teams webhook channel.
// Multiple webhook targets can be configured and selected via ChatID at send time.
type TeamsWebhookSettings struct {
	Webhooks map[string]TeamsWebhookTarget `json:"webhooks" yaml:"webhooks,omitempty"`
}

// TeamsWebhookTarget represents a single Teams webhook destination.
type TeamsWebhookTarget struct {
	WebhookURL SecureString `json:"webhook_url,omitzero" yaml:"webhook_url,omitempty"`
	Title      string       `json:"title,omitempty"      yaml:"-"`
}

type MQTTSettings struct {
	Broker      string       `json:"broker"                 yaml:"-"                  env:"PICOCLAW_CHANNELS_MQTT_BROKER"`
	AgentID     string       `json:"agent_id"               yaml:"-"                  env:"PICOCLAW_CHANNELS_MQTT_AGENT_ID"`
	TopicPrefix string       `json:"topic_prefix,omitempty" yaml:"-"                  env:"PICOCLAW_CHANNELS_MQTT_TOPIC_PREFIX"`
	Username    SecureString `json:"username,omitzero"      yaml:"username,omitempty" env:"PICOCLAW_CHANNELS_MQTT_USERNAME"`
	Password    SecureString `json:"password,omitzero"      yaml:"password,omitempty" env:"PICOCLAW_CHANNELS_MQTT_PASSWORD"`
	ClientID    string       `json:"client_id,omitempty"    yaml:"-"                  env:"PICOCLAW_CHANNELS_MQTT_CLIENT_ID"`
	KeepAlive   int          `json:"keep_alive,omitempty"   yaml:"-"                  env:"PICOCLAW_CHANNELS_MQTT_KEEP_ALIVE"`
	QoS         int          `json:"qos,omitempty"          yaml:"-"                  env:"PICOCLAW_CHANNELS_MQTT_QOS"`
	// TLSInsecureSkipVerify disables TLS certificate verification when
	// connecting to the broker. Only enable for brokers with self-signed
	// certificates on trusted networks.
	TLSInsecureSkipVerify bool `json:"tls_insecure_skip_verify,omitempty" yaml:"-" env:"PICOCLAW_CHANNELS_MQTT_TLS_INSECURE_SKIP_VERIFY"`
}

// MailSettings configures the IMAP/SMTP mail channel.
//
// Inbound mail is read over IMAP (IDLE when the server supports it, polling
// otherwise); replies are sent over SMTP. When OAuthToken is set it is used
// for XOAUTH2 instead of the passwords.
type MailSettings struct {
	IMAPHost             string       `json:"imap_host"                       yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_IMAP_HOST"`
	IMAPPort             int          `json:"imap_port,omitempty"             yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_IMAP_PORT"`
	IMAPFolder           string       `json:"imap_folder,omitempty"           yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_IMAP_FOLDER"`
	IMAPPlaintext        bool         `json:"imap_plaintext,omitempty"        yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_IMAP_PLAINTEXT"`
	AllowInsecure        bool         `json:"allow_insecure,omitempty"        yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_ALLOW_INSECURE"`
	SMTPHost             string       `json:"smtp_host"                       yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_SMTP_HOST"`
	SMTPPort             int          `json:"smtp_port,omitempty"             yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_SMTP_PORT"`
	SMTPImplicitTLS      bool         `json:"smtp_implicit_tls,omitempty"     yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_SMTP_IMPLICIT_TLS"`
	Username             string       `json:"username"                        yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_USERNAME"`
	Password             SecureString `json:"password,omitzero"               yaml:"password,omitempty"      env:"PICOCLAW_CHANNELS_MAIL_PASSWORD"`
	SMTPUsername         string       `json:"smtp_username,omitempty"         yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_SMTP_USERNAME"`
	SMTPPassword         SecureString `json:"smtp_password,omitzero"          yaml:"smtp_password,omitempty" env:"PICOCLAW_CHANNELS_MAIL_SMTP_PASSWORD"`
	OAuthToken           SecureString `json:"oauth_token,omitzero"            yaml:"oauth_token,omitempty"   env:"PICOCLAW_CHANNELS_MAIL_OAUTH_TOKEN"`
	FromAddress          string       `json:"from_address,omitempty"          yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_FROM_ADDRESS"`
	AllowUnauthenticated bool         `json:"allow_unauthenticated,omitempty" yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_ALLOW_UNAUTHENTICATED"`
	DefaultSubject       string       `json:"default_subject,omitempty"       yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_DEFAULT_SUBJECT"`
	PollIntervalSecs     int          `json:"poll_interval_secs,omitempty"    yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_POLL_INTERVAL_SECS"`
	IdleTimeoutSecs      int          `json:"idle_timeout_secs,omitempty"     yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_IDLE_TIMEOUT_SECS"`
	ObserverMode         bool         `json:"observer_mode,omitempty"         yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_OBSERVER_MODE"`
	PlainTextOnly        bool         `json:"plain_text_only,omitempty"       yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_PLAIN_TEXT_ONLY"`
	MaxAttachmentBytes   int          `json:"max_attachment_bytes,omitempty"  yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_MAX_ATTACHMENT_BYTES"`
	MaxMessageBytes      int          `json:"max_message_bytes,omitempty"     yaml:"-"                       env:"PICOCLAW_CHANNELS_MAIL_MAX_MESSAGE_BYTES"`
}

// SlackWebhookSettings configures the output-only Slack webhook channel.
type SlackWebhookSettings struct {
	Webhooks map[string]SlackWebhookTarget `json:"webhooks" yaml:"webhooks,omitempty"`
}

// SlackWebhookTarget represents a single Slack Incoming Webhook destination.
type SlackWebhookTarget struct {
	WebhookURL SecureString `json:"webhook_url,omitzero" yaml:"webhook_url,omitempty"`
	Username   string       `json:"username,omitempty"   yaml:"-"`
	IconEmoji  string       `json:"icon_emoji,omitempty" yaml:"-"`
}

type HeartbeatConfig struct {
	Enabled  bool `json:"enabled"  env:"PICOCLAW_HEARTBEAT_ENABLED"`
	Interval int  `json:"interval" env:"PICOCLAW_HEARTBEAT_INTERVAL"` // minutes, min 5
}

type PowerConfig struct {
	LowPower                  bool `json:"low_power,omitempty"                    env:"PICOCLAW_POWER_LOW_POWER"`
	LowPowerHeartbeatInterval int  `json:"low_power_heartbeat_interval,omitempty" env:"PICOCLAW_POWER_LOW_POWER_HEARTBEAT_INTERVAL"`
	PollIntervalMultiplier    int  `json:"poll_interval_multiplier,omitempty"     env:"PICOCLAW_POWER_POLL_INTERVAL_MULTIPLIER"`
}

func (c PowerConfig) IsZero() bool { return c == (PowerConfig{}) }

func (c PowerConfig) EffectiveHeartbeatInterval(normal int) int {
	if !c.LowPower {
		return normal
	}
	interval := c.LowPowerHeartbeatInterval
	if interval <= 0 {
		interval = 120
	}
	return max(normal, interval)
}

func (c PowerConfig) ScalePollInterval(interval time.Duration) time.Duration {
	if !c.LowPower {
		return interval
	}
	multiplier := c.PollIntervalMultiplier
	if multiplier <= 0 {
		multiplier = 5
	}
	if interval > time.Duration(1<<63-1)/time.Duration(multiplier) {
		return time.Duration(1<<63 - 1)
	}
	return interval * time.Duration(multiplier)
}

type DevicesConfig struct {
	Enabled    bool `json:"enabled"     env:"PICOCLAW_DEVICES_ENABLED"`
	MonitorUSB bool `json:"monitor_usb" env:"PICOCLAW_DEVICES_MONITOR_USB"`
}

type VoiceConfig struct {
	Mode              string `json:"mode,omitempty"               env:"PICOCLAW_VOICE_MODE"`
	ModelName         string `json:"model_name,omitempty"         env:"PICOCLAW_VOICE_MODEL_NAME"`
	TTSModelName      string `json:"tts_model_name,omitempty"     env:"PICOCLAW_VOICE_TTS_MODEL_NAME"`
	EchoTranscription bool   `json:"echo_transcription"           env:"PICOCLAW_VOICE_ECHO_TRANSCRIPTION"`
	ElevenLabsAPIKey  string `json:"elevenlabs_api_key,omitempty" env:"PICOCLAW_VOICE_ELEVENLABS_API_KEY"`
}

// NormalizeVoiceMode validates a default voice mode and returns its canonical
// form. An empty value means "off".
func NormalizeVoiceMode(mode string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "off":
		return "off", nil
	case "on":
		return "on", nil
	case "tts":
		return "tts", nil
	default:
		return "", fmt.Errorf("voice.mode %q is invalid: expected off, on, or tts", mode)
	}
}

// EffectiveMode returns the normalized default voice mode. Invalid values fall
// back to "off"; LoadConfig rejects them before the config is used.
func (v VoiceConfig) EffectiveMode() string {
	mode, err := NormalizeVoiceMode(v.Mode)
	if err != nil {
		return "off"
	}
	return mode
}

// ValidateVoiceMode checks the configured default voice mode.
func (c *Config) ValidateVoiceMode() error {
	if c == nil {
		return nil
	}
	_, err := NormalizeVoiceMode(c.Voice.Mode)
	return err
}

type ModelStreamingConfig struct {
	Enabled bool `json:"enabled,omitempty"`
}

func (c ModelStreamingConfig) IsZero() bool {
	return !c.Enabled
}

// ModelConfig represents a model-centric provider configuration.
// It allows adding new providers (especially OpenAI-compatible ones) via configuration only.
// The Model field may be either a plain model identifier or a provider-prefixed
// identifier such as "openai/gpt-5.4" or "nvidia/z-ai/glm-5.1".
// Supported providers include openai, anthropic, antigravity, claude-cli,
// codex-cli, github-copilot, and named OpenAI-compatible protocols such as
// groq, deepseek, modelscope, and novita.
type ModelConfig struct {
	// Required fields
	ModelName string `json:"model_name"` // User-facing alias for the model
	Provider  string `json:"provider"`   // Provider name for routing and selection. When empty, provider resolution infers it from Model.
	Model     string `json:"model"`      // Model identifier, optionally provider-prefixed.

	// HTTP-based providers
	APIBase   string   `json:"api_base,omitempty"`  // API endpoint URL
	Proxy     string   `json:"proxy,omitempty"`     // HTTP proxy URL
	Fallbacks []string `json:"fallbacks,omitempty"` // Fallback model names for failover

	// Special providers (CLI-based, OAuth, etc.)
	AuthMethod  string `json:"auth_method,omitempty"`  // Authentication method: oauth, token
	ConnectMode string `json:"connect_mode,omitempty"` // Connection mode: stdio, grpc
	Workspace   string `json:"workspace,omitempty"`    // Workspace path for CLI-based providers

	// Optional optimizations
	RPM                 int                  `json:"rpm,omitempty"`              // Requests per minute limit
	MaxTokensField      string               `json:"max_tokens_field,omitempty"` // Field name for max tokens (e.g., "max_completion_tokens")
	RequestTimeout      int                  `json:"request_timeout,omitempty"`
	ProviderSort        string               `json:"provider_sort,omitempty"`         // OpenRouter provider routing: price|throughput|latency
	ThinkingLevel       string               `json:"thinking_level,omitempty"`        // Extended thinking: off|low|medium|high|xhigh|adaptive
	ToolSchemaTransform string               `json:"tool_schema_transform,omitempty"` // Optional tool schema compatibility transform (e.g. "simple")
	Streaming           ModelStreamingConfig `json:"streaming,omitzero"`              // Opt-in for provider streaming on this model entry
	ExtraBody           map[string]any       `json:"extra_body,omitempty"`            // Additional fields to inject into request body
	CustomHeaders       map[string]string    `json:"custom_headers,omitempty"`        // Additional headers to inject into every HTTP request
	// InputModalities optionally declares the input types accepted by this
	// model (for example ["text", "image", "audio"]). When non-empty it is
	// authoritative for deciding whether audio messages can be sent directly
	// to the model instead of being transcribed. Leave empty to use the
	// built-in detection for known audio-capable model families.
	InputModalities []string `json:"input_modalities,omitempty"`

	// MaxTokens, Temperature and ContextWindow override the matching
	// agents.defaults values for requests sent to this model entry. Zero (or
	// nil for Temperature, where 0 is a valid value) inherits the global default.
	MaxTokens     int      `json:"max_tokens,omitempty"`     // Max output tokens per request
	Temperature   *float64 `json:"temperature,omitempty"`    // Sampling temperature
	ContextWindow int      `json:"context_window,omitempty"` // Context window size in tokens

	APIKeys SecureStrings `json:"api_keys,omitzero" yaml:"api_keys,omitempty"` // API authentication keys (multiple keys for failover)

	// Enabled indicates whether this model entry is active. When omitted in
	// existing configs, the field is inferred during load: models with API keys
	// or the reserved "local-model" name are auto-enabled.
	Enabled bool `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	// UserAgent is the user agent string to use for HTTP requests.
	UserAgent string `json:"user_agent,omitempty" yaml:"-"`

	// SessionHeader is the request header name that carries a stable
	// per-conversation session ID. Providers supporting the generic session-key
	// header receive it through SetSessionHeader during provider construction.
	// Leave empty to disable the header for this model.
	SessionHeader string `json:"session_header,omitempty" yaml:"-"`

	// isVirtual marks this model as a virtual model generated from multi-key expansion.
	// Virtual models should not be persisted to config files.
	isVirtual bool
	// generatedFallbacks lists the virtual model names that multi-key expansion
	// prepended to Fallbacks. They are dropped again when the config is saved.
	generatedFallbacks []string
}

// APIKey returns the first API key from apiKeys
func (c *ModelConfig) APIKey() string { return firstKey(c.APIKeys) }

// IsVirtual returns true if this model was generated from multi-key expansion.
func (c *ModelConfig) IsVirtual() bool {
	return c.isVirtual
}

// forPersistence returns the entry as it should be written to the config
// files: without the fallbacks generated by multi-key expansion. The receiver
// is not modified.
func (c *ModelConfig) forPersistence() *ModelConfig {
	if len(c.generatedFallbacks) == 0 {
		return c
	}
	persisted := *c
	persisted.Fallbacks = slices.DeleteFunc(slices.Clone(c.Fallbacks), func(name string) bool {
		return slices.Contains(c.generatedFallbacks, name)
	})
	persisted.generatedFallbacks = nil
	return &persisted
}

// Validate checks if the ModelConfig has all required fields.
func (c *ModelConfig) Validate() error {
	if c.ModelName == "" {
		return fmt.Errorf("model_name is required")
	}
	if c.Model == "" {
		return fmt.Errorf("model is required")
	}
	if _, err := providercommon.NormalizeToolSchemaTransform(c.ToolSchemaTransform); err != nil {
		return err
	}
	if _, err := providercommon.NormalizeProviderSort(c.ProviderSort); err != nil {
		return err
	}
	if c.MaxTokens < 0 {
		return fmt.Errorf("max_tokens must not be negative")
	}
	if c.ContextWindow < 0 {
		return fmt.Errorf("context_window must not be negative")
	}
	if c.Temperature != nil && *c.Temperature < 0 {
		return fmt.Errorf("temperature must not be negative")
	}

	// Reject whitespace in model identifier
	if strings.ContainsAny(c.Model, " \t\n\r") {
		return fmt.Errorf("model identifier contains whitespace")
	}

	// Reject leading slash
	if strings.HasPrefix(c.Model, "/") {
		return fmt.Errorf("model identifier must not start with /")
	}

	// Reject consecutive slashes
	if strings.Contains(c.Model, "//") {
		return fmt.Errorf("model identifier must not contain //")
	}

	// Reject header names that cannot be written on the wire
	if c.SessionHeader != "" && !httpguts.ValidHeaderFieldName(c.SessionHeader) {
		return fmt.Errorf("session_header must be a valid HTTP header name")
	}
	return nil
}

func (c *ModelConfig) SetAPIKey(value string) {
	if len(c.APIKeys) > 0 {
		c.APIKeys[0].Set(value)
	} else {
		c.APIKeys = append(c.APIKeys, NewSecureString(value))
	}
}

type ToolDiscoveryConfig struct {
	Enabled          bool `json:"enabled"            env:"PICOCLAW_TOOLS_DISCOVERY_ENABLED"`
	TTL              int  `json:"ttl"                env:"PICOCLAW_TOOLS_DISCOVERY_TTL"`
	MaxSearchResults int  `json:"max_search_results" env:"PICOCLAW_MAX_SEARCH_RESULTS"`
}

type ToolConfig struct {
	Enabled bool `json:"enabled" yaml:"-" env:"ENABLED"`
}

type MessageToolsConfig struct {
	ToolConfig `yaml:"-" envPrefix:"PICOCLAW_TOOLS_MESSAGE_"`

	MediaEnabled bool `json:"media_enabled" yaml:"-" env:"PICOCLAW_TOOLS_MESSAGE_MEDIA_ENABLED"`

	// Targets maps a model-facing alias to a fixed destination. The message
	// tool's `target` argument accepts only these aliases, so the model never
	// handles the platform chat ID.
	Targets map[string]MessageTarget `json:"targets,omitempty" yaml:"-"`
}

// MessageTarget is a named destination for the message tool.
type MessageTarget struct {
	// Channel is the key of the channel_list entry that delivers the message.
	Channel string `json:"channel"`
	// ChatID is the platform chat ID, for example "-1001234567890/8" for a
	// Telegram forum topic. It is never shown to the model.
	ChatID FlexibleString `json:"chat_id"`
	// From lists the sessions that may use the target, as "*", "<channel>" or
	// "<channel>:<chat_id>". Internal channels and the destination chat itself
	// may always use it.
	From []string `json:"from,omitempty"`
}

// UsableFrom reports whether a session on channel and chatID may send to the
// target.
func (t MessageTarget) UsableFrom(channel, chatID string) bool {
	if constants.IsInternalChannel(channel) {
		return true
	}
	if channel == t.Channel && chatID == string(t.ChatID) {
		return true
	}
	return constants.SessionListed(channel, chatID, t.From)
}

// ValidateMessageTargets checks tools.message.targets.
func (c *Config) ValidateMessageTargets() error {
	if c == nil {
		return nil
	}
	for alias, target := range c.Tools.Message.Targets {
		field := fmt.Sprintf("tools.message.targets[%q]", alias)
		if alias == "" || strings.ContainsFunc(alias, unicode.IsSpace) {
			return fmt.Errorf("%s: alias must be non-empty and contain no whitespace", field)
		}
		if target.Channel == "" || strings.TrimSpace(target.Channel) != target.Channel {
			return fmt.Errorf("%s: channel must be a channel_list key without surrounding whitespace", field)
		}
		if c.Channels.Get(target.Channel) == nil {
			return fmt.Errorf("%s: channel %q is not in channel_list", field, target.Channel)
		}
		if id := string(target.ChatID); id == "" || strings.TrimSpace(id) != id {
			return fmt.Errorf("%s: chat_id must be non-empty without surrounding whitespace", field)
		}
		for _, entry := range target.From {
			if strings.TrimSpace(entry) == "" {
				return fmt.Errorf("%s: from must not contain empty entries", field)
			}
		}
	}
	return nil
}

type BraveConfig struct {
	Enabled    bool          `json:"enabled"           yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_BRAVE_ENABLED"`
	APIKeys    SecureStrings `json:"api_keys,omitzero" yaml:"api_keys,omitempty" env:"PICOCLAW_TOOLS_WEB_BRAVE_API_KEYS"`
	MaxResults int           `json:"max_results"       yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_BRAVE_MAX_RESULTS"`
}

// APIKey returns the Brave API key
func (c *BraveConfig) APIKey() string { return firstKey(c.APIKeys) }

// SetAPIKey sets the Brave API key
func (c *BraveConfig) SetAPIKey(key string) { setKeys(&c.APIKeys, key) }

// SetAPIKeys sets the Brave API keys
func (c *BraveConfig) SetAPIKeys(keys []string) { setKeys(&c.APIKeys, keys...) }

type TavilyConfig struct {
	Enabled    bool          `json:"enabled"           yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_TAVILY_ENABLED"`
	APIKeys    SecureStrings `json:"api_keys,omitzero" yaml:"api_keys,omitempty" env:"PICOCLAW_TOOLS_WEB_TAVILY_API_KEYS"`
	BaseURL    string        `json:"base_url"          yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_TAVILY_BASE_URL"`
	MaxResults int           `json:"max_results"       yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_TAVILY_MAX_RESULTS"`
}

// APIKey returns the Tavily API key
func (c *TavilyConfig) APIKey() string { return firstKey(c.APIKeys) }

// SetAPIKey sets the Tavily API key
func (c *TavilyConfig) SetAPIKey(key string) { setKeys(&c.APIKeys, key) }

// SetAPIKeys sets the Tavily API keys
func (c *TavilyConfig) SetAPIKeys(keys []string) { setKeys(&c.APIKeys, keys...) }

type KagiConfig struct {
	Enabled    bool          `json:"enabled"           yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_KAGI_ENABLED"`
	APIKeys    SecureStrings `json:"api_keys,omitzero" yaml:"api_keys,omitempty" env:"PICOCLAW_TOOLS_WEB_KAGI_API_KEYS"`
	BaseURL    string        `json:"base_url"          yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_KAGI_BASE_URL"`
	MaxResults int           `json:"max_results"       yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_KAGI_MAX_RESULTS"`
}

// APIKey returns the Kagi API key
func (c *KagiConfig) APIKey() string { return firstKey(c.APIKeys) }

// SetAPIKey sets the Kagi API key
func (c *KagiConfig) SetAPIKey(key string) { setKeys(&c.APIKeys, key) }

// SetAPIKeys sets the Kagi API keys
func (c *KagiConfig) SetAPIKeys(keys []string) { setKeys(&c.APIKeys, keys...) }

// KeenableConfig configures the Keenable web search provider. An API key is
// optional: without one, requests go to Keenable's public endpoint, which is
// rate limited per IP. A key only lifts those limits.
type KeenableConfig struct {
	Enabled    bool          `json:"enabled"           yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_KEENABLE_ENABLED"`
	APIKeys    SecureStrings `json:"api_keys,omitzero" yaml:"api_keys,omitempty" env:"PICOCLAW_TOOLS_WEB_KEENABLE_API_KEYS"`
	BaseURL    string        `json:"base_url"          yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_KEENABLE_BASE_URL"`
	MaxResults int           `json:"max_results"       yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_KEENABLE_MAX_RESULTS"`
}

// APIKey returns the Keenable API key
func (c *KeenableConfig) APIKey() string { return firstKey(c.APIKeys) }

// SetAPIKey sets the Keenable API key
func (c *KeenableConfig) SetAPIKey(key string) { setKeys(&c.APIKeys, key) }

// SetAPIKeys sets the Keenable API keys
func (c *KeenableConfig) SetAPIKeys(keys []string) { setKeys(&c.APIKeys, keys...) }

// FirecrawlConfig configures the Firecrawl web search provider. An API key is
// optional: without one, requests go to Firecrawl's public keyless cloud
// endpoint. A key switches to the authenticated API.
type FirecrawlConfig struct {
	Enabled    bool          `json:"enabled"           yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_FIRECRAWL_ENABLED"`
	APIKeys    SecureStrings `json:"api_keys,omitzero" yaml:"api_keys,omitempty" env:"PICOCLAW_TOOLS_WEB_FIRECRAWL_API_KEYS"`
	BaseURL    string        `json:"base_url"          yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_FIRECRAWL_BASE_URL"`
	MaxResults int           `json:"max_results"       yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_FIRECRAWL_MAX_RESULTS"`
}

// APIKey returns the Firecrawl API key
func (c *FirecrawlConfig) APIKey() string { return firstKey(c.APIKeys) }

// SetAPIKey sets the Firecrawl API key
func (c *FirecrawlConfig) SetAPIKey(key string) { setKeys(&c.APIKeys, key) }

// SetAPIKeys sets the Firecrawl API keys
func (c *FirecrawlConfig) SetAPIKeys(keys []string) { setKeys(&c.APIKeys, keys...) }

type GeminiSearchConfig struct {
	Enabled    bool         `json:"enabled"          yaml:"-"                 env:"PICOCLAW_TOOLS_WEB_GEMINI_ENABLED"`
	APIKey     SecureString `json:"api_key,omitzero" yaml:"api_key,omitempty" env:"PICOCLAW_TOOLS_WEB_GEMINI_API_KEY"`
	Model      string       `json:"model"            yaml:"-"                 env:"PICOCLAW_TOOLS_WEB_GEMINI_MODEL"`
	MaxResults int          `json:"max_results"      yaml:"-"                 env:"PICOCLAW_TOOLS_WEB_GEMINI_MAX_RESULTS"`
}

type PerplexityConfig struct {
	Enabled    bool          `json:"enabled"           yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_PERPLEXITY_ENABLED"`
	APIKeys    SecureStrings `json:"api_keys,omitzero" yaml:"api_keys,omitempty" env:"PICOCLAW_TOOLS_WEB_PERPLEXITY_API_KEYS"`
	MaxResults int           `json:"max_results"       yaml:"-"                  env:"PICOCLAW_TOOLS_WEB_PERPLEXITY_MAX_RESULTS"`
}

// APIKey returns the Perplexity API key
func (c *PerplexityConfig) APIKey() string { return firstKey(c.APIKeys) }

// SetAPIKey sets the Perplexity API key
func (c *PerplexityConfig) SetAPIKey(key string) { setKeys(&c.APIKeys, key) }

type SearXNGConfig struct {
	Enabled    bool   `json:"enabled"     env:"PICOCLAW_TOOLS_WEB_SEARXNG_ENABLED"`
	BaseURL    string `json:"base_url"    env:"PICOCLAW_TOOLS_WEB_SEARXNG_BASE_URL"`
	MaxResults int    `json:"max_results" env:"PICOCLAW_TOOLS_WEB_SEARXNG_MAX_RESULTS"`
}

type GLMSearchConfig struct {
	Enabled bool         `json:"enabled"          yaml:"-"                 env:"PICOCLAW_TOOLS_WEB_GLM_ENABLED"`
	APIKey  SecureString `json:"api_key,omitzero" yaml:"api_key,omitempty" env:"PICOCLAW_TOOLS_WEB_GLM_API_KEY"`
	BaseURL string       `json:"base_url"         yaml:"-"                 env:"PICOCLAW_TOOLS_WEB_GLM_BASE_URL"`
	// SearchEngine specifies the search backend: "search_std" (default),
	// "search_pro", "search_pro_sogou", or "search_pro_quark".
	SearchEngine string `json:"search_engine" yaml:"-" env:"PICOCLAW_TOOLS_WEB_GLM_SEARCH_ENGINE"`
	MaxResults   int    `json:"max_results"   yaml:"-" env:"PICOCLAW_TOOLS_WEB_GLM_MAX_RESULTS"`
}

type BaiduSearchConfig struct {
	Enabled    bool         `json:"enabled"          yaml:"-"                 env:"PICOCLAW_TOOLS_WEB_BAIDU_ENABLED"`
	APIKey     SecureString `json:"api_key,omitzero" yaml:"api_key,omitempty" env:"PICOCLAW_TOOLS_WEB_BAIDU_API_KEY"`
	BaseURL    string       `json:"base_url"         yaml:"-"                 env:"PICOCLAW_TOOLS_WEB_BAIDU_BASE_URL"`
	MaxResults int          `json:"max_results"      yaml:"-"                 env:"PICOCLAW_TOOLS_WEB_BAIDU_MAX_RESULTS"`
}

type WebToolsConfig struct {
	ToolConfig  `                   yaml:"-"                      envPrefix:"PICOCLAW_TOOLS_WEB_"`
	Brave       BraveConfig        `yaml:"brave,omitempty"                                        json:"brave"`
	Tavily      TavilyConfig       `yaml:"tavily,omitempty"                                       json:"tavily"`
	Kagi        KagiConfig         `yaml:"kagi,omitempty"                                         json:"kagi"`
	Keenable    KeenableConfig     `yaml:"keenable,omitempty"                                     json:"keenable"`
	Firecrawl   FirecrawlConfig    `yaml:"firecrawl,omitempty"                                    json:"firecrawl"`
	Gemini      GeminiSearchConfig `yaml:"gemini,omitempty"                                       json:"gemini"`
	Perplexity  PerplexityConfig   `yaml:"perplexity,omitempty"                                   json:"perplexity"`
	SearXNG     SearXNGConfig      `yaml:"-"                                                      json:"searxng"`
	GLMSearch   GLMSearchConfig    `yaml:"glm_search,omitempty"                                   json:"glm_search"`
	BaiduSearch BaiduSearchConfig  `yaml:"baidu_search,omitempty"                                 json:"baidu_search"`
	Provider    string             `yaml:"-"                                                      json:"provider,omitempty" env:"PICOCLAW_TOOLS_WEB_PROVIDER"`
	// MultiConcurrency limits how many ready providers are queried at once when
	// Provider is "multi". Non-positive values use the default.
	MultiConcurrency int `yaml:"-" json:"multi_concurrency,omitempty" env:"PICOCLAW_TOOLS_WEB_MULTI_CONCURRENCY"`
	// PreferNative controls whether to use provider-native web search when
	// the active LLM supports it (e.g. OpenAI web_search_preview). When true,
	// the client-side web_search tool is hidden to avoid duplicate search surfaces,
	// and the provider's built-in search is used instead. Falls back to client-side
	// search when the provider does not support native search.
	PreferNative bool `yaml:"-" json:"prefer_native" env:"PICOCLAW_TOOLS_WEB_PREFER_NATIVE"`
	// Proxy is an optional proxy URL for web tools (http/https/socks5/socks5h).
	// For authenticated proxies, prefer HTTP_PROXY/HTTPS_PROXY env vars instead of embedding credentials in config.
	Proxy                string              `yaml:"-" json:"proxy,omitempty"                  env:"PICOCLAW_TOOLS_WEB_PROXY"`
	FetchLimitBytes      int64               `yaml:"-" json:"fetch_limit_bytes,omitempty"      env:"PICOCLAW_TOOLS_WEB_FETCH_LIMIT_BYTES"`
	Format               string              `yaml:"-" json:"format,omitempty"                 env:"PICOCLAW_TOOLS_WEB_FORMAT"`
	PrivateHostWhitelist FlexibleStringSlice `yaml:"-" json:"private_host_whitelist,omitempty" env:"PICOCLAW_TOOLS_WEB_PRIVATE_HOST_WHITELIST"`
}

// DefaultCronMaxConcurrent is the default number of cron jobs that may execute
// at the same time.
const DefaultCronMaxConcurrent = 5

type CronToolsConfig struct {
	ToolConfig `envPrefix:"PICOCLAW_TOOLS_CRON_"`
	// 0 means no timeout.
	ExecTimeoutMinutes    int      `json:"exec_timeout_minutes"    env:"PICOCLAW_TOOLS_CRON_EXEC_TIMEOUT_MINUTES"`
	AllowCommand          bool     `json:"allow_command"           env:"PICOCLAW_TOOLS_CRON_ALLOW_COMMAND"`
	CommandAllowedRemotes []string `json:"command_allowed_remotes" env:"PICOCLAW_TOOLS_CRON_COMMAND_ALLOWED_REMOTES"`
	// MaxConcurrent caps how many jobs run at the same time. A due occurrence
	// that finds every slot busy is skipped and recorded with lastStatus
	// "skipped". 0 disables the cap.
	MaxConcurrent int `json:"max_concurrent" env:"PICOCLAW_TOOLS_CRON_MAX_CONCURRENT"`
}

// ExecConfig configures shell command execution.
//
// EnableDenyPatterns disables the optional built-in guard set: the Unix
// shell-construct deny patterns and the AST risk classifier. Hardline patterns
// and CustomDenyPatterns still apply when it is false.
type ExecConfig struct {
	ToolConfig `envPrefix:"PICOCLAW_TOOLS_EXEC_"`
	// EnableDenyPatterns is the deprecated combined switch. It is still honored
	// when the specific toggles below are unset. Prefer DefaultDenyEnabled and
	// RiskClassifierEnabled.
	EnableDenyPatterns bool `json:"enable_deny_patterns" env:"PICOCLAW_TOOLS_EXEC_ENABLE_DENY_PATTERNS"`
	// DefaultDenyEnabled controls the built-in shell-construct deny set. When
	// nil, EnableDenyPatterns is used.
	DefaultDenyEnabled *bool `json:"default_deny_enabled,omitempty" env:"PICOCLAW_TOOLS_EXEC_DEFAULT_DENY_ENABLED"`
	// RiskClassifierEnabled controls the AST risk classifier. When nil,
	// EnableDenyPatterns is used.
	RiskClassifierEnabled *bool    `json:"risk_classifier_enabled,omitempty" env:"PICOCLAW_TOOLS_EXEC_RISK_CLASSIFIER_ENABLED"`
	AllowRemote           bool     `json:"allow_remote"                      env:"PICOCLAW_TOOLS_EXEC_ALLOW_REMOTE"`
	CustomDenyPatterns    []string `json:"custom_deny_patterns"              env:"PICOCLAW_TOOLS_EXEC_CUSTOM_DENY_PATTERNS"`
	CustomAllowPatterns   []string `json:"custom_allow_patterns"             env:"PICOCLAW_TOOLS_EXEC_CUSTOM_ALLOW_PATTERNS"`
	// CommandRules is the unified allow/deny list. Each entry maps a
	// full-command regular expression to "allow" or "deny". Deny wins over
	// allow. An allow rule exempts the default deny set, the risk classifier
	// and the unknown-command approval gate; hardline rules, custom deny
	// patterns and the workspace boundary still apply. JSON only.
	CommandRules []ExecCommandRule `json:"command_rules,omitempty" yaml:"-" env:"-"`
	// RiskOverrides extends the built-in command risk table from configuration.
	// Each entry maps a regular expression, matched against the whole normalized
	// command, to a risk level. A command absent from the table becomes known at
	// that level; a known command is raised to it. JSON only: the list shape has
	// no environment representation.
	RiskOverrides  []ExecRiskOverride `json:"risk_overrides,omitempty" yaml:"-" env:"-"`
	TimeoutSeconds int                `json:"timeout_seconds"                   env:"PICOCLAW_TOOLS_EXEC_TIMEOUT_SECONDS"`  // 0 means use default (180s)
	MaxOutputChars int                `json:"max_output_chars"                  env:"PICOCLAW_TOOLS_EXEC_MAX_OUTPUT_CHARS"` // 0 means use default (50000 chars)

	// RiskThreshold is the highest risk level allowed when the built-in
	// dangerous-command guard is enabled: low, medium, high or critical.
	// Empty means medium.
	RiskThreshold string `json:"risk_threshold,omitempty" env:"PICOCLAW_TOOLS_EXEC_RISK_THRESHOLD"`
	// UnknownCommandPolicy controls commands the AST risk classifier cannot
	// resolve: "ask" (default) requests approval from the originating user,
	// "allow" runs them without approval, and "block" rejects them. The
	// classifier must be active (enable_deny_patterns=true, non-Windows).
	UnknownCommandPolicy string `json:"unknown_command_policy,omitempty" env:"PICOCLAW_TOOLS_EXEC_UNKNOWN_COMMAND_POLICY"`
	// ApprovalTimeoutSeconds is how long an unknown-command approval prompt
	// waits for the user before the command is denied. It overrides
	// hooks.defaults.approval_timeout_ms for this prompt. 0 means 300s.
	ApprovalTimeoutSeconds int `json:"approval_timeout_seconds,omitempty" env:"PICOCLAW_TOOLS_EXEC_APPROVAL_TIMEOUT_SECONDS"`
	// FileInspectionPolicy controls exec commands that only inspect files with
	// shell utilities (grep, cat, head, tail, sed without -i, find): "warn"
	// (default) appends guidance to use read_file/search_files/edit_file,
	// "block" rejects them with an error, and "allow" disables both.
	FileInspectionPolicy string `json:"file_inspection_policy,omitempty" env:"PICOCLAW_TOOLS_EXEC_FILE_INSPECTION_POLICY"`
	// EnvSet lists variables always injected into exec child processes. Values
	// are trusted configuration and override inherited variables, including
	// PATH. It is not exposed as a tool argument; JSON only.
	EnvSet map[string]string `json:"env_set,omitempty" yaml:"-" env:"-"`
	// EnvAllowlist extends the built-in allowlist with additional parent
	// variable names inherited by exec child processes. Use explicit names,
	// never wildcards: allowlisting a secret exposes it to every command.
	EnvAllowlist []string `json:"env_allowlist,omitempty" yaml:"-" env:"PICOCLAW_TOOLS_EXEC_ENV_ALLOWLIST"`
}

// ExecRiskOverride is one operator-defined entry in the exec risk table.
// Pattern is a regular expression matched against the whole normalized command;
// Level is one of low, medium, high or critical.
type ExecRiskOverride struct {
	Pattern string `json:"pattern"`
	Level   string `json:"level"`
}

// ExecCommandRule is one operator-defined allow or deny rule. Pattern is a
// regular expression matched against the whole normalized command; Action is
// "allow" or "deny".
type ExecCommandRule struct {
	Pattern string `json:"pattern"`
	Action  string `json:"action"`
}

// IsDefaultDenyEnabled reports whether the built-in shell-construct deny set is
// active, honoring the deprecated combined switch.
func (c ExecConfig) IsDefaultDenyEnabled() bool {
	if c.DefaultDenyEnabled != nil {
		return *c.DefaultDenyEnabled
	}
	return c.EnableDenyPatterns
}

// IsRiskClassifierEnabled reports whether the AST risk classifier is active,
// honoring the deprecated combined switch.
func (c ExecConfig) IsRiskClassifierEnabled() bool {
	if c.RiskClassifierEnabled != nil {
		return *c.RiskClassifierEnabled
	}
	return c.EnableDenyPatterns
}

// DefaultExecTimeoutSeconds is the foreground command timeout used when
// tools.exec.timeout_seconds is unset or zero.
const DefaultExecTimeoutSeconds = 180

// DefaultExecApprovalTimeoutSeconds is how long an unknown-command approval
// prompt waits when tools.exec.approval_timeout_seconds is unset or zero.
const DefaultExecApprovalTimeoutSeconds = 300

// MaxExecForegroundTimeoutSeconds caps a single foreground exec invocation.
// Requests above the cap are promoted to a tracked background session.
const MaxExecForegroundTimeoutSeconds = 600

// DefaultExecMaxOutputChars bounds foreground exec output before it is
// truncated to a head+tail window with an omission notice.
const DefaultExecMaxOutputChars = 50000

// Unknown command policies. They control commands the AST risk classifier
// cannot map to a known command: dynamic command names, opaque shells, and
// unparseable input.
const (
	// ExecUnknownCommandAsk requests approval from the originating user. When
	// no interactive user is available, the command is denied.
	ExecUnknownCommandAsk = "ask"
	// ExecUnknownCommandAllow runs unknown commands without approval.
	ExecUnknownCommandAllow = "allow"
	// ExecUnknownCommandBlock rejects unknown commands without asking.
	ExecUnknownCommandBlock = "block"
)

// ParseExecUnknownCommandPolicy validates and normalizes an unknown-command
// policy. An empty value means ask.
func ParseExecUnknownCommandPolicy(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", ExecUnknownCommandAsk:
		return ExecUnknownCommandAsk, nil
	case ExecUnknownCommandAllow:
		return ExecUnknownCommandAllow, nil
	case ExecUnknownCommandBlock:
		return ExecUnknownCommandBlock, nil
	default:
		return ExecUnknownCommandAsk, fmt.Errorf(
			"unknown command policy %q, must be one of: ask, allow, block", value,
		)
	}
}

// GetUnknownCommandPolicy returns the normalized policy, defaulting to ask.
func (c ExecConfig) GetUnknownCommandPolicy() string {
	policy, err := ParseExecUnknownCommandPolicy(c.UnknownCommandPolicy)
	if err != nil {
		return ExecUnknownCommandAsk
	}
	return policy
}

const (
	// ExecFileInspectionAllow disables the file-inspection shell policy.
	ExecFileInspectionAllow = "allow"
	// ExecFileInspectionWarn appends steering guidance when exec only inspects
	// files with shell utilities (default).
	ExecFileInspectionWarn = "warn"
	// ExecFileInspectionBlock rejects pure file-inspection shell commands.
	ExecFileInspectionBlock = "block"
)

// ParseExecFileInspectionPolicy validates and normalizes a file-inspection
// shell policy. An empty value means warn.
func ParseExecFileInspectionPolicy(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", ExecFileInspectionWarn:
		return ExecFileInspectionWarn, nil
	case ExecFileInspectionAllow:
		return ExecFileInspectionAllow, nil
	case ExecFileInspectionBlock:
		return ExecFileInspectionBlock, nil
	default:
		return ExecFileInspectionWarn, fmt.Errorf(
			"file inspection policy %q, must be one of: allow, warn, block", value,
		)
	}
}

// GetFileInspectionPolicy returns the normalized policy, defaulting to warn.
func (c ExecConfig) GetFileInspectionPolicy() string {
	policy, err := ParseExecFileInspectionPolicy(c.FileInspectionPolicy)
	if err != nil {
		return ExecFileInspectionWarn
	}
	return policy
}

func (c ExecConfig) GetTimeoutSeconds() int {
	if c.TimeoutSeconds > 0 {
		return c.TimeoutSeconds
	}
	return DefaultExecTimeoutSeconds
}

func (c ExecConfig) GetApprovalTimeoutSeconds() int {
	if c.ApprovalTimeoutSeconds > 0 {
		return c.ApprovalTimeoutSeconds
	}
	return DefaultExecApprovalTimeoutSeconds
}

func (c ExecConfig) GetMaxOutputChars() int {
	if c.MaxOutputChars > 0 {
		return c.MaxOutputChars
	}
	return DefaultExecMaxOutputChars
}

type SkillsToolsConfig struct {
	ToolConfig `                       yaml:"-"                    envPrefix:"PICOCLAW_TOOLS_SKILLS_"`
	Registries SkillsRegistriesConfig `yaml:"registries,omitempty"                                    json:"registries"`
	// Deprecated: use registries.github instead.
	Github                SkillsGithubConfig `yaml:"github,omitempty" json:"github"`
	MaxConcurrentSearches int                `yaml:"-"                json:"max_concurrent_searches" env:"PICOCLAW_TOOLS_SKILLS_MAX_CONCURRENT_SEARCHES"`
	// Deprecated: search_cache is no longer used; field retained for backward config compatibility only.
	SearchCache SearchCacheConfig `yaml:"-" json:"search_cache"`
}

type MediaCleanupConfig struct {
	ToolConfig `    envPrefix:"PICOCLAW_MEDIA_CLEANUP_"`
	MaxAge     int `                                    json:"max_age_minutes"  env:"PICOCLAW_MEDIA_CLEANUP_MAX_AGE"`
	Interval   int `                                    json:"interval_minutes" env:"PICOCLAW_MEDIA_CLEANUP_INTERVAL"`
}

type ReadFileToolConfig struct {
	Enabled         bool   `json:"enabled"            env:"ENABLED"`
	Mode            string `json:"mode"               env:"MODE"`
	MaxReadFileSize int    `json:"max_read_file_size" env:"MAX_READ_FILE_SIZE"`
	// MaxLines caps how many lines a single line-mode read returns; requests
	// above it are clamped. 0 means use the default (2000).
	MaxLines int `json:"max_lines" env:"MAX_LINES"`
	// MaxLineLength caps how long any single line may be in the line-numbered
	// view; the remainder is replaced by a " ... [truncated]" marker. 0 means
	// use the default (2000).
	MaxLineLength int `json:"max_line_length" env:"MAX_LINE_LENGTH"`
}

const (
	DefaultReadFileMaxLines      = 2000
	DefaultReadFileMaxLineLength = 2000
)

func (c ReadFileToolConfig) GetMaxLines() int {
	if c.MaxLines > 0 {
		return c.MaxLines
	}
	return DefaultReadFileMaxLines
}

func (c ReadFileToolConfig) GetMaxLineLength() int {
	if c.MaxLineLength > 0 {
		return c.MaxLineLength
	}
	return DefaultReadFileMaxLineLength
}

type ImageGenerateToolConfig struct {
	ToolConfig `       yaml:"-" envPrefix:"PICOCLAW_TOOLS_IMAGE_GENERATE_"`
	ModelName  string `                                                    json:"model_name" env:"PICOCLAW_TOOLS_IMAGE_GENERATE_MODEL_NAME"`
}

const (
	// DefaultLoadVideoTimeoutSeconds bounds one load_video model request.
	DefaultLoadVideoTimeoutSeconds = 180
	// DefaultLoadVideoTemperature keeps video descriptions close to deterministic.
	DefaultLoadVideoTemperature = 0.1
)

// LoadVideoToolConfig configures load_video. The tool is off by default and
// posts the clip to ModelName (a model_list entry speaking OpenAI-style chat
// completions with video_url parts); empty falls back to the agent's own model.
type LoadVideoToolConfig struct {
	ToolConfig     `         yaml:"-" envPrefix:"PICOCLAW_TOOLS_LOAD_VIDEO_"`
	ModelName      string   `                                                json:"model_name,omitempty"      env:"PICOCLAW_TOOLS_LOAD_VIDEO_MODEL_NAME"`
	TimeoutSeconds int      `                                                json:"timeout_seconds,omitempty" env:"PICOCLAW_TOOLS_LOAD_VIDEO_TIMEOUT_SECONDS"`
	Temperature    *float64 `                                                json:"temperature,omitempty"`
}

const (
	// SessionVisibilityChat isolates session_search and session_history to
	// sessions of the caller's account and chat. It is the default.
	SessionVisibilityChat = "chat"
	// SessionVisibilityChannel limits them to sessions of the calling channel,
	// including other users' chats on that channel. It is opt-in.
	SessionVisibilityChannel = "channel"
	// SessionVisibilityAgent lets session_search and session_history read every
	// session of the agent. It is opt-in and only safe for a trusted
	// single-user deployment.
	SessionVisibilityAgent = "agent"
)

// SessionSearchToolConfig configures session_search and session_history, which
// share one switch. They exist only under the legacy context manager.
type SessionSearchToolConfig struct {
	ToolConfig `       yaml:"-" envPrefix:"PICOCLAW_TOOLS_SESSION_SEARCH_"`
	Visibility string `                                                    json:"visibility,omitempty" env:"PICOCLAW_TOOLS_SESSION_SEARCH_VISIBILITY"`
}

const (
	// ReadFileModeAuto returns line-numbered output for text files and falls
	// back to raw byte output for binary files.
	ReadFileModeAuto  = "auto"
	ReadFileModeBytes = "bytes"
	ReadFileModeLines = "lines"
)

func (c ReadFileToolConfig) EffectiveMode() string {
	switch strings.ToLower(strings.TrimSpace(c.Mode)) {
	case ReadFileModeLines:
		return ReadFileModeLines
	case ReadFileModeBytes:
		return ReadFileModeBytes
	case "", ReadFileModeAuto:
		return ReadFileModeAuto
	default:
		return ReadFileModeAuto
	}
}

type ToolsConfig struct {
	AllowReadPaths  []string `json:"allow_read_paths"  yaml:"-" env:"PICOCLAW_TOOLS_ALLOW_READ_PATHS"`
	AllowWritePaths []string `json:"allow_write_paths" yaml:"-" env:"PICOCLAW_TOOLS_ALLOW_WRITE_PATHS"`
	// FilterSensitiveData controls whether to filter sensitive values (API keys,
	// tokens, secrets) from tool results before sending to the LLM.
	// Default: true (enabled)
	FilterSensitiveData bool `json:"filter_sensitive_data" yaml:"-" env:"PICOCLAW_TOOLS_FILTER_SENSITIVE_DATA"`
	// FilterMinLength is the minimum content length required for filtering.
	// Content shorter than this will be returned unchanged for performance.
	// Default: 8
	FilterMinLength int `json:"filter_min_length" yaml:"-" env:"PICOCLAW_TOOLS_FILTER_MIN_LENGTH"`
	// ArtifactMaxFiles caps how many files are kept in each artifact directory
	// (for example <workspace>/.artifacts/tool and .artifacts/mcp) after
	// age-based pruning. Default: 128. A non-positive value disables the count
	// bound.
	ArtifactMaxFiles int `json:"artifact_max_files" yaml:"-" env:"PICOCLAW_TOOLS_ARTIFACT_MAX_FILES"`
	// ArtifactMaxAgeHours caps how old an artifact file may be before it is
	// pruned. Default: 24. A non-positive value disables age-based pruning.
	ArtifactMaxAgeHours int                     `json:"artifact_max_age_hours" yaml:"-"                env:"PICOCLAW_TOOLS_ARTIFACT_MAX_AGE_HOURS"`
	PromptInjection     PromptInjectionConfig   `json:"prompt_injection"       yaml:"-"`
	Web                 WebToolsConfig          `json:"web"                    yaml:"web,omitempty"`
	Cron                CronToolsConfig         `json:"cron"                   yaml:"-"`
	Exec                ExecConfig              `json:"exec"                   yaml:"-"`
	Skills              SkillsToolsConfig       `json:"skills"                 yaml:"skills,omitempty"`
	MediaCleanup        MediaCleanupConfig      `json:"media_cleanup"          yaml:"-"`
	MCP                 MCPConfig               `json:"mcp"                    yaml:"-"`
	AppendFile          ToolConfig              `json:"append_file"            yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_APPEND_FILE_"`
	DeleteFile          ToolConfig              `json:"delete_file"            yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_DELETE_FILE_"`
	EditFile            ToolConfig              `json:"edit_file"              yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_EDIT_FILE_"`
	FindSkills          ToolConfig              `json:"find_skills"            yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_FIND_SKILLS_"`
	I2C                 ToolConfig              `json:"i2c"                    yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_I2C_"`
	ImageGenerate       ImageGenerateToolConfig `json:"image_generate"         yaml:"-"`
	InstallSkill        ToolConfig              `json:"install_skill"          yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_INSTALL_SKILL_"`
	ListDir             ToolConfig              `json:"list_dir"               yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_LIST_DIR_"`
	LoadImage           ToolConfig              `json:"load_image"             yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_LOAD_IMAGE_"`
	LoadVideo           LoadVideoToolConfig     `json:"load_video"             yaml:"-"`
	Message             MessageToolsConfig      `json:"message"                yaml:"-"`
	Reaction            ToolConfig              `json:"reaction"               yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_REACTION_"`
	ReadFile            ReadFileToolConfig      `json:"read_file"              yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_READ_FILE_"`
	SearchFiles         ToolConfig              `json:"search_files"           yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_SEARCH_FILES_"`
	Serial              ToolConfig              `json:"serial"                 yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_SERIAL_"`
	SendFile            ToolConfig              `json:"send_file"              yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_SEND_FILE_"`
	SendTTS             ToolConfig              `json:"send_tts"               yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_SEND_TTS_"`
	SessionSearch       SessionSearchToolConfig `json:"session_search"         yaml:"-"`
	Spawn               ToolConfig              `json:"spawn"                  yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_SPAWN_"`
	SpawnStatus         ToolConfig              `json:"spawn_status"           yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_SPAWN_STATUS_"`
	SPI                 ToolConfig              `json:"spi"                    yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_SPI_"`
	Subagent            ToolConfig              `json:"subagent"               yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_SUBAGENT_"`
	Todo                ToolConfig              `json:"todo"                   yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_TODO_"`
	WebFetch            ToolConfig              `json:"web_fetch"              yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_WEB_FETCH_"`
	WriteFile           ToolConfig              `json:"write_file"             yaml:"-"                                                            envPrefix:"PICOCLAW_TOOLS_WRITE_FILE_"`

	Self SelfToolConfig `json:"self" yaml:"-"`
}

type PromptInjectionConfig struct {
	Enabled         bool `json:"enabled"           env:"PICOCLAW_TOOLS_PROMPT_INJECTION_ENABLED"`
	MaxWrappedChars int  `json:"max_wrapped_chars" env:"PICOCLAW_TOOLS_PROMPT_INJECTION_MAX_WRAPPED_CHARS"`
}

// IsFilterSensitiveDataEnabled returns true if sensitive data filtering is enabled
func (c *ToolsConfig) IsFilterSensitiveDataEnabled() bool {
	return c.FilterSensitiveData
}

// GetFilterMinLength returns the minimum content length for filtering (default: 8)
func (c *ToolsConfig) GetFilterMinLength() int {
	if c.FilterMinLength <= 0 {
		return 8
	}
	return c.FilterMinLength
}

const (
	// DefaultArtifactMaxFiles is the default cap on files kept per artifact
	// directory after age-based pruning.
	DefaultArtifactMaxFiles = 128
	// DefaultArtifactMaxAgeHours is the default retention window for artifact
	// files, in hours.
	DefaultArtifactMaxAgeHours = 24
)

// GetArtifactMaxFiles returns the per-directory artifact file cap.
// A non-positive value disables the count bound.
func (c *ToolsConfig) GetArtifactMaxFiles() int {
	return c.ArtifactMaxFiles
}

// GetArtifactMaxAge returns the artifact retention window.
// A non-positive duration disables age-based pruning.
func (c *ToolsConfig) GetArtifactMaxAge() time.Duration {
	return time.Duration(c.ArtifactMaxAgeHours) * time.Hour
}

// SearchCacheConfig is retained solely for backward JSON config compatibility.
// The search cache has been removed; these fields are parsed but ignored.
type SearchCacheConfig struct {
	MaxSize    int `json:"max_size"    env:"PICOCLAW_SKILLS_SEARCH_CACHE_MAX_SIZE"`
	TTLSeconds int `json:"ttl_seconds" env:"PICOCLAW_SKILLS_SEARCH_CACHE_TTL_SECONDS"`
}

//nolint:recvcheck // Marshaling uses value receivers; unmarshaling mutates the configuration.
type SkillsRegistriesConfig []*SkillRegistryConfig

func (c *SkillsRegistriesConfig) Get(name string) (SkillRegistryConfig, bool) {
	if c == nil {
		return SkillRegistryConfig{}, false
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return SkillRegistryConfig{}, false
	}
	for _, registry := range *c {
		if registry == nil || registry.Name != name {
			continue
		}
		return *registry, true
	}
	return SkillRegistryConfig{}, false
}

func (c *SkillsRegistriesConfig) Set(name string, cfg SkillRegistryConfig) {
	if c == nil {
		return
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	cfg.Name = name
	for i, registry := range *c {
		if registry == nil || registry.Name != name {
			continue
		}
		(*c)[i] = &cfg
		return
	}
	*c = append(*c, &cfg)
}

type SkillsGithubConfig struct {
	BaseURL string       `json:"base_url,omitempty" yaml:"-"               env:"PICOCLAW_TOOLS_SKILLS_GITHUB_BASE_URL"`
	Token   SecureString `json:"token,omitzero"     yaml:"token,omitempty" env:"PICOCLAW_TOOLS_SKILLS_GITHUB_TOKEN"`
	Proxy   string       `json:"proxy,omitempty"    yaml:"-"               env:"PICOCLAW_TOOLS_SKILLS_GITHUB_PROXY"`
}

//nolint:recvcheck // Marshaling uses value receivers; unmarshaling mutates the configuration.
type SkillRegistryConfig struct {
	Name      string         `json:"name,omitempty"      yaml:"-"                    env:"-"`
	Enabled   bool           `json:"enabled"             yaml:"-"                    env:"-"`
	BaseURL   string         `json:"base_url"            yaml:"-"                    env:"-"`
	AuthToken SecureString   `json:"auth_token,omitzero" yaml:"auth_token,omitempty" env:"-"`
	Param     map[string]any `json:"-"                   yaml:"-"                    env:"-"`
}

const (
	envSkillsClawHubEnabled         = "PICOCLAW_SKILLS_REGISTRIES_CLAWHUB_ENABLED"
	envSkillsClawHubBaseURL         = "PICOCLAW_SKILLS_REGISTRIES_CLAWHUB_BASE_URL"
	envSkillsClawHubAuthToken       = "PICOCLAW_SKILLS_REGISTRIES_CLAWHUB_AUTH_TOKEN"
	envSkillsClawHubSearchPath      = "PICOCLAW_SKILLS_REGISTRIES_CLAWHUB_SEARCH_PATH"
	envSkillsClawHubSkillsPath      = "PICOCLAW_SKILLS_REGISTRIES_CLAWHUB_SKILLS_PATH"
	envSkillsClawHubDownloadPath    = "PICOCLAW_SKILLS_REGISTRIES_CLAWHUB_DOWNLOAD_PATH"
	envSkillsClawHubTimeout         = "PICOCLAW_SKILLS_REGISTRIES_CLAWHUB_TIMEOUT"
	envSkillsClawHubMaxZipSize      = "PICOCLAW_SKILLS_REGISTRIES_CLAWHUB_MAX_ZIP_SIZE"
	envSkillsClawHubMaxResponseSize = "PICOCLAW_SKILLS_REGISTRIES_CLAWHUB_MAX_RESPONSE_SIZE"
	envSkillsGitHubEnabled          = "PICOCLAW_SKILLS_REGISTRIES_GITHUB_ENABLED"
	envSkillsGitHubBaseURL          = "PICOCLAW_SKILLS_REGISTRIES_GITHUB_BASE_URL"
	envSkillsGitHubAuthToken        = "PICOCLAW_SKILLS_REGISTRIES_GITHUB_AUTH_TOKEN"
	envSkillsGitHubProxy            = "PICOCLAW_SKILLS_REGISTRIES_GITHUB_PROXY"
)

func (c *SkillRegistryConfig) DecodeParam(target any) error {
	if c == nil {
		return nil
	}
	if len(c.Param) == 0 {
		return nil
	}
	data, err := json.Marshal(c.Param)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}

// MCPOAuthConfig enables browser-based OAuth for a remote MCP server.
// Empty client_id uses dynamic client registration.
type MCPOAuthConfig struct {
	ClientID     string   `json:"client_id,omitempty"`
	Issuer       string   `json:"issuer,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	CallbackPort int      `json:"callback_port,omitempty"`
}

// MCPServerConfig defines configuration for a single MCP server
type MCPServerConfig struct {
	// Enabled indicates whether this MCP server is active
	Enabled bool `json:"enabled"`
	// Deferred controls whether this server's tools are registered as hidden (deferred/discovery mode).
	// When nil, the global Discovery.Enabled setting applies.
	// When explicitly set to true or false, it overrides the global setting for this server only.
	Deferred *bool `json:"deferred,omitempty"`
	// Command is the executable to run (e.g., "npx", "python", "/path/to/server")
	Command string `json:"command"`
	// Args are the arguments to pass to the command
	Args []string `json:"args,omitempty"`
	// IsolationImage overrides the Docker isolation image for this stdio
	// server. Empty uses isolation.docker.mcp_image, then isolation.docker.image.
	IsolationImage string `json:"isolation_image,omitempty"`
	// Env are environment variables to set for the server process (stdio only)
	Env map[string]string `json:"env,omitempty"`
	// EnvFile is the path to a file containing environment variables (stdio only)
	EnvFile string `json:"env_file,omitempty"`
	// InheritEnv passes the full parent environment to the stdio process when explicitly enabled.
	// By default, only basic process variables and explicitly configured variables are passed.
	InheritEnv bool `json:"inherit_env,omitempty"`
	// Lazy defers spawning a stdio server until its first tool call. Tool
	// schemas come from an on-disk cache so the model still sees the tools.
	// Ignored for sse/http (no process to save).
	Lazy bool `json:"lazy,omitempty"`
	// IdleTimeoutSeconds stops a lazy stdio server after this many seconds
	// without a tool call; the next call starts it again. <= 0 never stops it.
	// Server state held in the process is lost when it stops.
	IdleTimeoutSeconds int `json:"idle_timeout_seconds,omitempty"`
	// Type is "stdio", "sse", "http", or "streamable-http".
	// "http" and "streamable-http" both select streamable HTTP request-response
	// mode, while "sse" keeps the standalone SSE listener enabled for
	// server-initiated notifications. Defaults: stdio if command is set, sse if
	// url is set.
	Type string `json:"type,omitempty"`
	// URL is used for SSE/HTTP transport
	URL string `json:"url,omitempty"`
	// Headers are HTTP headers to send with requests (sse/http only)
	Headers map[string]string `json:"headers,omitempty"`
	// OAuth opts into browser login and persisted credentials.
	OAuth *MCPOAuthConfig `json:"oauth,omitempty"`
	// SupportsParallelToolCalls lets calls to this server's tools run
	// concurrently when the model emits several in one response. Off by default:
	// the server must tolerate overlapping requests.
	SupportsParallelToolCalls bool `json:"supports_parallel_tool_calls,omitempty"`
	// AllowTools, when non-empty, restricts this server's registered tools to
	// the listed raw MCP tool names (case-insensitive). Every other tool the
	// server exposes is ignored. An empty list means "allow all".
	AllowTools []string `json:"allow_tools,omitempty"`
	// ExcludeTools removes the listed raw MCP tool names (case-insensitive)
	// from registration. Applied after AllowTools, so an exclude always wins
	// over an allow on the same name.
	ExcludeTools []string `json:"exclude_tools,omitempty"`
}

// FilteredToolNameSet normalizes a list of tool names into a lower-cased set
// for case-insensitive matching against raw MCP tool names.
func FilteredToolNameSet(names []string) map[string]struct{} {
	if len(names) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(names))
	for _, name := range names {
		trimmed := strings.ToLower(strings.TrimSpace(name))
		if trimmed == "" {
			continue
		}
		set[trimmed] = struct{}{}
	}
	return set
}

// MCPConfig defines configuration for all MCP servers
type MCPConfig struct {
	ToolConfig `                    envPrefix:"PICOCLAW_TOOLS_MCP_"`
	Discovery  ToolDiscoveryConfig `                                json:"discovery"`
	// MaxInlineTextChars controls how much MCP text stays inline before it is saved as an artifact.
	MaxInlineTextChars int `json:"max_inline_text_chars,omitempty" env:"PICOCLAW_TOOLS_MCP_MAX_INLINE_TEXT_CHARS"`
	// Servers is a map of server name to server configuration
	Servers map[string]MCPServerConfig `json:"servers,omitempty"`
}

const DefaultMCPMaxInlineTextChars = 16 * 1024

func (c *MCPConfig) GetMaxInlineTextChars() int {
	if c.MaxInlineTextChars > 0 {
		return c.MaxInlineTextChars
	}
	return DefaultMCPMaxInlineTextChars
}

func LoadConfig(path string) (*Config, error) {
	updateResolver(filepath.Dir(path))

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			logger.WarnF(
				"config file not found, using default config",
				map[string]any{"path": path},
			)
			return DefaultConfig(), nil
		}
		return nil, err
	}

	// First, try to detect config version by reading the version field
	var versionInfo struct {
		Version int `json:"version"`
	}
	if e := json.Unmarshal(data, &versionInfo); e != nil {
		e = wrapJSONError(data, e, "config.json")
		logger.ErrorCF(
			"config",
			"Malformed config file: "+e.Error(),
			map[string]any{"path": path},
		)
		return nil, e
	}
	if len(data) <= 10 {
		logger.Warn(fmt.Sprintf("content is [%s]", string(data)))
		return DefaultConfig(), nil
	}

	// Load config based on detected version
	var cfg *Config
	switch versionInfo.Version {
	case 2:
		// V2→V3 migration: rename channels→channel_list, convert flat→nested
		logger.InfoF(
			"config migrate start",
			map[string]any{"from": versionInfo.Version, "to": CurrentVersion},
		)
		if err = validateLegacyConfigDiagnostics(data); err != nil {
			logger.ErrorCF(
				"config",
				"Failed to load config: "+err.Error(),
				map[string]any{"path": path},
			)
			return nil, err
		}
		var m map[string]any
		m, err = loadConfigMap(path)
		if err != nil {
			logger.ErrorCF(
				"config",
				"Failed to load config: "+err.Error(),
				map[string]any{"path": path},
			)
			return nil, err
		}
		migrateErr := migrateV2ToV3(m)
		if migrateErr != nil {
			return nil, fmt.Errorf("V2→V3 migration failed: %w", migrateErr)
		}

		var migrated []byte
		migrated, err = json.Marshal(m)
		if err != nil {
			return nil, err
		}

		cfg, err = loadConfig(migrated)
		if err != nil {
			return nil, err
		}

		err = MakeBackup(path)
		if err != nil {
			return nil, err
		}

		defer func(cfg *Config) {
			_ = SaveConfig(path, cfg)
		}(cfg)
		logger.InfoF(
			"config migrate success",
			map[string]any{"from": versionInfo.Version, "to": CurrentVersion},
		)
	case CurrentVersion:
		// Current version
		cfg, err = loadConfig(data)
		if err != nil {
			logger.ErrorCF(
				"config",
				"Failed to load config: "+err.Error(),
				map[string]any{"path": path},
			)
			return nil, err
		}
		// Load security configuration
		secPath := securityPath(path)
		err = loadSecurityConfig(cfg, secPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("failed to load security config: %w", err)
		}

	default:
		return nil, fmt.Errorf("unsupported config version: %d", versionInfo.Version)
	}

	applyLegacyBindingsMigration(data, cfg)

	gatewayHostBeforeEnv := cfg.Gateway.Host

	if err = env.Parse(cfg); err != nil {
		return nil, err
	}
	if err = applyContextManagerConfigEnv(cfg); err != nil {
		return nil, err
	}
	applySkillsRegistryEnvCompat(cfg)

	if err = InitChannelList(cfg.Channels); err != nil {
		return nil, err
	}
	if err = cfg.ValidateTurnProfile(); err != nil {
		return nil, err
	}
	if err = cfg.ValidateBudgetWarningRatio(); err != nil {
		return nil, err
	}
	if err = cfg.ValidateTokenBudgets(); err != nil {
		return nil, err
	}
	if err = cfg.ValidateVoiceMode(); err != nil {
		return nil, err
	}
	if err = cfg.ValidateMessageTargets(); err != nil {
		return nil, err
	}
	cfg.Gateway.Host, err = resolveGatewayHostFromEnv(gatewayHostBeforeEnv)
	if err != nil {
		return nil, fmt.Errorf("invalid gateway host: %w", err)
	}

	// Reject null entries before expansion: expandMultiKeyModels dereferences
	// every entry, and a hand-edited or generated config can contain null.
	for i, model := range cfg.ModelList {
		if model == nil {
			return nil, fmt.Errorf("model_list[%d]: model entry is null", i)
		}
	}

	// Expand multi-key configs into separate entries for key-level failover
	cfg.ModelList = expandMultiKeyModels(cfg.ModelList)

	// Validate model_list for uniqueness and required fields
	if err = cfg.ValidateModelList(); err != nil {
		return nil, err
	}

	// Ensure Workspace has a default if not set
	if cfg.Agents.Defaults.Workspace == "" {
		homePath := GetHome()
		cfg.Agents.Defaults.Workspace = filepath.Join(homePath, pkg.WorkspaceName)
	}

	cfg.Session.ApplyDmScope()
	cfg.Session.DeriveDmScope()
	// Build metadata belongs to the running binary, not to the config file.
	// Always refresh it in memory so stale or empty values saved by older
	// builds or partial config writers do not survive a load.
	cfg.BuildInfo = CurrentBuildInfo()

	return cfg, nil
}

func applySkillsRegistryEnvCompat(cfg *Config) {
	if cfg == nil {
		return
	}

	registryCfg, foundClawHub := cfg.Tools.Skills.Registries.Get("clawhub")
	if !foundClawHub {
		registryCfg = SkillRegistryConfig{
			Name:  "clawhub",
			Param: map[string]any{},
		}
	}
	if registryCfg.Param == nil {
		registryCfg.Param = map[string]any{}
	}

	if raw, envSet := os.LookupEnv(envSkillsClawHubEnabled); envSet {
		if value, err := strconv.ParseBool(strings.TrimSpace(raw)); err == nil {
			registryCfg.Enabled = value
		}
	}
	if value, envSet := os.LookupEnv(envSkillsClawHubBaseURL); envSet {
		registryCfg.BaseURL = value
	}
	if value, envSet := os.LookupEnv(envSkillsClawHubAuthToken); envSet {
		registryCfg.AuthToken = *NewSecureString(value)
	}
	if value, envSet := os.LookupEnv(envSkillsClawHubSearchPath); envSet {
		registryCfg.Param["search_path"] = value
	}
	if value, envSet := os.LookupEnv(envSkillsClawHubSkillsPath); envSet {
		registryCfg.Param["skills_path"] = value
	}
	if value, envSet := os.LookupEnv(envSkillsClawHubDownloadPath); envSet {
		registryCfg.Param["download_path"] = value
	}
	if raw, envSet := os.LookupEnv(envSkillsClawHubTimeout); envSet {
		if value, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil {
			registryCfg.Param["timeout"] = value
		}
	}
	if raw, envSet := os.LookupEnv(envSkillsClawHubMaxZipSize); envSet {
		if value, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil {
			registryCfg.Param["max_zip_size"] = value
		}
	}
	if raw, envSet := os.LookupEnv(envSkillsClawHubMaxResponseSize); envSet {
		if value, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil {
			registryCfg.Param["max_response_size"] = value
		}
	}

	cfg.Tools.Skills.Registries.Set("clawhub", registryCfg)

	githubCfg, foundGitHub := cfg.Tools.Skills.Registries.Get("github")
	if !foundGitHub {
		githubCfg = SkillRegistryConfig{
			Name:  "github",
			Param: map[string]any{},
		}
	}
	if githubCfg.Param == nil {
		githubCfg.Param = map[string]any{}
	}

	if raw, envSet := os.LookupEnv(envSkillsGitHubEnabled); envSet {
		if value, err := strconv.ParseBool(strings.TrimSpace(raw)); err == nil {
			githubCfg.Enabled = value
		}
	}
	if value, envSet := os.LookupEnv(envSkillsGitHubBaseURL); envSet {
		githubCfg.BaseURL = value
	}
	if value, envSet := os.LookupEnv(envSkillsGitHubAuthToken); envSet {
		githubCfg.AuthToken = *NewSecureString(value)
	}
	if value, envSet := os.LookupEnv(envSkillsGitHubProxy); envSet {
		githubCfg.Param["proxy"] = value
	}

	cfg.Tools.Skills.Registries.Set("github", githubCfg)
}

func MakeBackup(path string) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	}
	dateSuffix := time.Now().Format(".20060102.bak")
	// Backup config file
	bakPath := path + dateSuffix
	if err := fileutil.CopyFile(path, bakPath, 0o600); err != nil {
		logger.ErrorF("failed to create config backup", map[string]any{"error": err})
		return fmt.Errorf("failed to create config backup: %w", err)
	}
	// Backup security config file
	secPath := securityPath(path)
	if _, err := os.Stat(secPath); err == nil {
		secBakPath := secPath + dateSuffix
		if secErr := fileutil.CopyFile(secPath, secBakPath, 0o600); secErr != nil {
			logger.ErrorF("failed to create security backup", map[string]any{"error": secErr})
			return fmt.Errorf("failed to create security backup: %w", secErr)
		}
	}
	return nil
}

func toNameIndex(list []*ModelConfig) []string {
	nameList := make([]string, 0, len(list))
	countMap := make(map[string]int)
	for _, model := range list {
		name := model.ModelName
		index := countMap[name]
		nameList = append(nameList, fmt.Sprintf("%s:%d", name, index))
		countMap[name]++
	}
	return nameList
}

func SaveConfig(path string, cfg *Config) error {
	if cfg.Version < CurrentVersion {
		cfg.Version = CurrentVersion
	}
	cfg.BuildInfo = CurrentBuildInfo()
	// Filter out virtual models and the fallbacks generated for them before
	// serializing to config file
	nonVirtualModels := make([]*ModelConfig, 0, len(cfg.ModelList))
	for _, m := range cfg.ModelList {
		if !m.isVirtual {
			nonVirtualModels = append(nonVirtualModels, m.forPersistence())
		}
	}
	// Temporarily replace ModelList with filtered version for serialization
	originalModelList := cfg.ModelList
	defer func() {
		// Restore original ModelList after serialization
		cfg.ModelList = originalModelList
	}()
	cfg.ModelList = nonVirtualModels

	if err := saveSecurityConfig(securityPath(path), cfg); err != nil {
		logger.ErrorCF("config", "cannot save .security.yml", map[string]any{"error": err})
		return err
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return fileutil.WriteFileAtomic(path, data, 0o600)
}

func (c *Config) WorkspacePath() string {
	return fileutil.ExpandHome(c.Agents.Defaults.Workspace)
}

// GetModelConfig returns the ModelConfig for the given model name.
// If multiple configs exist with the same model_name, it uses round-robin
// selection for load balancing. Returns an error if the model is not found.
func (c *Config) GetModelConfig(modelName string) (*ModelConfig, error) {
	matches := c.findMatches(modelName)
	if len(matches) == 0 {
		return nil, fmt.Errorf("model %q not found in model_list or providers", modelName)
	}
	if len(matches) == 1 {
		return matches[0], nil
	}

	// Multiple configs - use round-robin for load balancing
	idx := (rrCounter.Add(1) - 1) % uint64(len(matches))
	return matches[idx], nil
}

// findMatches finds all ModelConfig entries with the given model_name.
func (c *Config) findMatches(modelName string) []*ModelConfig {
	var matches []*ModelConfig
	for i := range c.ModelList {
		if c.ModelList[i].ModelName == modelName {
			matches = append(matches, c.ModelList[i])
		}
	}
	return matches
}

// ValidateModelList validates all ModelConfig entries in the model_list.
// It checks that each model config is valid.
// Note: Multiple entries with the same model_name are allowed for load balancing.
func (c *Config) ValidateModelList() error {
	for i := range c.ModelList {
		if c.ModelList[i] == nil {
			return fmt.Errorf("model_list[%d]: model entry is null", i)
		}
		if err := c.ModelList[i].Validate(); err != nil {
			return fmt.Errorf("model_list[%d]: %w", i, err)
		}
	}
	return nil
}

func (c *Config) SecurityCopyFrom(path string) error {
	return loadSecurityConfig(c, securityPath(path))
}

// ResetToDefaults backs up the current config, creates a default config,
// preserves security credentials from the existing config, and saves it.
func ResetToDefaults(configPath string) error {
	if err := MakeBackup(configPath); err != nil {
		return fmt.Errorf("backup before reset: %w", err)
	}
	cfg := DefaultConfig()
	cfg.Session.ApplyDmScope()
	cfg.Session.DeriveDmScope()
	if err := cfg.SecurityCopyFrom(configPath); err != nil {
		logger.WarnF("could not preserve security config", map[string]any{"error": err})
	}
	return SaveConfig(configPath, cfg)
}

func expandMultiKeyModels(models []*ModelConfig) []*ModelConfig {
	var expanded []*ModelConfig

	for _, m := range models {
		keys := m.APIKeys.Values()

		// Single key or no keys: keep as-is
		if len(keys) <= 1 {
			expanded = append(expanded, m)
			continue
		}

		// Multiple keys: expand
		originalName := m.ModelName

		// Create entries for additional keys (key_1, key_2, ...)
		var fallbackNames []string
		for i := 1; i < len(keys); i++ {
			suffix := fmt.Sprintf("__key_%d", i)
			expandedName := originalName + suffix

			// Clone all shared fields; then apply per-key overrides.
			// Fields deliberately absent from the original literal are reset:
			// virtual copies are never directly enabled and have no fallbacks.
			additionalEntry := *m
			additionalEntry.ModelName = expandedName
			additionalEntry.APIKeys = SimpleSecureStrings(keys[i])
			additionalEntry.isVirtual = true
			additionalEntry.Enabled = false
			additionalEntry.Fallbacks = nil
			additionalEntry.generatedFallbacks = nil
			expanded = append(expanded, &additionalEntry)
			fallbackNames = append(fallbackNames, expandedName)
		}

		// Create the primary entry with fallbacks. It keeps the original
		// APIKeys (APIKey() still returns the first one) so that SaveConfig
		// persists every key, including enc:// and file:// references.
		primaryEntry := *m
		primaryEntry.isVirtual = false
		primaryEntry.generatedFallbacks = nil
		primaryEntry.Fallbacks = nil

		// Prepend new fallbacks to existing ones
		if len(fallbackNames) > 0 {
			primaryEntry.Fallbacks = append(slices.Clone(fallbackNames), m.Fallbacks...)
			primaryEntry.generatedFallbacks = fallbackNames
		} else if len(m.Fallbacks) > 0 {
			primaryEntry.Fallbacks = m.Fallbacks
		}

		expanded = append(expanded, &primaryEntry)
	}

	return expanded
}
