package evolution

import (
	"context"
	"sort"
	"strings"
)

type focusKey struct{}

// WithFocus attaches a user-provided review focus to a cold-path context.
// The focus is advisory: it prioritizes related task records and is included in
// the LLM clustering/draft prompts, but it never narrows the evidence to the
// point where a valid pattern is lost.
func WithFocus(ctx context.Context, focus string) context.Context {
	focus = strings.TrimSpace(focus)
	if focus == "" {
		return ctx
	}
	return context.WithValue(ctx, focusKey{}, focus)
}

func FocusFromContext(ctx context.Context) string {
	focus, _ := ctx.Value(focusKey{}).(string)
	return strings.TrimSpace(focus)
}

// prioritizeTaskRecordsByFocus orders records that mention the focus first.
// The sort is stable, so records with the same score keep their original order.
func prioritizeTaskRecordsByFocus(records []LearningRecord, focus string) []LearningRecord {
	terms := focusTerms(focus)
	if len(terms) == 0 || len(records) < 2 {
		return records
	}
	type scored struct {
		record LearningRecord
		score  int
	}
	items := make([]scored, 0, len(records))
	for _, record := range records {
		items = append(items, scored{record: record, score: scoreRecordFocus(record, terms)})
	}
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].score > items[j].score
	})
	out := make([]LearningRecord, 0, len(items))
	for _, item := range items {
		out = append(out, item.record)
	}
	return out
}

func focusTerms(focus string) []string {
	fields := strings.Fields(strings.ToLower(focus))
	out := make([]string, 0, len(fields))
	seen := make(map[string]struct{}, len(fields))
	for _, field := range fields {
		field = strings.Trim(field, ".,;:!?()[]{}\"'")
		if len([]rune(field)) < 3 {
			continue
		}
		if _, ok := seen[field]; ok {
			continue
		}
		seen[field] = struct{}{}
		out = append(out, field)
	}
	return out
}

func scoreRecordFocus(record LearningRecord, terms []string) int {
	text := strings.ToLower(strings.Join([]string{
		record.Summary,
		record.UserGoal,
		record.FinalOutput,
		record.Label,
		record.ClusterReason,
		strings.Join(record.WinningPath, " "),
		strings.Join(record.MatchedSkillNames, " "),
	}, "\n"))
	score := 0
	for _, term := range terms {
		score += strings.Count(text, term)
	}
	return score
}
