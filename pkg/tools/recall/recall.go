// Package recalltools implements session_search and session_history: read-only
// recall over the past session transcripts of one agent. They exist for the
// legacy context manager, whose compaction deletes the summarized part of a
// session; seahorse has short_grep for the same purpose.
//
// Everything is streamed: a session file is read one line at a time, one
// message is decoded at a time, and no index or background work exists.
package recalltools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/memory"
	"github.com/afjcjsbx/picoclaw/pkg/redact"
	"github.com/afjcjsbx/picoclaw/pkg/security"
	sessionpkg "github.com/afjcjsbx/picoclaw/pkg/session"
	"github.com/afjcjsbx/picoclaw/pkg/textutil"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

const (
	// scanDeadline bounds one call, enumeration included. A search that matches
	// nothing reads every session, so the worst case needs a ceiling.
	scanDeadline = 3 * time.Second
	// cancelEvery is how many lines pass between context checks in a stream.
	cancelEvery = 64
	// maxScanBytes caps the bytes one call reads, so the cost does not depend
	// on how fast the machine is.
	maxScanBytes = 64 << 20
	// maxDecodeBytes is the longest line that is decoded. A longer line still
	// takes its ordinal but is never emitted.
	maxDecodeBytes = 1 << 20
	// pageBytes is the static cap of a result, lowered by the model's budget.
	pageBytes = 16 << 10
	// refLen is the length of a session ref in hex characters. 16 hex chars
	// (64 bits) keep the birthday collision bound in the billions instead of
	// tens of thousands.
	refLen = 16

	snippetRadius = 80
	titleRunes    = 80
	// titleScanBytes bounds the head read while looking for the first user
	// message. A session whose first user message is later gets an empty title
	// instead of an unbounded read.
	titleScanBytes = 64 << 10
	timeLayout     = "2006-01-02 15:04"
)

// toolLinePrefix starts every persisted tool message: Role is the first
// marshaled field of providers.Message. A line without it is decoded
// normally, so a different layout can only make a scan slower, never wrong.
var toolLinePrefix = []byte(`{"role":"tool"`)

var errScanBudget = errors.New("scan budget exhausted")

// visibilityMode is how much of the agent's transcript history a caller may
// read.
type visibilityMode int

const (
	// visibilityChat is the default and the only mode that isolates users:
	// a call sees only sessions of the caller's account and chat.
	visibilityChat visibilityMode = iota
	// visibilityChannel sees every chat of the caller's channel, including
	// other users' chats. It is opt-in.
	visibilityChannel
	// visibilityAgent sees every session of the agent. It is opt-in and is
	// only safe for a trusted single-user deployment.
	visibilityAgent
)

// store is the read side shared by both tools: one agent's sessions directory
// plus the visibility rule.
type store struct {
	dir             string
	visibility      visibilityMode
	promptInjection config.PromptInjectionConfig
}

// newStore builds a store over dir. "chat" (default and the safest fallback)
// restricts a call to its own account and chat, "channel" to its own channel,
// and "agent" to every session of the agent. An unknown value behaves like
// "chat", so a typo narrows access instead of widening it.
func newStore(dir, visibility string) *store {
	mode := visibilityChat
	switch strings.ToLower(strings.TrimSpace(visibility)) {
	case config.SessionVisibilityAgent:
		mode = visibilityAgent
	case config.SessionVisibilityChannel:
		mode = visibilityChannel
	}
	return &store{dir: dir, visibility: mode}
}

// check rejects callers that must not read transcripts. The a2a channel serves
// untrusted remote peers; sub-turns inherit the channel of their parent turn.
func (s *store) check(ctx context.Context) error {
	// Normalize before comparing: a caller that uppercases or pads the
	// channel must not bypass the untrusted-peer deny.
	if normalizeScopeValue(toolshared.ToolChannel(ctx)) == normalizeScopeValue(config.ChannelA2A) {
		return errors.New("session recall is not available on the a2a channel")
	}
	return nil
}

func (s *store) allowed(ctx context.Context, scope sessionpkg.SessionScope) bool {
	if s.visibility == visibilityAgent {
		return true
	}
	if s.visibility == visibilityChannel {
		channel := normalizeScopeValue(toolshared.ToolChannel(ctx))
		return channel != "" && normalizeScopeValue(scope.Channel) == channel
	}
	// The caller's structured scope is the only trustworthy source of the
	// account and chat. A direct call without one is denied rather than
	// widened to another user's sessions.
	caller := toolshared.ToolSessionScope(ctx)
	if caller == nil {
		return false
	}
	channel := normalizeScopeValue(caller.Channel)
	chat := normalizeScopeValue(caller.Values["chat"])
	if channel == "" || chat == "" {
		return false
	}
	if caller.AgentID != "" && scope.AgentID != "" && caller.AgentID != scope.AgentID {
		return false
	}
	return normalizeScopeValue(scope.Channel) == channel &&
		scope.Account == caller.Account &&
		normalizeScopeValue(scope.Values["chat"]) == chat
}

