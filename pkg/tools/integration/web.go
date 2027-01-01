package integrationtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/security"
	"github.com/afjcjsbx/picoclaw/pkg/textutil"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

const (
	userAgent       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
	userAgentHonest = "picoclaw/%s (+https://github.com/afjcjsbx/picoclaw; AI assistant bot)"

	// HTTP client timeouts for web tool providers.
	searchTimeout     = 10 * time.Second // Brave, Tavily, Firecrawl, Keenable
	perplexityTimeout = 30 * time.Second // Perplexity (LLM-based, slower)
	fetchTimeout      = 60 * time.Second // WebFetchTool

	// defaultMaxChars is a flood-guard fallback used only when the caller does
	// not supply a preview budget (for example when large-result spilling is
	// disabled). Normal runtime constructs the tool with the agent's effective,
	// model-aware tool-result budget, so maxChars defaults to the same threshold
	// as the spill layer. A per-call maxChars may only lower that budget; the
	// full page is still persisted up to maxArtifactChars, so an explicit small
	// preview remains recoverable from the artifact.
	defaultMaxChars = 2_000_000
	maxRedirects    = 5

	// maxArtifactChars caps the full page persisted for a truncated web_fetch
	// preview, independently of the requested maxChars. It bounds flash writes
	// and artifact size on low-resource devices; when a page exceeds it, the
	// artifact keeps a head+tail window plus an explicit truncation notice.
	// Counted in Unicode characters, so multibyte text can use up to 4x this
	// value in bytes.
	maxArtifactChars = 2_000_000

	// minMaxChars is the floor for a per-call maxChars. A smaller request is
	// raised to the floor so the model cannot ask for a preview too small to
	// be useful; the configured budget still wins when it is below the floor.
	minMaxChars = 1500

	// noReadableContentMessage is returned when neither Markdown conversion nor
	// the plaintext fallback finds any readable content. The page may need a
	// real browser to execute JavaScript or clear a consent/challenge wall.
	noReadableContentMessage = "No readable content could be extracted from this page; it may be script-rendered. Try with a browser, if you have one configured."

	// maxSearchResponseBytes caps how much of a search provider's HTTP response
	// is buffered in memory. Search providers return compact JSON; anything
	// larger is either an error page or a misbehaving upstream, and reading it
	// unbounded could exhaust RAM on constrained devices.
	maxSearchResponseBytes = 2 << 20 // 2 MiB

	// maxErrorBodyBytes caps how much of an upstream error body is echoed into
	// an error message, which ends up in logs and in the LLM's tool result.
	maxErrorBodyBytes = 1 << 10 // 1 KiB

	keenableDefaultBaseURL = "https://api.keenable.ai"
	// keenableAppTitle identifies PicoClaw to Keenable's public (keyless)
	// endpoint, which rejects requests without an X-Keenable-Title header.
	keenableAppTitle = "picoclaw"
	// keenableSnippetMaxLength asks the API for snippets of roughly this many
	// characters, in line with what the other providers return per result.
	keenableSnippetMaxLength = 500

	firecrawlDefaultBaseURL = "https://api.firecrawl.dev"
)

// Pre-compiled regexes for HTML text extraction
var (
	reTags = regexp.MustCompile(`<[^>]+>`)

	// reBlankLineRuns matches two or more newlines, allowing spaces and tabs
	// on the blank lines between them. Search snippets are collapsed with it
	// without flattening their line structure.
	reBlankLineRuns = regexp.MustCompile(`\n(?:[ \t]*\n)+`)

	// rePerplexityNumberedEntry matches the numbered title line requested from
	// the Perplexity search prompt.
	rePerplexityNumberedEntry = regexp.MustCompile(`^\d+\.\s+(.+)$`)
)

type APIKeyPool struct {
	keys    []string
	current uint32
}

func NewAPIKeyPool(keys []string) *APIKeyPool {
	return &APIKeyPool{
		keys: keys,
	}
}

type APIKeyIterator struct {
	pool     *APIKeyPool
	startIdx uint32
	attempt  uint32
}

func (p *APIKeyPool) NewIterator() *APIKeyIterator {
	if len(p.keys) == 0 {
		return &APIKeyIterator{pool: p}
	}
	idx := atomic.AddUint32(&p.current, 1) - 1
	return &APIKeyIterator{
		pool:     p,
		startIdx: idx,
	}
}

func (it *APIKeyIterator) Next() (string, bool) {
	length := uint32(len(it.pool.keys))
	if length == 0 || it.attempt >= length {
		return "", false
	}
	key := it.pool.keys[(it.startIdx+it.attempt)%length]
	it.attempt++
	return key, true
}

// SearchOutput is the structured result of one search provider call: the
// rendered text returned to the model plus the source entries that text makes
// available to it.
type SearchOutput struct {
	Text  string
	Items []SearchResultItem
}

type SearchProvider interface {
	Search(ctx context.Context, query string, count int, rangeCode string) (SearchOutput, error)
}

// SearchResultItem is one source entry returned by a search provider.
type SearchResultItem = toolshared.WebSearchProfileItem

func noSearchResults(query string) SearchOutput {
	return SearchOutput{Text: fmt.Sprintf("No results for: %s", query)}
}

