package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

type longMemEvalMessage struct {
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	HasAnswer bool            `json:"has_answer,omitempty"`
}

type longMemEvalInstance struct {
	QuestionID         string                 `json:"question_id"`
	QuestionType       string                 `json:"question_type"`
	Question           string                 `json:"question"`
	Answer             json.RawMessage        `json:"answer"`
	QuestionDate       string                 `json:"question_date"`
	HaystackDates      []string               `json:"haystack_dates"`
	HaystackSessionIDs []string               `json:"haystack_session_ids"`
	HaystackSessions   [][]longMemEvalMessage `json:"haystack_sessions"`
	AnswerSessionIDs   []string               `json:"answer_session_ids"`
}

type longMemEvalDataset struct{}

func (d *longMemEvalDataset) Name() string { return DatasetLongMemEvalS }

func (d *longMemEvalDataset) Load(path string) ([]Conversation, error) {
	files, err := resolveDatasetFiles(path, "longmemeval_s")
	if err != nil {
		return nil, err
	}
	var convs []Conversation
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", file, err)
		}
		var instances []longMemEvalInstance
		if err := json.Unmarshal(data, &instances); err != nil {
			return nil, fmt.Errorf("parse %s: %w", file, err)
		}
		for i := range instances {
			conv, err := longMemEvalInstanceToConversation(&instances[i])
			if err != nil {
				return nil, fmt.Errorf("instance %s in %s: %w", instances[i].QuestionID, file, err)
			}
			convs = append(convs, conv)
		}
	}
	return convs, nil
}

func longMemEvalInstanceToConversation(inst *longMemEvalInstance) (Conversation, error) {
	if len(inst.HaystackSessions) != len(inst.HaystackDates) {
		return Conversation{}, fmt.Errorf(
			"haystack_sessions (%d) and haystack_dates (%d) length mismatch",
			len(inst.HaystackSessions), len(inst.HaystackDates))
	}
	conv := Conversation{ID: inst.QuestionID}
	for si, session := range inst.HaystackSessions {
		dateRaw := strings.TrimSpace(inst.HaystackDates[si])
		createdAt := parseSessionDate(dateRaw)
		sessionHasTurns := false
		for ti, msg := range session {
			content := rawMessageContent(msg.Content)
			if content == "" {
				continue
			}
			role := strings.ToLower(strings.TrimSpace(msg.Role))
			if role == "" {
				role = "user"
			}
			created := createdAt
			if !created.IsZero() {
				created = created.Add(time.Duration(ti) * time.Second)
			}
			dateLabel := ""
			if !sessionHasTurns {
				dateLabel = dateRaw
			}
			conv.Turns = append(conv.Turns, Turn{
				Role:      role,
				Text:      content,
				CreatedAt: created,
				DateLabel: dateLabel,
			})
			sessionHasTurns = true
		}
	}

	isAbstention := strings.HasSuffix(strings.ToLower(inst.QuestionID), "_abs") ||
		strings.EqualFold(inst.QuestionType, "abstention")
	prompt := inst.Question
	if strings.TrimSpace(inst.QuestionDate) != "" {
		prompt = fmt.Sprintf("Current Date: %s\nQuestion: %s", inst.QuestionDate, inst.Question)
	}
	conv.Questions = []Question{{
		ID:               inst.QuestionID,
		Text:             inst.Question,
		PromptText:       prompt,
		GoldAnswer:       rawMessageAnswer(inst.Answer),
		Category:         inst.QuestionType,
		AnswerSessionIDs: append([]string(nil), inst.AnswerSessionIDs...),
		IsAbstention:     isAbstention,
		QuestionDate:     inst.QuestionDate,
	}}
	return conv, nil
}

// rawMessageContent decodes a LongMemEval message content (a JSON string in
// the released dataset; other JSON values are rendered compactly).
func rawMessageContent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return strings.TrimSpace(string(raw))
}

// rawMessageAnswer decodes a LongMemEval answer (string in most instances, int
// in some).
func rawMessageAnswer(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		return n.String()
	}
	return strings.Trim(strings.TrimSpace(string(raw)), `"`)
}
