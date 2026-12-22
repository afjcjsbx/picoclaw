package evolution

import (
	"fmt"
	"testing"
	"time"
)

func TestLimitTaskRecordsForColdPathKeepsOldestPending(t *testing.T) {
	records := make([]LearningRecord, 0, 12)
	for i := 0; i < 10; i++ {
		records = append(records, LearningRecord{
			ID:          fmt.Sprintf("task-%02d", i),
			Kind:        RecordKindTask,
			WorkspaceID: "workspace",
			CreatedAt:   time.Unix(int64(i), 0).UTC(),
			Status:      RecordStatus("new"),
		})
	}
	records = append(
		records,
		LearningRecord{
			ID:          "other-workspace",
			Kind:        RecordKindTask,
			WorkspaceID: "other",
			Status:      RecordStatus("new"),
		},
		LearningRecord{
			ID:          "clustered",
			Kind:        RecordKindTask,
			WorkspaceID: "workspace",
			Status:      RecordStatus("clustered"),
		},
		LearningRecord{
			ID:          "judge-rejected",
			Kind:        RecordKindTask,
			WorkspaceID: "workspace",
			Status:      RecordStatus("new"),
			JudgeStatus: JudgeStatusRejected,
		},
	)

	selected := limitTaskRecordsForColdPath(records, "workspace", 3)
	if len(selected) != 3 {
		t.Fatalf("selected %d records, want 3", len(selected))
	}
	for i, record := range selected {
		if record.ID != fmt.Sprintf("task-%02d", i) {
			t.Fatalf("selected[%d] = %q", i, record.ID)
		}
	}
	selected = limitTaskRecordsForColdPath(records, "workspace", 20)
	for _, record := range selected {
		if record.ID == "judge-rejected" {
			return
		}
	}
	t.Fatal("rejected evidence should be included when capacity remains")
}
