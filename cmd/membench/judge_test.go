package main

import (
	"strings"
	"testing"
)

func boolPtr(v bool) *bool { return &v }

func TestParseJudgeVerdict(t *testing.T) {
	tests := []struct {
		raw  string
		want *bool
	}{
		{"yes", boolPtr(true)},
		{"Yes.", boolPtr(true)},
		{"no", boolPtr(false)},
		{"NO", boolPtr(false)},
		{"The answer is yes", boolPtr(true)},
		{"The answer is no", boolPtr(false)},
		{"**Yes.**", boolPtr(true)},
		{"No, it says yes but is outdated.", boolPtr(false)},
		{"not sure", nil},
		{"", nil},
		{"Answer yes or no only.", nil},
		{"Is the model response correct? Answer yes or no only. yes", nil},
		{"The answer is not yes, so no", nil},
		{
			"I will give you a question, a correct answer, and a response. Please answer yes if the response contains the correct answer. Otherwise, answer no.",
			nil,
		},
	}
	for _, tt := range tests {
		got := parseJudgeVerdict(tt.raw)
		switch {
		case tt.want == nil && got != nil:
			t.Errorf("parseJudgeVerdict(%q) = %v, want nil", tt.raw, *got)
		case tt.want != nil && (got == nil || *got != *tt.want):
			t.Errorf("parseJudgeVerdict(%q) = %v, want %v", tt.raw, got, *tt.want)
		}
	}
}

func TestJudgePrompts(t *testing.T) {
	q := &Question{
		Text:         "What did Caroline research?",
		GoldAnswer:   "Adoption agencies",
		Category:     "1",
		IsAbstention: false,
	}
	p := buildJudgePrompt(DatasetLoCoMo, q, "Adoption agencies")
	if !strings.Contains(p, "Question: What did Caroline research?") ||
		!strings.Contains(p, "Correct Answer: Adoption agencies") ||
		!strings.Contains(p, "Model Response: Adoption agencies") {
		t.Errorf("LoCoMo prompt = %q", p)
	}

	adv := &Question{
		Text:         "What did Caroline realize?",
		GoldAnswer:   "No information available",
		Category:     "5",
		IsAbstention: true,
	}
	p = buildJudgePrompt(DatasetLoCoMo, adv, "self-care is important")
	if !strings.Contains(p, "Expected behavior:") || !strings.Contains(p, "not available") {
		t.Errorf("LoCoMo adversarial prompt = %q", p)
	}

	lmeTemporal := &Question{
		Text:       "How many days ago?",
		GoldAnswer: "18 days",
		Category:   "temporal-reasoning",
	}
	p = buildJudgePrompt(DatasetLongMemEvalS, lmeTemporal, "19 days")
	if !strings.Contains(p, "off-by-one errors") {
		t.Errorf("LongMemEval temporal prompt missing off-by-one rule: %q", p)
	}

	lmeAbs := &Question{
		Text:         "Which task first?",
		GoldAnswer:   "The information provided is not enough.",
		Category:     "knowledge-update",
		IsAbstention: true,
	}
	p = buildJudgePrompt(DatasetLongMemEvalS, lmeAbs, "I don't know")
	if !strings.Contains(p, "correctly identifies the question as unanswerable") ||
		!strings.Contains(p, "Explanation: The information provided is not enough.") {
		t.Errorf("LongMemEval abstention prompt = %q", p)
	}

	lmePref := &Question{
		Text:       "What resources would I prefer?",
		GoldAnswer: "Resources about Adobe Premiere Pro advanced settings.",
		Category:   "single-session-preference",
	}
	p = buildJudgePrompt(DatasetLongMemEvalS, lmePref, "Premiere Pro tutorials")
	if !strings.Contains(p, "Rubric:") {
		t.Errorf("LongMemEval preference prompt = %q", p)
	}
}