// normalizeScopeValue makes channel/chat comparisons tolerant of accidental
// whitespace and case differences without widening the scope.
func normalizeScopeValue(v string) string {
	return strings.ToLower(strings.TrimSpace(v))
}

// session is one readable session, small enough to keep thousands in memory.
type session struct {
	stem, key, ref, channel string
	updated                 time.Time
	skip, count             int
	summary                 string // snippet of a summary match, search only
}

func (s *store) path(se session) string { return filepath.Join(s.dir, se.stem+".jsonl") }

func refOf(stem string) string {
	sum := sha256.Sum256([]byte(stem))
	return hex.EncodeToString(sum[:refLen/2])
}

func scopeOf(raw json.RawMessage) sessionpkg.SessionScope {
	var scope sessionpkg.SessionScope
	_ = json.Unmarshal(raw, &scope)
	return scope
}

func newSession(dir, stem string, meta memory.SessionMeta, channel string) session {
	updated := meta.UpdatedAt
	if updated.IsZero() {
		if info, err := os.Stat(filepath.Join(dir, stem+".jsonl")); err == nil {
			updated = info.ModTime()
		}
	}
	return session{
		stem:    stem,
		key:     meta.Key,
		ref:     refOf(stem),
		channel: channel,
		updated: updated,
		skip:    meta.Skip,
		count:   max(meta.Count-meta.Skip, 0),
	}
}

type listOpts struct {
	cutoff time.Time // zero = no age limit
	cur    string    // current session key, excluded
	match  *terms    // when set, the summary is matched while the meta is read
}

// list returns the sessions a search may read, newest first. The current
// session is excluded (everything it retains is already in the prompt), and so
// are alias shadows: a legacy-keyed file that promotion copied into its
// canonical session and left behind.
//
// ponytail: every meta is read once per call (O(sessions)). Upgrade path: sort
// by DirEntry.Info().ModTime() and read metas lazily.
func (s *store) list(ctx context.Context, o listOpts) ([]session, error) {
	var out []session
	aliased := map[string]struct{}{}
	err := memory.EachSessionMeta(s.dir, func(stem string, meta memory.SessionMeta) bool {
		if ctx.Err() != nil {
			return false
		}
		scope := scopeOf(meta.Scope)
		if !s.allowed(ctx, scope) {
			return true
		}
		// Only a visible session may shadow its legacy alias. Collecting
		// aliases from hidden sessions would let one channel's stale metadata
		// hide another channel's live session.
		for _, alias := range meta.Aliases {
			aliased[alias] = struct{}{}
		}
		if o.cur != "" && (meta.Key == o.cur || slices.Contains(meta.Aliases, o.cur)) {
			return true
		}
		se := newSession(s.dir, stem, meta, scope.Channel)
		if !o.cutoff.IsZero() && se.updated.Before(o.cutoff) {
			return true
		}
		if o.match != nil {
			se.summary = o.match.snippet(meta.Summary)
		}
		out = append(out, se)
		return true
	})
	if err != nil {
		return nil, err
	}
	out = slices.DeleteFunc(out, func(se session) bool {
		_, shadow := aliased[se.key]
		return shadow
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].updated.Equal(out[j].updated) {
			return out[i].stem < out[j].stem
		}
		return out[i].updated.After(out[j].updated)
	})
	return out, ctx.Err()
}

