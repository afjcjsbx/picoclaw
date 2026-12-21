package evolution

import (
	"regexp"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/redact"
)

type DraftReviewResult struct {
	Status      DraftStatus
	Findings    []string
	ReviewNotes []string
}

func ReviewDraft(draft SkillDraft) DraftReviewResult {
	return ReviewDraftWithContext(draft, DraftReviewContext{})
}

func ReviewDraftWithContext(draft SkillDraft, reviewCtx DraftReviewContext) DraftReviewResult {
	findings := append([]string(nil), ValidateDraft(draft)...)
	findings = append(findings, scanDraftContent(draft)...)
	findings = append(findings, scanDraftCapturePolicy(draft, reviewCtx)...)

	result := DraftReviewResult{
		Status:      DraftStatusCandidate,
		Findings:    findings,
		ReviewNotes: []string{"local structural validation completed"},
	}
	if len(findings) > 0 {
		result.Status = DraftStatusQuarantined
	}
	return result
}

var draftCredentialAssignmentPattern = regexp.MustCompile(
	`(?i)\b(?:api[_-]?key|apikey|access[_-]?token|auth[_-]?token|token|client[_-]?secret|password|passwd|secret)` +
		`\s*[:=]\s*["']?[A-Za-z0-9_./+=-]{4,}["']?(?:\s|$|[,;])`,
)

var draftVendorTokenPattern = regexp.MustCompile(
	`(?i)\b(?:[a-z]{2,8}_sk_|sk[-_]|rk[-_]|gh[pousr]_|github_pat_|xox[baprs]-|AIza)[A-Za-z0-9_-]{4,}`,
)

// scanDraftContent quarantines drafts that would copy credentials from task
// evidence into a workspace skill. Keep this conservative: apply mode writes
// the body without human review, so a false positive is safer than a leak.
func scanDraftContent(draft SkillDraft) []string {
	fields := []string{
		draft.BodyOrPatch,
		draft.HumanSummary,
		strings.Join(draft.IntendedUseCases, "\n"),
		strings.Join(draft.AvoidPatterns, "\n"),
	}
	body := strings.Join(fields, "\n")
	findings := make([]string, 0, 3)

	if redact.Content(body) != body || draftVendorTokenPattern.MatchString(body) {
		findings = append(findings, "secret-like token detected in draft")
	}
	if draftCredentialAssignmentPattern.MatchString(body) {
		findings = append(findings, "credential assignment detected in draft")
	}
	if strings.Contains(strings.ToLower(body), "-----begin private key-----") ||
		strings.Contains(strings.ToLower(body), "-----begin rsa private key-----") ||
		strings.Contains(strings.ToLower(body), "-----begin openssh private key-----") {
		findings = append(findings, "private key material detected in draft")
	}

	return findings
}
