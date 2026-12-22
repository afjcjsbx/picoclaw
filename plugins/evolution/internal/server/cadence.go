package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/fileutil"
	"github.com/afjcjsbx/picoclaw/plugins/evolution/internal/evolution"
	logger "github.com/afjcjsbx/picoclaw/plugins/evolution/internal/plog"
)

const evolutionCadenceFileName = "cadence.json"

// evolutionCadenceState is the persisted after-turn cadence for one workspace.
// Persisting it means a plugin restart does not turn the first turn into a
// review and IntervalHours still holds across processes.
type evolutionCadenceState struct {
	TurnsSinceReview     int       `json:"turns_since_review"`
	ToolCallsSinceReview int       `json:"tool_calls_since_review"`
	LastTurnAt           time.Time `json:"last_turn_at,omitempty"`
	LastColdPathAt       time.Time `json:"last_cold_path_at,omitempty"`
}

// evolutionCadence gates the after-turn cold path. It only decides when a run
// is due; the cold path itself still runs asynchronously through the existing
// ColdPathRunner.
type evolutionCadence struct {
	cfg                  evolution.Config
	stateDirForWorkspace func(workspace string) string
	trigger              func(workspace string)
	now                  func() time.Time

	opMu   sync.Mutex
	mu     sync.Mutex
	states map[string]*evolutionCadenceState
	timers map[string]*time.Timer
	closed bool
}

func newEvolutionCadence(
	cfg evolution.Config,
	stateDirForWorkspace func(workspace string) string,
	trigger func(workspace string),
	now func() time.Time,
) *evolutionCadence {
	if now == nil {
		now = time.Now
	}
	return &evolutionCadence{
		cfg:                  cfg,
		stateDirForWorkspace: stateDirForWorkspace,
		trigger:              trigger,
		now:                  now,
		states:               make(map[string]*evolutionCadenceState),
		timers:               make(map[string]*time.Timer),
	}
}

func (c *evolutionCadence) RecordTurn(workspace string, toolCalls int) {
	if c == nil {
		return
	}
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return
	}
	if toolCalls < 0 {
		toolCalls = 0
	}

	c.opMu.Lock()
	defer c.opMu.Unlock()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	now := c.now()
	state := c.loadState(workspace)
	state.TurnsSinceReview++
	state.ToolCallsSinceReview += toolCalls
	state.LastTurnAt = now
	c.saveState(workspace, state)
	if !evolutionCadenceDue(c.cfg, state, now) {
		return
	}
	c.schedule(workspace, state, now)
}

func evolutionCadenceDue(
	cfg evolution.Config,
	state *evolutionCadenceState,
	now time.Time,
) bool {
	if state == nil {
		return false
	}
	if interval := cfg.EffectiveIntervalHours(); interval > 0 && !state.LastColdPathAt.IsZero() {
		if now.Sub(state.LastColdPathAt) < time.Duration(interval)*time.Hour {
			return false
		}
	}
	turns := cfg.EffectiveReviewEveryTurns()
	tools := cfg.EffectiveReviewEveryToolCalls()
	if turns <= 0 && tools <= 0 {
		return true
	}
	return (turns > 0 && state.TurnsSinceReview >= turns) ||
		(tools > 0 && state.ToolCallsSinceReview >= tools)
}

func (c *evolutionCadence) schedule(workspace string, state *evolutionCadenceState, now time.Time) {
	idle := time.Duration(c.cfg.EffectiveMinIdleMinutes()) * time.Minute
	wait := idle - now.Sub(state.LastTurnAt)
	if wait < 0 {
		wait = 0
	}

	c.mu.Lock()
	if timer := c.timers[workspace]; timer != nil {
		timer.Stop()
	}
	// Always use a timer, even for wait == 0, so the caller never re-enters
	// fire() while it holds opMu.
	c.timers[workspace] = time.AfterFunc(wait, func() {
		c.fire(workspace)
	})
	c.mu.Unlock()
}

func (c *evolutionCadence) fire(workspace string) {
	c.opMu.Lock()
	defer c.opMu.Unlock()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	now := c.now()
	state := c.loadState(workspace)
	idle := time.Duration(c.cfg.EffectiveMinIdleMinutes()) * time.Minute
	if wait := idle - now.Sub(state.LastTurnAt); wait > 0 {
		c.schedule(workspace, state, now)
		return
	}
	if !evolutionCadenceDue(c.cfg, state, now) {
		return
	}

	c.mu.Lock()
	delete(c.timers, workspace)
	c.mu.Unlock()

	if c.trigger != nil {
		c.trigger(workspace)
	}
	state.TurnsSinceReview = 0
	state.ToolCallsSinceReview = 0
	state.LastColdPathAt = now
	c.saveState(workspace, state)
}

func (c *evolutionCadence) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.closed = true
	for workspace, timer := range c.timers {
		timer.Stop()
		delete(c.timers, workspace)
	}
	c.mu.Unlock()

	// Wait for a timer callback that already passed the closed check. A
	// callback that starts after this point sees closed and returns before
	// touching the state files.
	c.opMu.Lock()
	c.opMu.Unlock()
}

func (c *evolutionCadence) statePath(workspace string) string {
	stateDir := ""
	if c.stateDirForWorkspace != nil {
		stateDir = c.stateDirForWorkspace(workspace)
	}
	return filepath.Join(evolution.NewPaths(workspace, stateDir).RootDir, evolutionCadenceFileName)
}

func (c *evolutionCadence) loadState(workspace string) *evolutionCadenceState {
	c.mu.Lock()
	if cached, ok := c.states[workspace]; ok {
		snapshot := *cached
		c.mu.Unlock()
		return &snapshot
	}
	c.mu.Unlock()

	state := &evolutionCadenceState{}
	if data, err := os.ReadFile(c.statePath(workspace)); err == nil {
		if err := json.Unmarshal(data, state); err != nil {
			logger.WarnCF("evolution", "Invalid evolution cadence state", map[string]any{
				"workspace": workspace,
				"error":     err.Error(),
			})
			state = &evolutionCadenceState{}
		}
	}

	c.mu.Lock()
	c.states[workspace] = state
	snapshot := *state
	c.mu.Unlock()
	return &snapshot
}

func (c *evolutionCadence) saveState(workspace string, state *evolutionCadenceState) {
	if state == nil {
		return
	}
	c.mu.Lock()
	snapshot := *state
	c.states[workspace] = &snapshot
	c.mu.Unlock()

	data, err := json.Marshal(state)
	if err != nil {
		return
	}
	path := c.statePath(workspace)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		logger.WarnCF("evolution", "Failed to create evolution cadence directory", map[string]any{
			"workspace": workspace,
			"error":     err.Error(),
		})
		return
	}
	if err := fileutil.WriteFileAtomic(path, data, 0o600); err != nil {
		logger.WarnCF("evolution", "Failed to save evolution cadence state", map[string]any{
			"workspace": workspace,
			"error":     err.Error(),
		})
	}
}
