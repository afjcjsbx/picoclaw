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