// resolve maps a ref to a readable session by hashing the directory listing:
// no state is kept, and no path is ever built from model input.
func (s *store) resolve(ctx context.Context, ref string) (session, memory.SessionMeta, error) {
	ref = strings.ToLower(strings.TrimSpace(ref))
	unknown := fmt.Errorf("unknown session %q: use a ref from session_search", ref)
	if err := ctx.Err(); err != nil {
		return session{}, memory.SessionMeta{}, err
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return session{}, memory.SessionMeta{}, unknown
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return session{}, memory.SessionMeta{}, ctxErr
	}
	var stems []string
	for i, entry := range entries {
		if i%cancelEvery == 0 && ctx.Err() != nil {
			return session{}, memory.SessionMeta{}, ctx.Err()
		}
		if stem, ok := strings.CutSuffix(entry.Name(), ".meta.json"); ok && refOf(stem) == ref {
			stems = append(stems, stem)
		}
	}
	if len(stems) > 1 {
		return session{}, memory.SessionMeta{}, fmt.Errorf("session ref %q is ambiguous", ref)
	}
	if len(stems) == 0 {
		return session{}, memory.SessionMeta{}, unknown
	}
	metaPath := filepath.Join(s.dir, stems[0]+".meta.json")
	if info, statErr := os.Stat(metaPath); statErr == nil && info.Size() > memory.MaxSessionMetaBytes {
		return session{}, memory.SessionMeta{}, unknown
	}
	data, err := os.ReadFile(metaPath)
	var meta memory.SessionMeta
	if err != nil || len(data) > memory.MaxSessionMetaBytes || json.Unmarshal(data, &meta) != nil {
		return session{}, memory.SessionMeta{}, unknown
	}
	scope := scopeOf(meta.Scope)
	if !s.allowed(ctx, scope) {
		// A session hidden by visibility looks the same as a missing one.
		return session{}, memory.SessionMeta{}, unknown
	}
	return newSession(s.dir, stems[0], meta, scope.Channel), meta, nil
}

// message is the part of a persisted providers.Message that history renders.
type message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	CreatedAt  *time.Time `json:"created_at"`
	ToolCallID string     `json:"tool_call_id"`
	Media      []string   `json:"media"`
	ToolCalls  []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

// textMessage is all that search needs; skipping tool_calls keeps large
// write_file arguments from being allocated.
type textMessage struct {
	Role      string     `json:"role"`
	Content   string     `json:"content"`
	CreatedAt *time.Time `json:"created_at"`
}

// title is the first user message of a session, read from the head of the file.
func (s *store) title(ctx context.Context, se session) string {
	title := ""
	budget := int64(titleScanBytes)
	_, _ = memory.EachSessionLine(s.path(se), se.skip, func(i int, line []byte) bool {
		if scanGuard(ctx, i, len(line), &budget) != nil {
			return false
		}
		if bytes.HasPrefix(line, toolLinePrefix) || len(line) > maxDecodeBytes {
			return true
		}
		var m textMessage
		if json.Unmarshal(line, &m) != nil || m.Role != "user" || strings.TrimSpace(m.Content) == "" {
			return true
		}
		title = flatten(textutil.TruncateRunes(strings.TrimSpace(redact.Content(m.Content)), titleRunes))
		return false
	})
	return title
}

// scanGuard enforces the byte budget and the deadline on every line.
func scanGuard(ctx context.Context, i, n int, budget *int64) error {
	if *budget -= int64(n); *budget < 0 {
		return errScanBudget
	}
	if i%cancelEvery == 0 {
		return ctx.Err()
	}
	return nil
}

// sessionLine renders the one-line description of a session.
func (s *store) sessionLine(ctx context.Context, se session) string {
	channel := se.channel
	if channel == "" {
		channel = "-"
	}
	return fmt.Sprintf("[%s] %s %q %q ~%d msgs",
		se.ref, se.updated.UTC().Format(timeLayout), channel, s.title(ctx, se), se.count)
}

// terms are the keywords of a query. Every term must occur in a message.
type terms struct {
	raw   []string
	lower [][]rune
}

const (
	maxQueryBytes = 256
	maxTerms      = 6
	minTermRunes  = 2
)

