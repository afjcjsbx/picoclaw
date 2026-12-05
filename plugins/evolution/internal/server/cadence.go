package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sipeed/picoclaw/pkg/fileutil"
	"github.com/sipeed/picoclaw/plugins/evolution/internal/evolution"
	logger "github.com/sipeed/picoclaw/plugins/evolution/internal/plog"
)

const cadenceStateFileName = "cadence.json"

// cadenceState is the persisted after_turn cadence for one workspace. Keeping
// it on disk means a gateway restart does not turn every first turn into a
// review, and IntervalHours still holds across processes.
type cadenceState struct {
	TurnsSinceReview     int       `json:"turns_since_review"`
	ToolCallsSinceReview int       `json:"tool_calls_since_review"`
	LastTurnAt           time.Time `json:"last_turn_at,omitempty"`
	LastColdPathAt       time.Time `json:"last_cold_path_at,omitempty"`
}

// recordCadenceTurn advances the per-workspace cadence and schedules the cold
// path once the review thresholds, the interval, and the idle window are all
// satisfied. The hot path only writes the small cadence file; cold-path work
// stays asynchronous.
func (s *Server) recordCadenceTurn(workspace string, toolCalls int) {
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return
	}

	s.mu.Lock()
	cfg := s.cfg
	runner := s.runner
	s.mu.Unlock()
	if runner == nil || !cfg.RunsColdPathAfterTurn() {
		return
	}
	if mode := cfg.EffectiveMode(); mode != "draft" && mode != "apply" {
		return
	}
	if toolCalls < 0 {
		toolCalls = 0
	}

	s.cadenceOpMu.Lock()
	defer s.cadenceOpMu.Unlock()

	now := s.cadenceNow()
	state := s.loadCadenceState(workspace)
	state.TurnsSinceReview++
	state.ToolCallsSinceReview += toolCalls
	state.LastTurnAt = now
	s.saveCadenceState(workspace, state)
	if !cadenceDue(cfg, state, now) {
		return
	}
	s.scheduleCadenceRun(workspace, cfg, now)
}

// cadenceDue answers whether the counters and the minimum interval allow a
// run. The idle window is checked separately because it can only be evaluated
// when the timer fires.
func cadenceDue(cfg evolution.Config, state *cadenceState, now time.Time) bool {
	if state == nil {
		return false
	}
	if cfg.IntervalHours > 0 && !state.LastColdPathAt.IsZero() {
		if now.Sub(state.LastColdPathAt) < time.Duration(cfg.IntervalHours)*time.Hour {
			return false
		}
	}
	if cfg.ReviewEveryTurns <= 0 && cfg.ReviewEveryToolCalls <= 0 {
		return true
	}
	turnsDue := cfg.ReviewEveryTurns > 0 && state.TurnsSinceReview >= cfg.ReviewEveryTurns
	toolsDue := cfg.ReviewEveryToolCalls > 0 && state.ToolCallsSinceReview >= cfg.ReviewEveryToolCalls
	return turnsDue || toolsDue
}

func (s *Server) scheduleCadenceRun(workspace string, cfg evolution.Config, now time.Time) {
	idle := time.Duration(cfg.MinIdleMinutes) * time.Minute
	state := s.loadCadenceState(workspace)
	wait := idle - now.Sub(state.LastTurnAt)
	if wait < 0 {
		wait = 0
	}

	s.cadenceMu.Lock()
	if timer := s.cadenceTimers[workspace]; timer != nil {
		timer.Stop()
	}
	// Always go through a timer, even for wait == 0, so the caller never
	// re-enters fireCadence while it holds cadenceOpMu.
	s.cadenceTimers[workspace] = time.AfterFunc(wait, func() {
		s.fireCadence(workspace)
	})
	s.cadenceMu.Unlock()
}

func (s *Server) fireCadence(workspace string) {
	s.cadenceOpMu.Lock()
	defer s.cadenceOpMu.Unlock()

	s.mu.Lock()
	closed := s.closed
	cfg := s.cfg
	runner := s.runner
	s.mu.Unlock()
	if closed || runner == nil || !cfg.RunsColdPathAfterTurn() {
		return
	}

	now := s.cadenceNow()
	state := s.loadCadenceState(workspace)
	idle := time.Duration(cfg.MinIdleMinutes) * time.Minute
	if wait := idle - now.Sub(state.LastTurnAt); wait > 0 {
		s.scheduleCadenceRun(workspace, cfg, now)
		return
	}
	if !cadenceDue(cfg, state, now) {
		return
	}

	s.cadenceMu.Lock()
	delete(s.cadenceTimers, workspace)
	s.cadenceMu.Unlock()

	if !runner.Trigger(workspace) {
		return
	}
	state.TurnsSinceReview = 0
	state.ToolCallsSinceReview = 0
	state.LastColdPathAt = now
	s.saveCadenceState(workspace, state)
}

func (s *Server) stopCadenceTimers() {
	s.cadenceMu.Lock()
	for workspace, timer := range s.cadenceTimers {
		timer.Stop()
		delete(s.cadenceTimers, workspace)
	}
	s.cadenceMu.Unlock()
}

func (s *Server) cadenceNow() time.Time {
	if s.opts.Now != nil {
		return s.opts.Now()
	}
	return time.Now()
}

func (s *Server) cadenceStatePath(workspace string) string {
	return filepath.Join(s.stateDirForWorkspace(workspace), cadenceStateFileName)
}

func (s *Server) loadCadenceState(workspace string) *cadenceState {
	s.cadenceMu.Lock()
	if cached, ok := s.cadenceStates[workspace]; ok {
		copy := *cached
		s.cadenceMu.Unlock()
		return &copy
	}
	s.cadenceMu.Unlock()

	state := &cadenceState{}
	if data, err := os.ReadFile(s.cadenceStatePath(workspace)); err == nil {
		if err := json.Unmarshal(data, state); err != nil {
			logger.WarnCF("evolution", "Invalid cadence state", map[string]any{
				"workspace": workspace,
				"error":     err.Error(),
			})
			state = &cadenceState{}
		}
	}

	s.cadenceMu.Lock()
	s.cadenceStates[workspace] = state
	copy := *state
	s.cadenceMu.Unlock()
	return &copy
}

func (s *Server) saveCadenceState(workspace string, state *cadenceState) {
	if state == nil {
		return
	}
	s.cadenceMu.Lock()
	copy := *state
	s.cadenceStates[workspace] = &copy
	s.cadenceMu.Unlock()

	data, err := json.Marshal(state)
	if err != nil {
		return
	}
	path := s.cadenceStatePath(workspace)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		logger.WarnCF("evolution", "Failed to create cadence state directory", map[string]any{
			"workspace": workspace,
			"error":     err.Error(),
		})
		return
	}
	if err := fileutil.WriteFileAtomic(path, data, 0o600); err != nil {
		logger.WarnCF("evolution", "Failed to save cadence state", map[string]any{
			"workspace": workspace,
			"error":     err.Error(),
		})
	}
}
