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
//   - Well-known token formats and high-entropy machine-generated tokens are
//     detected heuristically, so a leak introduced by code we have not seen
//     yet is still masked.
package redact

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"math"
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

// minPartialSecret is the shortest trailing fragment masked by a writer flush.
// Shorter fragments cannot meaningfully identify a credential and masking them
// would corrupt ordinary text that happens to share a one- or two-byte prefix.
const minPartialSecret = 4

// Writer returns an io.WriteCloser that replaces exact registered credentials
// in a byte stream as it is written. It is meant for data that is persisted
// incrementally (exec spill files, artifact windows) where materializing the
// whole payload to run the filter would defeat the memory bound.
//
// At most one byte less than the longest registered credential is held back, so
// a credential split across Write calls is still detected. Flush/Close write
// that tail and mask a trailing partial credential; Close does not close the
// underlying writer. Values are read from the atomically swapped registry on
// every write, so a config reload applies to an in-flight stream.
func Writer(w io.Writer) io.WriteCloser {
	return &secretWriter{dst: w}
}

type secretWriter struct {
	dst     io.Writer
	pending []byte
	err     error
}

// Write converts the chunk to a string and reuses the string path. io.Copy
// feeds this writer in small chunks, so the transient copy is chunk-sized, not
// artifact-sized.
func (w *secretWriter) Write(p []byte) (int, error) {
	return w.WriteString(string(p))
}

// WriteString implements io.StringWriter so large artifact parts can be
// redacted straight from the source string without a []byte copy.
func (w *secretWriter) WriteString(p string) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if p == "" {
		return 0, nil
	}

	set := registered.Load()
	if len(set.forms) == 0 {
		if err := w.flushPending(); err != nil {
			return 0, err
		}
		n, err := io.WriteString(w.dst, p)
		if err == nil && n != len(p) {
			err = io.ErrShortWrite
		}
		if err != nil {
			w.err = err
			return n, err
		}
		return n, nil
	}

	n := len(p)
	if len(w.pending) > 0 {
		p = string(w.pending) + p
		w.pending = w.pending[:0]
	}
	hold := set.maxLen - 1
	if hold < 0 {
		hold = 0
	}
	if len(p) <= hold {
		w.pending = append(w.pending[:0], p...)
		return n, nil
	}
	cut := set.safeCutString(p, len(p)-hold)
	if cut > 0 {
		if _, err := set.replacer.WriteString(w.dst, p[:cut]); err != nil {
			w.err = err
			return 0, err
		}
	}
	w.pending = append(w.pending[:0], p[cut:]...)
	return n, nil
}

// Flush writes the held-back tail, masking a trailing partial credential.
// Artifact writers call it between non-contiguous head/notice/tail parts;
// Close calls it at the end of the stream.
func (w *secretWriter) Flush() error {
	if w.err != nil {
		return w.err
	}
	if len(w.pending) == 0 {
		return nil
	}
	set := registered.Load()
	if len(set.forms) == 0 {
		return w.flushPending()
	}
	_, err := io.WriteString(w.dst, set.replaceFinal(string(w.pending)))
	w.pending = w.pending[:0]
	w.err = err
	return err
}

func (w *secretWriter) Close() error {
	return w.Flush()
}

func (w *secretWriter) flushPending() error {
	if len(w.pending) == 0 {
		return nil
	}
	n, err := w.dst.Write(w.pending)
	if err == nil && n != len(w.pending) {
		err = io.ErrShortWrite
	}
	w.pending = w.pending[:0]
	if err != nil {
		w.err = err
		return err
	}
	return nil
}

// MaxSecretLen returns the length of the longest registered credential. A
// caller that truncates text can widen a kept window by this many bytes on each
// side, which keeps a credential crossing the cut whole in either window.
func MaxSecretLen() int {
	return registered.Load().maxLen
}

func (s *secretSet) safeCutString(text string, cut int) int {
	for cut > 0 {
		moved := false
		for _, secret := range s.forms {
			for n := min(len(secret)-1, cut); n > 0; n-- {
				if strings.HasSuffix(text[:cut], secret[:n]) {
					cut -= n
					moved = true
					break
				}
			}
			if moved {
				break
			}
		}
		if !moved {
			return cut
		}
	}
	return cut
}

// replaceFinal replaces credentials in a final fragment and masks a trailing
// proper prefix of a registered credential, which would otherwise leak an
// unmatchable fragment when the stream ends mid-secret. Fragments shorter than
// minPartialSecret are left alone: they cannot identify a credential and
// masking them would corrupt ordinary text with a shared one- or two-byte
// prefix.
func (s *secretSet) replaceFinal(p string) string {
	cut := s.safeCutString(p, len(p))
	if len(p)-cut < minPartialSecret {
		return s.replacer.Replace(p)
	}
	return s.replacer.Replace(p[:cut]) + Marker
}