// buildSearchOutput renders the shared search result layout and returns the
// structured source entries alongside it. Empty source entries are ignored and
// a missing title falls back to the URL.
func buildSearchOutput(header string, intro []string, items []SearchResultItem) SearchOutput {
	lines := []string{header}
	for _, text := range intro {
		if trimmed := strings.TrimSpace(text); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	normalized := items[:0]
	for _, item := range items {
		if strings.TrimSpace(item.URL) == "" {
			continue
		}
		title := item.Title
		if strings.TrimSpace(title) == "" {
			title = item.URL
		}
		item.Title = title
		published := ""
		if item.Published != "" {
			published = "Published: " + item.Published
		}
		lines = appendSearchResult(lines, len(normalized)+1, title, item.URL, published, item.Snippet)
		normalized = append(normalized, item)
	}
	return SearchOutput{Text: strings.Join(lines, "\n"), Items: normalized}
}

// appendSearchResult appends one result using the shared layout: a numbered
// title, the indented URL, then each non-empty detail block indented. Provider
// snippets are excerpts from arbitrary pages, so they may contain hard wraps,
// tabs, and markdown structure. Blank-line runs are collapsed, but line breaks,
// indentation, and tabs are preserved so lists, code, and tables keep meaning.
func appendSearchResult(lines []string, index int, title, resultURL string, details ...string) []string {
	lines = append(lines, fmt.Sprintf(
		"%d. %s\n   %s",
		index,
		singleLineSearchTitle(title),
		strings.TrimSpace(resultURL),
	))
	for _, detail := range details {
		if detail = normalizeSearchSnippet(detail); detail != "" {
			lines = append(lines, "   "+detail)
		}
	}
	return lines
}

// singleLineSearchTitle flattens a result title. A title is a label, not
// markdown content, so a provider-supplied line break must not split the
// numbered header.
func singleLineSearchTitle(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// normalizeSearchSnippet collapses runs of blank lines to a single newline and
// normalizes CRLF, while preserving single line breaks, tabs, and indentation.
// Search snippets are not documents, but their markdown structure still
// matters; flattening every whitespace run would turn lists and code samples
// into one unreadable line.
func normalizeSearchSnippet(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = reBlankLineRuns.ReplaceAllString(text, "\n")
	return strings.Trim(text, "\n")
}

func normalizeSearchRange(raw string) (string, error) {
	rangeCode := strings.ToLower(strings.TrimSpace(raw))
	switch rangeCode {
	case "", "d", "w", "m", "y":
		return rangeCode, nil
	default:
		return "", fmt.Errorf("range must be one of: d, w, m, y")
	}
}

func mapBraveFreshness(rangeCode string) string {
	switch rangeCode {
	case "d":
		return "pd"
	case "w":
		return "pw"
	case "m":
		return "pm"
	case "y":
		return "py"
	default:
		return ""
	}
}

func mapTavilyTimeRange(rangeCode string) string {
	switch rangeCode {
	case "d":
		return "day"
	case "w":
		return "week"
	case "m":
		return "month"
	case "y":
		return "year"
	default:
		return ""
	}
}

func mapPerplexityRecencyFilter(rangeCode string) string {
	switch rangeCode {
	case "d":
		return "day"
	case "w":
		return "week"
	case "m":
		return "month"
	case "y":
		return "year"
	default:
		return ""
	}
}

func mapSearXNGTimeRange(rangeCode string) string {
	switch rangeCode {
	case "d":
		return "day"
	case "w":
		return "week"
	case "m":
		return "month"
	case "y":
		return "year"
	default:
		return ""
	}
}

func mapGLMRecencyFilter(rangeCode string) string {
	switch rangeCode {
	case "d":
		return "oneDay"
	case "w":
		return "oneWeek"
	case "m":
		return "oneMonth"
	case "y":
		return "oneYear"
	default:
		return "noLimit"
	}
}

func mapBaiduRecencyFilter(rangeCode string) string {
	switch rangeCode {
	case "d", "w":
		// Baidu does not expose a day-level filter. Use the closest supported
		// window to keep recency bias instead of silently dropping the filter.
		return "week"
	case "m":
		return "month"
	case "y":
		return "year"
	default:
		return ""
	}
}

func mapKeenablePublishedAfter(rangeCode string, now time.Time) string {
	var since time.Time
	switch rangeCode {
	case "d":
		since = now.AddDate(0, 0, -1)
	case "w":
		since = now.AddDate(0, 0, -7)
	case "m":
		since = now.AddDate(0, -1, 0)
	case "y":
		since = now.AddDate(-1, 0, 0)
	default:
		return ""
	}
	return since.UTC().Format(time.DateOnly)
}

// kagiLens is the time filter of a Kagi search request.
type kagiLens struct {
	TimeRelative string `json:"time_relative,omitempty"`
	TimeAfter    string `json:"time_after,omitempty"`
}

func mapKagiLensTimeFilter(rangeCode string, now time.Time) *kagiLens {
	switch rangeCode {
	case "d":
		return &kagiLens{TimeRelative: "day"}
	case "w":
		return &kagiLens{TimeRelative: "week"}
	case "m":
		return &kagiLens{TimeRelative: "month"}
	case "y":
		return &kagiLens{TimeAfter: now.AddDate(-1, 0, 0).Format(time.DateOnly)}
	default:
		return nil
	}
}

// retryableSearchStatus reports whether a failed search response is worth
// retrying with another API key: rate limits, rejected keys and upstream
// failures are key- or quota-related, every other status is final.
func retryableSearchStatus(status int) bool {
	return status == http.StatusTooManyRequests ||
		status == http.StatusUnauthorized ||
		status == http.StatusForbidden ||
		status >= 500
}

// sendSearchRequest performs one search request and returns its status code
// with the bounded body, already read and closed: the response itself never
// escapes, so no caller can reach a closed body. Providers keep their own
// status handling, error texts and retry decisions; this only removes the
// repeated send/read/close sequence, with the two standard transport errors
// spelled once.
func sendSearchRequest(client *http.Client, req *http.Request) (body []byte, status int, err error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("request failed: %w", err)
	}

	body, err = readSearchBody(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("failed to read response: %w", err)
	}
	return body, resp.StatusCode, nil
}

// readSearchBody reads a search provider response, failing loudly when it is
// larger than maxSearchResponseBytes instead of handing a silently truncated
// body to the parser (which would surface as a misleading JSON error).
func readSearchBody(r io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxSearchResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxSearchResponseBytes {
		return nil, fmt.Errorf("response exceeds %d bytes", maxSearchResponseBytes)
	}
	return body, nil
}

// errorBodySnippet renders an upstream response body for an error message:
// trimmed, cut to limit bytes and marked with "..." when it was cut, so a large
// error page doesn't flood logs or the model. A multi-byte rune straddling the
// cut is dropped rather than split.
func errorBodySnippet(body []byte, limit int) string {
	truncated := len(body) > limit
	if truncated {
		body = body[:limit]
	}
	snippet := strings.TrimSpace(strings.ToValidUTF8(string(body), ""))
	if truncated {
		snippet += "..."
	}
	return snippet
}

type BraveSearchProvider struct {
	keyPool *APIKeyPool
	proxy   string
	client  *http.Client
}

func (p *BraveSearchProvider) Search(
	ctx context.Context,
	query string,
	count int,
	rangeCode string,
) (SearchOutput, error) {
	if p.keyPool == nil || len(p.keyPool.keys) == 0 {
		return SearchOutput{}, errors.New("no API key provided")
	}

	searchURL := fmt.Sprintf("https://api.search.brave.com/res/v1/web/search?q=%s&count=%d",
		url.QueryEscape(query), count)
	if freshness := mapBraveFreshness(rangeCode); freshness != "" {
		searchURL += "&freshness=" + url.QueryEscape(freshness)
	}

	var lastErr error
	iter := p.keyPool.NewIterator()

	for {
		apiKey, ok := iter.Next()
		if !ok {
			break
		}

		req, err := http.NewRequestWithContext(ctx, "GET", searchURL, nil)
		if err != nil {
			return SearchOutput{}, fmt.Errorf("failed to create request: %w", err)
		}

		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-Subscription-Token", apiKey)

		body, status, err := sendSearchRequest(p.client, req)
		if err != nil {
			lastErr = err
			continue
		}

		if status != http.StatusOK {
			lastErr = fmt.Errorf(
				"API error (status %d): %s",
				status,
				errorBodySnippet(body, maxErrorBodyBytes),
			)
			if retryableSearchStatus(status) {
				continue
			}
			return SearchOutput{}, lastErr
		}

		var searchResp struct {
			Web struct {
				Results []struct {
					Title       string `json:"title"`
					URL         string `json:"url"`
					Description string `json:"description"`
				} `json:"results"`
			} `json:"web"`
		}

		if err := json.Unmarshal(body, &searchResp); err != nil {
			// Log error body for debugging
			return SearchOutput{}, fmt.Errorf("failed to parse response: %w", err)
		}

		results := searchResp.Web.Results
		if len(results) == 0 {
			// Log a warning when the API returned 200 but no results.
			// This helps diagnose API format changes or silent errors
			// where the response body does not match the expected structure.
			bodyPreview := string(body)
			if len(bodyPreview) > 300 {
				bodyPreview = bodyPreview[:300]
			}
			logger.WarnCF("web_search", "Brave API returned empty results",
				map[string]any{
					"query":        query,
					"status":       status,
					"body_preview": bodyPreview,
				})
			return noSearchResults(query), nil
		}

		items := make([]SearchResultItem, 0, count)
		for _, item := range results {
			if len(items) >= count {
				break
			}
			items = append(items, SearchResultItem{
				Title:   item.Title,
				URL:     item.URL,
				Snippet: item.Description,
			})
		}
		return buildSearchOutput(fmt.Sprintf("Results for: %s", query), nil, items), nil
	}

	return SearchOutput{}, fmt.Errorf("all api keys failed, last error: %w", lastErr)
}

type TavilySearchProvider struct {
	keyPool *APIKeyPool
	baseURL string
	proxy   string
	client  *http.Client
}

func (p *TavilySearchProvider) Search(
	ctx context.Context,
	query string,
	count int,
	rangeCode string,
) (SearchOutput, error) {
	if p.keyPool == nil || len(p.keyPool.keys) == 0 {
		return SearchOutput{}, errors.New("no API key provided")
	}

	searchURL := p.baseURL
	if searchURL == "" {
		searchURL = "https://api.tavily.com/search"
	}

	var lastErr error
	iter := p.keyPool.NewIterator()

	for {
		apiKey, ok := iter.Next()
		if !ok {
			break
		}

		payload := map[string]any{
			"api_key":             apiKey,
			"query":               query,
			"search_depth":        "advanced",
			"include_answer":      false,
			"include_images":      false,
			"include_raw_content": false,
			"max_results":         count,
		}
		if timeRange := mapTavilyTimeRange(rangeCode); timeRange != "" {
			payload["time_range"] = timeRange
		}

		bodyBytes, err := json.Marshal(payload)
		if err != nil {
			return SearchOutput{}, fmt.Errorf("failed to marshal payload: %w", err)
		}

		req, err := http.NewRequestWithContext(ctx, "POST", searchURL, bytes.NewBuffer(bodyBytes))
		if err != nil {
			return SearchOutput{}, fmt.Errorf("failed to create request: %w", err)
		}

		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", userAgent)

		body, status, err := sendSearchRequest(p.client, req)
		if err != nil {
			lastErr = err
			continue
		}

		if status != http.StatusOK {
			lastErr = fmt.Errorf(
				"tavily api error (status %d): %s",
				status,
				errorBodySnippet(body, maxErrorBodyBytes),
			)
			if retryableSearchStatus(status) {
				continue
			}
			return SearchOutput{}, lastErr
		}

		var searchResp struct {
			Results []struct {
				Title   string `json:"title"`
				URL     string `json:"url"`
				Content string `json:"content"`
			} `json:"results"`
		}

		if err := json.Unmarshal(body, &searchResp); err != nil {
			return SearchOutput{}, fmt.Errorf("failed to parse response: %w", err)
		}

		results := searchResp.Results
		if len(results) == 0 {
			return noSearchResults(query), nil
		}

		items := make([]SearchResultItem, 0, count)
		for _, item := range results {
			if len(items) >= count {
				break
			}
			items = append(items, SearchResultItem{
				Title:   item.Title,
				URL:     item.URL,
				Snippet: item.Content,
			})
		}
		return buildSearchOutput(fmt.Sprintf("Results for: %s (via Tavily)", query), nil, items), nil
	}

	return SearchOutput{}, fmt.Errorf("all api keys failed, last error: %w", lastErr)
}

type KagiSearchProvider struct {
	keyPool *APIKeyPool
	baseURL string
	proxy   string
	client  *http.Client
}

func (p *KagiSearchProvider) Search(
	ctx context.Context,
	query string,
	count int,
	rangeCode string,
) (SearchOutput, error) {
	if p.keyPool == nil || len(p.keyPool.keys) == 0 {
		return SearchOutput{}, errors.New("no API key provided")
	}

	client := p.client
	if client == nil {
		client = &http.Client{Timeout: searchTimeout}
	}

	payload, err := json.Marshal(struct {
		Query      string    `json:"query"`
		Workflow   string    `json:"workflow"`
		Format     string    `json:"format"`
		Limit      int       `json:"limit"`
		SafeSearch bool      `json:"safe_search"`
		Lens       *kagiLens `json:"lens,omitempty"`
	}{query, "search", "json", count, true, mapKagiLensTimeFilter(rangeCode, time.Now().UTC())})
	if err != nil {
		return SearchOutput{}, fmt.Errorf("failed to marshal payload: %w", err)
	}
	searchURL := kagiServerURL(p.baseURL) + "/search"

	var lastErr error
	iter := p.keyPool.NewIterator()

	for {
		apiKey, ok := iter.Next()
		if !ok {
			break
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, searchURL, bytes.NewReader(payload))
		if err != nil {
			return SearchOutput{}, fmt.Errorf("failed to create request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("User-Agent", fmt.Sprintf(userAgentHonest, config.Version))

		body, status, err := sendSearchRequest(client, req)
		if err != nil {
			lastErr = err
			continue
		}

		if status < 200 || status > 299 {
			lastErr = kagiStatusError(status)
			if retryableSearchStatus(status) {
				continue
			}
			return SearchOutput{}, lastErr
		}

		results, err := parseKagiSearchResults(body, count)
		if err != nil {
			return SearchOutput{}, err
		}
		if len(results) == 0 {
			return noSearchResults(query), nil
		}
		if len(results) > count {
			results = results[:count]
		}
		return buildSearchOutput(fmt.Sprintf("Results for: %s (via Kagi)", query), nil, results), nil
	}

	return SearchOutput{}, fmt.Errorf("all api keys failed, last error: %w", lastErr)
}

// KeenableSearchProvider searches the web through the Keenable API.
// It needs no API key: without one it calls the public endpoint, which is
// rate limited per IP. Configured keys switch to the keyed endpoint and are
// rotated like the other key-pool providers.
type KeenableSearchProvider struct {
	keyPool *APIKeyPool
	baseURL string
	proxy   string
	client  *http.Client
}

func (p *KeenableSearchProvider) Search(
	ctx context.Context,
	query string,
	count int,
	rangeCode string,
) (SearchOutput, error) {
	baseURL := strings.TrimSuffix(p.baseURL, "/")
	if baseURL == "" {
		baseURL = keenableDefaultBaseURL
	}

	payload := map[string]any{
		"query":              query,
		"max_results":        count,
		"snippet_max_length": keenableSnippetMaxLength,
	}
	if publishedAfter := mapKeenablePublishedAfter(rangeCode, time.Now()); publishedAfter != "" {
		payload["published_after"] = publishedAfter
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return SearchOutput{}, fmt.Errorf("failed to marshal payload: %w", err)
	}

	// Collect the attempts up front: every configured key, or a single
	// keyless request when none is configured.
	var apiKeys []string
	if p.keyPool != nil {
		iter := p.keyPool.NewIterator()
		for {
			apiKey, ok := iter.Next()
			if !ok {
				break
			}
			apiKeys = append(apiKeys, apiKey)
		}
	}
	keyless := len(apiKeys) == 0
	if keyless {
		apiKeys = []string{""}
	}

	var lastErr error
	for _, apiKey := range apiKeys {
		searchURL := baseURL + "/v1/search"
		if apiKey == "" {
			searchURL = baseURL + "/v1/search/public"
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, searchURL, bytes.NewReader(bodyBytes))
		if err != nil {
			return SearchOutput{}, fmt.Errorf("failed to create request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Keenable-Title", keenableAppTitle)
		if apiKey != "" {
			req.Header.Set("X-Api-Key", apiKey)
		}

		body, status, err := sendSearchRequest(p.client, req)
		if err != nil {
			lastErr = err
			continue
		}

		if status != http.StatusOK {
			lastErr = fmt.Errorf(
				"keenable api error (status %d): %s",
				status,
				errorBodySnippet(body, maxErrorBodyBytes),
			)
			if status == http.StatusTooManyRequests && keyless {
				lastErr = fmt.Errorf(
					"keenable api error (status %d): public rate limit reached, retry later or configure an API key",
					status,
				)
			}
			if retryableSearchStatus(status) {
				continue
			}
			return SearchOutput{}, lastErr
		}

		var searchResp struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Snippet     string `json:"snippet"`
				Description string `json:"description"`
			} `json:"results"`
		}
		if err := json.Unmarshal(body, &searchResp); err != nil {
			return SearchOutput{}, fmt.Errorf("failed to parse response: %w", err)
		}

		results := searchResp.Results
		if len(results) == 0 {
			return noSearchResults(query), nil
		}

		items := make([]SearchResultItem, 0, count)
		for _, item := range results {
			if len(items) >= count {
				break
			}
			content := item.Snippet
			if content == "" {
				content = item.Description
			}
			items = append(items, SearchResultItem{
				Title:   item.Title,
				URL:     item.URL,
				Snippet: content,
			})
		}
		return buildSearchOutput(fmt.Sprintf("Results for: %s (via Keenable)", query), nil, items), nil
	}

	if keyless {
		return SearchOutput{}, lastErr
	}
	return SearchOutput{}, fmt.Errorf("all api keys failed, last error: %w", lastErr)
}

// FirecrawlSearchProvider searches the web through Firecrawl's v2 search API.
// It needs no API key: without one it calls the public keyless cloud endpoint
// (no Authorization header). Configured keys switch to the authenticated API
// and are rotated like the other key-pool providers.
type FirecrawlSearchProvider struct {
	keyPool *APIKeyPool
	baseURL string
	proxy   string
	client  *http.Client
}

func (p *FirecrawlSearchProvider) Search(
	ctx context.Context,
	query string,
	count int,
	rangeCode string,
) (SearchOutput, error) {
	baseURL := strings.TrimSuffix(strings.TrimSpace(p.baseURL), "/")
	if baseURL == "" {
		baseURL = firecrawlDefaultBaseURL
	}
	searchURL := baseURL + "/v2/search"
	if strings.HasSuffix(baseURL, "/v2") {
		searchURL = baseURL + "/search"
	}

	payload := map[string]any{
		"query": query,
		"limit": count,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return SearchOutput{}, fmt.Errorf("failed to marshal payload: %w", err)
	}

	var apiKeys []string
	if p.keyPool != nil {
		iter := p.keyPool.NewIterator()
		for {
			apiKey, ok := iter.Next()
			if !ok {
				break
			}
			apiKeys = append(apiKeys, apiKey)
		}
	}
	keyless := len(apiKeys) == 0
	if keyless {
		apiKeys = []string{""}
	}

	var lastErr error
	for _, apiKey := range apiKeys {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, searchURL, bytes.NewReader(bodyBytes))
		if err != nil {
			return SearchOutput{}, fmt.Errorf("failed to create request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}

		body, status, err := sendSearchRequest(p.client, req)
		if err != nil {
			lastErr = err
			continue
		}

		if status != http.StatusOK {
			lastErr = fmt.Errorf(
				"firecrawl api error (status %d): %s",
				status,
				errorBodySnippet(body, maxErrorBodyBytes),
			)
			if keyless && status == http.StatusTooManyRequests {
				lastErr = fmt.Errorf(
					"firecrawl api error (status %d): keyless rate limit reached, retry later or configure an API key",
					status,
				)
			}
			if retryableSearchStatus(status) {
				continue
			}
			return SearchOutput{}, lastErr
		}

		var searchResp struct {
			Success bool `json:"success"`
			Data    struct {
				Web []struct {
					Title       string `json:"title"`
					URL         string `json:"url"`
					Description string `json:"description"`
				} `json:"web"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &searchResp); err != nil {
			return SearchOutput{}, fmt.Errorf("failed to parse response: %w", err)
		}
		if !searchResp.Success && len(searchResp.Data.Web) == 0 {
			return SearchOutput{}, fmt.Errorf("firecrawl search failed: %s", errorBodySnippet(body, maxErrorBodyBytes))
		}

		results := searchResp.Data.Web
		if len(results) == 0 {
			return noSearchResults(query), nil
		}

		items := make([]SearchResultItem, 0, count)
		for _, item := range results {
			if len(items) >= count {
				break
			}
			items = append(items, SearchResultItem{
				Title:   item.Title,
				URL:     item.URL,
				Snippet: item.Description,
			})
		}
		return buildSearchOutput(fmt.Sprintf("Results for: %s (via Firecrawl)", query), nil, items), nil
	}

	if keyless {
		return SearchOutput{}, lastErr
	}
	return SearchOutput{}, fmt.Errorf("all api keys failed, last error: %w", lastErr)
}

func kagiServerURL(baseURL string) string {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return "https://kagi.com/api/v1"
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.TrimSuffix(baseURL, "/")
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	if strings.HasSuffix(parsed.Path, "/search") {
		parsed.Path = strings.TrimSuffix(parsed.Path, "/search")
	}
	if parsed.Path == "" {
		parsed.Path = "/"
	}
	return strings.TrimRight(parsed.String(), "/")
}

func kagiStatusError(statusCode int) error {
	switch statusCode {
	case http.StatusUnauthorized:
		return fmt.Errorf("Kagi Search API authentication failed (status %d)", statusCode)
	case http.StatusForbidden:
		return fmt.Errorf("Kagi Search API request forbidden (status %d)", statusCode)
	case http.StatusTooManyRequests:
		return fmt.Errorf("Kagi Search API rate limited (status %d)", statusCode)
	default:
		if statusCode >= 500 {
			return fmt.Errorf("Kagi Search API server error (status %d)", statusCode)
		}
		return fmt.Errorf("Kagi Search API error (status %d)", statusCode)
	}
}

type kagiResult struct {
	Type      int    `json:"t"`
	URL       string `json:"url"`
	Title     string `json:"title"`
	Snippet   string `json:"snippet"`
	Time      string `json:"time"`
	Published string `json:"published"`
}

func parseKagiSearchResults(body []byte, count int) ([]SearchResultItem, error) {
	if count <= 0 {
		count = 10
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}
	data := bytes.TrimSpace(envelope.Data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return nil, nil
	}

	results := make([]SearchResultItem, 0, count)
	switch data[0] {
	case '{':
		var modern struct {
			Search []kagiResult `json:"search"`
		}
		if err := json.Unmarshal(data, &modern); err != nil {
			return nil, fmt.Errorf("failed to parse response: %w", err)
		}
		appendKagiResults(&results, modern.Search, count, false)
	case '[':
		var legacy []kagiResult
		if err := json.Unmarshal(data, &legacy); err != nil {
			return nil, fmt.Errorf("failed to parse response: %w", err)
		}
		appendKagiResults(&results, legacy, count, true)
	default:
		return nil, fmt.Errorf("failed to parse response: unexpected data shape")
	}
	return results, nil
}

func appendKagiResults(
	results *[]SearchResultItem,
	items []kagiResult,
	count int,
	requireLegacyType bool,
) {
	for _, item := range items {
		if len(*results) >= count {
			return
		}
		if requireLegacyType && item.Type != 0 {
			continue
		}
		urlStr := strings.TrimSpace(item.URL)
		if urlStr == "" {
			continue
		}
		published := strings.TrimSpace(item.Published)
		if published == "" {
			published = strings.TrimSpace(item.Time)
		}
		*results = append(*results, SearchResultItem{
			Title:     cleanSearchText(item.Title),
			URL:       urlStr,
			Snippet:   cleanSearchText(item.Snippet),
			Published: published,
		})
	}
}

func cleanSearchText(content string) string {
	return strings.TrimSpace(html.UnescapeString(stripTags(content)))
}

type GeminiSearchProvider struct {
	apiKey string
	model  string
	proxy  string
	client *http.Client
}

func (p *GeminiSearchProvider) Search(
	ctx context.Context,
	query string,
	count int,
	rangeCode string,
) (SearchOutput, error) {
	if strings.TrimSpace(p.apiKey) == "" {
		return SearchOutput{}, errors.New("no API key provided")
	}
	model := strings.TrimSpace(p.model)
	if model == "" {
		model = "gemini-2.5-flash"
	}

	payload := map[string]any{
		"contents": []map[string]any{{
			"parts": []map[string]string{{"text": query}},
		}},
		"tools": []map[string]any{{"google_search": map[string]any{}}},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return SearchOutput{}, fmt.Errorf("failed to marshal payload: %w", err)
	}

	endpoint := fmt.Sprintf(
		"https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent",
		url.PathEscape(model),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return SearchOutput{}, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Goog-Api-Key", p.apiKey)
	req.Header.Set("User-Agent", fmt.Sprintf(userAgentHonest, config.Version))

	body, status, err := sendSearchRequest(p.client, req)
	if err != nil {
		return SearchOutput{}, err
	}
	if status != http.StatusOK {
		return SearchOutput{}, fmt.Errorf(
			"gemini search api error (status %d): %s",
			status,
			errorBodySnippet(body, maxErrorBodyBytes),
		)
	}

	var searchResp struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
			GroundingMetadata struct {
				GroundingChunks []struct {
					Web struct {
						URI   string `json:"uri"`
						Title string `json:"title"`
					} `json:"web"`
				} `json:"groundingChunks"`
			} `json:"groundingMetadata"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(body, &searchResp); err != nil {
		return SearchOutput{}, fmt.Errorf("failed to parse response: %w", err)
	}
	if len(searchResp.Candidates) == 0 {
		return noSearchResults(query), nil
	}

	candidate := searchResp.Candidates[0]
	parts := make([]string, 0, len(candidate.Content.Parts))
	for _, part := range candidate.Content.Parts {
		parts = append(parts, part.Text)
	}
	items := make([]SearchResultItem, 0, count)
	for _, chunk := range candidate.GroundingMetadata.GroundingChunks {
		if len(items) >= count {
			break
		}
		if strings.TrimSpace(chunk.Web.URI) == "" {
			continue
		}
		title := strings.TrimSpace(chunk.Web.Title)
		if title == "" {
			title = chunk.Web.URI
		}
		items = append(items, SearchResultItem{
			Title: title,
			URL:   chunk.Web.URI,
		})
	}
	return buildSearchOutput(
		fmt.Sprintf("Results for: %s (via Gemini Google Search)", query),
		parts,
		items,
	), nil
}

func stripTags(content string) string {
	return reTags.ReplaceAllString(content, "")
}

type PerplexitySearchProvider struct {
	keyPool *APIKeyPool
	proxy   string
	client  *http.Client
}

func (p *PerplexitySearchProvider) Search(
	ctx context.Context,
	query string,
	count int,
	rangeCode string,
) (SearchOutput, error) {
	if p.keyPool == nil || len(p.keyPool.keys) == 0 {
		return SearchOutput{}, errors.New("no API key provided")
	}

	searchURL := "https://api.perplexity.ai/chat/completions"

	var lastErr error
	iter := p.keyPool.NewIterator()

	for {
		apiKey, ok := iter.Next()
		if !ok {
			break
		}

		payload := map[string]any{
			"model": "sonar",
			"messages": []map[string]string{
				{
					"role":    "system",
					"content": "You are a search assistant. Provide concise search results with titles, URLs, and brief descriptions in the following format:\n1. Title\n   URL\n   Description\n\nDo not add extra commentary.",
				},
				{
					"role": "user",
					"content": fmt.Sprintf(
						"Search for: %s. Provide up to %d relevant results.",
						query,
						count,
					),
				},
			},
			"max_tokens": 1000,
		}
		if recencyFilter := mapPerplexityRecencyFilter(rangeCode); recencyFilter != "" {
			payload["search_recency_filter"] = recencyFilter
		}

		payloadBytes, err := json.Marshal(payload)
		if err != nil {
			return SearchOutput{}, fmt.Errorf("failed to marshal request: %w", err)
		}

		req, err := http.NewRequestWithContext(
			ctx,
			"POST",
			searchURL,
			strings.NewReader(string(payloadBytes)),
		)
		if err != nil {
			return SearchOutput{}, fmt.Errorf("failed to create request: %w", err)
		}

		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("User-Agent", userAgent)

		body, status, err := sendSearchRequest(p.client, req)
		if err != nil {
			lastErr = err
			continue
		}

		if status != http.StatusOK {
			lastErr = fmt.Errorf("Perplexity API error: %s", errorBodySnippet(body, maxErrorBodyBytes))
			if retryableSearchStatus(status) {
				continue
			}
			return SearchOutput{}, lastErr
		}

		var searchResp struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Citations     []string `json:"citations"`
			SearchResults []struct {
				Title string `json:"title"`
				URL   string `json:"url"`
			} `json:"search_results"`
		}

		if err := json.Unmarshal(body, &searchResp); err != nil {
			return SearchOutput{}, fmt.Errorf("failed to parse response: %w", err)
		}

		if len(searchResp.Choices) == 0 {
			return noSearchResults(query), nil
		}

		content := strings.TrimSpace(searchResp.Choices[0].Message.Content)
		items := make([]SearchResultItem, 0, count)
		for _, result := range searchResp.SearchResults {
			if len(items) >= count {
				break
			}
			if strings.TrimSpace(result.URL) == "" {
				continue
			}
			items = append(items, SearchResultItem{Title: result.Title, URL: result.URL})
		}
		if len(items) == 0 {
			for _, citation := range searchResp.Citations {
				if len(items) >= count {
					break
				}
				if strings.TrimSpace(citation) == "" {
					continue
				}
				items = append(items, SearchResultItem{URL: citation})
			}
		}
		if len(items) == 0 {
			items = parsePerplexityNumberedItems(content, count)
		}
		return buildSearchOutput(
			fmt.Sprintf("Results for: %s (via Perplexity)", query),
			[]string{content},
			items,
		), nil
	}

	return SearchOutput{}, fmt.Errorf("all api keys failed, last error: %w", lastErr)
}

// parsePerplexityNumberedItems extracts the numbered title/URL layout the
// Perplexity prompt asks the model for. Free-form answers without that layout
// return no items rather than inventing sources.
func parsePerplexityNumberedItems(content string, limit int) []SearchResultItem {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	items := make([]SearchResultItem, 0, limit)
	for i := 0; i < len(lines) && len(items) < limit; {
		match := rePerplexityNumberedEntry.FindStringSubmatch(strings.TrimSpace(lines[i]))
		if match == nil {
			i++
			continue
		}
		title := strings.TrimSpace(match[1])
		i++
		resultURL := ""
		if i < len(lines) {
			candidate := strings.TrimSpace(lines[i])
			if candidate != "" && !rePerplexityNumberedEntry.MatchString(candidate) {
				resultURL = candidate
				i++
			}
		}
		var details []string
		for i < len(lines) && rePerplexityNumberedEntry.FindStringSubmatch(strings.TrimSpace(lines[i])) == nil {
			if detail := strings.TrimSpace(lines[i]); detail != "" {
				details = append(details, detail)
			}
			i++
		}
		if strings.TrimSpace(resultURL) == "" {
			continue
		}
		items = append(items, SearchResultItem{
			Title:   title,
			URL:     resultURL,
			Snippet: strings.Join(details, "\n"),
		})
	}
	return items
}

type SearXNGSearchProvider struct {
	baseURL string
	proxy   string
	client  *http.Client
}

func (p *SearXNGSearchProvider) Search(
	ctx context.Context,
	query string,
	count int,
	rangeCode string,
) (SearchOutput, error) {
	if p.baseURL == "" {
		return SearchOutput{}, errors.New("no SearXNG URL provided")
	}

	searchURL := fmt.Sprintf("%s/search?q=%s&format=json&categories=general",
		strings.TrimSuffix(p.baseURL, "/"),
		url.QueryEscape(query))
	if timeRange := mapSearXNGTimeRange(rangeCode); timeRange != "" {
		searchURL += "&time_range=" + url.QueryEscape(timeRange)
	}

	req, err := http.NewRequestWithContext(ctx, "GET", searchURL, nil)
	if err != nil {
		return SearchOutput{}, fmt.Errorf("failed to create request: %w", err)
	}

	client := p.client
	if client == nil {
		client = &http.Client{Timeout: searchTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return SearchOutput{}, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return SearchOutput{}, fmt.Errorf("SearXNG returned status %d", resp.StatusCode)
	}

	var result struct {
		Results []struct {
			Title   string  `json:"title"`
			URL     string  `json:"url"`
			Content string  `json:"content"`
			Engine  string  `json:"engine"`
			Score   float64 `json:"score"`
		} `json:"results"`
	}

	body, err := readSearchBody(resp.Body)
	if err != nil {
		return SearchOutput{}, fmt.Errorf("failed to read response: %w", err)
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return SearchOutput{}, fmt.Errorf("failed to parse response: %w", err)
	}

	if len(result.Results) == 0 {
		return noSearchResults(query), nil
	}

	// Limit results to requested count
	if len(result.Results) > count {
		result.Results = result.Results[:count]
	}

	items := make([]SearchResultItem, 0, len(result.Results))
	for _, r := range result.Results {
		items = append(items, SearchResultItem{
			Title:   r.Title,
			URL:     r.URL,
			Snippet: r.Content,
		})
	}
	return buildSearchOutput(fmt.Sprintf("Results for: %s (via SearXNG)", query), nil, items), nil
}

type GLMSearchProvider struct {
	apiKey       string
	baseURL      string
	searchEngine string
	proxy        string
	client       *http.Client
}

func (p *GLMSearchProvider) Search(
	ctx context.Context,
	query string,
	count int,
	rangeCode string,
) (SearchOutput, error) {
	if p.apiKey == "" {
		return SearchOutput{}, errors.New("no API key provided")
	}

	searchURL := p.baseURL
	if searchURL == "" {
		searchURL = "https://open.bigmodel.cn/api/paas/v4/web_search"
	}

	payload := map[string]any{
		"search_query":  query,
		"search_engine": p.searchEngine,
		"search_intent": false,
		"count":         count,
		"content_size":  "medium",
	}
	if recencyFilter := mapGLMRecencyFilter(rangeCode); recencyFilter != "" {
		payload["search_recency_filter"] = recencyFilter
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return SearchOutput{}, fmt.Errorf("failed to marshal payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", searchURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return SearchOutput{}, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.apiKey)

	body, status, err := sendSearchRequest(p.client, req)
	if err != nil {
		return SearchOutput{}, err
	}

	if status != http.StatusOK {
		return SearchOutput{}, fmt.Errorf(
			"GLM Search API error (status %d): %s",
			status,
			errorBodySnippet(body, maxErrorBodyBytes),
		)
	}

	var searchResp struct {
		SearchResult []struct {
			Title   string `json:"title"`
			Content string `json:"content"`
			Link    string `json:"link"`
		} `json:"search_result"`
	}

	if err := json.Unmarshal(body, &searchResp); err != nil {
		return SearchOutput{}, fmt.Errorf("failed to parse response: %w", err)
	}

	results := searchResp.SearchResult
	if len(results) == 0 {
		return noSearchResults(query), nil
	}

	items := make([]SearchResultItem, 0, count)
	for _, item := range results {
		if len(items) >= count {
			break
		}
		items = append(items, SearchResultItem{
			Title:   item.Title,
			URL:     item.Link,
			Snippet: item.Content,
		})
	}
	return buildSearchOutput(fmt.Sprintf("Results for: %s (via GLM Search)", query), nil, items), nil
}

type BaiduSearchProvider struct {
	apiKey  string
	baseURL string
	proxy   string
	client  *http.Client
}

func (p *BaiduSearchProvider) Search(
	ctx context.Context,
	query string,
	count int,
	rangeCode string,
) (SearchOutput, error) {
	if p.apiKey == "" {
		return SearchOutput{}, errors.New("no API key provided")
	}

	searchURL := p.baseURL
	if searchURL == "" {
		searchURL = "https://qianfan.baidubce.com/v2/ai_search/web_search"
	}

	payload := map[string]any{
		"messages": []map[string]string{
			{
				"role":    "user",
				"content": query,
			},
		},
		"search_source":        "baidu_search_v2",
		"resource_type_filter": []map[string]any{{"type": "web", "top_k": count}},
	}
	if recencyFilter := mapBaiduRecencyFilter(rangeCode); recencyFilter != "" {
		payload["search_recency_filter"] = recencyFilter
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return SearchOutput{}, fmt.Errorf("failed to marshal payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", searchURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return SearchOutput{}, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.apiKey)

	resp, err := p.client.Do(req)
	if err != nil {
		return SearchOutput{}, fmt.Errorf("baidu search request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := readSearchBody(resp.Body)
	if err != nil {
		return SearchOutput{}, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return SearchOutput{}, fmt.Errorf(
			"baidu search API error %d: %s",
			resp.StatusCode,
			errorBodySnippet(body, maxErrorBodyBytes),
		)
	}

	var result struct {
		References []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"references"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return SearchOutput{}, fmt.Errorf("failed to parse response: %w", err)
	}

	if len(result.References) == 0 {
		return noSearchResults(query), nil
	}

	items := make([]SearchResultItem, 0, count)
	for _, item := range result.References {
		if len(items) >= count {
			break
		}
		items = append(items, SearchResultItem{
			Title:   item.Title,
			URL:     item.URL,
			Snippet: item.Content,
		})
	}
	return buildSearchOutput(fmt.Sprintf("Results for: %s (via Baidu Search)", query), nil, items), nil
}

type WebSearchTool struct {
	provider         SearchProvider
	maxResults       int
	providerResolver func(query string) (SearchProvider, int)
	providerOrder    func(query string) []webSearchProvider
	multiProviders   []webSearchProvider
	multiConcurrency int
	shuffleProviders func([]webSearchProvider)
}

func (t *WebSearchTool) searchResult(ctx context.Context, result SearchOutput) *toolshared.ToolResult {
	toolResult := &toolshared.ToolResult{
		ForLLM:          result.Text,
		ForUser:         result.Text,
		UntrustedSource: security.SourceWebSearch,
	}
	if toolshared.PortableProfileCaptureEnabled(ctx) {
		toolResult.PortableProfile = &toolshared.PortableProfile{
			WebSearch: &toolshared.WebSearchProfileResult{Items: result.Items},
		}
	}
	return toolResult
}

type WebSearchToolOptions struct {
	Provider              string
	MultiConcurrency      int
	BraveAPIKeys          []string
	BraveMaxResults       int
	BraveEnabled          bool
	TavilyAPIKeys         []string
	TavilyBaseURL         string
	TavilyMaxResults      int
	TavilyEnabled         bool
	KagiAPIKeys           []string
	KagiBaseURL           string
	KagiMaxResults        int
	KagiEnabled           bool
	KeenableAPIKeys       []string
	KeenableBaseURL       string
	KeenableMaxResults    int
	KeenableEnabled       bool
	FirecrawlAPIKeys      []string
	FirecrawlBaseURL      string
	FirecrawlMaxResults   int
	FirecrawlEnabled      bool
	GeminiAPIKey          string
	GeminiModel           string
	GeminiMaxResults      int
	GeminiEnabled         bool
	PerplexityAPIKeys     []string
	PerplexityMaxResults  int
	PerplexityEnabled     bool
	SearXNGBaseURL        string
	SearXNGMaxResults     int
	SearXNGEnabled        bool
	GLMSearchAPIKey       string
	GLMSearchBaseURL      string
	GLMSearchEngine       string
	GLMSearchMaxResults   int
	GLMSearchEnabled      bool
	BaiduSearchAPIKey     string
	BaiduSearchBaseURL    string
	BaiduSearchMaxResults int
	BaiduSearchEnabled    bool
	Proxy                 string
}

func WebSearchToolOptionsFromConfig(cfg *config.Config) WebSearchToolOptions {
	return WebSearchToolOptions{
		Provider:              cfg.Tools.Web.Provider,
		MultiConcurrency:      cfg.Tools.Web.MultiConcurrency,
		BraveAPIKeys:          cfg.Tools.Web.Brave.APIKeys.Values(),
		BraveMaxResults:       cfg.Tools.Web.Brave.MaxResults,
		BraveEnabled:          cfg.Tools.Web.Brave.Enabled,
		TavilyAPIKeys:         cfg.Tools.Web.Tavily.APIKeys.Values(),
		TavilyBaseURL:         cfg.Tools.Web.Tavily.BaseURL,
		TavilyMaxResults:      cfg.Tools.Web.Tavily.MaxResults,
		TavilyEnabled:         cfg.Tools.Web.Tavily.Enabled,
		KagiAPIKeys:           cfg.Tools.Web.Kagi.APIKeys.Values(),
		KagiBaseURL:           cfg.Tools.Web.Kagi.BaseURL,
		KagiMaxResults:        cfg.Tools.Web.Kagi.MaxResults,
		KagiEnabled:           cfg.Tools.Web.Kagi.Enabled,
		KeenableAPIKeys:       cfg.Tools.Web.Keenable.APIKeys.Values(),
		KeenableBaseURL:       cfg.Tools.Web.Keenable.BaseURL,
		KeenableMaxResults:    cfg.Tools.Web.Keenable.MaxResults,
		KeenableEnabled:       cfg.Tools.Web.Keenable.Enabled,
		FirecrawlAPIKeys:      cfg.Tools.Web.Firecrawl.APIKeys.Values(),
		FirecrawlBaseURL:      cfg.Tools.Web.Firecrawl.BaseURL,
		FirecrawlMaxResults:   cfg.Tools.Web.Firecrawl.MaxResults,
		FirecrawlEnabled:      cfg.Tools.Web.Firecrawl.Enabled,
		GeminiAPIKey:          cfg.Tools.Web.Gemini.APIKey.String(),
		GeminiModel:           cfg.Tools.Web.Gemini.Model,
		GeminiMaxResults:      cfg.Tools.Web.Gemini.MaxResults,
		GeminiEnabled:         cfg.Tools.Web.Gemini.Enabled,
		PerplexityAPIKeys:     cfg.Tools.Web.Perplexity.APIKeys.Values(),
		PerplexityMaxResults:  cfg.Tools.Web.Perplexity.MaxResults,
		PerplexityEnabled:     cfg.Tools.Web.Perplexity.Enabled,
		SearXNGBaseURL:        cfg.Tools.Web.SearXNG.BaseURL,
		SearXNGMaxResults:     cfg.Tools.Web.SearXNG.MaxResults,
		SearXNGEnabled:        cfg.Tools.Web.SearXNG.Enabled,
		GLMSearchAPIKey:       cfg.Tools.Web.GLMSearch.APIKey.String(),
		GLMSearchBaseURL:      cfg.Tools.Web.GLMSearch.BaseURL,
		GLMSearchEngine:       cfg.Tools.Web.GLMSearch.SearchEngine,
		GLMSearchMaxResults:   cfg.Tools.Web.GLMSearch.MaxResults,
		GLMSearchEnabled:      cfg.Tools.Web.GLMSearch.Enabled,
		BaiduSearchAPIKey:     cfg.Tools.Web.BaiduSearch.APIKey.String(),
		BaiduSearchBaseURL:    cfg.Tools.Web.BaiduSearch.BaseURL,
		BaiduSearchMaxResults: cfg.Tools.Web.BaiduSearch.MaxResults,
		BaiduSearchEnabled:    cfg.Tools.Web.BaiduSearch.Enabled,
		Proxy:                 cfg.Tools.Web.Proxy,
	}
}

func WebSearchProviderReady(opts WebSearchToolOptions, name string) bool {
	return opts.providerReady(name)
}

func ResolveWebSearchProviderName(opts WebSearchToolOptions, query string) (string, error) {
	return opts.resolveProviderName(query)
}

var (
	knownWebSearchProviders       = config.WebSearchProviderNames()
	autoPrimaryWebSearchProviders = []string{
		"perplexity",
		"brave",
		"kagi",
		"searxng",
		"tavily",
		"gemini",
		"keenable",
		"firecrawl",
	}
	autoFallbackWebSearchProviders = []string{"baidu_search", "glm_search"}
)

func isKnownWebSearchProvider(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	for _, known := range knownWebSearchProviders {
		if name == known {
			return true
		}
	}
	return false
}

func (opts WebSearchToolOptions) providerReady(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "multi":
		for _, provider := range knownWebSearchProviders {
			if opts.providerReady(provider) {
				return true
			}
		}
		return false
	case "gemini":
		return opts.GeminiEnabled && strings.TrimSpace(opts.GeminiAPIKey) != ""
	case "brave":
		return opts.BraveEnabled && len(opts.BraveAPIKeys) > 0
	case "tavily":
		return opts.TavilyEnabled && len(opts.TavilyAPIKeys) > 0
	case "kagi":
		return opts.KagiEnabled && len(opts.KagiAPIKeys) > 0
	case "keenable":
		// No key needed: the public endpoint is used when none is configured.
		return opts.KeenableEnabled
	case "firecrawl":
		// No key needed: the public keyless cloud endpoint is used when none is configured.
		return opts.FirecrawlEnabled
	case "perplexity":
		return opts.PerplexityEnabled && len(opts.PerplexityAPIKeys) > 0
	case "searxng":
		return opts.SearXNGEnabled && strings.TrimSpace(opts.SearXNGBaseURL) != ""
	case "glm_search":
		return opts.GLMSearchEnabled && strings.TrimSpace(opts.GLMSearchAPIKey) != ""
	case "baidu_search":
		return opts.BaiduSearchEnabled && strings.TrimSpace(opts.BaiduSearchAPIKey) != ""
	default:
		return false
	}
}

func (opts WebSearchToolOptions) normalizedProviderName() string {
	providerName := strings.ToLower(strings.TrimSpace(opts.Provider))
	if providerName != "" &&
		providerName != "auto" &&
		providerName != "multi" &&
		!isKnownWebSearchProvider(providerName) {
		// Tolerate stale or manually edited config values at runtime by
		// treating them as "auto" and falling back to the next ready provider.
		return "auto"
	}
	return providerName
}

// resolveProviderNames returns the ready providers to try, in order. An
// explicitly configured ready provider is the only candidate; otherwise the
// auto order applies. The caller can try the remaining candidates when one
// fails or returns no results.
func (opts WebSearchToolOptions) resolveProviderNames() []string {
	providerName := opts.normalizedProviderName()
	if providerName == "multi" {
		return nil
	}
	if providerName != "" && providerName != "auto" && opts.providerReady(providerName) {
		return []string{providerName}
	}

	names := make([]string, 0, len(autoPrimaryWebSearchProviders)+len(autoFallbackWebSearchProviders))
	for _, name := range autoPrimaryWebSearchProviders {
		if opts.providerReady(name) {
			names = append(names, name)
		}
	}
	for _, name := range autoFallbackWebSearchProviders {
		if opts.providerReady(name) {
			names = append(names, name)
		}
	}
	return names
}

func (opts WebSearchToolOptions) resolveProviderName(_ string) (string, error) {
	providerName := opts.normalizedProviderName()
	if providerName == "multi" {
		if opts.providerReady("multi") {
			return "multi", nil
		}
		return "", nil
	}
	names := opts.resolveProviderNames()
	if len(names) > 0 {
		return names[0], nil
	}
	return "", nil
}

func (opts WebSearchToolOptions) providerByName(name string) (SearchProvider, int, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "auto", "multi":
		return nil, 0, nil
	case "perplexity":
		if !opts.providerReady("perplexity") {
			return nil, 0, nil
		}
		client, err := utils.CreateHTTPClient(opts.Proxy, perplexityTimeout)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to create HTTP client for Perplexity: %w", err)
		}
		maxResults := 10
		if opts.PerplexityMaxResults > 0 {
			maxResults = min(opts.PerplexityMaxResults, 10)
		}
		return &PerplexitySearchProvider{
			keyPool: NewAPIKeyPool(opts.PerplexityAPIKeys),
			proxy:   opts.Proxy,
			client:  client,
		}, maxResults, nil
	case "brave":
		if !opts.providerReady("brave") {
			return nil, 0, nil
		}
		client, err := utils.CreateHTTPClient(opts.Proxy, searchTimeout)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to create HTTP client for Brave: %w", err)
		}
		maxResults := 10
		if opts.BraveMaxResults > 0 {
			maxResults = min(opts.BraveMaxResults, 10)
		}
		return &BraveSearchProvider{
			keyPool: NewAPIKeyPool(opts.BraveAPIKeys),
			proxy:   opts.Proxy,
			client:  client,
		}, maxResults, nil
	case "gemini":
		if !opts.providerReady("gemini") {
			return nil, 0, nil
		}
		client, err := utils.CreateHTTPClient(opts.Proxy, searchTimeout)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to create HTTP client for Gemini: %w", err)
		}
		maxResults := 10
		if opts.GeminiMaxResults > 0 {
			maxResults = min(opts.GeminiMaxResults, 10)
		}
		return &GeminiSearchProvider{
			apiKey: opts.GeminiAPIKey,
			model:  opts.GeminiModel,
			proxy:  opts.Proxy,
			client: client,
		}, maxResults, nil
	case "searxng":
		if !opts.providerReady("searxng") {
			return nil, 0, nil
		}
		client, err := utils.CreateHTTPClient(opts.Proxy, searchTimeout)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to create HTTP client for SearXNG: %w", err)
		}
		maxResults := 10
		if opts.SearXNGMaxResults > 0 {
			maxResults = min(opts.SearXNGMaxResults, 10)
		}
		return &SearXNGSearchProvider{
			baseURL: opts.SearXNGBaseURL,
			proxy:   opts.Proxy,
			client:  client,
		}, maxResults, nil
	case "tavily":
		if !opts.providerReady("tavily") {
			return nil, 0, nil
		}
		client, err := utils.CreateHTTPClient(opts.Proxy, searchTimeout)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to create HTTP client for Tavily: %w", err)
		}
		maxResults := 10
		if opts.TavilyMaxResults > 0 {
			maxResults = min(opts.TavilyMaxResults, 10)
		}
		return &TavilySearchProvider{
			keyPool: NewAPIKeyPool(opts.TavilyAPIKeys),
			baseURL: opts.TavilyBaseURL,
			proxy:   opts.Proxy,
			client:  client,
		}, maxResults, nil
	case "kagi":
		if !opts.providerReady("kagi") {
			return nil, 0, nil
		}
		client, err := utils.CreateHTTPClient(opts.Proxy, searchTimeout)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to create HTTP client for Kagi: %w", err)
		}
		maxResults := 10
		if opts.KagiMaxResults > 0 {
			maxResults = min(opts.KagiMaxResults, 10)
		}
		return &KagiSearchProvider{
			keyPool: NewAPIKeyPool(opts.KagiAPIKeys),
			baseURL: opts.KagiBaseURL,
			proxy:   opts.Proxy,
			client:  client,
		}, maxResults, nil
	case "keenable":
		if !opts.providerReady("keenable") {
			return nil, 0, nil
		}
		client, err := utils.CreateHTTPClient(opts.Proxy, searchTimeout)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to create HTTP client for Keenable: %w", err)
		}
		maxResults := 10
		if opts.KeenableMaxResults > 0 {
			maxResults = min(opts.KeenableMaxResults, 10)
		}
		return &KeenableSearchProvider{
			keyPool: NewAPIKeyPool(opts.KeenableAPIKeys),
			baseURL: opts.KeenableBaseURL,
			proxy:   opts.Proxy,
			client:  client,
		}, maxResults, nil
	case "firecrawl":
		if !opts.providerReady("firecrawl") {
			return nil, 0, nil
		}
		client, err := utils.CreateHTTPClient(opts.Proxy, searchTimeout)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to create HTTP client for Firecrawl: %w", err)
		}
		maxResults := 10
		if opts.FirecrawlMaxResults > 0 {
			maxResults = min(opts.FirecrawlMaxResults, 10)
		}
		return &FirecrawlSearchProvider{
			keyPool: NewAPIKeyPool(opts.FirecrawlAPIKeys),
			baseURL: opts.FirecrawlBaseURL,
			proxy:   opts.Proxy,
			client:  client,
		}, maxResults, nil
	case "baidu_search":
		if !opts.providerReady("baidu_search") {
			return nil, 0, nil
		}
		client, err := utils.CreateHTTPClient(opts.Proxy, perplexityTimeout)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to create HTTP client for Baidu Search: %w", err)
		}
		maxResults := 10
		if opts.BaiduSearchMaxResults > 0 {
			maxResults = min(opts.BaiduSearchMaxResults, 10)
		}
		return &BaiduSearchProvider{
			apiKey:  opts.BaiduSearchAPIKey,
			baseURL: opts.BaiduSearchBaseURL,
			proxy:   opts.Proxy,
			client:  client,
		}, maxResults, nil
	case "glm_search":
		if !opts.providerReady("glm_search") {
			return nil, 0, nil
		}
		client, err := utils.CreateHTTPClient(opts.Proxy, searchTimeout)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to create HTTP client for GLM Search: %w", err)
		}
		searchEngine := opts.GLMSearchEngine
		if searchEngine == "" {
			searchEngine = "search_std"
		}
		maxResults := 10
		if opts.GLMSearchMaxResults > 0 {
			maxResults = min(opts.GLMSearchMaxResults, 10)
		}
		return &GLMSearchProvider{
			apiKey:       opts.GLMSearchAPIKey,
			baseURL:      opts.GLMSearchBaseURL,
			searchEngine: searchEngine,
			proxy:        opts.Proxy,
			client:       client,
		}, maxResults, nil
	default:
		return nil, 0, fmt.Errorf("unknown web search provider %q", name)
	}
}