// singleRuneKeyword reports whether a one-rune term is a meaningful keyword.
// Scripts written without spaces between words use one character as a word;
// requiring two of them would reject queries such as 猫 or あ.
func singleRuneKeyword(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul,
		unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

func parseTerms(query string) (*terms, error) {
	if len(query) > maxQueryBytes {
		return nil, fmt.Errorf("query is too long (max %d bytes)", maxQueryBytes)
	}
	words := strings.Fields(query)
	if len(words) > maxTerms {
		return nil, fmt.Errorf("too many keywords (max %d)", maxTerms)
	}
	t := &terms{}
	for _, word := range words {
		folded, lower := textutil.FoldQuery(word)
		if len(lower) < minTermRunes && !(len(lower) == 1 && singleRuneKeyword(lower[0])) {
			return nil, fmt.Errorf("keyword %q is too short (min %d characters)", folded, minTermRunes)
		}
		t.raw = append(t.raw, folded)
		t.lower = append(t.lower, lower)
	}
	return t, nil
}

// find returns the byte offset of the first term when every term occurs in
// content, or -1.
func (t *terms) find(content string) int {
	content = textutil.Normalize(content)
	first := -1
	for i, word := range t.raw {
		at := textutil.IndexFold(content, word, t.lower[i])
		if at < 0 {
			return -1
		}
		if i == 0 {
			first = at
		}
	}
	return first
}

// snippet returns a redacted window around the first term when every term
// occurs in content, else "". Matching runs on the raw text; the window is cut
// from the redacted text, and a match that redaction removed is dropped, so a
// secret split by the window edge is never shown.
func (t *terms) snippet(content string) string {
	content = textutil.Normalize(content)
	if t.find(content) < 0 {
		return ""
	}
	text := redact.Content(content)
	at := t.find(text)
	if at < 0 {
		return ""
	}
	head := textutil.RuneSuffix(text[:at], snippetRadius)
	rest := text[at:]
	tail := textutil.RunePrefix(rest, len(t.lower[0])+snippetRadius)
	var b strings.Builder
	if len(head) < at {
		b.WriteString("…")
	}
	b.WriteString(head)
	b.WriteString(tail)
	if len(tail) < len(rest) {
		b.WriteString("…")
	}
	return flatten(b.String())
}

var flatReplacer = strings.NewReplacer(
	"\n", " ", "\r", " ", "\t", " ", "\u2028", " ", "\u2029", " ",
)

// flatten returns s with line breaks replaced by spaces, for one-line fields.
func flatten(s string) string {
	return flatReplacer.Replace(s)
}

var continuationReplacer = strings.NewReplacer(
	"\r\n", "\n", "\r", "\n", "\u2028", "\n", "\u2029", "\n",
)

// indentContinuation keeps every continuation line inside the entry it belongs
// to, so quoted content cannot forge a "#N role ..." row at the start of a line.
func indentContinuation(s string) string {
	return strings.ReplaceAll(continuationReplacer.Replace(s), "\n", "\n    ")
}

// clip redacts s and keeps its head and tail within maxChars runes. Redaction
// comes first so a secret cut by the clip is still masked.
func clip(s string, maxChars int) string {
	out, _ := textutil.TruncateHeadTail(redact.Content(s), maxChars, " […] ")
	return out
}

// stamp renders a message time; a missing one renders as "-".
func stamp(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "-"
	}
	return t.UTC().Format(timeLayout)
}

// pageLimit is the byte cap of one result: the static cap, lowered by the
// model's per-result budget (the pattern search_files uses).
func pageLimit(ctx context.Context) int {
	limit := int64(pageBytes)
	if budget, ok := toolshared.ToolResultBudgetFromContext(ctx); ok && budget > 0 {
		limit = toolshared.ReadPageBytes(budget, limit)
	}
	return int(limit)
}

// done is the result of a recall tool: bounded by pageLimit, so it is
// self-paged and never spilled to an artifact.
func (s *store) done(text string) *toolshared.ToolResult {
	if s != nil {
		pi := s.promptInjection
		if pi.Enabled && pi.WrapRecall {
			if pi.LogSuspicious {
				if hits := security.DetectSuspiciousPatterns(text); len(hits) > 0 {
					logger.WarnCF("security", "suspicious pattern in recall content", map[string]any{
						"source": security.SourceRecall, "patterns": hits,
					})
				}
			}
			text = security.TruncateSanitizedExternalContent(text, pi.MaxWrappedChars)
			text = security.WrapSanitizedExternalContent(text, security.WrapOptions{
				Source: security.SourceRecall, IncludeWarning: true,
			})
		}
	}
	res := toolshared.NewToolResult(text)
	res.SelfPaged = true
	return res
}

// intArg reads an optional integer argument and clamps it to [lo, hi]; an
// absent or null argument is def.
func intArg(args map[string]any, key string, def, lo, hi int) (int, error) {
	if raw, ok := args[key]; ok && raw == nil {
		return def, nil
	}
	v, err := toolshared.Int64Arg(args, key, int64(def))
	if err != nil {
		return 0, err
	}
	return int(min(max(v, int64(lo)), int64(hi))), nil
}

// stringArg reads an optional string argument. A present non-string value is
// an error instead of being silently ignored; null means absent.
func stringArg(args map[string]any, key string) (string, error) {
	raw, ok := args[key]
	if !ok || raw == nil {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", key)
	}
	return s, nil
}

// boolArg reads an optional boolean. Models sometimes send "true"/"false" as
// strings; accept those, but reject numbers and objects instead of defaulting
// to false.
func boolArg(args map[string]any, key string) (bool, error) {
	raw, ok := args[key]
	if !ok || raw == nil {
		return false, nil
	}
	switch v := raw.(type) {
	case bool:
		return v, nil
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, fmt.Errorf("%s must be a boolean", key)
}
