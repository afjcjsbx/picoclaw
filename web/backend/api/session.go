package api

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/memory"
	"github.com/sipeed/picoclaw/pkg/providers"
	"github.com/sipeed/picoclaw/pkg/providers/messageutil"
	"github.com/sipeed/picoclaw/pkg/routing"
	"github.com/sipeed/picoclaw/pkg/session"
	"github.com/sipeed/picoclaw/pkg/usage"
	"github.com/sipeed/picoclaw/pkg/utils"
)

// registerSessionRoutes binds session list and detail endpoints to the ServeMux.
func (h *Handler) registerSessionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sessions", h.handleListSessions)
	mux.HandleFunc("GET /api/sessions/search", h.handleSearchSessions)
	mux.HandleFunc("GET /api/sessions/{id}/usage", h.handleGetSessionUsage)
	mux.HandleFunc("GET /api/sessions/{id}", h.handleGetSession)
	mux.HandleFunc("POST /api/sessions/{id}/fork", h.handleForkSession)
	mux.HandleFunc("DELETE /api/sessions/{id}", h.handleDeleteSession)
}

// sessionFile mirrors the legacy on-disk session JSON structure (sessions/*.json).
type sessionFile struct {
	Key        string               `json:"key"`
	Messages   []providers.Message  `json:"messages"`
	Summary    string               `json:"summary,omitempty"`
	ForkedFrom string               `json:"forked_from,omitempty"`
	ForkIndex  int                  `json:"fork_index,omitempty"`
	ForkTitle  string               `json:"fork_title,omitempty"`
	ForkDepth  int                  `json:"fork_depth,omitempty"`
	Created    time.Time            `json:"created"`
	Updated    time.Time            `json:"updated"`
	AgentID    string               `json:"agent_id,omitempty"`
	Scope      session.SessionScope `json:"-"`

	// hasMetadata reports whether the session has persisted metadata on disk.
	// A session cleared with /clear keeps its metadata while its message
	// history is empty; unlike an orphaned empty file, it is still a real
	// conversation the user can return to.
	hasMetadata bool
}

// sessionListItem is a lightweight summary returned by GET /api/sessions.
type sessionListItem struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Preview      string `json:"preview"`
	MessageCount int    `json:"message_count"`
	Created      string `json:"created"`
	Updated      string `json:"updated"`
	ForkedFrom   string `json:"forked_from,omitempty"`
	ForkIndex    int    `json:"fork_index,omitempty"`
	ForkDepth    int    `json:"fork_depth,omitempty"`
	AgentID      string `json:"agent_id,omitempty"`
}

type sessionChatMessage struct {
	Role        string                  `json:"role"`
	Content     string                  `json:"content"`
	Kind        string                  `json:"kind,omitempty"`
	ModelName   string                  `json:"model_name,omitempty"`
	CreatedAt   *time.Time              `json:"created_at,omitempty"`
	Media       []string                `json:"media,omitempty"`
	Attachments []sessionChatAttachment `json:"attachments,omitempty"`
	ToolCalls   []utils.VisibleToolCall `json:"tool_calls,omitempty"`
	Usage       *sessionUsage           `json:"usage,omitempty"`
}

