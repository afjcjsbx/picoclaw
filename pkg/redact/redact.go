// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

// Package redact masks credential-looking values in text that may reach logs,
// runtime events, or user-facing channels.
//
// Two layers work together:
//
//   - Exact values registered with SetSecrets are always replaced, regardless
//     of their format. Runtime registrations come from the loaded config, so
//     provider keys and channel tokens are masked even when they look like
//     ordinary identifiers.
//   - Well-known token formats, credential assignments, auth headers and URL
//     credentials are detected heuristically, so common leaks are masked even
//     when the value was not registered.
package redact

import (
	"crypto/sha256"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
)

// Marker is the placeholder substituted for masked values.
const Marker = "[FILTERED]"

// secretSet holds the exact credential values registered for the running
// process. It is replaced atomically on config load/reload, so log calls only
// pay for an atomic load plus, when configured, one linear replacement pass.
type secretSet struct {
	replacer *strings.Replacer
	// forms are the strings the replacer looks for, kept so secrets can tell
	// with allocation-free substring scans whether the replacer has any work.
	forms []string
	// maxLen is the longest form, used to size the streaming writer's carry
	// buffer. It is zero when no credentials are registered.
	maxLen int
}

var registered atomic.Pointer[secretSet]

func init() {
	registered.Store(&secretSet{replacer: strings.NewReplacer()})
}

// SetSecrets replaces the registered exact credential values. Empty and very
// short values are ignored: they would mask ordinary text without protecting
// anything meaningful.
//
// Each value is also registered in its JSON-escaped form, so a credential that
// contains `&`, `<`, `>`, `"` or `\` is still masked in text that was marshaled
// to JSON, such as composite log fields.
func SetSecrets(values []string) {
	cleaned := normalizeSecrets(values)
	forms := make([]string, 0, len(cleaned)*2)
	forms = append(forms, cleaned...)
	for _, value := range cleaned {
		if escaped := jsonEscaped(value); escaped != value {
			forms = append(forms, escaped)
		}
	}
	// Replacer picks the first matching pattern. Sorting longest first keeps
	// a registered key that contains another registered value intact.
	sort.Slice(forms, func(i, j int) bool {
		if len(forms[i]) != len(forms[j]) {
			return len(forms[i]) > len(forms[j])
		}
		return forms[i] < forms[j]
	})
	pairs := make([]string, 0, len(forms)*2)
	maxLen := 0
	for _, form := range forms {
		pairs = append(pairs, form, Marker)
		if len(form) > maxLen {
			maxLen = len(form)
		}
	}
	registered.Store(&secretSet{
		replacer: strings.NewReplacer(pairs...),
		forms:    forms,
		maxLen:   maxLen,
	})
}

// jsonEscaped returns s as it appears inside a JSON string literal.
func jsonEscaped(s string) string {
	b, err := json.Marshal(s)
	if err != nil || len(b) < 2 {
		return s
	}
	return string(b[1 : len(b)-1])
}

func normalizeSecrets(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	cleaned := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		// A three-character secret cannot be protected meaningfully and
		// would corrupt unrelated text.
		if len(value) <= 3 {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		cleaned = append(cleaned, value)
	}
	return cleaned
}

// secrets replaces only the exact credential values registered with
// SetSecrets, leaving heuristic detection off.
func secrets(s string) string {
	if s == "" {
		return s
	}
	set := registered.Load()
	// strings.Replacer copies its input even when nothing matches, which costs
	// about two bytes of garbage per byte of text on every streamed update.
	// Substring scans allocate nothing, so only hand over text that has a hit.
	for _, form := range set.forms {
		if strings.Contains(s, form) {
			return set.replacer.Replace(s)
		}
	}
	return s
}

// Text masks registered credentials and credential-looking values in s,
// including key=value assignments, credential headers and URL credentials.
// Those looser rules also match ordinary prose and code, so use it only on
// machine-written text such as logs, errors and event payloads; use Content
// for text that must stay readable as written.
func Text(s string) string {
	return maskLines(secrets(s), true)
}

// Content masks registered credentials and well-known credential formats in
// text the model wrote or a person reads, such as chat replies and streamed
// updates. It skips the assignment, header and URL rules of Text, which would
// turn `password = getPassword()` in a code block into `password = [FILTERED]`.
// It allocates nothing when there is nothing to mask, so streaming paths can
// call it on every update.
func Content(s string) string {
	return maskLines(secrets(s), false)
}

// maskLines masks s one line at a time, because the rules assume a single
// line. It copies only when a line changes, so text with nothing to mask costs
// no allocation.
func maskLines(s string, loose bool) string {
	var out strings.Builder
	copied := 0 // s[:copied] is already in out
	for start := 0; start <= len(s); {
		end := len(s)
		if i := strings.IndexByte(s[start:], '\n'); i >= 0 {
			end = start + i
		}
		if masked := line(s[start:end], loose); masked != s[start:end] {
			out.WriteString(s[copied:start])
			out.WriteString(masked)
			copied = end
		}
		start = end + 1
	}
	if copied == 0 && out.Len() == 0 {
		return s
	}
	out.WriteString(s[copied:])
	return out.String()
}