func (opts WebSearchToolOptions) buildProviderRegistry() (
	func(query string) (SearchProvider, int),
	[]webSearchProvider,
	error,
) {
	providersByName := make(map[string]webSearchProvider, len(knownWebSearchProviders))
	providers := make([]webSearchProvider, 0, len(knownWebSearchProviders))

	for _, name := range knownWebSearchProviders {
		if !opts.providerReady(name) {
			continue
		}
		provider, maxResults, err := opts.providerByName(name)
		if err != nil {
			return nil, nil, err
		}
		if provider == nil {
			continue
		}
		candidate := webSearchProvider{
			name:       name,
			provider:   provider,
			maxResults: maxResults,
		}
		providersByName[name] = candidate
		providers = append(providers, candidate)
	}

	return func(query string) (SearchProvider, int) {
		name, err := opts.resolveProviderName(query)
		if err != nil {
			return nil, 0
		}
		candidate, ok := providersByName[name]
		if !ok {
			return nil, 0
		}
		return candidate.provider, candidate.maxResults
	}, providers, nil
}

func NewWebSearchTool(opts WebSearchToolOptions) (*WebSearchTool, error) {
	resolver, providers, err := opts.buildProviderRegistry()
	if err != nil {
		return nil, err
	}
	if len(providers) == 0 {
		return nil, nil
	}

	provider, maxResults := resolver("")
	var multiProviders []webSearchProvider
	var providerOrder func(query string) []webSearchProvider
	if opts.normalizedProviderName() == "multi" {
		provider = providers[0].provider
		maxResults = providers[0].maxResults
		multiProviders = providers
	} else {
		providersByName := make(map[string]webSearchProvider, len(providers))
		for _, candidate := range providers {
			providersByName[candidate.name] = candidate
		}
		providerOrder = func(_ string) []webSearchProvider {
			names := opts.resolveProviderNames()
			ordered := make([]webSearchProvider, 0, len(names))
			for _, name := range names {
				if candidate, ok := providersByName[name]; ok {
					ordered = append(ordered, candidate)
				}
			}
			return ordered
		}
	}
	if provider == nil {
		return nil, nil
	}

	return &WebSearchTool{
		provider:         provider,
		maxResults:       maxResults,
		providerResolver: resolver,
		providerOrder:    providerOrder,
		multiProviders:   multiProviders,
		multiConcurrency: opts.MultiConcurrency,
	}, nil
}