type sessionUsage struct {
	InputTokens         int     `json:"input_tokens"`
	OutputTokens        int     `json:"output_tokens"`
	TotalTokens         int     `json:"total_tokens"`
	CacheReadTokens     int     `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens int     `json:"cache_creation_tokens,omitempty"`
	CostUSD             float64 `json:"cost_usd,omitempty"`
	Requests            int     `json:"requests,omitempty"`
	Turns               int     `json:"turns,omitempty"`
	ContextTokens       int     `json:"context_tokens,omitempty"`
	DurationMS          int64   `json:"duration_ms,omitempty"`
	ElapsedMS           int64   `json:"elapsed_ms,omitempty"`
	ToolDurationMS      int64   `json:"tool_duration_ms,omitempty"`
	AverageTTFTMS       int64   `json:"average_ttft_ms,omitempty"`
}

func sessionMessageUsage(usage *providers.UsageInfo) *sessionUsage {
	if usage == nil {
		return nil
	}
	if usage.PromptTokens <= 0 && usage.CompletionTokens <= 0 && usage.TotalTokens <= 0 &&
		usage.CostUSD <= 0 {
		return nil
	}
	return &sessionUsage{
		InputTokens:         usage.PromptTokens,
		OutputTokens:        usage.CompletionTokens,
		TotalTokens:         usage.TotalTokens,
		CacheReadTokens:     usage.CacheReadTokens,
		CacheCreationTokens: usage.CacheCreationTokens,
		CostUSD:             usage.CostUSD,
		Requests:            usage.Requests,
		ContextTokens:       usage.ContextTokens,
		DurationMS:          usage.DurationMS,
		ElapsedMS:           usage.ElapsedMS,
		ToolDurationMS:      usage.ToolDurationMS,
		AverageTTFTMS:       usage.AverageTTFTMS,
	}
}

// sessionUsageTotals converts a cumulative usage summary into the shape the
// session API exposes. Cache counters are a subset of the input tokens.
func sessionUsageTotals(summary usage.Summary) sessionUsage {
	return sessionUsage{
		InputTokens:         summary.InputTokens,
		OutputTokens:        summary.OutputTokens,
		TotalTokens:         summary.TotalTokens,
		CacheReadTokens:     summary.CacheReadTokens,
		CacheCreationTokens: summary.CacheCreationTokens,
		CostUSD:             summary.CostUSD,
		Requests:            summary.Requests,
		Turns:               summary.Turns,
	}
}

// sessionContextUsage mirrors the live Pico context_usage payload so a stored
// session can restore the composer context ring after a reload.
type sessionContextUsage struct {
	UsedTokens       int `json:"used_tokens"`
	TotalTokens      int `json:"total_tokens"`
	CompressAtTokens int `json:"compress_at_tokens"`
	UsedPercent      int `json:"used_percent"`
}

// latestSessionContextUsage reconstructs context-window usage from the
// provider-reported prompt size persisted on the last assistant turn. Live Pico
// messages carry this data, but without it the composer ring disappeared on
// reload or when switching conversations.
func latestSessionContextUsage(
	cfg *config.Config,
	messages []providers.Message,
) *sessionContextUsage {
	if cfg == nil {
		return nil
	}

	for i := len(messages) - 1; i >= 0; i-- {
		msgUsage := messages[i].Usage
		if msgUsage == nil || msgUsage.ContextTokens <= 0 {
			continue
		}

		modelName := messages[i].ModelName
		if modelName == "" {
			modelName = cfg.Agents.Defaults.GetModelName()
		}
		var modelCfg *config.ModelConfig
		if modelName != "" {
			if matched, err := cfg.GetModelConfig(modelName); err == nil {
				modelCfg = matched
			}
		}

		contextWindow, maxTokens := sessionContextLimits(cfg, modelCfg)
		compressAt := contextWindow - maxTokens
		if compressAt < 0 {
			compressAt = contextWindow
		}
		usedPercent := 0
		if compressAt > 0 {
			usedPercent = msgUsage.ContextTokens * 100 / compressAt
			if usedPercent > 100 {
				usedPercent = 100
			}
		}

		return &sessionContextUsage{
			UsedTokens:       msgUsage.ContextTokens,
			TotalTokens:      contextWindow,
			CompressAtTokens: compressAt,
			UsedPercent:      usedPercent,
		}
	}

	return nil
}

// sessionContextLimits resolves the effective context window and output reserve
// for a model, matching pkg/agent resolveContextWindow semantics.
func sessionContextLimits(
	cfg *config.Config,
	modelCfg *config.ModelConfig,
) (contextWindow, maxTokens int) {
	if modelCfg != nil {
		maxTokens = modelCfg.MaxTokens
	}
	if maxTokens <= 0 {
		maxTokens = cfg.Agents.Defaults.MaxTokens
	}
	if maxTokens <= 0 {
		maxTokens = 8192
	}

	if modelCfg != nil && modelCfg.ContextWindow > 0 {
		return modelCfg.ContextWindow, maxTokens
	}
	if cfg.Agents.Defaults.ContextWindow > 0 {
		return cfg.Agents.Defaults.ContextWindow, maxTokens
	}
	return maxTokens * 4, maxTokens
}

// usageSummaryFromMessages sums the provider-reported usage persisted on each
// turn's terminal assistant message. It is the fallback for sessions whose
// metadata predates the cumulative usage counters.
func usageSummaryFromMessages(messages []providers.Message) usage.Summary {
	var summary usage.Summary
	for _, msg := range messages {
		if msg.Usage == nil {
			continue
		}
		summary.AddMessage(msg.ModelName, *msg.Usage)
	}
	summary.SortModels()
	return summary
}

// sessionUsageSummaryInDirs returns the cumulative usage of a stored session.
// The metadata counters are authoritative because they also cover turns
// truncated or cleared from the transcript. Sessions written before counters
// existed are summed from their messages.
func (h *Handler) sessionUsageSummaryInDirs(
	dirs []string,
	sessionID string,
) (usage.Summary, error) {
	ref, err := h.findPicoJSONLSessionInDirs(dirs, sessionID)
	if err == nil {
		dir := ref.Dir
		metaPath := filepath.Join(dir, sanitizeSessionKey(ref.Key)+".meta.json")
		meta, metaErr := h.readSessionMeta(metaPath, ref.Key)
		if metaErr != nil {
			return usage.Summary{}, metaErr
		}
		if meta.UsageTracked {
			var summary usage.Summary
			if meta.Usage != nil {
				summary = *meta.Usage
			}
			summary.SortModels()
			return summary, nil
		}

		messages, readErr := h.readSessionMessages(
			filepath.Join(dir, sanitizeSessionKey(ref.Key)+".jsonl"),
			0,
		)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return usage.Summary{}, readErr
		}
		return usageSummaryFromMessages(messages), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return usage.Summary{}, err
	}

	legacyRef, legacyErr := h.findLegacyPicoSessionInDirs(dirs, sessionID)
	if legacyErr != nil {
		return usage.Summary{}, legacyErr
	}
	sess, legacyErr := h.readLegacySession(legacyRef.Path)
	if legacyErr != nil {
		return usage.Summary{}, legacyErr
	}
	return usageSummaryFromMessages(sess.Messages), nil
}

type sessionChatAttachment struct {
	Type        string `json:"type,omitempty"`
	URL         string `json:"url,omitempty"`
	Filename    string `json:"filename,omitempty"`
	ContentType string `json:"content_type,omitempty"`
}

// legacyPicoSessionPrefix is the legacy key prefix used by older Pico JSON/JSONL
// sessions before structured scope metadata existed.
const (
	legacyPicoSessionPrefix = "agent:main:pico:direct:pico:"
	picoSessionPrefix       = legacyPicoSessionPrefix

	// cronSessionKeyPrefix matches the keys built in pkg/tools/cron.go.
	cronSessionKeyPrefix   = "agent:cron-"
	cronSessionTitlePrefix = "[cron] "

	// Keep the session API aligned with the shared JSONL store reader limit in
	// pkg/memory/jsonl.go so oversized lines fail consistently everywhere.
	maxSessionJSONLLineSize   = 10 * 1024 * 1024
	maxSessionTitleRunes      = 60
	sessionHistoryPageSize    = 50
	maxSessionHistoryPageSize = 200

	handledToolResponseSummaryText = "Requested output delivered via tool attachment."
)

func defaultToolFeedbackMaxArgsLength() int {
	defaults := config.AgentDefaults{}
	return defaults.GetToolFeedbackMaxArgsLength()
}

// extractLegacyPicoSessionID extracts the public session ID and owning agent
// from an old Pico key such as agent:support:pico:direct:pico:<session-id>.
func extractLegacyPicoSessionID(key string) (sessionID, agentID string, ok bool) {
	rest, ok := strings.CutPrefix(key, "agent:")
	if !ok {
		return "", "", false
	}
	parts := strings.SplitN(rest, ":", 4)
	if len(parts) != 4 || parts[1] != "pico" || parts[2] != "direct" {
		return "", "", false
	}
	sessionID, ok = strings.CutPrefix(parts[3], "pico:")
	if !ok || sessionID == "" {
		return "", "", false
	}
	return sessionID, routing.NormalizeAgentID(parts[0]), true
}

func sanitizeSessionKey(key string) string {
	key = strings.ReplaceAll(key, ":", "_")
	key = strings.ReplaceAll(key, "/", "_")
	key = strings.ReplaceAll(key, "\\", "_")
	return key
}

func (h *Handler) readLegacySession(path string) (sessionFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return sessionFile{}, err
	}

	var sess sessionFile
	if err := json.Unmarshal(data, &sess); err != nil {
		return sessionFile{}, err
	}
	sess.hasMetadata = true
	if sess.AgentID == "" {
		if _, agentID, ok := extractLegacyPicoSessionID(sess.Key); ok {
			sess.AgentID = agentID
		} else {
			sess.AgentID = routing.DefaultAgentID
		}
	}
	return sess, nil
}

func (h *Handler) readSessionMeta(path, sessionKey string) (memory.SessionMeta, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return memory.SessionMeta{Key: sessionKey}, nil
	}
	if err != nil {
		return memory.SessionMeta{}, err
	}

	var meta memory.SessionMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return memory.SessionMeta{}, err
	}
	if meta.Key == "" {
		meta.Key = sessionKey
	}
	return meta, nil
}

func (h *Handler) readSessionMessages(path string, skip int) ([]providers.Message, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	msgs := make([]providers.Message, 0)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), maxSessionJSONLLineSize)

	seen := 0
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		seen++
		if seen <= skip {
			continue
		}

		var msg providers.Message
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		if messageutil.IsTransientAssistantThoughtMessage(msg) {
			continue
		}
		msgs = append(msgs, msg)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return msgs, nil
}

func (h *Handler) readJSONLSession(dir, sessionKey string) (sessionFile, error) {
	base := filepath.Join(dir, sanitizeSessionKey(sessionKey))
	jsonlPath := base + ".jsonl"
	metaPath := base + ".meta.json"

	_, metaErr := os.Stat(metaPath)
	hasMetadata := metaErr == nil

	meta, err := h.readSessionMeta(metaPath, sessionKey)
	if err != nil {
		return sessionFile{}, err
	}
	var scope session.SessionScope
	if len(meta.Scope) > 0 {
		if err = json.Unmarshal(meta.Scope, &scope); err != nil {
			return sessionFile{}, err
		}
	}
	agentID := routing.NormalizeAgentID(scope.AgentID)
	if len(meta.Scope) == 0 {
		agentID = routing.DefaultAgentID
		if _, legacyAgentID, ok := extractLegacyPicoSessionID(meta.Key); ok {
			agentID = legacyAgentID
		} else {
			for _, alias := range meta.Aliases {
				if _, legacyAgentID, ok := extractLegacyPicoSessionID(alias); ok {
					agentID = legacyAgentID
					break
				}
			}
		}
	}
	if meta.ForkedFrom == "" {
		for _, alias := range meta.Aliases {
			aliasPath := filepath.Join(dir, sanitizeSessionKey(alias)+".meta.json")
			aliasMeta, aliasErr := h.readSessionMeta(aliasPath, alias)
			if aliasErr == nil && aliasMeta.ForkedFrom != "" {
				meta.ForkedFrom = aliasMeta.ForkedFrom
				meta.ForkIndex = aliasMeta.ForkIndex
				meta.ForkTitle = aliasMeta.ForkTitle
				meta.ForkDepth = aliasMeta.ForkDepth
				break
			}
		}
	}

	messages, err := h.readSessionMessages(jsonlPath, meta.Skip)
	if err != nil {
		return sessionFile{}, err
	}

	updated := meta.UpdatedAt
	created := meta.CreatedAt
	if created.IsZero() || updated.IsZero() {
		if info, statErr := os.Stat(jsonlPath); statErr == nil {
			if created.IsZero() {
				created = info.ModTime()
			}
			if updated.IsZero() {
				updated = info.ModTime()
			}
		}
	}

	return sessionFile{
		Key:        meta.Key,
		Messages:   messages,
		Summary:    meta.Summary,
		ForkedFrom: meta.ForkedFrom,
		ForkIndex:  meta.ForkIndex,
		ForkTitle:  meta.ForkTitle,
		ForkDepth:  meta.ForkDepth,
		Created:    created,
		Updated:    updated,
		AgentID:    agentID,
		Scope:      scope,

		hasMetadata: hasMetadata,
	}, nil
}

type picoJSONLSessionRef struct {
	ID      string
	Key     string
	Dir     string
	AgentID string
}

type picoLegacySessionRef struct {
	ID      string
	Path    string
	Dir     string
	AgentID string
}

func extractPicoSessionIDFromScope(scope session.SessionScope) (string, bool) {
	if !strings.EqualFold(strings.TrimSpace(scope.Channel), "pico") {
		return "", false
	}

	candidates := []string{
		strings.TrimSpace(scope.Values["sender"]),
		strings.TrimSpace(scope.Values["chat"]),
	}
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if idx := strings.Index(candidate, "pico:"); idx >= 0 {
			sessionID := strings.TrimSpace(candidate[idx+len("pico:"):])
			if sessionID != "" {
				return sessionID, true
			}
		}
	}
	return "", false
}

func sessionRefFromMeta(meta memory.SessionMeta) (picoJSONLSessionRef, bool) {
	// Cron runs persist the target chat's scope, so their pico ID would equal the
	// real conversation's and shadow it. Use the sanitized key as ID instead.
	if strings.HasPrefix(meta.Key, cronSessionKeyPrefix) {
		return picoJSONLSessionRef{ID: sanitizeSessionKey(meta.Key), Key: meta.Key}, true
	}
	if len(meta.Scope) == 0 {
		if sessionID, agentID, ok := extractLegacyPicoSessionID(meta.Key); ok {
			return picoJSONLSessionRef{ID: sessionID, Key: meta.Key, AgentID: agentID}, true
		}
		for _, alias := range meta.Aliases {
			if sessionID, agentID, ok := extractLegacyPicoSessionID(alias); ok {
				return picoJSONLSessionRef{ID: sessionID, Key: meta.Key, AgentID: agentID}, true
			}
		}
		return picoJSONLSessionRef{}, false
	}
	var scope session.SessionScope
	if err := json.Unmarshal(meta.Scope, &scope); err != nil {
		return picoJSONLSessionRef{}, false
	}
	sessionID, ok := extractPicoSessionIDFromScope(scope)
	if !ok {
		if legacySessionID, agentID, ok := extractLegacyPicoSessionID(meta.Key); ok {
			return picoJSONLSessionRef{ID: legacySessionID, Key: meta.Key, AgentID: agentID}, true
		}
		for _, alias := range meta.Aliases {
			if legacySessionID, agentID, ok := extractLegacyPicoSessionID(alias); ok {
				return picoJSONLSessionRef{
					ID:      legacySessionID,
					Key:     meta.Key,
					AgentID: agentID,
				}, true
			}
		}
		return picoJSONLSessionRef{}, false
	}
	return picoJSONLSessionRef{
		ID:      sessionID,
		Key:     meta.Key,
		AgentID: routing.NormalizeAgentID(scope.AgentID),
	}, true
}

func (h *Handler) findPicoJSONLSessions(dir string) ([]picoJSONLSessionRef, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	refs := make([]picoJSONLSessionRef, 0)
	refIndexes := make(map[string]int)
	scopedIDs := make(map[string]bool)
	metaBackedBases := make(map[string]struct{})
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".meta.json") {
			continue
		}
		name := entry.Name()
		metaPath := filepath.Join(dir, name)
		meta, err := h.readSessionMeta(metaPath, "")
		if err != nil {
			continue
		}
		ref, ok := sessionRefFromMeta(meta)
		if !ok || ref.Key == "" || ref.ID == "" {
			continue
		}
		ref.Dir = dir
		metaBackedBases[strings.TrimSuffix(name, ".meta.json")] = struct{}{}
		index, exists := refIndexes[ref.ID]
		if exists {
			// Alias metadata can remain beside a canonical session after promotion.
			// Prefer the scoped canonical record so history loads the latest JSONL.
			if len(meta.Scope) > 0 && !scopedIDs[ref.ID] {
				refs[index] = ref
				scopedIDs[ref.ID] = true
			}
			continue
		}
		refIndexes[ref.ID] = len(refs)
		scopedIDs[ref.ID] = len(meta.Scope) > 0
		refs = append(refs, ref)
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		name := entry.Name()
		base := strings.TrimSuffix(name, ".jsonl")
		if _, ok := metaBackedBases[base]; ok {
			continue
		}
		ref, ok := jsonlSessionRefFromFilename(name)
		if !ok || ref.Key == "" || ref.ID == "" {
			continue
		}
		ref.Dir = dir
		if _, exists := refIndexes[ref.ID]; exists {
			continue
		}
		refIndexes[ref.ID] = len(refs)
		refs = append(refs, ref)
	}
	return refs, nil
}

func (h *Handler) findPicoJSONLSession(dir, sessionID string) (picoJSONLSessionRef, error) {
	refs, err := h.findPicoJSONLSessions(dir)
	if err != nil {
		return picoJSONLSessionRef{}, err
	}
	for _, ref := range refs {
		if ref.ID == sessionID {
			return ref, nil
		}
	}
	return picoJSONLSessionRef{}, os.ErrNotExist
}

func (h *Handler) findPicoJSONLSessionInDirs(
	dirs []string,
	sessionID string,
) (picoJSONLSessionRef, error) {
	for _, dir := range dirs {
		ref, err := h.findPicoJSONLSession(dir, sessionID)
		if err == nil {
			return ref, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return picoJSONLSessionRef{}, err
		}
	}
	return picoJSONLSessionRef{}, os.ErrNotExist
}

func (h *Handler) findLegacyPicoSessions(dir string) ([]picoLegacySessionRef, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	refs := make([]picoLegacySessionRef, 0)
	seen := make(map[string]struct{})
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".json" || strings.HasSuffix(name, ".meta.json") {
			continue
		}

		path := filepath.Join(dir, entry.Name())
		sess, err := h.readLegacySession(path)
		if err != nil {
			continue
		}

		sessionID, agentID, ok := extractLegacyPicoSessionID(sess.Key)
		if !ok || sessionID == "" {
			continue
		}
		if _, exists := seen[sessionID]; exists {
			continue
		}
		seen[sessionID] = struct{}{}
		refs = append(
			refs,
			picoLegacySessionRef{ID: sessionID, Path: path, Dir: dir, AgentID: agentID},
		)
	}
	return refs, nil
}

func jsonlSessionRefFromFilename(name string) (picoJSONLSessionRef, bool) {
	if !strings.HasSuffix(name, ".jsonl") {
		return picoJSONLSessionRef{}, false
	}
	base := strings.TrimSuffix(name, ".jsonl")
	if base == "" {
		return picoJSONLSessionRef{}, false
	}

	const legacyMarker = "_pico_direct_pico_"
	if strings.HasPrefix(base, "agent_") {
		if markerIndex := strings.LastIndex(base, legacyMarker); markerIndex > len("agent_") {
			agentID := routing.NormalizeAgentID(base[len("agent_"):markerIndex])
			sessionID := base[markerIndex+len(legacyMarker):]
			if sessionID != "" {
				return picoJSONLSessionRef{
					ID:      sessionID,
					Key:     "agent:" + agentID + ":pico:direct:pico:" + sessionID,
					AgentID: agentID,
				}, true
			}
		}
	}

	if session.IsOpaqueSessionKey(base) {
		return picoJSONLSessionRef{
			ID:  base,
			Key: base,
		}, true
	}

	return picoJSONLSessionRef{}, false
}

func (h *Handler) findLegacyPicoSession(dir, sessionID string) (picoLegacySessionRef, error) {
	refs, err := h.findLegacyPicoSessions(dir)
	if err != nil {
		return picoLegacySessionRef{}, err
	}
	for _, ref := range refs {
		if ref.ID == sessionID {
			return ref, nil
		}
	}
	return picoLegacySessionRef{}, os.ErrNotExist
}

func (h *Handler) findLegacyPicoSessionInDirs(
	dirs []string,
	sessionID string,
) (picoLegacySessionRef, error) {
	for _, dir := range dirs {
		ref, err := h.findLegacyPicoSession(dir, sessionID)
		if err == nil {
			return ref, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return picoLegacySessionRef{}, err
		}
	}
	return picoLegacySessionRef{}, os.ErrNotExist
}

func (h *Handler) readPicoSession(dir, sessionID string) (sessionFile, error) {
	if ref, err := h.findPicoJSONLSession(dir, sessionID); err == nil {
		return h.readJSONLSession(dir, ref.Key)
	}
	ref, err := h.findLegacyPicoSession(dir, sessionID)
	if err != nil {
		return sessionFile{}, err
	}
	return h.readLegacySession(ref.Path)
}

func (h *Handler) readPicoSessionInDirs(
	dirs []string,
	sessionID string,
) (sessionFile, string, error) {
	ref, err := h.findPicoJSONLSessionInDirs(dirs, sessionID)
	if err == nil {
		sess, readErr := h.readJSONLSession(ref.Dir, ref.Key)
		return sess, ref.Dir, readErr
	}
	if !errors.Is(err, os.ErrNotExist) {
		return sessionFile{}, "", err
	}
	legacyRef, err := h.findLegacyPicoSessionInDirs(dirs, sessionID)
	if err != nil {
		return sessionFile{}, "", err
	}
	sess, readErr := h.readLegacySession(legacyRef.Path)
	return sess, legacyRef.Dir, readErr
}

func (h *Handler) hydrateForkDisplay(dir string, sess *sessionFile, toolFeedbackMaxArgsLength int) {
	if sess.ForkedFrom == "" {
		return
	}
	if sess.ForkTitle == "" {
		if parent, err := h.readPicoSession(dir, sess.ForkedFrom); err == nil {
			transcript := detailSessionMessages(parent.Messages, toolFeedbackMaxArgsLength)
			if sess.ForkIndex >= 0 && sess.ForkIndex < len(transcript) {
				sess.ForkTitle = transcript[sess.ForkIndex].Content
			}
		}
	}
	if sess.ForkDepth == 0 {
		seen := map[string]bool{}
		for parentID := sess.ForkedFrom; parentID != "" && !seen[parentID]; {
			seen[parentID] = true
			sess.ForkDepth++
			parent, err := h.readPicoSession(dir, parentID)
			if err != nil {
				break
			}
			parentID = parent.ForkedFrom
		}
	}
}

func buildSessionListItem(
	sessionID string,
	sess sessionFile,
	toolFeedbackMaxArgsLength int,
) sessionListItem {
	transcript := visibleSessionMessages(sess.Messages, toolFeedbackMaxArgsLength)

	preview := ""
	for _, msg := range transcript {
		if msg.Role == "user" {
			preview = sessionChatMessagePreview(msg)
		}
		if preview != "" {
			break
		}
	}
	preview = truncateRunes(preview, maxSessionTitleRunes)

	if preview == "" {
		// A cleared session keeps its metadata but has no messages. Leave the
		// title empty so the UI can label it as a new conversation instead of
		// showing a stale "(empty)" transcript marker.
		if !isEmptySession(sess) {
			preview = "(empty)"
		}
	}
	title := preview
	if sess.ForkedFrom != "" {
		prefix := strings.Repeat("fork: ", max(1, sess.ForkDepth))
		remaining := max(0, maxSessionTitleRunes-len([]rune(prefix)))
		title = truncateRunes(prefix+truncateRunes(sess.ForkTitle, remaining), maxSessionTitleRunes)
	}

	return sessionListItem{
		ID:           sessionID,
		Title:        title,
		Preview:      preview,
		MessageCount: len(transcript),
		Created:      sess.Created.Format(time.RFC3339),
		Updated:      sess.Updated.Format(time.RFC3339),
		ForkedFrom:   sess.ForkedFrom,
		ForkIndex:    sess.ForkIndex,
		ForkDepth:    sess.ForkDepth,
		AgentID:      sess.AgentID,
	}
}

func isEmptySession(sess sessionFile) bool {
	return len(sess.Messages) == 0 && strings.TrimSpace(sess.Summary) == ""
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= maxLen {
		return string(runes)
	}
	return string(runes[:maxLen]) + "..."
}

func sessionChatMessageVisible(msg sessionChatMessage) bool {
	return strings.TrimSpace(msg.Content) != "" ||
		len(msg.Media) > 0 ||
		len(msg.Attachments) > 0 ||
		len(msg.ToolCalls) > 0
}

func sessionChatMessagePreview(msg sessionChatMessage) string {
	if content := strings.TrimSpace(msg.Content); content != "" {
		return content
	}
	if len(msg.Attachments) > 0 {
		if strings.EqualFold(strings.TrimSpace(msg.Attachments[0].Type), "image") {
			return "[image]"
		}
		return "[attachment]"
	}
	if len(msg.Media) > 0 {
		if strings.HasPrefix(strings.TrimSpace(msg.Media[0]), "data:image/") {
			return "[image]"
		}
		return "[attachment]"
	}
	if len(msg.ToolCalls) > 0 {
		return "[tool call]"
	}
	return ""
}

func visibleSessionMessages(
	messages []providers.Message,
	toolFeedbackMaxArgsLength int,
) []sessionChatMessage {
	return sessionTranscriptMessages(messages, toolFeedbackMaxArgsLength, false)
}

func detailSessionMessages(
	messages []providers.Message,
	toolFeedbackMaxArgsLength int,
) []sessionChatMessage {
	return sessionTranscriptMessages(messages, toolFeedbackMaxArgsLength, true)
}

func sessionTranscriptMessages(
	messages []providers.Message,
	toolFeedbackMaxArgsLength int,
	includeThoughts bool,
) []sessionChatMessage {
	transcript := make([]sessionChatMessage, 0, len(messages))
	toolOutputs := make(map[string][]string)
	for _, msg := range messages {
		if msg.Role == "tool" && strings.TrimSpace(msg.ToolCallID) != "" {
			toolOutputs[msg.ToolCallID] = append(toolOutputs[msg.ToolCallID], msg.Content)
		}
	}

	for _, msg := range messages {
		attachments := sessionAttachments(msg)

		switch msg.Role {
		case "tool":
			continue

		case "user":
			chatMsg := sessionChatMessage{
				Role:        "user",
				Content:     msg.Content,
				ModelName:   msg.ModelName,
				CreatedAt:   msg.CreatedAt,
				Media:       append([]string(nil), msg.Media...),
				Attachments: attachments,
			}
			if sessionChatMessageVisible(chatMsg) {
				transcript = append(transcript, chatMsg)
			}

		case "assistant":
			if messageutil.IsTransientAssistantThoughtMessage(msg) {
				continue
			}
			if includeThoughts {
				if thoughtMsg, ok := assistantThoughtMessage(msg); ok {
					transcript = append(transcript, thoughtMsg)
				}
			}

			toolCallsMsg, hasToolCallsMsg := assistantToolCallsMessage(
				msg.ToolCalls,
				msg.ModelName,
				toolFeedbackMaxArgsLength,
				msg.CreatedAt,
			)
			for i := range toolCallsMsg.ToolCalls {
				callID := toolCallsMsg.ToolCalls[i].ID
				if outputs := toolOutputs[callID]; len(outputs) > 0 {
					toolCallsMsg.ToolCalls[i].Output = outputs[0]
					toolOutputs[callID] = outputs[1:]
				}
			}
			visibleToolMessages := visibleAssistantToolMessages(
				msg.ToolCalls,
				msg.ModelName,
				msg.CreatedAt,
			)

			// Pico web chat can persist both visible `message` tool output and a
			// later plain assistant reply in the same turn. Hide only the fixed
			// internal summary that marks handled tool delivery.
			content := msg.Content
			if assistantMessageInternalOnly(msg) {
				if len(attachments) == 0 {
					if hasToolCallsMsg {
						transcript = append(transcript, toolCallsMsg)
					}
					if len(visibleToolMessages) > 0 {
						transcript = append(transcript, visibleToolMessages...)
					}
					continue
				}
				content = ""
			}
			if hasToolCallsMsg &&
				utils.ToolCallExplanationDuplicatesContent(content, msg.ToolCalls) {
				content = ""
			}

			chatMsg := sessionChatMessage{
				Role:        "assistant",
				Content:     content,
				ModelName:   msg.ModelName,
				CreatedAt:   msg.CreatedAt,
				Media:       append([]string(nil), msg.Media...),
				Attachments: attachments,
				Usage:       sessionMessageUsage(msg.Usage),
			}
			if !sessionChatMessageVisible(chatMsg) {
				if hasToolCallsMsg {
					transcript = append(transcript, toolCallsMsg)
				}
				if len(visibleToolMessages) > 0 {
					transcript = append(transcript, visibleToolMessages...)
				}
				continue
			}

			transcript = append(transcript, chatMsg)
			if hasToolCallsMsg {
				transcript = append(transcript, toolCallsMsg)
			}
			if len(visibleToolMessages) > 0 {
				transcript = append(transcript, visibleToolMessages...)
			}
		}
	}

	return filterSessionChatMessages(transcript)
}

func filterSessionChatMessages(messages []sessionChatMessage) []sessionChatMessage {
	filtered := messages[:0]
	for _, msg := range messages {
		if msg.Role != "user" && msg.Role != "assistant" {
			continue
		}
		filtered = append(filtered, msg)
	}
	return filtered
}

func sessionAttachments(msg providers.Message) []sessionChatAttachment {
	if len(msg.Attachments) == 0 {
		return nil
	}

	attachments := make([]sessionChatAttachment, 0, len(msg.Attachments))
	for _, attachment := range msg.Attachments {
		urlValue, ok := sessionAttachmentURL(attachment)
		if !ok {
			continue
		}
		attachmentType := strings.TrimSpace(attachment.Type)
		if attachmentType == "" {
			attachmentType = sessionAttachmentType(attachment)
		}
		attachments = append(attachments, sessionChatAttachment{
			Type:        attachmentType,
			URL:         urlValue,
			Filename:    strings.TrimSpace(attachment.Filename),
			ContentType: strings.TrimSpace(attachment.ContentType),
		})
	}

	if len(attachments) == 0 {
		return nil
	}
	return attachments
}

func sessionAttachmentURL(attachment providers.Attachment) (string, bool) {
	if rawURL := strings.TrimSpace(attachment.URL); rawURL != "" {
		return rawURL, true
	}

	ref := strings.TrimSpace(attachment.Ref)
	if ref == "" {
		return "", false
	}
	if strings.HasPrefix(ref, "media://") {
		// Persisted session history must only expose durable attachment locations.
		// media:// refs depend on the live in-memory MediaStore and may stop
		// resolving after a restart or cleanup, so omit them from reopened history.
		return "", false
	}
	return ref, true
}

func sessionAttachmentType(attachment providers.Attachment) string {
	contentType := strings.ToLower(strings.TrimSpace(attachment.ContentType))
	filename := strings.ToLower(strings.TrimSpace(attachment.Filename))
	rawRef := strings.ToLower(strings.TrimSpace(attachment.Ref))
	rawURL := strings.ToLower(strings.TrimSpace(attachment.URL))

	switch {
	case strings.HasPrefix(contentType, "image/"),
		strings.HasPrefix(rawRef, "data:image/"),
		strings.HasPrefix(rawURL, "data:image/"):
		return "image"
	case strings.HasPrefix(contentType, "audio/"):
		return "audio"
	case strings.HasPrefix(contentType, "video/"):
		return "video"
	}

	switch ext := filepath.Ext(filename); ext {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".svg":
		return "image"
	case ".mp3", ".wav", ".ogg", ".m4a", ".flac", ".aac", ".wma", ".opus":
		return "audio"
	case ".mp4", ".avi", ".mov", ".webm", ".mkv":
		return "video"
	default:
		return "file"
	}
}

func assistantMessageInternalOnly(msg providers.Message) bool {
	return strings.TrimSpace(msg.Content) == handledToolResponseSummaryText
}

func assistantThoughtMessage(msg providers.Message) (sessionChatMessage, bool) {
	reasoning := strings.TrimSpace(msg.ReasoningContent)
	if reasoning == "" {
		return sessionChatMessage{}, false
	}
	if reasoning == strings.TrimSpace(msg.Content) {
		return sessionChatMessage{}, false
	}
	return sessionChatMessage{
		Role:      "assistant",
		Content:   reasoning,
		Kind:      "thought",
		ModelName: msg.ModelName,
		CreatedAt: msg.CreatedAt,
	}, true
}

func assistantToolCallsMessage(
	toolCalls []providers.ToolCall,
	modelName string,
	toolFeedbackMaxArgsLength int,
	createdAt *time.Time,
) (sessionChatMessage, bool) {
	if len(toolCalls) == 0 {
		return sessionChatMessage{}, false
	}
	if toolFeedbackMaxArgsLength <= 0 {
		toolFeedbackMaxArgsLength = defaultToolFeedbackMaxArgsLength()
	}

	visibleToolCalls := utils.BuildVisibleToolCalls(toolCalls, toolFeedbackMaxArgsLength)
	if len(visibleToolCalls) == 0 {
		return sessionChatMessage{}, false
	}

	return sessionChatMessage{
		Role:      "assistant",
		Kind:      "tool_calls",
		ModelName: modelName,
		CreatedAt: createdAt,
		ToolCalls: visibleToolCalls,
	}, true
}

func visibleAssistantToolArgsPreview(
	tc providers.ToolCall,
	toolFeedbackMaxArgsLength int,
) string {
	return utils.VisibleToolCallArgumentsPreview(tc, toolFeedbackMaxArgsLength)
}

func visibleAssistantToolMessages(
	toolCalls []providers.ToolCall,
	modelName string,
	createdAt *time.Time,
) []sessionChatMessage {
	if len(toolCalls) == 0 {
		return nil
	}

	messages := make([]sessionChatMessage, 0, len(toolCalls))
	for _, tc := range toolCalls {
		name, argsJSON := utils.VisibleToolCallNameAndArguments(tc)
		if name != "message" {
			continue
		}
		content, ok := parseMessageToolContent(argsJSON)
		if !ok {
			continue
		}
		messages = append(messages, sessionChatMessage{
			Role:      "assistant",
			Content:   content,
			Kind:      "tool_feedback",
			ModelName: modelName,
			CreatedAt: createdAt,
		})
	}

	return messages
}

func parseMessageToolContent(argsJSON string) (string, bool) {
	var args struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", false
	}
	if strings.TrimSpace(args.Content) == "" {
		return "", false
	}
	return args.Content, true
}

// sessionRuntimeSettingsWithConfig resolves the session storage directory and
// the tool-feedback argument limit, plus the loaded config, so callers that
// also need model settings avoid loading the config twice.
func (h *Handler) sessionRuntimeSettingsWithConfig() (string, int, *config.Config, error) {
	cfg, err := config.LoadConfig(h.configPath)
	if err != nil {
		return "", 0, nil, err
	}

	return resolveSessionsDir(cfg.Agents.Defaults.Workspace),
		cfg.Agents.Defaults.GetToolFeedbackMaxArgsLength(),
		cfg,
		nil
}

func sessionDirs(cfg *config.Config) []string {
	dirs := []string{resolveSessionsDir(cfg.Agents.Defaults.Workspace)}
	seen := map[string]struct{}{filepath.Clean(dirs[0]): {}}
	for i := range cfg.Agents.List {
		dir := resolveSessionsDir(effectiveAgentWorkspace(cfg, &cfg.Agents.List[i]))
		clean := filepath.Clean(dir)
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		dirs = append(dirs, dir)
	}
	return dirs
}

func resolveSessionsDir(workspace string) string {
	if workspace == "" {
		home, _ := os.UserHomeDir()
		workspace = filepath.Join(home, ".picoclaw", "workspace")
	}

	// Expand ~ prefix
	if len(workspace) > 0 && workspace[0] == '~' {
		home, _ := os.UserHomeDir()
		if len(workspace) > 1 && workspace[1] == '/' {
			workspace = home + workspace[1:]
		} else {
			workspace = home
		}
	}

	return filepath.Join(workspace, "sessions")
}

// handleListSessions returns a list of Pico session summaries.
//
//	GET /api/sessions
func (h *Handler) handleListSessions(w http.ResponseWriter, r *http.Request) {
	_, toolFeedbackMaxArgsLength, cfg, err := h.sessionRuntimeSettingsWithConfig()
	if err != nil {
		http.Error(w, "failed to resolve sessions directory", http.StatusInternalServerError)
		return
	}

	agentFilter := strings.TrimSpace(r.URL.Query().Get("agent_id"))
	if agentFilter != "" {
		agentFilter = routing.NormalizeAgentID(agentFilter)
	}
	items := []sessionListItem{}
	seen := make(map[string]struct{})

	for _, dir := range sessionDirs(cfg) {
		if refs, findErr := h.findPicoJSONLSessions(dir); findErr == nil {
			for _, ref := range refs {
				if _, exists := seen[ref.ID]; exists {
					continue
				}
				sess, loadErr := h.readJSONLSession(dir, ref.Key)
				if loadErr != nil || (isEmptySession(sess) && !sess.hasMetadata) {
					continue
				}
				if agentFilter != "" && sess.AgentID != agentFilter {
					continue
				}
				h.hydrateForkDisplay(dir, &sess, toolFeedbackMaxArgsLength)
				seen[ref.ID] = struct{}{}
				item := buildSessionListItem(ref.ID, sess, toolFeedbackMaxArgsLength)
				if strings.HasPrefix(ref.Key, cronSessionKeyPrefix) {
					item.Title = cronSessionTitlePrefix + item.Title
				}
				items = append(items, item)
			}
		}

		if legacyRefs, findErr := h.findLegacyPicoSessions(dir); findErr == nil {
			for _, ref := range legacyRefs {
				if _, exists := seen[ref.ID]; exists {
					continue
				}
				sess, loadErr := h.readLegacySession(ref.Path)
				if loadErr != nil || (isEmptySession(sess) && !sess.hasMetadata) {
					continue
				}
				if agentFilter != "" && sess.AgentID != agentFilter {
					continue
				}
				h.hydrateForkDisplay(dir, &sess, toolFeedbackMaxArgsLength)
				seen[ref.ID] = struct{}{}
				items = append(items, buildSessionListItem(ref.ID, sess, toolFeedbackMaxArgsLength))
			}
		}
	}

	// Sort by updated descending (most recent first)
	sort.Slice(items, func(i, j int) bool {
		return items[i].Updated > items[j].Updated
	})

	// Pagination parameters
	offsetStr := r.URL.Query().Get("offset")
	limitStr := r.URL.Query().Get("limit")

	offset := 0
	limit := 20 // Default limit

	if val, err := strconv.Atoi(offsetStr); err == nil && val >= 0 {
		offset = val
	}
	if val, err := strconv.Atoi(limitStr); err == nil && val > 0 {
		limit = val
	}

	totalItems := len(items)

	end := offset + limit
	if offset >= totalItems {
		items = []sessionListItem{} // Out of bounds, return empty
	} else {
		if end > totalItems {
			end = totalItems
		}
		items = items[offset:end]
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(items)
}

// handleGetSession returns a page of message history for a specific session.
//
//	GET /api/sessions/{id}
func (h *Handler) handleGetSession(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if sessionID == "" {
		http.Error(w, "missing session id", http.StatusBadRequest)
		return
	}

	limit := sessionHistoryPageSize
	if rawLimit := r.URL.Query().Get("limit"); rawLimit != "" {
		parsed, parseErr := strconv.Atoi(rawLimit)
		if parseErr != nil || parsed < 1 || parsed > maxSessionHistoryPageSize {
			http.Error(w, "invalid session history limit", http.StatusBadRequest)
			return
		}
		limit = parsed
	}
	before := -1
	if rawBefore := r.URL.Query().Get("before"); rawBefore != "" {
		parsed, parseErr := strconv.Atoi(rawBefore)
		if parseErr != nil || parsed < 0 {
			http.Error(w, "invalid session history cursor", http.StatusBadRequest)
			return
		}
		before = parsed
	}

	_, toolFeedbackMaxArgsLength, cfg, err := h.sessionRuntimeSettingsWithConfig()
	if err != nil {
		http.Error(w, "failed to resolve sessions directory", http.StatusInternalServerError)
		return
	}

	sess, _, err := h.readPicoSessionInDirs(sessionDirs(cfg), sessionID)
	if err == nil && isEmptySession(sess) && !sess.hasMetadata {
		err = os.ErrNotExist
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.Error(w, "session not found", http.StatusNotFound)
		} else {
			http.Error(w, "failed to parse session", http.StatusInternalServerError)
		}
		return
	}

	for i := range sess.Messages {
		if sess.Messages[i].CreatedAt == nil {
			sess.Messages[i].CreatedAt = &sess.Updated
		}
	}
	messages := detailSessionMessages(sess.Messages, toolFeedbackMaxArgsLength)
	total := len(messages)
	end := total
	if before >= 0 && before < end {
		end = before
	}
	start := max(0, end-limit)
	page := messages[start:end]

	w.Header().Set("Content-Type", "application/json")
	response := map[string]any{
		"id":          sessionID,
		"messages":    page,
		"start":       start,
		"total":       total,
		"summary":     sess.Summary,
		"created":     sess.Created.Format(time.RFC3339),
		"updated":     sess.Updated.Format(time.RFC3339),
		"forked_from": sess.ForkedFrom,
		"fork_index":  sess.ForkIndex,
		"agent_id":    sess.AgentID,
	}
	if contextUsage := latestSessionContextUsage(cfg, sess.Messages); contextUsage != nil {
		response["context_usage"] = contextUsage
	}
	json.NewEncoder(w).Encode(response)
}

// handleGetSessionUsage returns the cumulative token usage and cost of a
// session. The totals come from the session's usage counters, so they also
// cover turns that are no longer part of the transcript.
//
//	GET /api/sessions/{id}/usage
func (h *Handler) handleGetSessionUsage(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if sessionID == "" {
		http.Error(w, "missing session id", http.StatusBadRequest)
		return
	}

	_, _, cfg, err := h.sessionRuntimeSettingsWithConfig()
	if err != nil {
		http.Error(w, "failed to resolve sessions directory", http.StatusInternalServerError)
		return
	}

	summary, err := h.sessionUsageSummaryInDirs(sessionDirs(cfg), sessionID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.Error(w, "session not found", http.StatusNotFound)
		} else {
			http.Error(w, "failed to read session usage", http.StatusInternalServerError)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(sessionUsageTotals(summary))
}

func (h *Handler) handleForkSession(w http.ResponseWriter, r *http.Request) {
	parentID := r.PathValue("id")
	var request struct {
		MessageIndex int `json:"message_index"`
	}
	if parentID == "" || json.NewDecoder(r.Body).Decode(&request) != nil ||
		request.MessageIndex < 0 {
		http.Error(w, "invalid fork request", http.StatusBadRequest)
		return
	}

	_, toolFeedbackMaxArgsLength, cfg, err := h.sessionRuntimeSettingsWithConfig()
	if err != nil {
		http.Error(w, "failed to resolve sessions directory", http.StatusInternalServerError)
		return
	}
	parent, dir, err := h.readPicoSessionInDirs(sessionDirs(cfg), parentID)
	if err != nil || isEmptySession(parent) {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	h.hydrateForkDisplay(dir, &parent, toolFeedbackMaxArgsLength)
	transcript := detailSessionMessages(parent.Messages, toolFeedbackMaxArgsLength)
	if request.MessageIndex >= len(transcript) {
		http.Error(w, "fork message not found", http.StatusBadRequest)
		return
	}
	if transcript[request.MessageIndex].Role != "assistant" ||
		(transcript[request.MessageIndex].Kind != "" && transcript[request.MessageIndex].Kind != "normal") {
		http.Error(w, "only assistant replies can be forked", http.StatusBadRequest)
		return
	}

	cut := -1
	visibleCount := 0
	for i, msg := range parent.Messages {
		visibleCount += len(
			detailSessionMessages([]providers.Message{msg}, toolFeedbackMaxArgsLength),
		)
		if visibleCount > request.MessageIndex {
			cut = i
			break
		}
	}
	if cut < 0 {
		http.Error(w, "fork message not found", http.StatusBadRequest)
		return
	}
	// Keep tool results attached to the assistant tool-call message at the fork point.
	for cut+1 < len(parent.Messages) && parent.Messages[cut+1].Role == "tool" {
		cut++
	}

	var idBytes [16]byte
	if _, readErr := rand.Read(idBytes[:]); readErr != nil {
		http.Error(w, "failed to create fork", http.StatusInternalServerError)
		return
	}
	id := hex.EncodeToString(idBytes[:])
	id = id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:]
	agentID := parent.AgentID
	if agentID == "" {
		agentID = routing.DefaultAgentID
	}
	if agentID != routing.DefaultAgentID {
		id = "v1:" + agentID + ":" + id
	}
	scope := session.SessionScope{
		Version:    session.ScopeVersionV1,
		AgentID:    agentID,
		Channel:    "pico",
		Account:    routing.NormalizeAccountID(parent.Scope.Account),
		Dimensions: []string{"chat"},
		Values:     map[string]string{"chat": "direct:pico:" + id},
	}
	key := session.BuildSessionKey(scope)
	base := filepath.Join(dir, sanitizeSessionKey(key))
	created := time.Now().UTC()
	messages := parent.Messages[:cut+1]
	scopeData, scopeErr := json.Marshal(scope)
	if scopeErr != nil {
		http.Error(w, "failed to create fork", http.StatusInternalServerError)
		return
	}

	file, err := os.OpenFile(base+".jsonl", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		http.Error(w, "failed to create fork", http.StatusInternalServerError)
		return
	}
	encoder := json.NewEncoder(file)
	for _, msg := range messages {
		if err = encoder.Encode(msg); err != nil {
			break
		}
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	meta := memory.SessionMeta{
		Key: key, Summary: parent.Summary, Count: len(messages),
		CreatedAt: created, UpdatedAt: created, ForkedFrom: parentID,
		ForkIndex: request.MessageIndex, ForkTitle: transcript[request.MessageIndex].Content,
		ForkDepth: parent.ForkDepth + 1, Scope: scopeData,
	}
	metaData, metaErr := json.Marshal(meta)
	if err == nil && metaErr == nil {
		err = os.WriteFile(base+".meta.json", metaData, 0o600)
	} else if err == nil {
		err = metaErr
	}
	if err != nil {
		_ = os.Remove(base + ".jsonl")
		_ = os.Remove(base + ".meta.json")
		http.Error(w, "failed to save fork", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).
		Encode(map[string]any{"id": id, "forked_from": parentID, "fork_index": request.MessageIndex, "agent_id": agentID})
}

// handleDeleteSession deletes a specific session.
//
//	DELETE /api/sessions/{id}
func (h *Handler) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if sessionID == "" {
		http.Error(w, "missing session id", http.StatusBadRequest)
		return
	}

	_, _, cfg, err := h.sessionRuntimeSettingsWithConfig()
	if err != nil {
		http.Error(w, "failed to resolve sessions directory", http.StatusInternalServerError)
		return
	}

	dirs := sessionDirs(cfg)
	removed := false
	if ref, err := h.findPicoJSONLSessionInDirs(dirs, sessionID); err == nil {
		base := filepath.Join(ref.Dir, sanitizeSessionKey(ref.Key))
		for _, path := range []string{base + ".jsonl", base + ".meta.json"} {
			if err := os.Remove(path); err != nil {
				if os.IsNotExist(err) {
					continue
				}
				http.Error(w, "failed to delete session", http.StatusInternalServerError)
				return
			}
			removed = true
		}
	}

	if legacyRef, err := h.findLegacyPicoSessionInDirs(dirs, sessionID); err == nil {
		if err := os.Remove(legacyRef.Path); err != nil {
			if !os.IsNotExist(err) {
				http.Error(w, "failed to delete session", http.StatusInternalServerError)
				return
			}
		} else {
			removed = true
		}
	}

	if !removed {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
