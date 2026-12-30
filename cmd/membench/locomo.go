package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// LocomoQA represents one question-answer pair from the LOCOMO dataset.
type LocomoQA struct {
	Question          string          `json:"question"`
	Answer            json.RawMessage `json:"answer"`             // can be string or int (category 1-4)
	AdversarialAnswer string          `json:"adversarial_answer"` // category 5 only
	Evidence          []string        `json:"evidence"`
	Category          int             `json:"category"` // 1=single-hop, 2=multi-hop, 3=open-ended, 4=temporal, 5=adversarial
}

// AnswerString returns the answer as a string, handling both string and int types.
func (qa *LocomoQA) AnswerString() string {
	// Prefer answer field (category 1-4)
	if len(qa.Answer) > 0 {
		var s string
		if err := json.Unmarshal(qa.Answer, &s); err == nil {
			return s
		}
		var n json.Number
		if err := json.Unmarshal(qa.Answer, &n); err == nil {
			return n.String()
		}
		return strings.Trim(string(qa.Answer), `"`)
	}
	// Fallback to adversarial_answer (category 5)
	return qa.AdversarialAnswer
}

// GoldAnswerString returns the expected answer used by the benchmark judge.
// Category 5 questions are adversarial: unless the dataset provides an explicit
// answer (for example "No"), the expected behavior is to say that the
// information is not available instead of repeating the misleading answer.
func (qa *LocomoQA) GoldAnswerString() string {
	if qa.Category == 5 {
		if len(qa.Answer) > 0 && strings.TrimSpace(string(qa.Answer)) != "null" {
			return qa.AnswerString()
		}
		return "No information available"
	}
	return qa.AnswerString()
}

type locomoTurnJSON struct {
	Speaker     string `json:"speaker"`
	DiaID       string `json:"dia_id"`
	Text        string `json:"text"`
	BlipCaption string `json:"blip_caption"`
}

type locomoSampleJSON struct {
	SampleID     string                     `json:"sample_id"`
	Conversation map[string]json.RawMessage `json:"conversation"`
	QA           []LocomoQA                 `json:"qa"`
}

type locomoDataset struct{}

func (d *locomoDataset) Name() string { return DatasetLoCoMo }

func (d *locomoDataset) Load(path string) ([]Conversation, error) {
	files, err := resolveDatasetFiles(path, "locomo")
	if err != nil {
		return nil, err
	}
	var convs []Conversation
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", file, err)
		}
		var samples []locomoSampleJSON
		if err := json.Unmarshal(data, &samples); err != nil {
			return nil, fmt.Errorf("parse %s: %w", file, err)
		}
		for si := range samples {
			conv, err := locomoSampleToConversation(&samples[si])
			if err != nil {
				return nil, fmt.Errorf("sample %s in %s: %w", samples[si].SampleID, file, err)
			}
			convs = append(convs, conv)
		}
	}
	return convs, nil
}

func locomoSampleToConversation(sample *locomoSampleJSON) (Conversation, error) {
	speakerA := rawJSONString(sample.Conversation["speaker_a"])
	speakerB := rawJSONString(sample.Conversation["speaker_b"])

	conv := Conversation{ID: sample.SampleID}
	for _, sessionName := range locomoSessionNames(sample.Conversation) {
		rawTurns, ok := sample.Conversation[sessionName]
		if !ok {
			continue
		}
		var turns []locomoTurnJSON
		if err := json.Unmarshal(rawTurns, &turns); err != nil {
			log.Printf("WARNING: unmarshal failed for session %q in sample %s: %v",
				sessionName, sample.SampleID, err)
			continue
		}
		dateRaw := rawJSONString(sample.Conversation[sessionName+"_date_time"])
		createdAt := parseSessionDate(dateRaw)
		sessionHasTurns := false
		for ti, turn := range turns {
			if turn.Text == "" && turn.BlipCaption == "" {
				continue
			}
			text := turn.Text
			if turn.BlipCaption != "" {
				if text == "" {
					text = "[shares image: " + turn.BlipCaption + "]"
				} else {
					text = text + " [shares image: " + turn.BlipCaption + "]"
				}
			}
			role := "user"
			switch {
			case speakerA != "" && strings.EqualFold(turn.Speaker, speakerA):
				role = "user"
			case speakerB != "" && strings.EqualFold(turn.Speaker, speakerB):
				role = "assistant"
			default:
				if ti%2 == 1 {
					role = "assistant"
				}
			}
			created := createdAt
			if !created.IsZero() {
				// Keep a deterministic order inside a session when all turns
				// share the same session timestamp.
				created = created.Add(time.Duration(ti) * time.Second)
			}
			dateLabel := ""
			if !sessionHasTurns {
				dateLabel = dateRaw
			}
			conv.Turns = append(conv.Turns, Turn{
				Speaker:   turn.Speaker,
				Role:      role,
				Text:      text,
				CreatedAt: created,
				DiaID:     turn.DiaID,
				DateLabel: dateLabel,
			})
			sessionHasTurns = true
		}
	}

	for i := range sample.QA {
		qa := &sample.QA[i]
		isAdversarial := qa.Category == 5
		conv.Questions = append(conv.Questions, Question{
			ID:           fmt.Sprintf("%s:qa%d", sample.SampleID, i),
			Text:         qa.Question,
			PromptText:   qa.Question,
			GoldAnswer:   qa.GoldAnswerString(),
			Category:     strconv.Itoa(qa.Category),
			Evidence:     append([]string(nil), qa.Evidence...),
			IsAbstention: isAdversarial,
		})
	}
	return conv, nil
}

// LocomoSessionNames returns sorted session keys (session_1, session_2, ...).
func LocomoSessionNames(conv map[string]json.RawMessage) []string {
	return locomoSessionNames(conv)
}

func locomoSessionNames(conv map[string]json.RawMessage) []string {
	var names []string
	for k := range conv {
		if strings.HasPrefix(k, "session_") && !strings.HasSuffix(k, "_date_time") {
			names = append(names, k)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		ni := locomoSessionNum(names[i])
		nj := locomoSessionNum(names[j])
		return ni < nj
	})
	return names
}

func locomoSessionNum(key string) int {
	parts := strings.SplitN(key, "_", 2)
	if len(parts) < 2 {
		return 0
	}
	n, _ := strconv.Atoi(parts[1])
	return n
}

func rawJSONString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return strings.Trim(strings.TrimSpace(string(raw)), `"`)
}