// Text masks registered credentials and credential-looking values in s,
// including key=value assignments, credential headers and URL credentials.
// Those looser rules also match ordinary prose and code, so use it only on
// machine-written text such as logs, errors and event payloads; use Content
// for text that must stay readable as written. High-entropy runs that contain a
// path separator are left alone because logs and error bodies routinely carry
// file paths, and masking one would hide the source of the problem.
func Text(s string) string {
	return maskLines(secrets(s), true, true)
}

// Content masks registered credentials and well-known credential formats in
// text the model wrote or a person reads, such as chat replies and streamed
// updates. It skips the assignment, header and URL rules of Text, which would
// turn `password = getPassword()` in a code block into `password = [FILTERED]`.
// It also leaves high-entropy runs that contain a path separator alone: in chat
// text those are overwhelmingly filesystem paths, and masking them would hide
// the path a user needs. It allocates nothing when there is nothing to mask, so
// streaming paths can call it on every update.
func Content(s string) string {
	return maskLines(secrets(s), false, true)
}

// Formats masks only well-known credential formats and high-entropy tokens.
// It skips registered values and the assignment, header and URL rules of Text,
// which would turn `password = getPassword()` into `password = [FILTERED]`. It
// suits content the model reads and may edit, such as file contents.
func Formats(s string) string {
	return maskLines(s, false, false)
}

// maskLines masks s one line at a time, because the rules assume a single
// line. keepPaths leaves high-entropy runs that contain a path separator alone,
// for human-readable text such as chat where a path is more likely than a
// credential. It copies only when a line changes, so text with nothing to mask
// costs no allocation.
func maskLines(s string, loose, keepPaths bool) string {
	var out strings.Builder
	copied := 0 // s[:copied] is already in out
	for start := 0; start <= len(s); {
		end := len(s)
		if i := strings.IndexByte(s[start:], '\n'); i >= 0 {
			end = start + i
		}
		if masked := line(s[start:end], loose, keepPaths); masked != s[start:end] {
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
// Formats leaves them out.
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

// highEntropyRunPattern matches candidate machine-generated tokens: runs of
// token characters at least as long as the smallest minimum length below
// (secretHintMinLength and opaqueMinLength, both 32). Shorter runs can never
// be masked, so the repetition count must not exceed that smallest length.
var highEntropyRunPattern = regexp.MustCompile(`[A-Za-z0-9+/=_-]{32,}`)

// highEntropyURLPattern is the same rule without "/". A URL path is full of
// slashes, and letting the run span them joined a normal article URL into one
// high-entropy token and replaced the path with [FILTERED]. Token-like values
// outside URL-bearing lines keep the standard base64 alphabet.
var highEntropyURLPattern = regexp.MustCompile(`[A-Za-z0-9+=_-]{32,}`)

const (
	// A machine-generated token is masked when it is long and random enough.
	// The thresholds are calibrated so ordinary code identifiers and prose
	// stay intact.
	opaqueMinEntropy = 4.5
	opaqueMinLength  = 32
)

// line masks credential-looking values in a single line. The loose rules
// (assignments, headers, URL credentials) only run when loose is set.
func line(text string, loose, keepPaths bool) string {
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
	return redactHighEntropyRuns(text, keepPaths)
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

func redactHighEntropyRuns(line string, keepPaths bool) string {
	// Every maskable token mixes letters and digits, so a line without any
	// digit can skip both the regexp and its copy.
	if !hasDigit(line) {
		return line
	}
	pattern := highEntropyRunPattern
	if strings.Contains(line, "://") || strings.Contains(line, "www.") {
		pattern = highEntropyURLPattern
	}
	if !pattern.MatchString(line) {
		return line
	}
	return maskOpaqueRuns(line, pattern, keepPaths)
}

func maskOpaqueRuns(line string, pattern *regexp.Regexp, keepPaths bool) string {
	return pattern.ReplaceAllStringFunc(line, func(token string) string {
		// A session key at the end of the run is an identifier, not a
		// credential. Judge only what precedes it, so "session_key=sk_v1_<hex>"
		// does not get masked as one opaque 80-character token.
		candidate, sessionKey := token, ""
		if i := strings.Index(token, sessionKeyPrefix); i >= 0 && isSessionKey(token[i:]) {
			candidate, sessionKey = token[:i], token[i:]
		}
		if len(candidate) < opaqueMinLength {
			return token
		}
		if keepPaths && strings.ContainsAny(candidate, `/\`) {
			// In chat text a long token with a path separator is a
			// filesystem path, not a credential; masking it would hide the
			// path the user needs. Exact registered values and known token
			// formats above still apply.
			return token
		}
		if isHexToken(candidate) || !hasLetterAndDigit(candidate) {
			// Hex hashes and pure letter or digit runs are far more likely
			// to be commit ids, checksums or identifiers than credentials,
			// even on a line that mentions a secret-like word.
			return token
		}
		if shannonEntropy(candidate) < opaqueMinEntropy {
			return token
		}
		return Marker + sessionKey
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

func hasDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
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
