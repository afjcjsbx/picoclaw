package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	DatasetLoCoMo       = "locomo"
	DatasetLongMemEvalS = "longmemeval_s"
)

// Turn is one message of a benchmark conversation, normalized across datasets.
type Turn struct {
	Speaker   string    // display name, when the dataset provides one (LoCoMo)
	Role      string    // provider role: user, assistant
	Text      string    // raw message text
	CreatedAt time.Time // timestamp of the turn when the dataset provides it
	DiaID     string    // LoCoMo turn id (D1:3)
	// DateLabel is the original session timestamp string (for example
	// "1:56 pm on 8 May, 2023"). When non-empty on the first turn of a session,
	// the content formatter prefixes it so models without timestamp support can
	// still reason about dates.
	DateLabel string
}

// Question is one QA pair for a conversation.
type Question struct {
	ID               string
	Text             string
	PromptText       string // text sent to the answering model (may include the question date)
	GoldAnswer       string
	Category         string // LoCoMo category number or LongMemEval question_type
	Evidence         []string
	AnswerSessionIDs []string
	IsAbstention     bool
	QuestionDate     string
}

// Conversation is one memory-evaluation instance: a chat history plus the
// questions asked about it.
type Conversation struct {
	ID        string
	Turns     []Turn
	Questions []Question
}

// Dataset loads benchmark conversations from a file or directory.
type Dataset interface {
	Name() string
	Load(path string) ([]Conversation, error)
}

// NewDataset returns the loader for the requested dataset name.
func NewDataset(name string) (Dataset, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", DatasetLoCoMo, "locomo10":
		return &locomoDataset{}, nil
	case DatasetLongMemEvalS, "longmemeval", "longmemeval-s", "longmemeval-s-cleaned":
		return &longMemEvalDataset{}, nil
	default:
		return nil, fmt.Errorf("unknown dataset %q (supported: locomo, longmemeval_s)", name)
	}
}

// resolveDatasetFiles accepts either a single JSON file or a directory. For a
// directory, files whose base name contains one of the hints are loaded in
// sorted order.
func resolveDatasetFiles(path string, hints ...string) ([]string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat dataset path %q: %w", path, err)
	}
	if !info.IsDir() {
		return []string{path}, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, fmt.Errorf("read dataset directory %q: %w", path, err)
	}
	var files []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		lower := strings.ToLower(entry.Name())
		for _, hint := range hints {
			if strings.Contains(lower, hint) {
				files = append(files, filepath.Join(path, entry.Name()))
				break
			}
		}
	}
	sort.Strings(files)
	if len(files) == 0 {
		return nil, fmt.Errorf(
			"no %s dataset JSON files found in %q (pass the dataset file directly with --data)",
			strings.Join(hints, "/"), path)
	}
	if len(files) > 1 {
		names := make([]string, len(files))
		for i, file := range files {
			names[i] = filepath.Base(file)
		}
		return nil, fmt.Errorf(
			"multiple %s dataset JSON files found in %q (%s); pass the dataset file directly with --data",
			strings.Join(hints, "/"), path, strings.Join(names, ", "))
	}
	return files, nil
}

// parseSessionDate parses the date formats used by LoCoMo and LongMemEval.
// Unparseable values return the zero time so the evaluator can still ingest
// the turn; the original label stays visible in the content.
func parseSessionDate(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	candidates := []string{raw}
	lower := strings.ToLower(raw)
	if lower != raw {
		candidates = append(candidates, lower)
	}
	// LongMemEval: "2023/04/10 (Mon) 17:50". The weekday in parentheses can be
	// ignored; parse the numeric parts directly.
	if t, ok := parseLongMemDate(raw); ok {
		return t
	}
	layouts := []string{
		"3:04 pm on 2 January, 2006",
		"3:04 pm on 2 Jan, 2006",
		"3:04 pm on January 2, 2006",
		"3:04 pm on Jan 2, 2006",
		"3:04pm on 2 January, 2006",
		"3:04pm on 2 Jan, 2006",
		"3:04pm on January 2, 2006",
		"3:04pm on Jan 2, 2006",
		"15:04 on 2 January, 2006",
		"2 January 2006 3:04 pm",
		"January 2, 2006 3:04 pm",
		"2006-01-02 15:04",
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02T15:04:05",
	}
	for _, cand := range candidates {
		for _, layout := range layouts {
			if t, err := time.Parse(layout, cand); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}

func parseLongMemDate(raw string) (time.Time, bool) {
	// Expected: "2023/04/10 (Mon) 17:50"; also tolerate a missing weekday.
	parts := strings.Fields(raw)
	if len(parts) == 0 {
		return time.Time{}, false
	}
	datePart := parts[0]
	timePart := ""
	if len(parts) >= 3 && strings.HasPrefix(parts[1], "(") {
		timePart = parts[2]
	} else if len(parts) >= 2 {
		timePart = parts[1]
	}
	if timePart == "" {
		return time.Time{}, false
	}
	t, err := time.Parse("2006/01/02 15:04", datePart+" "+timePart)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}
