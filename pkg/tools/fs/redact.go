package fstools

import (
	"math"
	"regexp"
	"strings"
)

// redactedMarker is the placeholder used by the pipeline-wide sensitive data
// filter (see docs/security/sensitive_data_filtering.md); search results use
// the same marker for consistency.
const redactedMarker = "[FILTERED]"

// secretPattern is a well-known credential format. Every match contains one
// of lits, so a plain substring test lets most lines skip the regexp: the
// patterns start with \b, which leaves Go's regexp without a literal prefix to
// search for and makes each one scan the whole line.
type secretPattern struct {
	re   *regexp.Regexp
	lits []string
	// fold compares lits case-insensitively; lits must then be lowercase
	// ASCII words.
	fold bool
}

func (p secretPattern) mayMatch(line string) bool {
	for _, lit := range p.lits {
		if p.fold && containsFold(line, lit) || !p.fold && strings.Contains(line, lit) {
			return true
		}
	}
	return false
}

// containsFold reports whether s contains lit, a lowercase ASCII word,
// ignoring case. It only compares at positions whose byte can start lit.
func containsFold(s, lit string) bool {
	for i := 0; i+len(lit) <= len(s); i++ {
		if s[i]|0x20 == lit[0] && strings.EqualFold(s[i:i+len(lit)], lit) {
			return true
		}
	}
	return false
}

// secretPatterns match well-known credential formats with high
// confidence, so they are always masked.
var secretPatterns = []secretPattern{
	// Authorization: Bearer <token>
	{regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9\-._~+/]{16,}=*`), []string{"bearer"}, true},
	// JSON Web Tokens: three dot-separated base64url segments starting with eyJ.
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), []string{"eyJ"}, false},
	// OpenAI / Stripe style keys: sk-..., sk_..., rk-..., rk_...
	{regexp.MustCompile(`\b(?:sk|rk)[-_][A-Za-z0-9_-]{16,}`), []string{"sk-", "sk_", "rk-", "rk_"}, false},
	// GitHub tokens: ghp_..., gho_..., ghu_..., ghs_..., ghr_..., github_pat_...
	{
		regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})`),
		[]string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"},
		false,
	},
	// AWS access key IDs.
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), []string{"AKIA", "ASIA"}, false},
	// Slack tokens: xoxb-..., xoxa-, xoxp-, xoxr-, xoxs-...
	{regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`), []string{"xox"}, false},
	// Google API keys.
	{regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`), []string{"AIza"}, false},
}

// highEntropyRunPattern matches candidate machine-generated tokens: runs of
// token characters at least as long as the smallest minimum length below
// (secretHintMinLength and opaqueMinLength, both 32). Shorter runs can never
// be masked, so the repetition count must not exceed that smallest length.
var highEntropyRunPattern = regexp.MustCompile(`[A-Za-z0-9+/=_-]{32,}`)

// highEntropyURLPattern is the same rule without "/". A URL path is full of
// slashes, and letting the run span them joined a normal CNBC article URL into
// one high-entropy token and replaced the path with [FILTERED]. Token-like
// values outside URL-bearing lines keep the standard base64 alphabet.
var highEntropyURLPattern = regexp.MustCompile(`[A-Za-z0-9+=_-]{32,}`)

// secretHintPattern detects a secret-like identifier on the line
// (api_key, token, password, ...), which lowers the entropy threshold: on a
// line that talks about a key, a shorter or slightly less random token is
// worth masking.
var secretHintPattern = regexp.MustCompile(
	`(?i)(?:^|[^A-Za-z0-9])(?:apikey|key|token|secret|password|passwd|credential|auth|bearer|signature|private)(?:$|[^A-Za-z0-9])`,
)

const (
	// Entropy thresholds in bits per character and minimum token lengths
	// for the generic high-entropy rule, calibrated so that ordinary code
	// identifiers and prose stay intact. Hinted thresholds apply on lines
	// that mention a secret-like identifier; they stay high enough that
	// names such as token_refresh_interval_seconds are not masked.
	secretHintMinEntropy = 4.25
	secretHintMinLength  = 32
	opaqueMinEntropy     = 4.75
	opaqueMinLength      = 32
)

// RedactSecrets masks credential-looking values in text that is about to be
// rendered to the model. It is the exported entry point for callers outside
// the filesystem tools (for example the context summarizer), which build
// model-facing text from history rather than from a file read.
func RedactSecrets(text string) string {
	return redactSecrets(text)
}

// redactSecrets masks credential-looking values in content rendered to the
// model (search results and file reads), so that secrets found in files do not
// reach the model even when they are not part of the configured sensitive
// values covered by the pipeline filter. Well-known token formats are always masked; other tokens are masked
// when they look machine-generated (long and high-entropy, and not a plain
// hex hash such as a commit id or checksum).
func redactSecrets(text string) string {
	if !strings.Contains(text, "\n") {
		return redactSecretLine(text)
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = redactSecretLine(line)
	}
	return strings.Join(lines, "\n")
}

// redactSecretLine masks credential-looking values in a single line.
func redactSecretLine(line string) string {
	for _, p := range secretPatterns {
		if p.mayMatch(line) {
			line = p.re.ReplaceAllString(line, redactedMarker)
		}
	}
	return redactHighEntropyRuns(line)
}

func redactHighEntropyRuns(line string) string {
	// A URL line is scanned without "/" so its path is not one candidate run.
	pattern := highEntropyRunPattern
	if strings.Contains(line, "://") || strings.Contains(line, "www.") {
		pattern = highEntropyURLPattern
	}
	// The hint regexp is costly and most lines hold no candidate run, so it
	// runs lazily, once, on the first candidate.
	var hinted, hintChecked bool
	return pattern.ReplaceAllStringFunc(line, func(token string) string {
		minEntropy, minLength := opaqueMinEntropy, opaqueMinLength
		if !hintChecked {
			hinted, hintChecked = secretHintPattern.MatchString(line), true
		}
		if hinted {
			minEntropy, minLength = secretHintMinEntropy, secretHintMinLength
		}
		if len(token) < minLength {
			return token
		}
		if isHexToken(token) || !hasLetterAndDigit(token) {
			// Hex hashes and pure letter or digit runs are far more likely
			// to be commit ids, checksums or identifiers than credentials,
			// even on a line that mentions a secret-like word.
			return token
		}
		if shannonEntropy(token) < minEntropy {
			return token
		}
		return redactedMarker
	})
}

func shannonEntropy(s string) float64 {
	if s == "" {
		return 0
	}
	var counts [256]int
	for i := 0; i < len(s); i++ {
		counts[s[i]]++
	}
	total := float64(len(s))
	var entropy float64
	for _, count := range counts {
		if count == 0 {
			continue
		}
		p := float64(count) / total
		entropy -= p * math.Log2(p)
	}
	return entropy
}

func isHexToken(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return s != ""
}

func hasLetterAndDigit(s string) bool {
	var letter, digit bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			digit = true
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
			letter = true
		}
	}
	return letter && digit
}
