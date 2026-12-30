package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAnswerString(t *testing.T) {
	tests := []struct {
		name string
		json string
		want string
	}{
		{
			"string answer",
			`{"question":"Q","answer":"Paris","evidence":[],"category":1}`,
			"Paris",
		},
		{
			"int answer",
			`{"question":"Q","answer":42,"evidence":[],"category":1}`,
			"42",
		},
		{
			"adversarial answer (category 5)",
			`{"question":"Q","evidence":[],"category":5,"adversarial_answer":"self-care is important"}`,
			"self-care is important",
		},
		{
			"both answer and adversarial_answer present",
			`{"question":"Q","answer":"normal","evidence":[],"category":5,"adversarial_answer":"adversarial"}`,
			"normal",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var qa LocomoQA
			if err := json.Unmarshal([]byte(tt.json), &qa); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			got := qa.AnswerString()
			if got != tt.want {
				t.Errorf("AnswerString() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGoldAnswerString(t *testing.T) {
	var noInfo LocomoQA
	if err := json.Unmarshal(
		[]byte(`{"question":"Q","evidence":[],"category":5,"adversarial_answer":"wrong"}`),
		&noInfo,
	); err != nil {
		t.Fatal(err)
	}
	if got := noInfo.GoldAnswerString(); got != "No information available" {
		t.Errorf("cat5 without answer GoldAnswerString() = %q", got)
	}

	var explicitNo LocomoQA
	if err := json.Unmarshal(
		[]byte(`{"question":"Q","answer":"No","evidence":[],"category":5,"adversarial_answer":"Yes"}`),
		&explicitNo,
	); err != nil {
		t.Fatal(err)
	}
	if got := explicitNo.GoldAnswerString(); got != "No" {
		t.Errorf("cat5 with answer GoldAnswerString() = %q, want No", got)
	}

	var normal LocomoQA
	if err := json.Unmarshal(
		[]byte(`{"question":"Q","answer":"Paris","evidence":[],"category":1}`),
		&normal,
	); err != nil {
		t.Fatal(err)
	}
	if got := normal.GoldAnswerString(); got != "Paris" {
		t.Errorf("normal GoldAnswerString() = %q, want Paris", got)
	}
}

func TestLocomoDateLabelOnFirstNonEmptyTurn(t *testing.T) {
	sample := &locomoSampleJSON{
		SampleID: "conv-empty-first",
		Conversation: map[string]json.RawMessage{
			"speaker_a":           json.RawMessage(`"A"`),
			"speaker_b":           json.RawMessage(`"B"`),
			"session_1_date_time": json.RawMessage(`"1:56 pm on 8 May, 2023"`),
			"session_1":           json.RawMessage(`[{"speaker":"A","dia_id":"D1:1","text":""},{"speaker":"A","dia_id":"D1:2","text":"hello"}]`),
		},
	}
	conv, err := locomoSampleToConversation(sample)
	if err != nil {
		t.Fatal(err)
	}
	if len(conv.Turns) != 1 {
		t.Fatalf("turns = %d, want 1", len(conv.Turns))
	}
	if conv.Turns[0].DateLabel != "1:56 pm on 8 May, 2023" {
		t.Errorf("DateLabel = %q, want session date", conv.Turns[0].DateLabel)
	}
}

func TestLocomoSessionNames(t *testing.T) {
	conv := map[string]json.RawMessage{
		"session_2":           {},
		"session_1":           {},
		"session_10":          {},
		"session_1_date_time": {},
		"speaker_a":           {},
	}
	names := LocomoSessionNames(conv)
	want := []string{"session_1", "session_2", "session_10"}
	if len(names) != len(want) {
		t.Fatalf("got %v, want %v", names, want)
	}
	for i, n := range names {
		if n != want[i] {
			t.Errorf("names[%d] = %q, want %q", i, n, want[i])
		}
	}
}

func TestLocomoDatasetLoad(t *testing.T) {
	raw := []map[string]any{
		{
			"sample_id": "conv-1",
			"conversation": map[string]any{
				"speaker_a":           "Caroline",
				"speaker_b":           "Melanie",
				"session_1_date_time": "1:56 pm on 8 May, 2023",
				"session_1": []map[string]any{
					{"speaker": "Caroline", "dia_id": "D1:1", "text": "Hello there"},
					{"speaker": "Melanie", "dia_id": "D1:2", "text": "Hi!", "blip_caption": "a sunny park"},
				},
				"session_2_date_time": "10:00 am on 9 May, 2023",
				"session_2": []map[string]any{
					{"speaker": "Caroline", "dia_id": "D2:1", "text": "Second day"},
					{"speaker": "Melanie", "dia_id": "D2:2", "text": "Indeed"},
				},
			},
			"qa": []map[string]any{
				{"question": "Where did Melanie go?", "answer": "park", "evidence": []string{"D1:2"}, "category": 1},
				{
					"question":           "What did Caroline realize?",
					"evidence":           []string{"D2:1"},
					"category":           5,
					"adversarial_answer": "self-care",
				},
				{
					"question":           "Did Caroline bowl?",
					"answer":             "No",
					"evidence":           []string{"D2:1"},
					"category":           5,
					"adversarial_answer": "Yes",
				},
			},
		},
	}
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "locomo10.json")
	if writeErr := os.WriteFile(path, data, 0o644); writeErr != nil {
		t.Fatal(writeErr)
	}

	ds, err := NewDataset("locomo")
	if err != nil {
		t.Fatal(err)
	}
	convs, err := ds.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(convs) != 1 {
		t.Fatalf("got %d conversations, want 1", len(convs))
	}
	conv := convs[0]
	if conv.ID != "conv-1" {
		t.Errorf("ID = %q", conv.ID)
	}
	if len(conv.Turns) != 4 {
		t.Fatalf("turns = %d, want 4", len(conv.Turns))
	}
	if conv.Turns[0].Role != "user" || conv.Turns[1].Role != "assistant" {
		t.Errorf("roles = %q/%q, want user/assistant", conv.Turns[0].Role, conv.Turns[1].Role)
	}
	wantDate := time.Date(2023, 5, 8, 13, 56, 0, 0, time.UTC)
	if !conv.Turns[0].CreatedAt.Equal(wantDate) {
		t.Errorf("CreatedAt = %v, want %v", conv.Turns[0].CreatedAt, wantDate)
	}
	if conv.Turns[0].DateLabel != "1:56 pm on 8 May, 2023" {
		t.Errorf("DateLabel = %q", conv.Turns[0].DateLabel)
	}
	if conv.Turns[1].DateLabel != "" {
		t.Errorf("second turn DateLabel = %q, want empty", conv.Turns[1].DateLabel)
	}
	if conv.Turns[2].DateLabel != "10:00 am on 9 May, 2023" {
		t.Errorf("second session DateLabel = %q", conv.Turns[2].DateLabel)
	}
	if conv.Turns[1].Text != "Hi! [shares image: a sunny park]" {
		t.Errorf("blip text = %q", conv.Turns[1].Text)
	}
	if len(conv.Questions) != 3 {
		t.Fatalf("questions = %d, want 3", len(conv.Questions))
	}
	if conv.Questions[0].Category != "1" || conv.Questions[0].GoldAnswer != "park" {
		t.Errorf("Q0 = %+v", conv.Questions[0])
	}
	if !conv.Questions[1].IsAbstention || conv.Questions[1].GoldAnswer != "No information available" {
		t.Errorf("Q1 = %+v", conv.Questions[1])
	}
	if !conv.Questions[2].IsAbstention || conv.Questions[2].GoldAnswer != "No" {
		t.Errorf("Q2 = %+v", conv.Questions[2])
	}
}