func (t *WebSearchTool) Name() string {
	return "web_search"
}

func (t *WebSearchTool) Description() string {
	return "Search the web for current information. Supports query, count, and an optional temporal range filter. Returns titles, URLs, and snippets from search results."
}

func (t *WebSearchTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "Search query",
			},
			"count": map[string]any{
				"type":        "integer",
				"description": "Number of results (default: 10, max: 10)",
				"minimum":     1.0,
				"maximum":     10.0,
			},
			"range": map[string]any{
				"type":        "string",
				"description": "Optional time filter: d (day), w (week), m (month), y (year)",
				"enum":        []string{"d", "w", "m", "y"},
			},
		},
		"required": []string{"query"},
	}
}

func (t *WebSearchTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	query, ok := args["query"].(string)
	if !ok || strings.TrimSpace(query) == "" {
		return toolshared.ErrorResult("query is required")
	}
	query = strings.TrimSpace(query)

	rangeCode, err := normalizeSearchRange("")
	if err != nil {
		return toolshared.ErrorResult(err.Error())
	}
	if rawRange, exists := args["range"]; exists {
		rangeStr, ok := rawRange.(string)
		if !ok {
			return toolshared.ErrorResult("range must be a string")
		}
		rangeCode, err = normalizeSearchRange(rangeStr)
		if err != nil {
			return toolshared.ErrorResult(err.Error())
		}
	}

	if len(t.multiProviders) > 0 {
		count64, countErr := toolshared.Int64Arg(args, "count", 10)
		if countErr != nil {
			return toolshared.ErrorResult(countErr.Error())
		}
		count := 10
		if count64 > 0 && count64 <= 10 {
			count = int(count64)
		}
		result, searchErr := t.searchMulti(ctx, query, count, rangeCode)
		if searchErr != nil {
			return toolshared.ErrorResult(fmt.Sprintf("search failed: %v", searchErr))
		}
		return t.searchResult(ctx, result)
	}

	if t.providerOrder != nil {
		candidates := t.providerOrder(query)
		if len(candidates) == 0 {
			return toolshared.ErrorResult("search provider is not configured")
		}
		var lastErr error
		var lastResult SearchOutput
		hadEmpty := false
		for _, candidate := range candidates {
			count64, countErr := toolshared.Int64Arg(args, "count", int64(candidate.maxResults))
			if countErr != nil {
				return toolshared.ErrorResult(countErr.Error())
			}
			count := candidate.maxResults
			if count64 > 0 && count64 <= 10 {
				count = min(int(count64), candidate.maxResults)
			}
			result, searchErr := candidate.provider.Search(ctx, query, count, rangeCode)
			if searchErr != nil {
				lastErr = fmt.Errorf("%s: %w", candidate.name, searchErr)
				continue
			}
			if isEmptySearchResult(result) {
				lastResult = result
				hadEmpty = true
				continue
			}
			return t.searchResult(ctx, result)
		}
		if hadEmpty {
			return t.searchResult(ctx, lastResult)
		}
		if lastErr != nil {
			return toolshared.ErrorResult(fmt.Sprintf("search failed: %v", lastErr))
		}
		return toolshared.ErrorResult("search provider is not configured")
	}

	provider := t.provider
	maxResults := t.maxResults
	if t.providerResolver != nil {
		provider, maxResults = t.providerResolver(query)
	}
	if provider == nil {
		return toolshared.ErrorResult("search provider is not configured")
	}

	count64, err := toolshared.Int64Arg(args, "count", int64(maxResults))
	if err != nil {
		return toolshared.ErrorResult(err.Error())
	}
	count := maxResults
	if count64 > 0 && count64 <= 10 {
		count = min(int(count64), maxResults)
	}

	result, err := provider.Search(ctx, query, count, rangeCode)
	if err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("search failed: %v", err))
	}
	return t.searchResult(ctx, result)
}

