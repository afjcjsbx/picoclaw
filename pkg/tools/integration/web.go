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
	"unicode"

	kagiopenapi "github.com/kagisearch/kagi-openapi-golang"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/logger"
	"github.com/sipeed/picoclaw/pkg/textutil"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
	"github.com/sipeed/picoclaw/pkg/utils"
	"github.com/sipeed/picoclaw/pkg/x402"
)

const (
	userAgent       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
	sogouUserAgent  = "Mozilla/5.0 (iPhone; CPU iPhone OS 16_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/16.0 Mobile/15E148 Safari/604.1"
	userAgentHonest = "picoclaw/%s (+https://github.com/sipeed/picoclaw; AI assistant bot)"

	// HTTP client timeouts for web tool providers.
	searchTimeout     = 10 * time.Second // Brave, Tavily, DuckDuckGo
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
)

// Pre-compiled regexes for HTML text extraction
var (
	reTags = regexp.MustCompile(`<[^>]+>`)

	// DuckDuckGo result extraction
	reDDGLink = regexp.MustCompile(
		`<a[^>]*class="[^"]*result__a[^"]*"[^>]*href="([^"]+)"[^>]*>([\s\S]*?)</a>`,
	)
	reDDGSnippet = regexp.MustCompile(
		`<a class="result__snippet[^"]*".*?>([\s\S]*?)</a>`,
	)
	// Sogou's WAP results now embed structured result data in JSON scripts.
	// Parsing those payloads avoids coupling the provider to generated CSS classes.
	reSogouResultJSON = regexp.MustCompile(
		`(?is)<script\b[^>]*\btype\s*=\s*["']application/json["'][^>]*>(.*?)</script>`,
	)

	// reBlankLineRuns matches two or more newlines, allowing spaces and tabs
	// on the blank lines between them. Search snippets are collapsed with it
	// without flattening their line structure.
	reBlankLineRuns = regexp.MustCompile(`\n(?:[ \t]*\n)+`)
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

type SearchProvider interface {
	Search(ctx context.Context, query string, count int, rangeCode string) (string, error)
}

type SearchResultItem struct {
	Title     string
	URL       string
	Snippet   string
	Published string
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

func applySogouRangeHint(query string, rangeCode string) string {
	switch rangeCode {
	case "d":
		return query + " 最近一天"
	case "w":
		return query + " 最近一周"
	case "m":
		return query + " 最近一个月"
	case "y":
		return query + " 最近一年"
	default:
		return query
	}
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

func mapDuckDuckGoDateFilter(rangeCode string) string {
	switch rangeCode {
	case "d":
		return "d"
	case "w":
		return "w"
	case "m":
		return "m"
	case "y":
		return "t"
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

func mapKagiLensTimeFilter(rangeCode string, now time.Time) *kagiopenapi.SearchRequestLens {
	lens := kagiopenapi.NewSearchRequestLens()
	switch rangeCode {
	case "d":
		lens.SetTimeRelative("day")
	case "w":
		lens.SetTimeRelative("week")
	case "m":
		lens.SetTimeRelative("month")
	case "y":
		lens.SetTimeAfter(now.AddDate(-1, 0, 0).Format("2006-01-02"))
	default:
		return nil
	}
	return lens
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

// searchAPIResult is the common shape of the JSON rows returned by the search
// providers. The upstream field names differ (url vs link, snippet vs
// description vs content), so decoding into one shape avoids a private struct
// and conversion loop per provider.
type searchAPIResult struct {
	Title       string `json:"title"`
	URL         string `json:"url"`
	Link        string `json:"link"`
	Snippet     string `json:"snippet"`
	Description string `json:"description"`
	Content     string `json:"content"`
}

func (r searchAPIResult) resultItem() SearchResultItem {
	item := SearchResultItem{
		Title:   strings.TrimSpace(r.Title),
		URL:     strings.TrimSpace(r.URL),
		Snippet: strings.TrimSpace(r.Snippet),
	}
	if item.URL == "" {
		item.URL = strings.TrimSpace(r.Link)
	}
	if item.Snippet == "" {
		item.Snippet = strings.TrimSpace(r.Description)
	}
	if item.Snippet == "" {
		item.Snippet = strings.TrimSpace(r.Content)
	}
	return item
}

// decodeSearchRows extracts a provider's result array from a JSON envelope.
// resultField is the envelope key that holds the rows (for example "results"
// or "references"); a missing or null field means no results.
func decodeSearchRows(body []byte, resultField string) ([]searchAPIResult, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}
	raw, ok := envelope[resultField]
	if !ok || len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var rows []searchAPIResult
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}
	return rows, nil
}

// bearerJSONRequest builds the authenticated JSON POST shared by providers
// that take a single bearer token and a pre-marshaled payload.
func bearerJSONRequest(
	ctx context.Context,
	searchURL string,
	apiKey string,
	payload []byte,
) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, searchURL, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	return req, nil
}

// apiSearchResults converts provider rows into the shared result shape,
// honoring count and dropping rows without a usable URL.
func apiSearchResults(rows []searchAPIResult, count int) []SearchResultItem {
	if count <= 0 {
		count = 10
	}
	items := make([]SearchResultItem, 0, min(count, len(rows)))
	for _, row := range rows {
		if len(items) >= count {
			break
		}
		item := row.resultItem()
		if item.URL == "" {
			continue
		}
		items = append(items, item)
	}
	return items
}

// formatSearchItems renders the shared numbered result layout. via is empty for
// providers whose historical header did not name them (Brave).
func formatSearchItems(query, via string, items []SearchResultItem) string {
	if len(items) == 0 {
		return fmt.Sprintf("No results for: %s", query)
	}
	header := fmt.Sprintf("Results for: %s", query)
	if via != "" {
		header += " (via " + via + ")"
	}
	lines := make([]string, 0, len(items)+1)
	lines = append(lines, header)
	for i, item := range items {
		lines = appendSearchResult(lines, i+1, item.Title, item.URL, item.Snippet)
	}
	return strings.Join(lines, "\n")
}

// keyedSearch describes a provider request that is attempted once per API key
// until one attempt succeeds. request receives the current key ("" on a keyless
// endpoint), decode turns a successful body into T, and format renders T for
// the model. statusError customizes the non-200 message when a provider has a
// dedicated error format.
type keyedSearch[T any] struct {
	provider     string
	client       *http.Client
	keyPool      *APIKeyPool
	allowKeyless bool
	request      func(ctx context.Context, apiKey string) (*http.Request, error)
	decode       func(body []byte) (T, error)
	format       func(value T) string
	statusError  func(status int, body []byte, apiKey string) error
}

// searchWithKeyPool runs a search against every configured API key. Failures
// that another key can fix (rate limits, rejected keys, upstream errors)
// rotate to the next key; any other API error is final. A provider that works
// without a key gets one attempt with an empty credential, so keyless public
// endpoints keep working.
func searchWithKeyPool[T any](ctx context.Context, search keyedSearch[T]) (string, error) {
	var keys []string
	if search.keyPool != nil {
		// Preserve the pool's round-robin start so concurrent searches spread
		// across configured keys instead of always trying the first one.
		iter := search.keyPool.NewIterator()
		for {
			apiKey, ok := iter.Next()
			if !ok {
				break
			}
			keys = append(keys, apiKey)
		}
	}
	keyless := len(keys) == 0
	if keyless {
		if !search.allowKeyless {
			return "", errors.New("no API key provided")
		}
		keys = []string{""}
	}

	client := search.client
	if client == nil {
		client = &http.Client{Timeout: searchTimeout}
	}

	var lastErr error
	for _, apiKey := range keys {
		req, err := search.request(ctx, apiKey)
		if err != nil {
			return "", err
		}

		body, status, err := sendSearchRequest(client, req)
		if err != nil {
			lastErr = err
			continue
		}

		if status != http.StatusOK {
			if search.statusError != nil {
				lastErr = search.statusError(status, body, apiKey)
			} else {
				lastErr = fmt.Errorf(
					"%s api error (status %d): %s",
					search.provider,
					status,
					errorBodySnippet(body, maxErrorBodyBytes),
				)
			}
			if retryableSearchStatus(status) {
				continue
			}
			return "", lastErr
		}

		value, err := search.decode(body)
		if err != nil {
			return "", err
		}
		return search.format(value), nil
	}

	if keyless {
		return "", lastErr
	}
	return "", fmt.Errorf("all api keys failed, last error: %w", lastErr)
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
) (string, error) {
	searchURL := fmt.Sprintf(
		"https://api.search.brave.com/res/v1/web/search?q=%s&count=%d",
		url.QueryEscape(query),
		count,
	)
	if freshness := mapBraveFreshness(rangeCode); freshness != "" {
		searchURL += "&freshness=" + url.QueryEscape(freshness)
	}

	return searchWithKeyPool(ctx, keyedSearch[[]SearchResultItem]{
		provider: "brave",
		client:   p.client,
		keyPool:  p.keyPool,
		request: func(ctx context.Context, apiKey string) (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, searchURL, nil)
			if err != nil {
				return nil, fmt.Errorf("failed to create request: %w", err)
			}
			req.Header.Set("Accept", "application/json")
			req.Header.Set("X-Subscription-Token", apiKey)
			return req, nil
		},
		decode: func(body []byte) ([]SearchResultItem, error) {
			var searchResp struct {
				Web struct {
					Results []searchAPIResult `json:"results"`
				} `json:"web"`
			}
			if err := json.Unmarshal(body, &searchResp); err != nil {
				return nil, fmt.Errorf("failed to parse response: %w", err)
			}
			items := apiSearchResults(searchResp.Web.Results, count)
			if len(items) == 0 {
				// A 200 with no results usually means the payload shape changed
				// or the API reported a silent error; keep a preview for logs.
				bodyPreview := string(body)
				if len(bodyPreview) > 300 {
					bodyPreview = bodyPreview[:300]
				}
				logger.WarnCF("web_search", "Brave API returned empty results",
					map[string]any{
						"query":        query,
						"status":       http.StatusOK,
						"body_preview": bodyPreview,
					})
			}
			return items, nil
		},
		format: func(items []SearchResultItem) string {
			return formatSearchItems(query, "", items)
		},
	})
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
) (string, error) {
	searchURL := p.baseURL
	if searchURL == "" {
		searchURL = "https://api.tavily.com/search"
	}

	return searchWithKeyPool(ctx, keyedSearch[[]SearchResultItem]{
		provider: "tavily",
		client:   p.client,
		keyPool:  p.keyPool,
		request: func(ctx context.Context, apiKey string) (*http.Request, error) {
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
				return nil, fmt.Errorf("failed to marshal payload: %w", err)
			}

			req, err := http.NewRequestWithContext(
				ctx,
				http.MethodPost,
				searchURL,
				bytes.NewReader(bodyBytes),
			)
			if err != nil {
				return nil, fmt.Errorf("failed to create request: %w", err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", userAgent)
			return req, nil
		},
		decode: func(body []byte) ([]SearchResultItem, error) {
			rows, err := decodeSearchRows(body, "results")
			if err != nil {
				return nil, err
			}
			return apiSearchResults(rows, count), nil
		},
		format: func(items []SearchResultItem) string {
			return formatSearchItems(query, "Tavily", items)
		},
	})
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
) (string, error) {
	if p.keyPool == nil || len(p.keyPool.keys) == 0 {
		return "", errors.New("no API key provided")
	}

	client := p.client
	if client == nil {
		client = &http.Client{Timeout: searchTimeout}
	}

	apiClient := newKagiAPIClient(client, p.baseURL)
	searchReq := kagiopenapi.NewSearchRequest(query)
	searchReq.SetLimit(int32(count))
	if lens := mapKagiLensTimeFilter(rangeCode, time.Now().UTC()); lens != nil {
		searchReq.SetLens(*lens)
	}

	var lastErr error
	iter := p.keyPool.NewIterator()

	for {
		apiKey, ok := iter.Next()
		if !ok {
			break
		}

		authCtx := context.WithValue(ctx, kagiopenapi.ContextAccessToken, apiKey)
		searchResp, httpResp, err := apiClient.SearchAPI.Search(authCtx).SearchRequest(*searchReq).Execute()
		if httpResp != nil && httpResp.Body != nil {
			defer httpResp.Body.Close()
		}
		if err != nil {
			if httpResp != nil {
				if httpResp.StatusCode >= 200 && httpResp.StatusCode < 300 {
					results, parseErr := fallbackKagiSearchResults(httpResp, count)
					if parseErr != nil {
						return "", parseErr
					}
					return formatKagiSearchResults(query, results), nil
				}
				lastErr = kagiStatusError(httpResp.StatusCode)
				if httpResp.StatusCode == http.StatusTooManyRequests ||
					httpResp.StatusCode == http.StatusUnauthorized ||
					httpResp.StatusCode == http.StatusForbidden ||
					httpResp.StatusCode >= 500 {
					continue
				}
				return "", lastErr
			}
			lastErr = fmt.Errorf("request failed: %w", err)
			continue
		}

		results := kagiSearchResults(searchResp, count)
		if len(results) == 0 {
			return fmt.Sprintf("No results for: %s", query), nil
		}

		return formatKagiSearchResults(query, results), nil
	}

	return "", fmt.Errorf("all api keys failed, last error: %w", lastErr)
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
) (string, error) {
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
		return "", fmt.Errorf("failed to marshal payload: %w", err)
	}

	return searchWithKeyPool(ctx, keyedSearch[[]SearchResultItem]{
		provider:     "keenable",
		client:       p.client,
		keyPool:      p.keyPool,
		allowKeyless: true,
		request: func(ctx context.Context, apiKey string) (*http.Request, error) {
			searchURL := baseURL + "/v1/search"
			if apiKey == "" {
				searchURL = baseURL + "/v1/search/public"
			}
			req, err := http.NewRequestWithContext(
				ctx,
				http.MethodPost,
				searchURL,
				bytes.NewReader(bodyBytes),
			)
			if err != nil {
				return nil, fmt.Errorf("failed to create request: %w", err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Keenable-Title", keenableAppTitle)
			if apiKey != "" {
				req.Header.Set("X-Api-Key", apiKey)
			}
			return req, nil
		},
		statusError: func(status int, body []byte, apiKey string) error {
			if status == http.StatusTooManyRequests && apiKey == "" {
				return fmt.Errorf(
					"keenable api error (status %d): public rate limit reached, retry later or configure an API key",
					status,
				)
			}
			return fmt.Errorf(
				"keenable api error (status %d): %s",
				status,
				errorBodySnippet(body, maxErrorBodyBytes),
			)
		},
		decode: func(body []byte) ([]SearchResultItem, error) {
			rows, err := decodeSearchRows(body, "results")
			if err != nil {
				return nil, err
			}
			return apiSearchResults(rows, count), nil
		},
		format: func(items []SearchResultItem) string {
			return formatSearchItems(query, "Keenable", items)
		},
	})
}

func newKagiAPIClient(client *http.Client, baseURL string) *kagiopenapi.APIClient {
	cfg := kagiopenapi.NewConfiguration()
	cfg.UserAgent = fmt.Sprintf(userAgentHonest, config.Version)
	cfg.HTTPClient = client
	cfg.Servers = kagiopenapi.ServerConfigurations{{
		URL:         kagiServerURL(baseURL),
		Description: "Kagi Search API endpoint",
	}}
	return kagiopenapi.NewAPIClient(cfg)
}

func formatKagiSearchResults(query string, results []SearchResultItem) string {
	if len(results) == 0 {
		return fmt.Sprintf("No results for: %s", query)
	}
	lines := []string{fmt.Sprintf("Results for: %s (via Kagi)", query)}
	for i, item := range results {
		title := item.Title
		if title == "" {
			title = item.URL
		}
		published := ""
		if item.Published != "" {
			published = "Published: " + item.Published
		}
		lines = appendSearchResult(lines, i+1, title, item.URL, published, item.Snippet)
	}
	return strings.Join(lines, "\n")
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

type kagiFallbackResult struct {
	Type      int    `json:"t"`
	URL       string `json:"url"`
	Title     string `json:"title"`
	Snippet   string `json:"snippet"`
	Time      string `json:"time"`
	Published string `json:"published"`
}

func fallbackKagiSearchResults(resp *http.Response, count int) ([]SearchResultItem, error) {
	if resp == nil || resp.Body == nil {
		return nil, fmt.Errorf("failed to parse response: empty response body")
	}
	body, err := readSearchBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	return parseFallbackKagiSearchResults(body, count)
}

func parseFallbackKagiSearchResults(body []byte, count int) ([]SearchResultItem, error) {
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
			Search []kagiFallbackResult `json:"search"`
		}
		if err := json.Unmarshal(data, &modern); err != nil {
			return nil, fmt.Errorf("failed to parse response: %w", err)
		}
		appendFallbackKagiResults(&results, modern.Search, count, false)
	case '[':
		var legacy []kagiFallbackResult
		if err := json.Unmarshal(data, &legacy); err != nil {
			return nil, fmt.Errorf("failed to parse response: %w", err)
		}
		appendFallbackKagiResults(&results, legacy, count, true)
	default:
		return nil, fmt.Errorf("failed to parse response: unexpected data shape")
	}
	return results, nil
}

func appendFallbackKagiResults(
	results *[]SearchResultItem,
	items []kagiFallbackResult,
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

func kagiSearchResults(searchResp *kagiopenapi.Search200Response, count int) []SearchResultItem {
	if count <= 0 {
		count = 10
	}
	if searchResp == nil || searchResp.Data == nil {
		return nil
	}

	results := make([]SearchResultItem, 0, count)
	for _, item := range searchResp.Data.Search {
		if len(results) >= count {
			break
		}
		urlStr := strings.TrimSpace(item.GetUrl())
		if urlStr == "" {
			continue
		}
		results = append(results, SearchResultItem{
			Title:     cleanSearchText(item.GetTitle()),
			URL:       urlStr,
			Snippet:   cleanSearchText(item.GetSnippet()),
			Published: strings.TrimSpace(item.GetTime()),
		})
	}
	return results
}

func cleanSearchText(content string) string {
	return strings.TrimSpace(html.UnescapeString(stripTags(content)))
}

type SogouSearchProvider struct {
	proxy  string
	client *http.Client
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
) (string, error) {
	if strings.TrimSpace(p.apiKey) == "" {
		return "", errors.New("no API key provided")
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
		return "", fmt.Errorf("failed to marshal payload: %w", err)
	}

	endpoint := fmt.Sprintf(
		"https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent",
		url.PathEscape(model),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Goog-Api-Key", p.apiKey)
	req.Header.Set("User-Agent", fmt.Sprintf(userAgentHonest, config.Version))

	body, status, err := sendSearchRequest(p.client, req)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf(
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
		return "", fmt.Errorf("failed to parse response: %w", err)
	}
	if len(searchResp.Candidates) == 0 {
		return fmt.Sprintf("No results for: %s", query), nil
	}

	candidate := searchResp.Candidates[0]
	lines := []string{fmt.Sprintf("Results for: %s (via Gemini Google Search)", query)}
	for _, part := range candidate.Content.Parts {
		if strings.TrimSpace(part.Text) != "" {
			lines = append(lines, strings.TrimSpace(part.Text))
		}
	}
	citationCount := 0
	for _, chunk := range candidate.GroundingMetadata.GroundingChunks {
		if strings.TrimSpace(chunk.Web.URI) == "" {
			continue
		}
		citationCount++
		title := strings.TrimSpace(chunk.Web.Title)
		if title == "" {
			title = chunk.Web.URI
		}
		lines = appendSearchResult(lines, citationCount, title, chunk.Web.URI)
		if citationCount >= count {
			break
		}
	}
	return strings.Join(lines, "\n"), nil
}

func parseSogouResults(pageHTML string, count int) []SearchResultItem {
	matches := reSogouResultJSON.FindAllStringSubmatch(pageHTML, -1)
	results := make([]SearchResultItem, 0, count)
	seenURLs := make(map[string]bool)

	for _, match := range matches {
		if len(match) < 2 {
			continue
		}

		var item struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
			Summary string `json:"summary"`
			Date    string `json:"date"`
		}
		if err := json.Unmarshal([]byte(match[1]), &item); err != nil {
			continue
		}

		title := strings.TrimSpace(html.UnescapeString(stripTags(item.Title)))
		link := strings.TrimSpace(html.UnescapeString(item.URL))
		if title == "" || link == "" || seenURLs[link] {
			continue
		}

		snippet := item.Content
		if strings.TrimSpace(snippet) == "" {
			snippet = item.Summary
		}
		snippet = strings.TrimSpace(html.UnescapeString(stripTags(snippet)))

		seenURLs[link] = true
		results = append(results, SearchResultItem{
			Title:     title,
			URL:       link,
			Snippet:   snippet,
			Published: strings.TrimSpace(item.Date),
		})
		if len(results) >= count {
			break
		}
	}

	return results
}

func (p *SogouSearchProvider) Search(
	ctx context.Context,
	query string,
	count int,
	rangeCode string,
) (string, error) {
	const sogouWAPURL = "https://wap.sogou.com/web/searchList.jsp"

	results := make([]SearchResultItem, 0, count)
	seenURLs := make(map[string]bool)
	maxPages := min(3, (count+1)/2+1)

	for page := 1; page <= maxPages && len(results) < count; page++ {
		params := url.Values{}
		params.Set("keyword", applySogouRangeHint(query, rangeCode))
		params.Set("v", "5")
		params.Set("p", fmt.Sprintf("%d", page))

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, sogouWAPURL+"?"+params.Encode(), nil)
		if err != nil {
			return "", fmt.Errorf("failed to create request: %w", err)
		}
		req.Header.Set("User-Agent", sogouUserAgent)

		body, status, err := sendSearchRequest(p.client, req)
		if err != nil {
			return "", err
		}
		if status != http.StatusOK {
			return "", fmt.Errorf("Sogou returned status %d", status)
		}

		html := string(body)
		if len(html) < 200 {
			break
		}

		for _, item := range parseSogouResults(html, count) {
			if seenURLs[item.URL] {
				continue
			}
			seenURLs[item.URL] = true
			results = append(results, item)
			if len(results) >= count {
				break
			}
		}
	}

	if len(results) == 0 {
		return fmt.Sprintf("No results for: %s", query), nil
	}

	lines := []string{fmt.Sprintf("Results for: %s (via Sogou)", query)}
	for i, item := range results {
		lines = appendSearchResult(lines, i+1, item.Title, item.URL, item.Snippet, item.Published)
	}
	return strings.Join(lines, "\n"), nil
}

type DuckDuckGoSearchProvider struct {
	proxy  string
	client *http.Client
}

func (p *DuckDuckGoSearchProvider) Search(
	ctx context.Context,
	query string,
	count int,
	rangeCode string,
) (string, error) {
	searchURL := fmt.Sprintf("https://html.duckduckgo.com/html/?q=%s", url.QueryEscape(query))
	if dateFilter := mapDuckDuckGoDateFilter(rangeCode); dateFilter != "" {
		searchURL += "&df=" + url.QueryEscape(dateFilter)
	}

	req, err := http.NewRequestWithContext(ctx, "GET", searchURL, nil)
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("User-Agent", userAgent)

	body, status, err := sendSearchRequest(p.client, req)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("DuckDuckGo returned status %d", status)
	}

	return p.extractResults(string(body), count, query)
}

func (p *DuckDuckGoSearchProvider) extractResults(
	html string,
	count int,
	query string,
) (string, error) {
	// Read one extra link to delimit the last requested result's snippet.
	links := reDDGLink.FindAllStringSubmatchIndex(html, count+1)
	if len(links) == 0 {
		return fmt.Sprintf("No results found or extraction failed. Query: %s", query), nil
	}

	lines := []string{fmt.Sprintf("Results for: %s (via DuckDuckGo)", query)}
	for i := range min(len(links), count) {
		link := links[i]
		urlStr := cleanDuckDuckGoURL(html[link[2]:link[3]])
		title := strings.TrimSpace(stripTags(html[link[4]:link[5]]))

		// Attach the snippet that sits between this result's link and the next
		// one, so a result without a snippet cannot borrow its neighbour's text.
		end := len(html)
		if i+1 < len(links) {
			end = links[i+1][0]
		}
		snippet := ""
		if match := reDDGSnippet.FindStringSubmatch(html[link[1]:end]); match != nil {
			snippet = stripTags(match[1])
		}
		lines = appendSearchResult(lines, i+1, title, urlStr, snippet)
	}

	return strings.Join(lines, "\n"), nil
}

// cleanDuckDuckGoURL unwraps DuckDuckGo's /l/?uddg= result redirect and drops
// its tracking parameters. DDG HTML escapes the separators as &amp;, so the
// href is unescaped before parsing; otherwise the target keeps "&rut=..." (or
// "&amp;rut=...") and the model receives a broken URL. Direct result URLs keep
// their own query string, minus DDG's rut token.
func cleanDuckDuckGoURL(raw string) string {
	raw = strings.TrimSpace(html.UnescapeString(raw))
	if raw == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if u.Host == "duckduckgo.com" || strings.HasSuffix(u.Host, ".duckduckgo.com") {
		if target := u.Query().Get("uddg"); target != "" {
			return target
		}
	}
	q := u.Query()
	if !q.Has("rut") {
		return raw
	}
	q.Del("rut")
	u.RawQuery = q.Encode()
	return u.String()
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
) (string, error) {
	return searchWithKeyPool(ctx, keyedSearch[[]string]{
		provider: "perplexity",
		client:   p.client,
		keyPool:  p.keyPool,
		request: func(ctx context.Context, apiKey string) (*http.Request, error) {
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
				return nil, fmt.Errorf("failed to marshal request: %w", err)
			}

			req, err := http.NewRequestWithContext(
				ctx,
				http.MethodPost,
				"https://api.perplexity.ai/chat/completions",
				bytes.NewReader(payloadBytes),
			)
			if err != nil {
				return nil, fmt.Errorf("failed to create request: %w", err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+apiKey)
			req.Header.Set("User-Agent", userAgent)
			return req, nil
		},
		decode: func(body []byte) ([]string, error) {
			var searchResp struct {
				Choices []struct {
					Message struct {
						Content string `json:"content"`
					} `json:"message"`
				} `json:"choices"`
			}
			if err := json.Unmarshal(body, &searchResp); err != nil {
				return nil, fmt.Errorf("failed to parse response: %w", err)
			}
			if len(searchResp.Choices) == 0 {
				return nil, nil
			}
			return []string{searchResp.Choices[0].Message.Content}, nil
		},
		format: func(choices []string) string {
			if len(choices) == 0 {
				return fmt.Sprintf("No results for: %s", query)
			}
			return fmt.Sprintf(
				"Results for: %s (via Perplexity)\n%s",
				query,
				choices[0],
			)
		},
		statusError: func(_ int, body []byte, _ string) error {
			return fmt.Errorf(
				"Perplexity API error: %s",
				errorBodySnippet(body, maxErrorBodyBytes),
			)
		},
	})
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
) (string, error) {
	if p.baseURL == "" {
		return "", errors.New("no SearXNG URL provided")
	}

	searchURL := fmt.Sprintf("%s/search?q=%s&format=json&categories=general",
		strings.TrimSuffix(p.baseURL, "/"),
		url.QueryEscape(query))
	if timeRange := mapSearXNGTimeRange(rangeCode); timeRange != "" {
		searchURL += "&time_range=" + url.QueryEscape(timeRange)
	}

	client := p.client
	if client == nil {
		client = &http.Client{Timeout: searchTimeout}
	}

	return searchWithKeyPool(ctx, keyedSearch[[]SearchResultItem]{
		provider:     "searxng",
		client:       client,
		allowKeyless: true,
		request: func(ctx context.Context, _ string) (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, searchURL, nil)
			if err != nil {
				return nil, fmt.Errorf("failed to create request: %w", err)
			}
			return req, nil
		},
		statusError: func(status int, _ []byte, _ string) error {
			return fmt.Errorf("SearXNG returned status %d", status)
		},
		decode: func(body []byte) ([]SearchResultItem, error) {
			rows, err := decodeSearchRows(body, "results")
			if err != nil {
				return nil, err
			}
			return apiSearchResults(rows, count), nil
		},
		format: func(items []SearchResultItem) string {
			return formatSearchItems(query, "SearXNG", items)
		},
	})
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
) (string, error) {
	if p.apiKey == "" {
		return "", errors.New("no API key provided")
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
		return "", fmt.Errorf("failed to marshal payload: %w", err)
	}

	return searchWithKeyPool(ctx, keyedSearch[[]SearchResultItem]{
		provider: "glm_search",
		client:   p.client,
		keyPool:  NewAPIKeyPool([]string{p.apiKey}),
		request: func(ctx context.Context, apiKey string) (*http.Request, error) {
			return bearerJSONRequest(ctx, searchURL, apiKey, bodyBytes)
		},
		statusError: func(status int, body []byte, _ string) error {
			return fmt.Errorf(
				"GLM Search API error (status %d): %s",
				status,
				errorBodySnippet(body, maxErrorBodyBytes),
			)
		},
		decode: func(body []byte) ([]SearchResultItem, error) {
			rows, err := decodeSearchRows(body, "search_result")
			if err != nil {
				return nil, err
			}
			return apiSearchResults(rows, count), nil
		},
		format: func(items []SearchResultItem) string {
			return formatSearchItems(query, "GLM Search", items)
		},
	})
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
) (string, error) {
	if p.apiKey == "" {
		return "", errors.New("no API key provided")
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
		return "", fmt.Errorf("failed to marshal payload: %w", err)
	}

	return searchWithKeyPool(ctx, keyedSearch[[]SearchResultItem]{
		provider: "baidu_search",
		client:   p.client,
		keyPool:  NewAPIKeyPool([]string{p.apiKey}),
		request: func(ctx context.Context, apiKey string) (*http.Request, error) {
			return bearerJSONRequest(ctx, searchURL, apiKey, bodyBytes)
		},
		statusError: func(status int, body []byte, _ string) error {
			return fmt.Errorf(
				"baidu search API error %d: %s",
				status,
				errorBodySnippet(body, maxErrorBodyBytes),
			)
		},
		decode: func(body []byte) ([]SearchResultItem, error) {
			rows, err := decodeSearchRows(body, "references")
			if err != nil {
				return nil, err
			}
			return apiSearchResults(rows, count), nil
		},
		format: func(items []SearchResultItem) string {
			return formatSearchItems(query, "Baidu Search", items)
		},
	})
}

type WebSearchTool struct {
	provider         SearchProvider
	maxResults       int
	providerResolver func(query string) (SearchProvider, int)
	multiProviders   []webSearchProvider
	multiConcurrency int
	shuffleProviders func([]webSearchProvider)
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
	SogouMaxResults       int
	SogouEnabled          bool
	DuckDuckGoMaxResults  int
	DuckDuckGoEnabled     bool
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
		SogouMaxResults:       cfg.Tools.Web.Sogou.MaxResults,
		SogouEnabled:          cfg.Tools.Web.Sogou.Enabled,
		DuckDuckGoMaxResults:  cfg.Tools.Web.DuckDuckGo.MaxResults,
		DuckDuckGoEnabled:     cfg.Tools.Web.DuckDuckGo.Enabled,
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
	autoPrimaryWebSearchProviders  = []string{"perplexity", "brave", "kagi", "searxng", "tavily", "gemini", "keenable"}
	autoFallbackWebSearchProviders = []string{"baidu_search", "glm_search"}
)

// webSearchProviderSpec is the single definition of a search provider: when it
// is ready, how many results it accepts, how its HTTP client is built, and how
// the provider is constructed. Adding a provider is one entry here instead of
// another branch in providerByName.
type webSearchProviderSpec struct {
	name        string
	label       string
	timeout     time.Duration
	ready       func(WebSearchToolOptions) bool
	maxResults  func(WebSearchToolOptions) int
	newProvider func(WebSearchToolOptions, *http.Client) SearchProvider
}

var webSearchProviderSpecs = []webSearchProviderSpec{
	{
		name:       "sogou",
		label:      "Sogou",
		timeout:    searchTimeout,
		ready:      func(opts WebSearchToolOptions) bool { return opts.SogouEnabled },
		maxResults: func(opts WebSearchToolOptions) int { return opts.SogouMaxResults },
		newProvider: func(opts WebSearchToolOptions, client *http.Client) SearchProvider {
			return &SogouSearchProvider{proxy: opts.Proxy, client: client}
		},
	},
	{
		name:       "duckduckgo",
		label:      "DuckDuckGo",
		timeout:    searchTimeout,
		ready:      func(opts WebSearchToolOptions) bool { return opts.DuckDuckGoEnabled },
		maxResults: func(opts WebSearchToolOptions) int { return opts.DuckDuckGoMaxResults },
		newProvider: func(opts WebSearchToolOptions, client *http.Client) SearchProvider {
			return &DuckDuckGoSearchProvider{proxy: opts.Proxy, client: client}
		},
	},
	{
		name:    "gemini",
		label:   "Gemini",
		timeout: searchTimeout,
		ready: func(opts WebSearchToolOptions) bool {
			return opts.GeminiEnabled && strings.TrimSpace(opts.GeminiAPIKey) != ""
		},
		maxResults: func(opts WebSearchToolOptions) int { return opts.GeminiMaxResults },
		newProvider: func(opts WebSearchToolOptions, client *http.Client) SearchProvider {
			return &GeminiSearchProvider{
				apiKey: opts.GeminiAPIKey,
				model:  opts.GeminiModel,
				proxy:  opts.Proxy,
				client: client,
			}
		},
	},
	{
		name:    "brave",
		label:   "Brave",
		timeout: searchTimeout,
		ready: func(opts WebSearchToolOptions) bool {
			return opts.BraveEnabled && len(opts.BraveAPIKeys) > 0
		},
		maxResults: func(opts WebSearchToolOptions) int { return opts.BraveMaxResults },
		newProvider: func(opts WebSearchToolOptions, client *http.Client) SearchProvider {
			return &BraveSearchProvider{
				keyPool: NewAPIKeyPool(opts.BraveAPIKeys),
				proxy:   opts.Proxy,
				client:  client,
			}
		},
	},
	{
		name:    "tavily",
		label:   "Tavily",
		timeout: searchTimeout,
		ready: func(opts WebSearchToolOptions) bool {
			return opts.TavilyEnabled && len(opts.TavilyAPIKeys) > 0
		},
		maxResults: func(opts WebSearchToolOptions) int { return opts.TavilyMaxResults },
		newProvider: func(opts WebSearchToolOptions, client *http.Client) SearchProvider {
			return &TavilySearchProvider{
				keyPool: NewAPIKeyPool(opts.TavilyAPIKeys),
				baseURL: opts.TavilyBaseURL,
				proxy:   opts.Proxy,
				client:  client,
			}
		},
	},
	{
		name:    "kagi",
		label:   "Kagi",
		timeout: searchTimeout,
		ready: func(opts WebSearchToolOptions) bool {
			return opts.KagiEnabled && len(opts.KagiAPIKeys) > 0
		},
		maxResults: func(opts WebSearchToolOptions) int { return opts.KagiMaxResults },
		newProvider: func(opts WebSearchToolOptions, client *http.Client) SearchProvider {
			return &KagiSearchProvider{
				keyPool: NewAPIKeyPool(opts.KagiAPIKeys),
				baseURL: opts.KagiBaseURL,
				proxy:   opts.Proxy,
				client:  client,
			}
		},
	},
	{
		name:    "keenable",
		label:   "Keenable",
		timeout: searchTimeout,
		// No key needed: the public endpoint is used when none is configured.
		ready:      func(opts WebSearchToolOptions) bool { return opts.KeenableEnabled },
		maxResults: func(opts WebSearchToolOptions) int { return opts.KeenableMaxResults },
		newProvider: func(opts WebSearchToolOptions, client *http.Client) SearchProvider {
			return &KeenableSearchProvider{
				keyPool: NewAPIKeyPool(opts.KeenableAPIKeys),
				baseURL: opts.KeenableBaseURL,
				proxy:   opts.Proxy,
				client:  client,
			}
		},
	},
	{
		name:    "perplexity",
		label:   "Perplexity",
		timeout: perplexityTimeout,
		ready: func(opts WebSearchToolOptions) bool {
			return opts.PerplexityEnabled && len(opts.PerplexityAPIKeys) > 0
		},
		maxResults: func(opts WebSearchToolOptions) int { return opts.PerplexityMaxResults },
		newProvider: func(opts WebSearchToolOptions, client *http.Client) SearchProvider {
			return &PerplexitySearchProvider{
				keyPool: NewAPIKeyPool(opts.PerplexityAPIKeys),
				proxy:   opts.Proxy,
				client:  client,
			}
		},
	},
	{
		name:    "searxng",
		label:   "SearXNG",
		timeout: searchTimeout,
		ready: func(opts WebSearchToolOptions) bool {
			return opts.SearXNGEnabled && strings.TrimSpace(opts.SearXNGBaseURL) != ""
		},
		maxResults: func(opts WebSearchToolOptions) int { return opts.SearXNGMaxResults },
		newProvider: func(opts WebSearchToolOptions, client *http.Client) SearchProvider {
			return &SearXNGSearchProvider{
				baseURL: opts.SearXNGBaseURL,
				proxy:   opts.Proxy,
				client:  client,
			}
		},
	},
	{
		name:    "glm_search",
		label:   "GLM Search",
		timeout: searchTimeout,
		ready: func(opts WebSearchToolOptions) bool {
			return opts.GLMSearchEnabled && strings.TrimSpace(opts.GLMSearchAPIKey) != ""
		},
		maxResults: func(opts WebSearchToolOptions) int { return opts.GLMSearchMaxResults },
		newProvider: func(opts WebSearchToolOptions, client *http.Client) SearchProvider {
			searchEngine := opts.GLMSearchEngine
			if searchEngine == "" {
				searchEngine = "search_std"
			}
			return &GLMSearchProvider{
				apiKey:       opts.GLMSearchAPIKey,
				baseURL:      opts.GLMSearchBaseURL,
				searchEngine: searchEngine,
				proxy:        opts.Proxy,
				client:       client,
			}
		},
	},
	{
		name:    "baidu_search",
		label:   "Baidu Search",
		timeout: perplexityTimeout,
		ready: func(opts WebSearchToolOptions) bool {
			return opts.BaiduSearchEnabled && strings.TrimSpace(opts.BaiduSearchAPIKey) != ""
		},
		maxResults: func(opts WebSearchToolOptions) int { return opts.BaiduSearchMaxResults },
		newProvider: func(opts WebSearchToolOptions, client *http.Client) SearchProvider {
			return &BaiduSearchProvider{
				apiKey:  opts.BaiduSearchAPIKey,
				baseURL: opts.BaiduSearchBaseURL,
				proxy:   opts.Proxy,
				client:  client,
			}
		},
	},
}

var webSearchProviderSpecsByName = func() map[string]webSearchProviderSpec {
	specs := make(map[string]webSearchProviderSpec, len(webSearchProviderSpecs))
	for _, spec := range webSearchProviderSpecs {
		specs[spec.name] = spec
	}
	return specs
}()

func isKnownWebSearchProvider(name string) bool {
	_, ok := webSearchProviderSpecsByName[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

func (opts WebSearchToolOptions) providerReady(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "multi" {
		for _, spec := range webSearchProviderSpecs {
			if spec.ready(opts) {
				return true
			}
		}
		return false
	}
	spec, ok := webSearchProviderSpecsByName[name]
	return ok && spec.ready(opts)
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

func (opts WebSearchToolOptions) resolveProviderName(query string) (string, error) {
	providerName := opts.normalizedProviderName()
	if providerName == "multi" {
		if opts.providerReady("multi") {
			return "multi", nil
		}
		return "", nil
	}
	if providerName != "" && providerName != "auto" && opts.providerReady(providerName) {
		return providerName, nil
	}

	sogouReady := opts.providerReady("sogou")
	duckReady := opts.providerReady("duckduckgo")

	for _, name := range autoPrimaryWebSearchProviders {
		if opts.providerReady(name) {
			return name, nil
		}
	}

	if sogouReady && duckReady {
		if prefersDuckDuckGoQuery(query) {
			return "duckduckgo", nil
		}
		return "sogou", nil
	}
	if sogouReady {
		return "sogou", nil
	}
	if duckReady {
		return "duckduckgo", nil
	}

	for _, name := range autoFallbackWebSearchProviders {
		if opts.providerReady(name) {
			return name, nil
		}
	}

	return "", nil
}

func (opts WebSearchToolOptions) providerByName(name string) (SearchProvider, int, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	switch name {
	case "", "auto", "multi":
		return nil, 0, nil
	}

	spec, ok := webSearchProviderSpecsByName[name]
	if !ok {
		return nil, 0, fmt.Errorf("unknown web search provider %q", name)
	}
	if !spec.ready(opts) {
		return nil, 0, nil
	}

	client, err := utils.CreateHTTPClient(opts.Proxy, spec.timeout)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to create HTTP client for %s: %w", spec.label, err)
	}

	maxResults := 10
	if configured := spec.maxResults(opts); configured > 0 {
		maxResults = min(configured, 10)
	}
	return spec.newProvider(opts, client), maxResults, nil
}

func containsHan(text string) bool {
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func containsLatinLetter(text string) bool {
	for _, r := range text {
		if unicode.IsLetter(r) && unicode.In(r, unicode.Latin) {
			return true
		}
	}
	return false
}

func prefersDuckDuckGoQuery(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if containsHan(trimmed) {
		return false
	}
	if containsLatinLetter(trimmed) {
		return true
	}
	return false
}

func (opts WebSearchToolOptions) buildProviderRegistry() (
	func(query string) (SearchProvider, int),
	[]webSearchProvider,
	error,
) {
	providersByName := make(map[string]webSearchProvider, len(webSearchProviderSpecs))
	providers := make([]webSearchProvider, 0, len(webSearchProviderSpecs))

	for _, spec := range webSearchProviderSpecs {
		if !spec.ready(opts) {
			continue
		}
		provider, maxResults, err := opts.providerByName(spec.name)
		if err != nil {
			return nil, nil, err
		}
		if provider == nil {
			continue
		}
		candidate := webSearchProvider{
			name:       spec.name,
			provider:   provider,
			maxResults: maxResults,
		}
		providersByName[spec.name] = candidate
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
	if opts.normalizedProviderName() == "multi" {
		provider = providers[0].provider
		maxResults = providers[0].maxResults
		multiProviders = providers
	}
	if provider == nil {
		return nil, nil
	}

	return &WebSearchTool{
		provider:         provider,
		maxResults:       maxResults,
		providerResolver: resolver,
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
		return &toolshared.ToolResult{
			ForLLM:  result,
			ForUser: result,
		}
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

	return &toolshared.ToolResult{
		ForLLM:  result,
		ForUser: result,
	}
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
			readLimit = int64(x402.MaxChallengeBytes)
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
		// resource is paid. Parse the challenge even when the bounded body read
		// was truncated, because the canonical details are in the headers.
		return paymentRequiredResult(urlStr, resp, body)
	}

	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return toolshared.ErrorResult(
				fmt.Sprintf(
					"failed to read response: size exceeded %d bytes limit",
					t.fetchLimitBytes,
				),
			)
		}
		return toolshared.ErrorResult(err.Error())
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
				return toolshared.ErrorResult(
					fmt.Sprintf("failed to read response: size exceeded %d bytes limit", t.fetchLimitBytes),
				)
			}
			return toolshared.ErrorResult(err2.Error())
		}
	}

	if resp.StatusCode == http.StatusPaymentRequired {
		// A 402 is not a generic fetch failure: the server has told us the
		// resource is paid. Parse the challenge so the agent can explain the
		// terms instead of reporting an opaque "request failed".
		return paymentRequiredResult(urlStr, resp, body)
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
			return toolshared.ErrorResult(noReadableContentMessage)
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
	header := fmt.Sprintf(
		"URL: %s\nStatus: %d\nExtractor: %s\nTruncated: %s\nLength: %d\n\n",
		urlStr, resp.StatusCode, extractor, truncatedStr, len(text),
	)

	toolResult := &toolshared.ToolResult{
		ForLLM: header + text,
		ForUser: fmt.Sprintf(
			"Fetched %d bytes from %s (extractor: %s, truncated: %v)",
			len(text),
			urlStr,
			extractor,
			truncated,
		),
		// The full page is capped even when the preview is not: an explicitly
		// requested small maxChars must not leave a huge artifact, and a page
		// larger than the cap still gets a head+tail artifact with a notice.
		ArtifactMaxRunes: maxArtifactChars,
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

func (t *WebFetchTool) extractText(htmlContent string) string {
	// One tokenizer pass over the document drops script/style bodies and tags
	// while collapsing horizontal whitespace, instead of running five regexps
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

	for i := 0; i < len(htmlContent); {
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
		closing := strings.IndexByte(htmlContent[i:], '>')
		if closing < 0 {
			appendText(htmlContent[i:])
			break
		}
		if closing == 1 {
			// "<>" has no tag name, so the original <[^>]+> kept it as text.
			appendText("<")
			i++
			continue
		}
		i += closing + 1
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
