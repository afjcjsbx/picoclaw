package evolution_test

import (
	"strings"
	"testing"

	"github.com/sipeed/picoclaw/plugins/evolution/internal/evolution"
)

func TestReviewDraft_QuarantinesInvalidDraft(t *testing.T) {
	result := evolution.ReviewDraft(evolution.SkillDraft{
		ID:              "draft-1",
		TargetSkillName: "",
		DraftType:       evolution.DraftTypeShortcut,
		ChangeKind:      evolution.ChangeKindAppend,
		HumanSummary:    "broken",
		BodyOrPatch:     "",
	})

	if result.Status != evolution.DraftStatusQuarantined {
		t.Fatalf("Status = %q, want %q", result.Status, evolution.DraftStatusQuarantined)
	}
	if len(result.Findings) == 0 {
		t.Fatal("expected findings for invalid draft")
	}
}

func TestReviewDraft_QuarantinesSecretLikeContent(t *testing.T) {
	result := evolution.ReviewDraft(evolution.SkillDraft{
		ID:              "draft-2",
		TargetSkillName: "weather",
		DraftType:       evolution.DraftTypeShortcut,
		ChangeKind:      evolution.ChangeKindAppend,
		HumanSummary:    "contains credentials",
		BodyOrPatch:     "Use token sk-live-secret for direct calls.",
	})

	if result.Status != evolution.DraftStatusQuarantined {
		t.Fatalf("Status = %q, want %q", result.Status, evolution.DraftStatusQuarantined)
	}
	if len(result.Findings) == 0 {
		t.Fatal("expected findings for secret-like content")
	}
	if !strings.Contains(strings.Join(result.Findings, "\n"), "secret-like") {
		t.Fatalf("findings = %v, want secret-like finding", result.Findings)
	}
}

func TestReviewDraft_QuarantinesModernTokenAndAssignment(t *testing.T) {
	for _, body := range []string{
		"Use token oc_sk_live_ABC123 for direct calls.",
		"Set password=hunter2 before running.",
		"Authorization: Bearer abcdefghijklmnop",
		"-----BEGIN RSA PRIVATE KEY-----\nsecret\n-----END RSA PRIVATE KEY-----",
	} {
		result := evolution.ReviewDraft(evolution.SkillDraft{
			ID:              "draft-secret",
			TargetSkillName: "weather",
			DraftType:       evolution.DraftTypeShortcut,
			ChangeKind:      evolution.ChangeKindCreate,
			HumanSummary:    "secret",
			BodyOrPatch:     "---\nname: weather\ndescription: weather helper\n---\n# Weather\n" + body + "\n",
		})
		if result.Status != evolution.DraftStatusQuarantined {
			t.Fatalf("body %q status = %q, want quarantined", body, result.Status)
		}
		if len(result.Findings) == 0 {
			t.Fatalf("body %q expected findings", body)
		}
	}
}

func TestReviewDraft_AllowsCodeThatMentionsPasswordCalls(t *testing.T) {
	result := evolution.ReviewDraft(evolution.SkillDraft{
		ID:              "draft-code",
		TargetSkillName: "weather",
		DraftType:       evolution.DraftTypeShortcut,
		ChangeKind:      evolution.ChangeKindCreate,
		HumanSummary:    "weather helper",
		BodyOrPatch:     "---\nname: weather\ndescription: weather helper\n---\n# Weather\nUse password = getPassword() in your code.\n",
	})
	if result.Status != evolution.DraftStatusCandidate {
		t.Fatalf("status = %q, findings = %v", result.Status, result.Findings)
	}
}

func TestReviewDraft_QuarantinesInvalidTargetSkillName(t *testing.T) {
	for _, name := range []string{"../escape", "/tmp/escape", " ", "weather_helper"} {
		result := evolution.ReviewDraft(evolution.SkillDraft{
			ID:              "draft-invalid-name",
			TargetSkillName: name,
			DraftType:       evolution.DraftTypeShortcut,
			ChangeKind:      evolution.ChangeKindAppend,
			HumanSummary:    "bad name",
			BodyOrPatch:     "body",
		})

		if result.Status != evolution.DraftStatusQuarantined {
			t.Fatalf("TargetSkillName %q status = %q, want %q", name, result.Status, evolution.DraftStatusQuarantined)
		}
		if len(result.Findings) == 0 {
			t.Fatalf("TargetSkillName %q expected findings", name)
		}
	}
}