type WebFetchTool struct {
	maxChars        int
	proxy           string
	client          *http.Client
	format          string
	fetchLimitBytes int64
	whitelist       *utils.PrivateHostWhitelist
}

func NewWebFetchTool(maxChars int, format string, fetchLimitBytes int64) (*WebFetchTool, error) {
	// createHTTPClient cannot fail with an empty proxy string.
	return NewWebFetchToolWithConfig(maxChars, "", format, fetchLimitBytes, nil)
}

// allowPrivateWebFetchHosts controls whether loopback/private hosts are allowed.
// This is false in normal runtime to reduce SSRF exposure, and tests can override it temporarily.
var allowPrivateWebFetchHosts atomic.Bool

func NewWebFetchToolWithProxy(
	maxChars int,
	proxy string,
	format string,
	fetchLimitBytes int64,
	privateHostWhitelist []string,
) (*WebFetchTool, error) {
	return NewWebFetchToolWithConfig(maxChars, proxy, format, fetchLimitBytes, privateHostWhitelist)
}

func NewWebFetchToolWithConfig(
	maxChars int,
	proxy string,
	format string,
	fetchLimitBytes int64,
	privateHostWhitelist []string,
) (*WebFetchTool, error) {
	if maxChars <= 0 {
		maxChars = defaultMaxChars
	}
	whitelist, err := utils.NewPrivateHostWhitelist(privateHostWhitelist)
	if err != nil {
		return nil, fmt.Errorf("failed to parse web fetch private host whitelist: %w", err)
	}
	client, err := utils.CreateSafeHTTPClient(utils.SafeHTTPClientOptions{
		ProxyURL:             proxy,
		Timeout:              fetchTimeout,
		PrivateHostWhitelist: privateHostWhitelist,
		AllowPrivateHosts: func() bool {
			return allowPrivateWebFetchHosts.Load()
		},
		MaxRedirects: maxRedirects,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP client for web fetch: %w", err)
	}
	if fetchLimitBytes <= 0 {
		fetchLimitBytes = 10 * 1024 * 1024 // Security Fallback
	}
	return &WebFetchTool{
		maxChars:        maxChars,
		proxy:           proxy,
		client:          client,
		format:          format,
		fetchLimitBytes: fetchLimitBytes,
		whitelist:       whitelist,
	}, nil
}

func (t *WebFetchTool) Name() string {
	return "web_fetch"
}

func (t *WebFetchTool) Description() string {
	return "Fetch a URL and extract readable content (HTML to text). Use this to get weather info, news, articles, or any web content."
}

func (t *WebFetchTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"url": map[string]any{
				"type":        "string",
				"description": "URL to fetch",
			},
			"maxChars": map[string]any{
				"type":        "integer",
				"description": "Maximum characters to extract",
				"minimum":     float64(minMaxChars),
			},
		},
		"required": []string{"url"},
	}
}