// secretPattern is a well-known credential format with an optional capture
// group that keeps the key name and masks only the value. keep carves known
// non-secrets out of a format that the regexp alone cannot exclude (RE2 has no
// lookahead).
type secretPattern struct {
	re          *regexp.Regexp
	replacement string
	keep        func(match string) bool
}

// secretPatterns match well-known credential formats with high
// confidence, so they are always masked.
var secretPatterns = []secretPattern{
	// Authorization: Bearer <token>
	{re: regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9\-._~+/]{16,}=*`)},
	// JSON Web Tokens: three dot-separated base64url segments starting with eyJ.
	{re: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)},
	// OpenAI / Stripe style keys: sk-..., sk_..., rk-..., rk_...
	{re: regexp.MustCompile(`\b(?:sk|rk)[-_][A-Za-z0-9_-]{16,}`), keep: isSessionKey},
	// GitHub tokens: ghp_..., gho_..., ghu_..., ghs_..., ghr_..., github_pat_...
	{re: regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})`)},
	// AWS access key IDs.
	{re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	// Slack tokens: xoxb-..., xoxa-, xoxp-, xoxr-, xoxs-...
	{re: regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`)},
	// Google API keys.
	{re: regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	// OpenCode Go keys and similar vendor-prefixed credentials.
	{re: regexp.MustCompile(`\b[a-z]{2,8}_sk_[A-Za-z0-9_-]{16,}`)},
}

// loosePatterns match credential-looking assignments and headers. They are
// useful on logs and error text but also hit ordinary prose and source code, so
// Content leaves them out.
var loosePatterns = []secretPattern{
	// Basic and Token authorization schemes, which the Bearer rule misses.
	{
		re:          regexp.MustCompile(`(?i)(\b(?:basic|token)\s+)[A-Za-z0-9+/=_-]{16,}`),
		replacement: "${1}" + Marker,
	},
	// Explicit credential headers with values too short for the entropy rule.
	{
		re: regexp.MustCompile(
			`(?i)(\b(?:x-api-key|x-goog-api-key|api-key|x-auth-token)\s*:\s*)[A-Za-z0-9._~+/=-]{8,}`,
		),
		replacement: "${1}" + Marker,
	},
	// key=value / key: value assignments in JSON, env files and error bodies.
	{
		re: regexp.MustCompile(
			`(?i)(\b[a-z0-9_-]*(?:api[_-]?key|apikey|access[_-]?token|auth[_-]?token|token|client[_-]?secret|` +
				`password|passwd|secret)\s*["']?\s*[=:]\s*["']?)([^\s"'&,;]{8,})`,
		),
		replacement: "${1}" + Marker,
	},
}

// basicAuthURLPattern masks the password in scheme://user:password@host URLs,
// which transport errors often print in full.
var basicAuthURLPattern = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://[^/\s:@]+:)([^/\s@]+)(@)`)

// sensitiveQueryParamPattern masks credentials carried in URL query strings,
// where the value may be short or not high-entropy (for example a signed URL).
var sensitiveQueryParamPattern = regexp.MustCompile(
	`(?i)([?&](?:api[_-]?key|apikey|key|token|access[_-]?token|refresh[_-]?token|` +
		`id[_-]?token|auth|authorization|password|passwd|secret|client[_-]?secret|` +
		`credential|sig|signature|code|awsaccesskeyid|x-amz-signature|x-amz-credential|` +
		`x-amz-security-token)=)([^&\s"'#]+)`,
)

// line masks credential-looking values in a single line. The loose rules
// (assignments, headers, URL credentials) only run when loose is set.
func line(text string, loose bool) string {
	text = applyPatterns(text, secretPatterns)
	if loose {
		text = applyPatterns(text, loosePatterns)
		// regexp.ReplaceAllString copies its input even without a match, so
		// these rules need the same cheap prefilter as the pattern lists.
		if strings.ContainsAny(text, "?&") && strings.Contains(text, "=") {
			text = sensitiveQueryParamPattern.ReplaceAllString(text, "${1}"+Marker)
		}
		if strings.Contains(text, "://") && strings.Contains(text, "@") {
			text = basicAuthURLPattern.ReplaceAllString(text, "${1}"+Marker+"${3}")
		}
	}
	return text
}

func applyPatterns(text string, patterns []secretPattern) string {
	for _, p := range patterns {
		if !p.re.MatchString(text) {
			continue
		}
		if p.keep != nil {
			text = p.re.ReplaceAllStringFunc(text, func(match string) string {
				if p.keep(match) {
					return match
				}
				return Marker
			})
			continue
		}
		replacement := p.replacement
		if replacement == "" {
			replacement = Marker
		}
		text = p.re.ReplaceAllString(text, replacement)
	}
	return text
}

// sessionKeyPrefix starts every canonical session key: "sk_v1_" followed by the
// 64 hex digits of a SHA-256 (see pkg/session).
const sessionKeyPrefix = "sk_v1_"

// isSessionKey reports whether s is exactly a canonical session key. Session
// keys are opaque identifiers derived from public routing data, not
// credentials, but their "sk_" prefix matches the API-key format. Masking them
// blanks the session_key field of log lines and makes sessions impossible to
// follow.
func isSessionKey(s string) bool {
	return len(s) == len(sessionKeyPrefix)+sha256.Size*2 &&
		strings.HasPrefix(s, sessionKeyPrefix) &&
		isHexToken(s[len(sessionKeyPrefix):])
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
