package agent

import (
	"fmt"
	"strings"
	"sync"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// sessionModelKey identifies the session that owns a runtime model override.
// The agent ID is part of the key because the same session key can route to
// different agents.
type sessionModelKey struct {
	agentID    string
	sessionKey string
}

// sessionModelOverride owns the provider instances created for one session.
// Providers are reference-counted: a turn keeps the override alive until it
// finishes, so replacing or clearing it never closes a provider mid-request.
type sessionModelOverride struct {
	modelRuntime

	refs    int
	retired bool
}

// newSessionModelOverride resolves a configured model alias and creates the
// provider instances needed to serve it. The caller owns the result until it
// stores it in the AgentLoop session map.
func (al *AgentLoop) newSessionModelOverride(
	cfg *config.Config,
	agent *AgentInstance,
	value string,
) (*sessionModelOverride, error) {
	value = strings.TrimSpace(value)
	if cfg == nil || agent == nil {
		return nil, fmt.Errorf("runtime control is unavailable")
	}
	if value == "" {
		return nil, fmt.Errorf("model name is required")
	}
	if !modelListContains(cfg, value) {
		return nil, fmt.Errorf("model %q is not in model_list", value)
	}

	runtime, err := newModelRuntimeBuilder(
		cfg,
		&cfg.Agents.Defaults,
		agent.Workspace,
		al.providerFactory,
	).build(
		value,
		agent.Fallbacks,
		agent.ImageCandidates,
		agent.LightCandidates,
		agent.CompactionCandidates,
		agent.SummarizerCandidates,
		agent.SubagentCandidates,
	)
	if err != nil {
		return nil, err
	}
	return &sessionModelOverride{modelRuntime: *runtime}, nil
}

// apply returns a shallow copy of agent with the session model and its
// provider set. The copy shares tools, sessions and the context builder with
// the configured agent; only model-owned state changes.
func (o *sessionModelOverride) apply(agent *AgentInstance) *AgentInstance {
	if o == nil || agent == nil {
		return agent
	}
	modelMu := agent.modelStateMutex()
	modelMu.RLock()
	clone := *agent
	modelMu.RUnlock()

	clone.modelMu = &sync.RWMutex{}
	o.modelRuntime.setOn(&clone)
	// An explicit session model must not be replaced by light-model routing.
	clone.Router = nil
	return &clone
}

func (o *sessionModelOverride) close() {
	if o == nil {
		return
	}
	o.modelRuntime.closeProviders()
}

func (al *AgentLoop) setSessionModel(agentID, sessionKey, model string, agent *AgentInstance) error {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return fmt.Errorf("model changes require an active session")
	}
	if agent == nil {
		return fmt.Errorf("runtime control is unavailable")
	}
	if agentID == "" {
		agentID = agent.ID
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return fmt.Errorf("model name is required")
	}

	key := sessionModelKey{agentID: agentID, sessionKey: sessionKey}
	if model == strings.TrimSpace(agentModelName(agent)) {
		al.clearSessionModelOverride(key)
		return nil
	}

	override, err := al.newSessionModelOverride(al.GetConfig(), agent, model)
	if err != nil {
		return err
	}

	al.sessionModelsMu.Lock()
	if al.sessionModels == nil {
		al.sessionModels = make(map[sessionModelKey]*sessionModelOverride)
	}
	previous := al.sessionModels[key]
	al.sessionModels[key] = override
	closePrevious := retireSessionModelOverride(previous)
	al.sessionModelsMu.Unlock()

	if closePrevious {
		previous.close()
	}
	return nil
}

func agentModelName(agent *AgentInstance) string {
	if agent == nil {
		return ""
	}
	modelMu := agent.modelStateMutex()
	modelMu.RLock()
	defer modelMu.RUnlock()
	return agent.Model
}

func (al *AgentLoop) acquireSessionModelOverride(key sessionModelKey) *sessionModelOverride {
	al.sessionModelsMu.Lock()
	defer al.sessionModelsMu.Unlock()
	override := al.sessionModels[key]
	if override != nil {
		override.refs++
	}
	return override
}

func (al *AgentLoop) releaseSessionModelOverride(override *sessionModelOverride) {
	if override == nil {
		return
	}
	al.sessionModelsMu.Lock()
	if override.refs > 0 {
		override.refs--
	}
	closeOverride := override.retired && override.refs == 0
	al.sessionModelsMu.Unlock()
	if closeOverride {
		override.close()
	}
}

// sessionModel returns the model override for a session, or nil when the
// session follows the agent's configured model.
func (al *AgentLoop) sessionModel(key sessionModelKey) *sessionModelOverride {
	al.sessionModelsMu.Lock()
	defer al.sessionModelsMu.Unlock()
	return al.sessionModels[key]
}

// clearSessionModelOverride drops one session's runtime model so the
// configured agent model applies again. In-flight turns keep it alive until
// they release their reference.
func (al *AgentLoop) clearSessionModelOverride(key sessionModelKey) {
	al.sessionModelsMu.Lock()
	override := al.sessionModels[key]
	delete(al.sessionModels, key)
	closeOverride := retireSessionModelOverride(override)
	al.sessionModelsMu.Unlock()
	if closeOverride {
		override.close()
	}
}

// clearSessionModelOverrides drops every runtime model and returns how many
// sessions had one.
func (al *AgentLoop) clearSessionModelOverrides() int {
	al.sessionModelsMu.Lock()
	dropped := len(al.sessionModels)
	closeOverrides := make([]*sessionModelOverride, 0, dropped)
	for key, override := range al.sessionModels {
		delete(al.sessionModels, key)
		if retireSessionModelOverride(override) {
			closeOverrides = append(closeOverrides, override)
		}
	}
	al.sessionModelsMu.Unlock()
	for _, override := range closeOverrides {
		override.close()
	}
	return dropped
}

func retireSessionModelOverride(override *sessionModelOverride) bool {
	if override == nil {
		return false
	}
	override.retired = true
	return override.refs == 0
}