func (t *WebFetchTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	urlStr, ok := args["url"].(string)
	if !ok {
		return toolshared.ErrorResult("url is required")
	}

	parsedURL, err := url.Parse(urlStr)
	if err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("invalid URL: %v", err))
	}

	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return toolshared.ErrorResult("only http/https URLs are allowed")
	}

	if parsedURL.Host == "" {
		return toolshared.ErrorResult("missing domain in URL")
	}

	// Lightweight pre-flight: block obvious localhost/literal-IP without DNS resolution.
	// The real SSRF guard is utils.NewSafeDialContext at connect time.
	hostname := parsedURL.Hostname()
	if utils.IsObviousPrivateHost(hostname, t.whitelist, func() bool {
		return allowPrivateWebFetchHosts.Load()
	}) {
		return toolshared.ErrorResult("fetching private or local network hosts is not allowed")
	}

	// A per-call maxChars may only lower the configured flood guard: the value
	// comes from the model, so an out-of-range number must not be able to
	// disable truncation entirely. Requests below the advertised floor are
	// raised to it, but never above the configured budget.
	maxChars := t.maxChars
	if limit, ok := toolshared.ToolResultBudgetFromContext(ctx); ok && limit > 0 && limit < maxChars {
		maxChars = limit
	}
	if mc, ok := args["maxChars"].(float64); ok {
		if mc < minMaxChars {
			mc = minMaxChars
		}
		if mc > float64(maxChars) {
			mc = float64(maxChars)
		}
		maxChars = int(mc)
	}
	captureProfile := toolshared.PortableProfileCaptureEnabled(ctx)

	doFetch := func(ua string) (*http.Response, []byte, error) {
		req, reqErr := http.NewRequestWithContext(ctx, "GET", urlStr, nil)
		if reqErr != nil {
			return nil, nil, fmt.Errorf("failed to create request: %w", reqErr)
		}
		utils.AllowConfiguredProxyFirstHop(req, t.client.Transport)
		req.Header.Set("User-Agent", ua)
		resp, doErr := t.client.Do(req)
		if doErr != nil {
			return nil, nil, fmt.Errorf("request failed: %w", doErr)
		}
		readLimit := t.fetchLimitBytes
		if resp.StatusCode == http.StatusPaymentRequired {
			// Payment details live in headers, so a huge 402 body must not
			// prevent parsing them or force buffering the whole error page.
			// Use the same limit the old x402 package used for challenge parsing.
			const maxChallengeBytes = 64 << 10
			readLimit = int64(maxChallengeBytes)
		}
		resp.Body = http.MaxBytesReader(nil, resp.Body, readLimit)

		b, readErr := io.ReadAll(resp.Body)
		return resp, b, readErr
	}

	resp, body, err := doFetch(userAgent)
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}

	if resp != nil && resp.StatusCode == http.StatusPaymentRequired {
		// A 402 is not a generic fetch failure: the server has told us the
		// resource is paid. Signal payment required without parsing x402 details.
		return paymentRequiredResult(urlStr, resp, body, captureProfile)
	}

	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return webFetchErrorWithStatus(
				fmt.Sprintf(
					"failed to read response: size exceeded %d bytes limit",
					t.fetchLimitBytes,
				),
				resp,
				captureProfile,
			)
		}
		return webFetchErrorWithStatus(err.Error(), resp, captureProfile)
	}

	// Cloudflare (and similar WAFs) signal bot challenges with 403 + cf-mitigated: challenge.
	// Retry once with an honest User-Agent that identifies picoclaw, which some
	// operators explicitly allow-list for AI assistants.
	if resp.StatusCode == http.StatusForbidden && resp.Header.Get("Cf-Mitigated") == "challenge" {
		logger.DebugCF("tool", "Cloudflare challenge detected, retrying with honest User-Agent",
			map[string]any{"url": urlStr})
		honestUA := fmt.Sprintf(userAgentHonest, config.Version)
		resp2, body2, err2 := doFetch(honestUA)
		if resp2 != nil && resp2.Body != nil {
			defer resp2.Body.Close()
		}

		switch {
		case resp2 != nil && resp2.StatusCode == http.StatusPaymentRequired:
			// The retry hit a paid resource. Keep the response so the payment
			// challenge can be parsed even if the bounded body read failed.
			resp, body = resp2, body2
		case err2 == nil:
			resp, body = resp2, body2
		default:
			var maxBytesErr *http.MaxBytesError
			if errors.As(err2, &maxBytesErr) {
				return webFetchErrorWithStatus(
					fmt.Sprintf("failed to read response: size exceeded %d bytes limit", t.fetchLimitBytes),
					resp2,
					captureProfile,
				)
			}
			return webFetchErrorWithStatus(err2.Error(), resp2, captureProfile)
		}
	}

	if resp.StatusCode == http.StatusPaymentRequired {
		// A 402 is not a generic fetch failure: the server has told us the
		// resource is paid. Signal payment required without parsing x402 details.
		return paymentRequiredResult(urlStr, resp, body, captureProfile)
	}

	bodyStr := string(body)
	contentType := resp.Header.Get("Content-Type")

	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		// The most common error here is "mime: no media type" if the header is empty.
		logger.WarnCF("tool", "Failed to parse Content-Type", map[string]any{
			"raw_header": contentType,
			"error":      err.Error(),
		})

		// security fallback
		mediaType = "application/octet-stream"
	}

	charset, hasCharset := params["charset"]
	if hasCharset {
		// If the charset is not utf-8, we might have to convert the bodyStr
		// before passing it to the HTML/Markdown parser
		if strings.ToLower(charset) != "utf-8" {
			logger.WarnCF(
				"tool",
				"Note: the content is not in UTF-8",
				map[string]any{"charset": charset},
			)
		}
	}

	var text, extractor string

	switch {
	case mediaType == "application/json":
		// json.Indent validates and formats the document without building an
		// interface{} tree, so a large payload does not pay reflection and
		// per-value allocations just to be re-marshaled.
		var formatted bytes.Buffer
		if err := json.Indent(&formatted, body, "", "  "); err != nil {
			text = bodyStr
			extractor = "raw"
			break
		}

		text = formatted.String()
		extractor = "json"

	case isHTMLContentType(mediaType, bodyStr):
		switch strings.ToLower(t.format) {
		case "markdown":
			var err error
			text, err = utils.HtmlToMarkdown(bodyStr)
			if err != nil {
				logger.DebugCF(
					"tool",
					"Markdown extraction failed, falling back to plaintext",
					map[string]any{"url": urlStr, "error": err.Error()},
				)
			}
			if strings.TrimSpace(text) == "" {
				logger.DebugCF(
					"tool",
					"Markdown extraction returned empty content, falling back to plaintext",
					map[string]any{"url": urlStr},
				)
				text = t.extractText(bodyStr)
				extractor = "text"
			} else {
				extractor = "markdown"
			}

		default:
			text = t.extractText(bodyStr)
			extractor = "text"
		}

		if strings.TrimSpace(text) == "" {
			return webFetchErrorWithStatus(noReadableContentMessage, resp, captureProfile)
		}

	default:
		text = bodyStr
		extractor = "raw"
	}

	fullText := text
	text, headEnd, tailStart, truncated := textutil.TruncateHeadTailLabelWithBounds(text, maxChars, "CONTENT")

	truncatedStr := "false"
	if truncated {
		truncatedStr = "true"
	}
	previewLen := len(text)
	header := fmt.Sprintf(
		"URL: %s\nStatus: %d\nExtractor: %s\nTruncated: %s\nLength: %d\n\n",
		urlStr, resp.StatusCode, extractor, truncatedStr, previewLen,
	)
	toolResult := &toolshared.ToolResult{
		ForLLM: header + text,
		ForUser: fmt.Sprintf(
			"Fetched %d bytes from %s (extractor: %s, truncated: %v)",
			previewLen,
			urlStr,
			extractor,
			truncated,
		),
		// The full page is capped even when the preview is not: an explicitly
		// requested small maxChars must not leave a huge artifact, and a page
		// larger than the cap still gets a head+tail artifact with a notice.
		ArtifactMaxRunes: maxArtifactChars,
		UntrustedSource:  security.SourceWebFetch,
	}
	if captureProfile {
		toolResult.PortableProfile = &toolshared.PortableProfile{
			WebFetch: &toolshared.WebFetchProfileResult{
				StatusCode: resp.StatusCode,
				Content:    text,
			},
		}
	}
	if truncated {
		// Hand the large-result spill the full page so a capped fetch stays
		// pageable from the artifact instead of losing the omitted middle. The
		// preview stays at the caller's maxChars when it fits the inline
		// budget; ForceArtifact persists the full text even when it would
		// otherwise fit under that budget.
		toolResult.FullText = fullText
		toolResult.FullTextHeadEnd, toolResult.FullTextTailStart = headEnd, tailStart
		toolResult.ForceArtifact = true
	}
	return toolResult
}

