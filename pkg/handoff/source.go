package handoff

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// SourceState is the page session state read from the agent browser.
type SourceState struct {
	URL string
	// TargetID identifies the source tab the state was read from, so a later
	// sync-back writes to that tab and not to whichever one is active by then.
	TargetID      string
	Cookies       []json.RawMessage
	StorageScript string
}

type sourcePageTarget struct {
	ID                   string `json:"id"`
	Type                 string `json:"type"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

func normalizeLoopbackEndpoint(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("source_cdp_endpoint is empty")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil || parsed.Host == "" {
		return "", errors.New("source_cdp_endpoint is not a valid URL")
	}
	if !strings.EqualFold(parsed.Scheme, "http") {
		return "", errors.New("source_cdp_endpoint must use http on loopback")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("source_cdp_endpoint must not contain credentials, query or fragment")
	}
	host := strings.ToLower(parsed.Hostname())
	if !isLoopbackHost(host) {
		return "", errors.New("source_cdp_endpoint must be a loopback address")
	}
	if parsed.Port() == "" {
		return "", errors.New("source_cdp_endpoint must include a port")
	}
	basePath := strings.TrimRight(parsed.Path, "/")
	if basePath != "" {
		return "", errors.New("source_cdp_endpoint must not include a path")
	}
	return "http://" + parsed.Host, nil
}

type sourceStorageState struct {
	Origin string            `json:"origin"`
	LS     map[string]string `json:"ls"`
	SS     map[string]string `json:"ss"`
}

const sourceStorageExpr = `(() => { try {
	const ls = {}, ss = {};
	for (let i = 0; i < localStorage.length; i++) { const k = localStorage.key(i); if (k !== null) ls[k] = localStorage.getItem(k) || ""; }
	for (let i = 0; i < sessionStorage.length; i++) { const k = sessionStorage.key(i); if (k !== null) ss[k] = sessionStorage.getItem(k) || ""; }
	return JSON.stringify({ origin: location.origin, ls, ss });
} catch (e) { return ""; } })()`

func listSourceTargets(ctx context.Context, base string) ([]sourcePageTarget, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/json/list", nil)
	if err != nil {
		return nil, err
	}
	client := directHTTPClient(5 * time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("query source browser: %w", err)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	if readErr != nil {
		return nil, fmt.Errorf("read source browser targets: %w", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("source browser targets: HTTP %d", resp.StatusCode)
	}
	var targets []sourcePageTarget
	if err := json.Unmarshal(body, &targets); err != nil {
		return nil, fmt.Errorf("decode source browser targets: %w", err)
	}
	return targets, nil
}

// dialSourcePage connects to the source tab with the given target id, or to the
// first http(s) tab (most recently active) when targetID is empty.
func dialSourcePage(ctx context.Context, endpoint, targetID string) (*cdpClient, *sourcePageTarget, error) {
	base, err := normalizeLoopbackEndpoint(endpoint)
	if err != nil {
		return nil, nil, err
	}
	targets, err := listSourceTargets(ctx, base)
	if err != nil {
		return nil, nil, err
	}
	var chosen *sourcePageTarget
	for i := range targets {
		t := targets[i]
		if t.Type != "page" || t.WebSocketDebuggerURL == "" {
			continue
		}
		if targetID != "" {
			if t.ID == targetID {
				chosen = &t
				break
			}
			continue
		}
		parsed, parseErr := url.Parse(t.URL)
		if parseErr != nil || parsed == nil || parsed.Host == "" {
			continue
		}
		if parsed.Scheme != "https" && parsed.Scheme != "http" {
			continue
		}
		chosen = &t
		break
	}
	if chosen == nil {
		if targetID != "" {
			return nil, nil, errors.New("the source page is no longer open in the source browser")
		}
		return nil, nil, errors.New("no active web page found in source CDP browser")
	}
	wsURL, ok := loopbackWSURL(chosen.WebSocketDebuggerURL)
	if !ok {
		return nil, nil, errors.New("source CDP websocket is not on loopback")
	}
	pageCDP, err := dialCDP(ctx, wsURL)
	if err != nil {
		return nil, nil, err
	}
	return pageCDP, chosen, nil
}

// ReadSourceState reads the current page URL, cookies for that URL
// and origin-scoped localStorage/sessionStorage from the agent's browser over
// CDP. The browser must be reachable on loopback.
func ReadSourceState(ctx context.Context, endpoint string) (*SourceState, error) {
	pageCDP, chosen, err := dialSourcePage(ctx, endpoint, "")
	if err != nil {
		return nil, err
	}
	defer pageCDP.Close()

	state := &SourceState{URL: chosen.URL, TargetID: chosen.ID}
	var cookiesResult struct {
		Cookies []json.RawMessage `json:"cookies"`
	}
	if err := pageCDP.Call(ctx, "Network.getCookies", map[string]any{
		"urls": []string{chosen.URL},
	}, &cookiesResult); err == nil {
		state.Cookies = filterCookiesForSetCookies(cookiesResult.Cookies)
	}
	var storageResult struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	storageExpr := sourceStorageExpr
	if err := pageCDP.Call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    storageExpr,
		"returnByValue": true,
	}, &storageResult); err == nil && storageResult.Result.Value != "" {
		var st sourceStorageState
		if err := json.Unmarshal([]byte(storageResult.Result.Value), &st); err == nil && st.Origin != "" {
			state.StorageScript = buildStorageScript(st)
		}
	}
	return state, nil
}

// ApplySourceState copies origin-scoped cookies and storage from a confirmed
// handoff back into the source tab (targetID, as returned by ReadSourceState)
// over loopback CDP. It is called only after the user explicitly confirms the
// handoff step. Cookies are applied one by one so a single rejected cookie does
// not block the rest, and anything that could not be copied is reported in the
// returned error, because the caller would otherwise tell the model it is
// signed in when it is not.
func ApplySourceState(ctx context.Context, endpoint, targetID string, state *SourceState) error {
	if state == nil || (len(state.Cookies) == 0 && strings.TrimSpace(state.StorageScript) == "") {
		return nil
	}
	pageCDP, _, err := dialSourcePage(ctx, endpoint, targetID)
	if err != nil {
		return err
	}
	defer pageCDP.Close()
	var problems []string
	if len(state.Cookies) > 0 {
		if failed := setCookies(ctx, pageCDP, state.Cookies); failed > 0 {
			problems = append(problems, fmt.Sprintf(
				"%d of %d cookies were rejected by the source browser", failed, len(state.Cookies)))
		}
	}
	if script := strings.TrimSpace(state.StorageScript); script != "" {
		var result struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		if err := pageCDP.Call(ctx, "Runtime.evaluate", map[string]any{
			"expression":    script,
			"returnByValue": true,
		}, &result); err != nil {
			problems = append(problems, fmt.Sprintf("storage was not copied: %v", err))
		} else {
			switch result.Result.Value {
			case storageApplied:
			case storageOriginMismatch:
				problems = append(problems,
					"storage was not copied because the source page is on a different origin than the handoff page")
			default:
				problems = append(problems, "storage could not be written in the source page")
			}
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// setCookies installs cookies in the page's browser one at a time and returns
// how many were rejected. Network.setCookies is all-or-nothing: one odd cookie
// fails the whole batch.
func setCookies(ctx context.Context, c *cdpClient, cookies []json.RawMessage) (failed int) {
	_ = c.Call(ctx, "Network.enable", nil, nil)
	for _, cookie := range cookies {
		var result struct {
			Success bool `json:"success"`
		}
		if err := c.Call(ctx, "Network.setCookie", cookie, &result); err != nil || !result.Success {
			failed++
		}
	}
	return failed
}

func filterCookiesForSetCookies(raw []json.RawMessage) []json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	allowed := map[string]struct{}{
		"name": {}, "value": {}, "domain": {}, "path": {}, "secure": {},
		"httpOnly": {}, "sameSite": {}, "expires": {}, "priority": {},
		"sameParty": {}, "sourceScheme": {}, "sourcePort": {}, "partitionKey": {},
		"url": {},
	}
	out := make([]json.RawMessage, 0, len(raw))
	for _, item := range raw {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(item, &fields); err != nil {
			continue
		}
		filtered := make(map[string]json.RawMessage, len(fields))
		for key, value := range fields {
			if _, ok := allowed[key]; ok {
				filtered[key] = value
			}
		}
		name, _ := filtered["name"]
		value, _ := filtered["value"]
		if len(name) == 0 || len(value) == 0 {
			continue
		}
		encoded, err := json.Marshal(filtered)
		if err != nil {
			continue
		}
		out = append(out, encoded)
	}
	return out
}

// filterCookiesForRelatedHost keeps cookies whose domain is the target host,
// one of its subdomains, or a parent domain, then strips fields that
// Network.setCookies does not accept. This catches auth cookies set on a
// sibling subdomain such as web.example.com during an isolated login.
func filterCookiesForRelatedHost(raw []json.RawMessage, targetURL string) []json.RawMessage {
	parsed, err := url.Parse(strings.TrimSpace(targetURL))
	if err != nil || parsed == nil {
		return filterCookiesForSetCookies(raw)
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if host == "" {
		return filterCookiesForSetCookies(raw)
	}
	related := make([]json.RawMessage, 0, len(raw))
	for _, item := range raw {
		var fields struct {
			Domain string `json:"domain"`
		}
		if err := json.Unmarshal(item, &fields); err != nil {
			continue
		}
		domain := strings.ToLower(strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(fields.Domain), "."), "."))
		if domain == "" {
			continue
		}
		if domain == host || strings.HasSuffix(host, "."+domain) || strings.HasSuffix(domain, "."+host) {
			related = append(related, item)
		}
	}
	return filterCookiesForSetCookies(related)
}

// Results of the storage seed script, returned by value when it is evaluated.
const (
	storageApplied        = "ok"
	storageOriginMismatch = "origin"
	storageWriteFailed    = "error"
)

func buildStorageScript(state sourceStorageState) string {
	if state.Origin == "" || (len(state.LS) == 0 && len(state.SS) == 0) {
		return ""
	}
	encoded, err := json.Marshal(map[string]any{
		"origin": state.Origin,
		"ls":     state.LS,
		"ss":     state.SS,
	})
	if err != nil {
		return ""
	}
	return `(function(){try{var d=` + string(encoded) +
		`;if(location.origin!==d.origin)return '` + storageOriginMismatch + `';var bad=false;` +
		`try{for(var k in d.ls){if(Object.prototype.hasOwnProperty.call(d.ls,k))localStorage.setItem(k,d.ls[k]);}}catch(e){bad=true}` +
		`try{for(var k in d.ss){if(Object.prototype.hasOwnProperty.call(d.ss,k))sessionStorage.setItem(k,d.ss[k]);}}catch(e){bad=true}` +
		`return bad?'` + storageWriteFailed + `':'` + storageApplied + `';}catch(e){return '` + storageWriteFailed + `';}})();`
}

// AllowAnyHost is the allowedHosts entry that accepts any HTTPS host. It never
// covers plain-HTTP loopback hosts, which must be listed by name.
const AllowAnyHost = "*"

// ValidateTargetURL checks that a handoff page URL is HTTPS (or loopback HTTP)
// and matches one of allowedHosts or its subdomains. It fails closed: the page
// is shown to the user under a trusted origin, so an empty allowlist is an
// error rather than "any host".
func ValidateTargetURL(raw string, allowedHosts []string) (string, error) {
	if len(allowedHosts) == 0 {
		return "", errors.New("no allowed hosts configured (set --allowed-hosts, or * to allow any HTTPS host)")
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || len([]rune(raw)) > 2048 {
		return "", errors.New("page URL must be a non-empty URL of at most 2048 characters")
	}
	if strings.ContainsAny(raw, " \t\r\n\\") {
		return "", errors.New("page URL must not contain whitespace or backslashes")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil || parsed.Opaque != "" || parsed.Host == "" || parsed.User != nil {
		return "", errors.New("page URL must be a valid absolute URL without embedded credentials")
	}
	scheme := strings.ToLower(parsed.Scheme)
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if host == "" {
		return "", errors.New("page URL has no host")
	}
	switch scheme {
	case "https":
	case "http":
		if !isLoopbackHost(host) {
			return "", errors.New("page URL must use https; http is only allowed for loopback test pages")
		}
	default:
		return "", errors.New("page URL must use https")
	}
	if !handoffHostAllowed(host, allowedHosts, scheme == "https") {
		return "", errors.New("page URL host is not in --allowed-hosts")
	}
	return raw, nil
}

// handoffHostAllowed reports whether host is listed (or a subdomain of a listed
// host). The AllowAnyHost wildcard only counts when anyHost is true.
func handoffHostAllowed(host string, allowedHosts []string, anyHost bool) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	for _, entry := range allowedHosts {
		entry = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(entry), "."))
		entry = strings.TrimPrefix(entry, ".")
		if entry == "" {
			continue
		}
		if entry == AllowAnyHost {
			if anyHost {
				return true
			}
			continue
		}
		if host == entry || strings.HasSuffix(host, "."+entry) {
			return true
		}
	}
	return false
}