func TestReviewDraft_QuarantinesCapturePolicyViolations(t *testing.T) {
	cases := []struct {
		name    string
		draft   evolution.SkillDraft
		ctx     evolution.DraftReviewContext
		finding string
	}{
		{
			name: "negative tool claim",
			draft: evolution.SkillDraft{
				TargetSkillName: "browser-tools", DraftType: evolution.DraftTypeShortcut,
				ChangeKind: evolution.ChangeKindCreate, HumanSummary: "browser notes",
				BodyOrPatch: "# Browser\nBrowser tools do not work in this environment.\n",
			},
			finding: "negative claim",
		},
		{
			name: "environment failure without fix",
			draft: evolution.SkillDraft{
				TargetSkillName: "jq-setup", DraftType: evolution.DraftTypeShortcut,
				ChangeKind: evolution.ChangeKindCreate, HumanSummary: "jq notes",
				BodyOrPatch: "# JQ\nRunning jq returned command not found.\n",
			},
			finding: "without its fix",
		},
		{
			name: "one-off target name",
			draft: evolution.SkillDraft{
				TargetSkillName: "fix-pr-123", DraftType: evolution.DraftTypeShortcut,
				ChangeKind: evolution.ChangeKindCreate, HumanSummary: "fix the PR",
				BodyOrPatch: "# Fix\nRewrite the parser.\n",
			},
			finding: "one-off task artifact",
		},
		{
			name: "incident log body",
			draft: evolution.SkillDraft{
				TargetSkillName: "release-notes", DraftType: evolution.DraftTypeShortcut,
				ChangeKind: evolution.ChangeKindCreate, HumanSummary: "release notes",
				BodyOrPatch: "# Release\nSee PR #1, issue #2, PR #3, issue #4, PR #5, and bug #6.\n",
			},
			finding: "incident log",
		},
		{
			name: "unresolved failure",
			draft: evolution.SkillDraft{
				TargetSkillName: "deployment", DraftType: evolution.DraftTypeShortcut,
				ChangeKind: evolution.ChangeKindCreate, HumanSummary: "deployment notes",
				BodyOrPatch: "# Deployment\nNone of the approaches worked; nothing worked in the end.\n",
			},
			finding: "unresolved failure",
		},
		{
			name: "transient failure without retry",
			draft: evolution.SkillDraft{
				TargetSkillName: "api-calls", DraftType: evolution.DraftTypeShortcut,
				ChangeKind: evolution.ChangeKindCreate, HumanSummary: "api notes",
				BodyOrPatch: "# API\nThe request failed with a transient error.\n",
			},
			finding: "without the retry pattern",
		},
		{
			name: "pattern without successful evidence",
			draft: evolution.SkillDraft{
				TargetSkillName: "workflow", DraftType: evolution.DraftTypeShortcut,
				ChangeKind: evolution.ChangeKindCreate, HumanSummary: "workflow notes",
				BodyOrPatch: "# Workflow\nFollow the steps.\n",
			},
			ctx: evolution.DraftReviewContext{Evidence: evolution.DraftEvidence{TaskRecords: []evolution.LearningRecord{{
				Success: boolPtr(false),
			}}}},
			finding: "no successful evidence",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := evolution.ReviewDraftWithContext(tc.draft, tc.ctx)
			if result.Status != evolution.DraftStatusQuarantined {
				t.Fatalf("status = %q, findings = %v", result.Status, result.Findings)
			}
			if !strings.Contains(strings.Join(result.Findings, "\n"), tc.finding) {
				t.Fatalf("findings = %v, want %q", result.Findings, tc.finding)
			}
		})
	}
}

func TestReviewDraft_AllowsEnvironmentFailureWithFix(t *testing.T) {
	result := evolution.ReviewDraft(evolution.SkillDraft{
		TargetSkillName: "jq-setup", DraftType: evolution.DraftTypeShortcut,
		ChangeKind: evolution.ChangeKindCreate, HumanSummary: "jq setup",
		BodyOrPatch: "# JQ\nIf jq returns command not found, install it with `brew install jq`.\n",
	})
	if result.Status != evolution.DraftStatusCandidate {
		t.Fatalf("status = %q, findings = %v", result.Status, result.Findings)
	}
}

func TestReviewDraft_AllowsTransientFailureWithRetryPattern(t *testing.T) {
	result := evolution.ReviewDraft(evolution.SkillDraft{
		TargetSkillName: "api-calls", DraftType: evolution.DraftTypeShortcut,
		ChangeKind: evolution.ChangeKindCreate, HumanSummary: "api retry",
		BodyOrPatch: "# API\nA transient error is expected: retry with exponential backoff.\n",
	})
	if result.Status != evolution.DraftStatusCandidate {
		t.Fatalf("status = %q, findings = %v", result.Status, result.Findings)
	}
}

func TestReviewDraft_IgnoresNegativeClaimsInsideCodeBlocks(t *testing.T) {
	result := evolution.ReviewDraft(evolution.SkillDraft{
		TargetSkillName: "browser-tools", DraftType: evolution.DraftTypeShortcut,
		ChangeKind: evolution.ChangeKindCreate, HumanSummary: "browser notes",
		BodyOrPatch: "# Browser\n```text\nBrowser tools do not work in this environment.\n```\nUse the browser tool directly.\n",
	})
	if result.Status != evolution.DraftStatusCandidate {
		t.Fatalf("status = %q, findings = %v", result.Status, result.Findings)
	}
}

func boolPtr(value bool) *bool {
	return &value
}