// isHTMLContentType keeps transport classification separate from extraction:
// HTML and XML documents go through the readable-content pipeline, while JSON
// and unknown binary/text payloads keep their dedicated handling.
func isHTMLContentType(mediaType, body string) bool {
	switch strings.ToLower(mediaType) {
	case "text/html", "application/xhtml+xml", "application/xml", "text/xml":
		return true
	case "", "application/octet-stream":
		// Missing or unparsable Content-Type is the only case where body
		// sniffing may override transport metadata.
		return looksLikeHTML(body)
	default:
		return false
	}
}

func looksLikeHTML(body string) bool {
	// Only the first tag matters, so compare a short prefix case-insensitively
	// instead of lowercasing the whole (possibly 10 MiB) response body.
	return hasHTMLPrefixFold(body, "<!doctype") || hasHTMLPrefixFold(body, "<html")
}

func hasHTMLPrefixFold(body, prefix string) bool {
	return len(body) >= len(prefix) && strings.EqualFold(body[:len(prefix)], prefix)
}

// webFetchErrorWithStatus builds a web.fetch diagnostic result that keeps the
// available HTTP status so the portable web.fetch profile is still emitted.
func webFetchErrorWithStatus(message string, resp *http.Response, captureProfile bool) *toolshared.ToolResult {
	res := toolshared.ErrorResult(message)
	if captureProfile && resp != nil && resp.StatusCode >= 100 && resp.StatusCode <= 599 {
		res.PortableProfile = &toolshared.PortableProfile{
			WebFetch: &toolshared.WebFetchProfileResult{
				StatusCode: resp.StatusCode,
				Content:    message,
			},
		}
	}
	return res
}

