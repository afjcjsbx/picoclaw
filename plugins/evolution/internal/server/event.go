package server

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/plugins/evolution/internal/evolution"
	logger "github.com/afjcjsbx/picoclaw/plugins/evolution/internal/plog"
)

// runtimeEvent mirrors the subset of pkg/events.Event that the evolution
// plugin needs. The payload is the shared TurnEndPayload contract, so host and
// plugin cannot drift on field names.
type runtimeEvent struct {
	Kind  string `json:"kind"`
	Scope struct {
		AgentID    string `json:"agent_id"`
		SessionKey string `json:"session_key"`
		TurnID     string `json:"turn_id"`
	} `json:"scope"`
	Payload runtimeevents.TurnEndPayload `json:"payload"`
}

func (s *Server) handleRuntimeEvent(params json.RawMessage) {
	if len(params) == 0 {
		return
	}
	var evt runtimeEvent
	if err := json.Unmarshal(params, &evt); err != nil {
		logger.WarnCF("evolution", "Invalid runtime event", map[string]any{"error": err.Error()})
		return
	}
	if evt.Kind != "agent.turn.end" {
		return
	}
	if strings.EqualFold(strings.TrimSpace(evt.Scope.SessionKey), "heartbeat") {
		return
	}
	workspace := strings.TrimSpace(evt.Payload.Workspace)
	if workspace == "" {
		return
	}
	s.rememberWorkspace(workspace)
	input := evolution.TurnCaseInput{
		Workspace:           workspace,
		TurnID:              evt.Scope.TurnID,
		SessionKey:          evt.Scope.SessionKey,
		AgentID:             evt.Scope.AgentID,
		Status:              string(evt.Payload.Status),
		UserMessage:         boundedText(evt.Payload.UserMessage),
		FinalContent:        boundedText(evt.Payload.FinalContent),
		ActiveSkillNames:    boundedNames(evt.Payload.ActiveSkills),
		AttemptedSkillNames: boundedNames(evt.Payload.AttemptedSkills),
		FinalSuccessfulPath: boundedNames(evt.Payload.FinalSuccessfulPath),
	}
	snapshots := evt.Payload.SkillContextSnapshots
	if len(snapshots) > maxSkillSnapshots {
		snapshots = snapshots[:maxSkillSnapshots]
	}
	for _, snapshot := range snapshots {
		input.SkillContextSnapshots = append(input.SkillContextSnapshots, evolution.SkillContextSnapshot{
			Sequence:   snapshot.Sequence,
			Trigger:    boundedText(snapshot.Trigger),
			SkillNames: boundedNames(snapshot.SkillNames),
		})
	}
	executions := evt.Payload.ToolExecutions
	if len(executions) > maxToolExecutions {
		executions = executions[:maxToolExecutions]
	}
	for _, exec := range executions {
		input.ToolExecutions = append(input.ToolExecutions, evolution.ToolExecutionRecord{
			Name:         boundedText(exec.Name),
			Success:      exec.Success,
			ErrorSummary: boundedText(exec.ErrorSummary),
			SkillNames:   boundedNames(exec.SkillNames),
		})
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	select {
	case s.events <- input:
	default:
		logger.WarnCF("evolution", "Event queue full, dropping turn", map[string]any{"turn_id": input.TurnID})
	}
}

func boundedText(value string) string {
	if len(value) <= maxEventText {
		return value
	}
	cut := maxEventText
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut]
}

func boundedNames(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	if len(values) > maxSkillNames {
		values = values[:maxSkillNames]
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = boundedText(strings.TrimSpace(value))
		if value != "" {
			out = append(out, value)
		}
	}
	return out
}
