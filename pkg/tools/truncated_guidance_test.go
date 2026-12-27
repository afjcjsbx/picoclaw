package tools

import (
	"strings"
	"testing"
)

func TestExecTruncatedGuidancePointsAtArtifactTools(t *testing.T) {
	withArtifact := execTruncatedGuidance("/tmp/exec_123.log")
	for _, want := range []string{"read_file", "offset/length", "search_files", "instead of re-running"} {
		if !strings.Contains(withArtifact, want) {
			t.Fatalf("artifact guidance missing %q: %s", want, withArtifact)
		}
	}
	withoutArtifact := execTruncatedGuidance("")
	if !strings.Contains(withoutArtifact, "read_file") || !strings.Contains(withoutArtifact, "instead of re-running") {
		t.Fatalf("fallback guidance missing read_file/re-run advice: %s", withoutArtifact)
	}
}

func TestArtifactReadGuidanceSaysNotToReRunCommand(t *testing.T) {
	cases := []struct {
		name   string
		paging artifactPaging
		want   string
	}{
		{
			name:   "bytes with offsets",
			paging: pagingBytes,
			want:   "offset/length or search_files on the artifact instead of re-running the command",
		},
		{name: "line-style tool", paging: pagingTool, want: "instead of re-running the command"},
		{
			name:   "no read_file",
			paging: pagingNone,
			want:   "search_files or exec on the artifact path instead of re-running the command",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := artifactReadInstructions(4096, tc.paging, false, 10_000, 2048, 8976)
			if !strings.Contains(got, tc.want) {
				t.Fatalf("guidance missing %q:\n%s", tc.want, got)
			}
			if tc.paging == pagingNone && strings.Contains(got, "read_file (offset") {
				t.Fatalf("no-read_file guidance names read_file byte ranges:\n%s", got)
			}
			if tc.paging == pagingTool && strings.Contains(got, "offset=") {
				t.Fatalf("line-mode guidance names byte offsets:\n%s", got)
			}
		})
	}
}