func (t *WebFetchTool) extractText(htmlContent string) string {
	// One tokenizer pass over the document drops script/style bodies, hidden
	// elements (HTML hidden/aria-hidden, hidden classes, and inline CSS), and
	// tags while collapsing horizontal whitespace, instead of running regexps
	// that each allocate a full-size copy of the input.
	out := make([]byte, 0, len(htmlContent))
	lastSpace := false
	appendText := func(segment string) {
		for i := 0; i < len(segment); i++ {
			c := segment[i]
			switch {
			case c == '\n':
				out = append(out, '\n')
				lastSpace = false
			case c == ' ' || c == '\t' || c == '\r' || c == '\v' || c == '\f':
				if !lastSpace {
					out = append(out, ' ')
					lastSpace = true
				}
			default:
				out = append(out, c)
				lastSpace = false
			}
		}
	}

	// A failed closing-tag lookup means no such closing tag exists anywhere in
	// the rest of the document, so remember it and never rescan the suffix for
	// the same element. Without this, a document full of unclosed <script>
	// tags turns the walk quadratic.
	noScriptClose := false
	noStyleClose := false
	hiddenTag := ""
	hiddenDepth := 0

	for i := 0; i < len(htmlContent); {
		if hiddenDepth > 0 {
			if htmlContent[i] != '<' {
				j := strings.IndexByte(htmlContent[i:], '<')
				if j < 0 {
					break
				}
				i += j
				continue
			}
			closing := findHTMLTagEnd(htmlContent, i)
			if closing < 0 {
				break
			}
			name, isClosing, selfClosing, _ := htmlTagParts(htmlContent[i : closing+1])
			if name != "" && strings.EqualFold(name, hiddenTag) {
				if isClosing {
					hiddenDepth--
					if hiddenDepth == 0 {
						hiddenTag = ""
					}
				} else if !selfClosing && !isVoidHTMLTag(name) {
					hiddenDepth++
				}
			}
			i = closing + 1
			continue
		}
		if htmlContent[i] != '<' {
			j := i + 1
			for j < len(htmlContent) && htmlContent[j] != '<' {
				j++
			}
			appendText(htmlContent[i:j])
			i = j
			continue
		}
		if !noScriptClose && hasTagPrefixFold(htmlContent[i:], "script") {
			if end := indexClosingTag(htmlContent[i:], "script"); end >= 0 {
				i += end + len("</script>")
				continue
			}
			noScriptClose = true
		}
		if !noStyleClose && hasTagPrefixFold(htmlContent[i:], "style") {
			if end := indexClosingTag(htmlContent[i:], "style"); end >= 0 {
				i += end + len("</style>")
				continue
			}
			noStyleClose = true
		}
		closing := findHTMLTagEnd(htmlContent, i)
		if closing < 0 {
			appendText(htmlContent[i:])
			break
		}
		if closing == i+1 {
			// "<>" has no tag name, so the original <[^>]+> kept it as text.
			appendText("<")
			i++
			continue
		}
		name, isClosing, selfClosing, attrs := htmlTagParts(htmlContent[i : closing+1])
		if !isClosing && name != "" && !selfClosing && !isVoidHTMLTag(name) && attrsMarkHidden(attrs) {
			hiddenTag = name
			hiddenDepth = 1
		}
		i = closing + 1
	}

	trimmed := strings.TrimSpace(string(out))

	lines := strings.Split(trimmed, "\n")
	cleanLines := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			cleanLines = append(cleanLines, line)
		}
	}
	return strings.Join(cleanLines, "\n")
}

func isHTMLSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

func findHTMLTagEnd(s string, start int) int {
	var quote byte
	for i := start + 1; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '>':
			return i
		}
	}
	return -1
}

func htmlTagParts(tag string) (name string, closing, selfClosing bool, attrs string) {
	if len(tag) < 3 || tag[0] != '<' {
		return "", false, false, ""
	}
	i := 1
	if tag[i] == '/' {
		closing = true
		i++
	}
	for i < len(tag) && isHTMLSpaceByte(tag[i]) {
		i++
	}
	nameStart := i
	for i < len(tag) && tag[i] != '>' && tag[i] != '/' && !isHTMLSpaceByte(tag[i]) {
		i++
	}
	name = tag[nameStart:i]
	attrsEnd := len(tag) - 1
	if attrsEnd < i {
		attrsEnd = i
	}
	attrs = tag[i:attrsEnd]
	end := len(attrs)
	for end > 0 && isHTMLSpaceByte(attrs[end-1]) {
		end--
	}
	if end > 0 && attrs[end-1] == '/' {
		selfClosing = true
		end--
	}
	for end > 0 && isHTMLSpaceByte(attrs[end-1]) {
		end--
	}
	return name, closing, selfClosing, attrs[:end]
}

func isVoidHTMLTag(name string) bool {
	switch len(name) {
	case 2:
		return strings.EqualFold(name, "br") || strings.EqualFold(name, "hr")
	case 3:
		return strings.EqualFold(name, "img") || strings.EqualFold(name, "col") ||
			strings.EqualFold(name, "wbr")
	case 4:
		return strings.EqualFold(name, "meta") || strings.EqualFold(name, "link") ||
			strings.EqualFold(name, "base") || strings.EqualFold(name, "area")
	case 5:
		return strings.EqualFold(name, "input") || strings.EqualFold(name, "embed")
	case 6:
		return strings.EqualFold(name, "source")
	case 7:
		return strings.EqualFold(name, "param") || strings.EqualFold(name, "track")
	}
	return false
}

func attrsMarkHidden(attrs string) bool {
	for i := 0; i < len(attrs); {
		for i < len(attrs) && (isHTMLSpaceByte(attrs[i]) || attrs[i] == '/') {
			i++
		}
		if i >= len(attrs) {
			break
		}
		nameStart := i
		for i < len(attrs) && !isHTMLSpaceByte(attrs[i]) && attrs[i] != '=' && attrs[i] != '/' {
			i++
		}
		name := attrs[nameStart:i]
		for i < len(attrs) && isHTMLSpaceByte(attrs[i]) {
			i++
		}
		value := ""
		if i < len(attrs) && attrs[i] == '=' {
			i++
			for i < len(attrs) && isHTMLSpaceByte(attrs[i]) {
				i++
			}
			if i < len(attrs) && (attrs[i] == '"' || attrs[i] == '\'') {
				quote := attrs[i]
				i++
				valueStart := i
				for i < len(attrs) && attrs[i] != quote {
					i++
				}
				value = attrs[valueStart:i]
				if i < len(attrs) {
					i++
				}
			} else {
				valueStart := i
				for i < len(attrs) && !isHTMLSpaceByte(attrs[i]) {
					i++
				}
				value = attrs[valueStart:i]
			}
		}
		trimmed := strings.TrimSpace(value)
		switch {
		case strings.EqualFold(name, "hidden"):
			return true
		case strings.EqualFold(name, "aria-hidden"):
			if strings.EqualFold(trimmed, "true") {
				return true
			}
		case strings.EqualFold(name, "style"):
			if utils.IsHiddenStyle(value) {
				return true
			}
		case strings.EqualFold(name, "class"):
			if utils.IsHiddenClass(value) {
				return true
			}
		}
	}
	return false
}

// hasTagPrefixFold reports whether s starts with "<name" followed by a tag
// delimiter, without allocating a lowercased copy.
func hasTagPrefixFold(s, name string) bool {
	if len(s) < len(name)+2 || s[0] != '<' || !strings.EqualFold(s[1:1+len(name)], name) {
		return false
	}
	switch s[1+len(name)] {
	case ' ', '\t', '\r', '\n', '>', '/':
		return true
	default:
		return false
	}
}

// indexClosingTag returns the offset of "</name>" in s, or -1 when absent.
func indexClosingTag(s, name string) int {
	needleLen := len(name) + 3
	for i := 0; i+needleLen <= len(s); i++ {
		if s[i] != '<' || s[i+1] != '/' {
			continue
		}
		if strings.EqualFold(s[i+2:i+2+len(name)], name) && s[i+2+len(name)] == '>' {
			return i
		}
	}
	return -1
}
