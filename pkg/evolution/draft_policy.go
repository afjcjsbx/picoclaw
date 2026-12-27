package evolution

import (
	"regexp"
	"strings"
)

// DraftReviewContext carries the evidence a draft was built from so the review
// can reject lessons that should never become persistent skill content.
type DraftReviewContext struct {
	Rule     LearningRecord
	Evidence DraftEvidence
}

var (
	// A negative claim about a tool or feature outlives the incident that
	// produced it and turns into a refusal the agent repeats months later.
	negativeToolClaimPattern = regexp.MustCompile(
		`(?i)\b(?:does not|doesn't|is not|isn't|are not|aren't|cannot|can't|won't|will not)\s+` +
			`(?:work|works|working|function|functioning|support|supports|be used|be available|be called)\b`,
	)
	negativeDoNotWorkPattern = regexp.MustCompile(
		`(?i)\bdo not work\b(?:\s+(?:in|on|with|for|from|as|when|because|properly|correctly|at all)\b|\s*[.,;:!?]|$)`,
	)
	brokenToolPattern = regexp.MustCompile(
		`(?i)\b(?:tool|feature|command|api|provider|model)\b[^.\n]{0,40}\b` +
			`(?:broken|unusable|not supported|unavailable|does not work|doesn't work)\b`,
	)
	incidentRefPattern = regexp.MustCompile(`(?i)\b(?:pr|pull request|issue|ticket|bug)\s*#?\d+\b`)
	datePattern        = regexp.MustCompile(`\b(?:19|20)\d{2}-\d{2}-\d{2}\b|\b\d{1,2}/\d{1,2}/\d{2,4}\b`)
	commitPattern      = regexp.MustCompile(`(?i)\bcommit\s+[0-9a-f]{7,40}\b`)
	oneOffNamePattern  = regexp.MustCompile(
		`(?i)^(?:fix|debug|review|analyze|investigate|pr|issue|ticket)[-_]?(?:pr|issue|ticket)?[-_]?\d+$`,
	)
	sessionNarrationPattern = regexp.MustCompile(
		`(?i)\b(?:this session|this conversation|the user asked|in this task|today's)\b`,
	)
	environmentFailurePattern = regexp.MustCompile(
		`(?i)(?:command not found|no such file or directory|permission denied|missing binary|` +
			`is not installed|not installed|unconfigured|credentials? (?:are|is) not set|` +
			`api key (?:is )?not set|fresh install|post-migration)`,
	)
	remediationPattern = regexp.MustCompile(
		`(?i)\b(?:install|brew|apt(?:-get)?|dnf|pacman|npm (?:install|i)|pnpm add|pip install|` +
			`go install|export |set |configure|add to path|restart)\b`,
	)
	transientErrorPattern = regexp.MustCompile(`(?i)\b(?:transient|temporary|intermittent|flaky)\b`)
	retryPattern          = regexp.MustCompile(`(?i)\b(?:retry|retries|backoff|poll|wait)\b`)
	unresolvedPattern     = regexp.MustCompile(
		`(?i)\b(?:none of the (?:approaches|attempts) worked|nothing worked|` +
			`did not find a working|could not resolve|remained unresolved)\b`,
	)
)

func scanDraftCapturePolicy(draft SkillDraft, reviewCtx DraftReviewContext) []string {
	body := stripFencedCodeBlocks(draft.BodyOrPatch)
	summary := strings.TrimSpace(draft.HumanSummary)
	target := strings.TrimSpace(draft.TargetSkillName)
	prose := strings.Join([]string{
		target,
		summary,
		body,
		strings.Join(draft.IntendedUseCases, "\n"),
		strings.Join(draft.AvoidPatterns, "\n"),
	}, "\n")
	findings := make([]string, 0, 4)

	if oneOffNamePattern.MatchString(target) {
		findings = append(findings, "capture policy: target skill name is a one-off task artifact")
	}
	if incidentRefPattern.MatchString(summary) || datePattern.MatchString(summary) {
		findings = append(findings, "capture policy: summary contains incident metadata")
	}
	if sessionNarrationPattern.MatchString(prose) {
		findings = append(findings, "capture policy: session narration is not a reusable lesson")
	}

	refs := incidentRefPattern.FindAllString(prose, -1)
	dates := datePattern.FindAllString(prose, -1)
	if len(refs) >= 5 || len(dates) >= 3 || commitPattern.MatchString(prose) {
		findings = append(findings, "capture policy: body reads like an incident log")
	}
	if negativeToolClaimPattern.MatchString(body) || negativeDoNotWorkPattern.MatchString(body) ||
		brokenToolPattern.MatchString(body) {
		findings = append(findings, "capture policy: negative claim about a tool or feature")
	}
	if environmentFailurePattern.MatchString(prose) && !remediationPattern.MatchString(prose) {
		findings = append(findings, "capture policy: environment failure captured without its fix")
	}
	if transientErrorPattern.MatchString(body) && !retryPattern.MatchString(body) {
		findings = append(findings, "capture policy: transient failure captured without the retry pattern")
	}
	if unresolvedPattern.MatchString(body) {
		findings = append(findings, "capture policy: unresolved failure presented as guidance")
	}
	if evidenceHasNoSuccess(reviewCtx.Evidence) {
		findings = append(findings, "capture policy: source pattern has no successful evidence")
	}

	return findings
}

func evidenceHasNoSuccess(evidence DraftEvidence) bool {
	if len(evidence.TaskRecords) == 0 {
		return false
	}
	for _, task := range evidence.TaskRecords {
		if task.Success == nil || *task.Success {
			return false
		}
	}
	return true
}

// stripFencedCodeBlocks keeps policy checks on prose. A code sample may
// legitimately contain an error string or a negative comment without turning
// the whole skill into a negative claim.
func stripFencedCodeBlocks(text string) string {
	for {
		start := strings.Index(text, "```")
		if start < 0 {
			return text
		}
		rest := text[start+3:]
		end := strings.Index(rest, "```")
		if end < 0 {
			return text[:start]
		}
		text = text[:start] + rest[end+3:]
	}
}
