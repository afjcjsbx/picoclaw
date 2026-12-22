package events

import "time"

// TurnEndStatus describes the terminal state of an agent turn.
type TurnEndStatus string

const (
	// TurnEndStatusCompleted indicates the turn finished normally.
	TurnEndStatusCompleted TurnEndStatus = "completed"
	// TurnEndStatusError indicates the turn ended because of an error.
	TurnEndStatusError TurnEndStatus = "error"
	// TurnEndStatusAborted indicates the turn was hard-aborted and rolled back.
	TurnEndStatusAborted TurnEndStatus = "aborted"
)

// SkillContextSnapshot records the skills present after a context rebuild.
type SkillContextSnapshot struct {
	Sequence   int      `json:"sequence"`
	Trigger    string   `json:"trigger"`
	SkillNames []string `json:"skill_names,omitempty"`
}

// ToolExecutionRecord is the slim tool summary attached to a turn-end event.
type ToolExecutionRecord struct {
	Name         string   `json:"name"`
	Success      bool     `json:"success"`
	ErrorSummary string   `json:"error_summary,omitempty"`
	SkillNames   []string `json:"skill_names,omitempty"`
}

// TurnEndPayload describes the completion of an agent turn. The capitalized
// JSON names are the historical runtime-event wire format and must stay stable
// for out-of-process consumers such as the evolution plugin.
type TurnEndPayload struct {
	Status                TurnEndStatus          `json:"Status"`
	Workspace             string                 `json:"Workspace"`
	Iterations            int                    `json:"Iterations"`
	Duration              time.Duration          `json:"Duration"`
	FinalContentLen       int                    `json:"FinalContentLen"`
	UserMessage           string                 `json:"UserMessage"`
	FinalContent          string                 `json:"FinalContent"`
	ActiveSkills          []string               `json:"ActiveSkills"`
	AttemptedSkills       []string               `json:"AttemptedSkills"`
	FinalSuccessfulPath   []string               `json:"FinalSuccessfulPath"`
	SkillContextSnapshots []SkillContextSnapshot `json:"SkillContextSnapshots"`
	ToolKinds             []string               `json:"ToolKinds"`
	ToolExecutions        []ToolExecutionRecord  `json:"ToolExecutions"`
}
