package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLongMemEvalDatasetLoad(t *testing.T) {
	raw := []map[string]any{
		{
			"question_id":          "q1_temporal",
			"question_type":        "temporal-reasoning",
			"question":             "What did I fix first?",
			"answer":               "the fence",
			"question_date":        "2023/05/30 (Tue) 08:08",
			"haystack_dates":       []string{"2023/04/10 (Mon) 17:50", "2023/05/20 (Sat) 02:21"},
			"haystack_session_ids": []string{"s1", "s2"},
			"haystack_sessions": [][]map[string]any{
				{
					{"role": "user", "content": "I fixed the fence.", "has_answer": true},
					{"role": "assistant", "content": "Great!"},
				},
				{
					{"role": "user", "content": "I fixed the gate."},
					{"role": "assistant", "content": "Nice."},
				},
			},
			"answer_session_ids": []string{"s1"},
		},
		{
			"question_id":          "q2_abs",
			"question_type":        "knowledge-update",
			"question":             "Which task did I complete first?",
			"answer":               "The information provided is not enough.",
			"question_date":        "2023/05/30 (Tue) 08:08",
			"haystack_dates":       []string{"2023/05/20 (Sat) 02:21"},
			"haystack_session_ids": []string{"s1"},
			"haystack_sessions": [][]map[string]any{
				{
					{"role": "user", "content": "I fixed the fence."},
				},
			},
			"answer_session_ids": []string{"s1"},
		},
	}
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "longmemeval_s.json")
	if writeErr := os.WriteFile(path, data, 0o644); writeErr != nil {
		t.Fatal(writeErr)
	}

	ds, err := NewDataset("longmemeval_s")
	if err != nil {
		t.Fatal(err)
	}
	convs, err := ds.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(convs) != 2 {
		t.Fatalf("got %d conversations, want 2", len(convs))
	}
	conv := convs[0]
	if conv.ID != "q1_temporal" {
		t.Errorf("ID = %q", conv.ID)
	}
	if len(conv.Turns) != 4 {
		t.Fatalf("turns = %d, want 4", len(conv.Turns))
	}
	if conv.Turns[0].Role != "user" || conv.Turns[1].Role != "assistant" {
		t.Errorf("roles = %q/%q", conv.Turns[0].Role, conv.Turns[1].Role)
	}
	wantDate := time.Date(2023, 4, 10, 17, 50, 0, 0, time.UTC)
	if !conv.Turns[0].CreatedAt.Equal(wantDate) {
		t.Errorf("CreatedAt = %v, want %v", conv.Turns[0].CreatedAt, wantDate)
	}
	if conv.Turns[0].DateLabel != "2023/04/10 (Mon) 17:50" {
		t.Errorf("DateLabel = %q", conv.Turns[0].DateLabel)
	}
	if conv.Turns[2].DateLabel != "2023/05/20 (Sat) 02:21" {
		t.Errorf("second session DateLabel = %q", conv.Turns[2].DateLabel)
	}
	if len(conv.Questions) != 1 {
		t.Fatalf("questions = %d, want 1", len(conv.Questions))
	}
	q := conv.Questions[0]
	if q.Category != "temporal-reasoning" || q.GoldAnswer != "the fence" {
		t.Errorf("question = %+v", q)
	}
	if q.IsAbstention {
		t.Errorf("q1 should not be abstention")
	}
	if !strings.Contains(q.PromptText, "Current Date: 2023/05/30 (Tue) 08:08") ||
		!strings.Contains(q.PromptText, "Question: What did I fix first?") {
		t.Errorf("PromptText = %q", q.PromptText)
	}
	if !convs[1].Questions[0].IsAbstention {
		t.Errorf("q2_abs should be abstention")
	}
}

func TestLongMemEvalDateLabelOnFirstNonEmptyMessage(t *testing.T) {
	inst := &longMemEvalInstance{
		QuestionID:   "q-empty-first",
		QuestionType: "single-session-user",
		Question:     "What?",
		Answer:       json.RawMessage(`"yes"`),
		HaystackDates: []string{
			"2023/04/10 (Mon) 17:50",
		},
		HaystackSessions: [][]longMemEvalMessage{{
			{Role: "user", Content: json.RawMessage(`""`)},
			{Role: "user", Content: json.RawMessage(`"hello"`)},
		}},
	}
	conv, err := longMemEvalInstanceToConversation(inst)
	if err != nil {
		t.Fatal(err)
	}
	if len(conv.Turns) != 1 {
		t.Fatalf("turns = %d, want 1", len(conv.Turns))
	}
	if conv.Turns[0].DateLabel != "2023/04/10 (Mon) 17:50" {
		t.Errorf("DateLabel = %q, want session date", conv.Turns[0].DateLabel)
	}
}

func TestLongMemEvalDatasetDirRejectsMultipleSMatches(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"longmemeval_s.json", "longmemeval_s_cleaned.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`[]`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := NewDataset("longmemeval_s")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ds.Load(
		dir,
	); err == nil ||
		!strings.Contains(err.Error(), "multiple longmemeval_s dataset JSON files") {
		t.Fatalf("Load(dir) error = %v, want multiple-match rejection", err)
	}
}

func TestLongMemEvalDatasetDirPrefersSFile(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"longmemeval_oracle.json", "longmemeval_s.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`[]`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := NewDataset("longmemeval_s")
	if err != nil {
		t.Fatal(err)
	}
	convs, err := ds.Load(dir)
	if err != nil {
		t.Fatalf("Load(dir) error = %v", err)
	}
	if len(convs) != 0 {
		t.Fatalf("got %d conversations, want 0", len(convs))
	}
}
