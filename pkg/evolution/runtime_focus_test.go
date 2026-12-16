package evolution_test

import (
	"context"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/evolution"
	"github.com/afjcjsbx/picoclaw/pkg/skills"
)

type focusCaptureDraftGenerator struct {
	focus string
}

func (g *focusCaptureDraftGenerator) GenerateDraft(
	ctx context.Context,
	_ evolution.LearningRecord,
	_ []skills.SkillInfo,
) (evolution.SkillDraft, error) {
	g.focus = evolution.FocusFromContext(ctx)
	return evolution.SkillDraft{
		ID:              "draft-focus",
		TargetSkillName: "weather",
		DraftType:       evolution.DraftTypeShortcut,
		ChangeKind:      evolution.ChangeKindAppend,
		HumanSummary:    "focus test",
		BodyOrPatch:     "## Start Here\nUse the focused path.",
	}, nil
}

func TestRuntime_RunColdPathOnceWithFocusPassesFocusToGenerator(t *testing.T) {
	root := t.TempDir()
	store := evolution.NewStore(evolution.NewPaths(root, ""))
	rule := evolution.LearningRecord{
		ID:          "rule-focus",
		Kind:        evolution.RecordKindPattern,
		WorkspaceID: root,
		CreatedAt:   time.Unix(1_700_000_000, 0).UTC(),
		Summary:     "release tag workflow",
		Status:      evolution.RecordStatus("ready"),
		EventCount:  4,
	}
	appendLearningRecords(t, store, []evolution.LearningRecord{rule})

	generator := &focusCaptureDraftGenerator{}
	rt, err := evolution.NewRuntime(evolution.RuntimeOptions{
		Config:         config.EvolutionConfig{Enabled: true, Mode: "draft"},
		Now:            func() time.Time { return time.Unix(1_700_000_100, 0).UTC() },
		Store:          store,
		DraftGenerator: generator,
		SkillsRecaller: evolution.NewSkillsRecaller(root),
	})
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}

	if err := rt.RunColdPathOnceWithFocus(context.Background(), root, "release tag missing"); err != nil {
		t.Fatalf("RunColdPathOnceWithFocus: %v", err)
	}
	if generator.focus != "release tag missing" {
		t.Fatalf("focus = %q, want release tag missing", generator.focus)
	}
}
