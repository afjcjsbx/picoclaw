package evolution_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/afjcjsbx/picoclaw/plugins/evolution/internal/evolution"
)

// appendLearningRecords is the test-side replacement for the removed
// Store.AppendLearningRecords convenience method. It keeps the same split
// between task and pattern records so tests exercise the live write paths.
func appendLearningRecords(
	t *testing.T,
	store *evolution.Store,
	records []evolution.LearningRecord,
) {
	t.Helper()

	var taskRecords, patternRecords []evolution.LearningRecord
	for _, record := range records {
		switch record.Kind {
		case evolution.RecordKindPattern:
			patternRecords = append(patternRecords, record)
		default:
			taskRecords = append(taskRecords, record)
		}
	}
	if len(taskRecords) > 0 {
		if err := store.AppendTaskRecords(context.Background(), taskRecords); err != nil {
			t.Fatalf("AppendTaskRecords: %v", err)
		}
	}
	if len(patternRecords) > 0 {
		if err := store.MergePatternRecords(patternRecords); err != nil {
			t.Fatalf("MergePatternRecords: %v", err)
		}
	}
}

// saveTaskRecords and savePatternRecords overwrite the JSONL snapshots. They
// replace Store.SaveTaskRecords/SavePatternRecords, which were only used to
// construct test fixtures.
func saveTaskRecords(t *testing.T, paths evolution.Paths, records []evolution.LearningRecord) {
	t.Helper()
	writeJSONLRecords(t, paths.TaskRecords, records)
}

func savePatternRecords(t *testing.T, paths evolution.Paths, records []evolution.LearningRecord) {
	t.Helper()
	writeJSONLRecords(t, paths.PatternRecords, records)
}

func writeJSONLRecords(t *testing.T, path string, records []evolution.LearningRecord) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", path, err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("Create(%s): %v", path, err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for i := range records {
		if err := enc.Encode(records[i]); err != nil {
			t.Fatalf("Encode(%s): %v", path, err)
		}
	}
}

// loadLearningRecords merges the two live read paths, replacing the removed
// Store.LoadLearningRecords helper.
func loadLearningRecords(store *evolution.Store) ([]evolution.LearningRecord, error) {
	tasks, err := store.LoadTaskRecords()
	if err != nil {
		return nil, err
	}
	patterns, err := store.LoadPatternRecords()
	if err != nil {
		return nil, err
	}
	return append(tasks, patterns...), nil
}

// loadProfile finds a workspace-scoped profile through the live LoadProfiles
// API. It mirrors Store.LoadProfile's workspace lookup, which was removed.
func loadProfile(
	t *testing.T,
	store *evolution.Store,
	workspace, skillName string,
) (evolution.SkillProfile, error) {
	t.Helper()
	profiles, err := store.LoadProfiles()
	if err != nil {
		return evolution.SkillProfile{}, err
	}
	var legacy *evolution.SkillProfile
	for i := range profiles {
		if profiles[i].SkillName != skillName {
			continue
		}
		if profiles[i].WorkspaceID == workspace {
			return profiles[i], nil
		}
		if profiles[i].WorkspaceID == "" {
			legacy = &profiles[i]
		}
	}
	if legacy != nil {
		return *legacy, nil
	}
	return evolution.SkillProfile{}, os.ErrNotExist
}
