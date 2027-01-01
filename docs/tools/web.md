---
description: "Web tools: web_search and web_fetch, their config switches, and how the results are shaped for the model."
---
# Web tools

Web tools are used for web search and fetching. `tools.web.enabled` (default `true`) is the master switch for both:

- `web_search` is enabled by `tools.web.enabled`.
- `web_fetch` is enabled by `tools.web_fetch.enabled` (default `true`) **and** `tools.web.enabled`. Disabling `tools.web.enabled` turns off both tools; disabling `tools.web_fetch.enabled` turns off only `web_fetch`.

Provider settings and fetch settings live under `tools.web.*`.

## Provider selection

| Config              | Type   | Default  | Description                                                                                   |
|---------------------|--------|----------|-----------------------------------------------------------------------------------------------|
| `provider`          | string | `auto`   | Search provider to use: `auto`, `multi`, `brave`, `firecrawl`, `gemini`, `glm_search`, `baidu_search`, `kagi`, `keenable`, `perplexity`, `searxng`, or `tavily`. Unknown values fall back to `auto` |
| `multi_concurrency` | int    | 3       | Maximum number of ready providers queried concurrently when `provider` is `multi` |
| `prefer_native`     | bool   | `true`  | Prefer the active LLM's built-in web search (for example OpenAI's native search) over the configured search engines. The client-side `web_search` tool is hidden while native search is available, and PicoClaw falls back to it automatically |

With `auto`, PicoClaw tries ready providers (enabled and fully configured for their type) in order: `perplexity`, `brave`, `kagi`, `searxng`, `tavily`, `gemini`, `keenable`, `firecrawl`, then `baidu_search` and `glm_search`. If a provider fails or returns no results, PicoClaw moves to the next ready provider in that order, so a keyless provider outage or rate limit does not break the search. Keenable and Firecrawl work without a key and are enabled by default, so a fresh install can search the web immediately; SearXNG needs a `base_url`; the other providers need an API key. A ready provider configured explicitly in `provider` is used alone and wins over the order.

With `provider: "multi"`, PicoClaw randomizes all ready providers and queries up to `multi_concurrency` of them in parallel. If a provider fails or returns no results, the next randomized provider is started. The first non-empty result is returned unchanged and the remaining requests are canceled; results are not aggregated or deduplicated.

## Web Fetcher
General settings for fetching and processing webpage content.

| Config              | Type   | Default       | Description                                                                                   |
|---------------------|--------|---------------|-----------------------------------------------------------------------------------------------|
| `tools.web_fetch.enabled` | bool | `true`   | Register the `web_fetch` tool to fetch and process webpage content; also requires `tools.web.enabled` |
| `tools.web.fetch_limit_bytes` | int | 10485760 | Maximum size of the webpage payload to fetch, in bytes (default is 10MB).                  |
| `tools.web.format`  | string | "plaintext"   | Output format of the fetched content. Options: `plaintext` or `markdown` (recommended).       |
| `tools.web.proxy`   | string | ""            | Optional proxy URL for web tools (`http`, `https`, `socks5`, `socks5h`). For authenticated proxies, prefer the `HTTP_PROXY`/`HTTPS_PROXY` environment variables instead of embedding credentials in config |

### Readable content extraction

For HTML, XHTML, and XML pages, `web_fetch` uses its built-in lightweight parser. In Markdown mode it selects the main content root using semantic landmarks such as `<main>`, `<article>`, and `role="main"`, or a text/link-density score when no landmark exists. It then removes scripts, styles, semantic navigation/banner/footer roles, hidden nodes, accessibility-only skip links, UI buttons, heading permalinks, and link-heavy table-of-contents blocks before conversion. Server-rendered `<noscript>` fallbacks and useful `<aside>` content are preserved, and parsing runs with scripting disabled so those fallbacks remain readable. No external extraction library or subprocess is used. When the Markdown result is empty, `web_fetch` falls back to full-page plaintext extraction. If that also returns nothing, the call fails with an explicit message suggesting a configured browser, because the page is probably rendered by JavaScript or hidden behind a consent/challenge wall. The `extractor` field reports which path was used: `markdown` for the local Markdown parser, or `text` for the plaintext fallback.

### Pages that need a real browser

`web_fetch` is an HTTP client, not a browser: it does not execute JavaScript, keep cookies or a login session, or interact with the page. When a site returns only a JavaScript shell, a 403/429, a cookie or consent wall, or content that appears after client-side rendering, use [browser automation](browser-automation.md) instead. Playwright MCP drives a real Chromium browser with the same agent, while `web_fetch` remains the cheaper default for static pages and structured endpoints.

`web_fetch` already retries one Cloudflare `cf-mitigated: challenge` response with an honest PicoClaw user agent, but it cannot execute the challenge page. If the retry still returns a challenge or a 403/429, the browser is the next step.

A real browser also helps with sites that treat non-browser clients differently, but it is not a CAPTCHA solver or a guarantee against bot detection. See [Anti-bot reality](browser-automation.md#anti-bot-reality).

## Brave

| Config        | Type     | Default | Description                                    |
|---------------|----------|---------|------------------------------------------------|
| `enabled`     | bool     | false   | Enable Brave search                            |
| `api_key`     | string   | -       | Brave Search API key                           |
| `api_keys`    | string[] | -       | Multiple API keys for rotation (takes priority over `api_key`) |
| `max_results` | int      | 5       | Maximum number of results                      |

## Gemini Google Search

Gemini search uses Gemini with Google Search grounding. It returns an AI-synthesized answer with citations from Google Search.

| Config        | Type   | Default              | Description                       |
|---------------|--------|----------------------|-----------------------------------|
| `enabled`     | bool   | false                | Enable Gemini Google Search       |
| `api_key`     | string | -                    | Google Gemini API key             |
| `model`       | string | `gemini-2.5-flash`   | Gemini model used for search      |
| `max_results` | int    | 5                    | Maximum number of citations       |

```json
{
  "tools": {
    "web": {
      "gemini": {
        "enabled": true,
        "api_key": "YOUR_GEMINI_API_KEY",
        "model": "gemini-2.5-flash",
        "max_results": 5
      }
    }
  }
}
```

## Baidu Search

Baidu Search uses the [Qianfan AI Search API](https://cloud.baidu.com/doc/qianfan-api/s/Wmbq4z7e5), which is AI-powered and optimized for Chinese-language queries.

| Config        | Type   | Default                                                | Description               |
|---------------|--------|--------------------------------------------------------|---------------------------|
| `enabled`     | bool   | false                                                  | Enable Baidu Search       |
| `api_key`     | string | -                                                      | Qianfan API key           |
| `base_url`    | string | `https://qianfan.baidubce.com/v2/ai_search/web_search` | Baidu Search API URL      |
| `max_results` | int    | 5                                                      | Maximum number of results |

```json
{
  "tools": {
    "web": {
      "baidu_search": {
        "enabled": true,
        "api_key": "YOUR_BAIDU_QIANFAN_API_KEY",
        "max_results": 10
      }
    }
  }
}
```

## Perplexity

| Config        | Type     | Default | Description                                    |
|---------------|----------|---------|------------------------------------------------|
| `enabled`     | bool     | false   | Enable Perplexity search                       |
| `api_key`     | string   | -       | Perplexity API key                             |
| `api_keys`    | string[] | -       | Multiple API keys for rotation (takes priority over `api_key`) |
| `max_results` | int      | 5       | Maximum number of results                      |

## Kagi Search

Kagi Search uses the official Kagi OpenAPI client for `POST /search` and returns normal web results from `data.search`.

| Config        | Type     | Default                               | Description                                    |
|---------------|----------|---------------------------------------|------------------------------------------------|
| `enabled`     | bool     | false                                 | Enable Kagi Search                             |
| `api_key`     | string   | -                                     | Kagi API key                                   |
| `api_keys`    | string[] | -                                     | Multiple API keys for rotation (takes priority over `api_key`) |
| `base_url`    | string   | `https://kagi.com/api/v1/search`      | Kagi Search API endpoint                       |
| `max_results` | int      | 5                                     | Maximum number of results                      |

```json
{
  "tools": {
    "web": {
      "provider": "kagi",
      "kagi": {
        "enabled": true,
        "max_results": 5,
        "base_url": "https://kagi.com/api/v1/search"
      }
    }
  }
}
```

Store Kagi API keys in `.security.yml`:

```yaml
web:
  kagi:
    api_keys:
      - "YOUR_KAGI_API_KEY"
```

Kagi API usage may be billed or limited separately from a normal Kagi subscription, depending on your account and API setup.

## Keenable

Keenable works without an API key. With no key configured, requests go to the public endpoint (`POST /v1/search/public`), which is rate limited per IP (10 requests/second, 1000 per hour). Setting a key switches to `POST /v1/search` and lifts those limits; nothing else changes.

| Config        | Type     | Default                   | Description                                                    |
|---------------|----------|---------------------------|----------------------------------------------------------------|
| `enabled`     | bool     | true                      | Enable Keenable search                                         |
| `api_keys`    | string[] | -                         | Optional API keys; rotated like other providers                |
| `base_url`    | string   | `https://api.keenable.ai` | Keenable API base URL                                          |
| `max_results` | int      | 5                         | Maximum number of results                                      |

```json
{
  "tools": {
    "web": {
      "provider": "keenable",
      "keenable": {
        "enabled": true,
        "max_results": 5
      }
    }
  }
}
```

To lift the keyless rate limits, store a key in `.security.yml`:

```yaml
web:
  keenable:
    api_keys:
      - "YOUR_KEENABLE_API_KEY"
```

The `range` parameter maps to `published_after` (`d`, `w`, `m`, `y` become a date 1 day, 7 days, 1 month, or 1 year before today).

## Firecrawl

Firecrawl works without an API key through its public keyless cloud endpoint (`POST /v2/search` with no `Authorization` header). Setting a key switches to the authenticated API and rotates keys like the other key-pool providers.

| Config        | Type     | Default                    | Description                                     |
|---------------|----------|----------------------------|-------------------------------------------------|
| `enabled`     | bool     | true                       | Enable Firecrawl search                         |
| `api_keys`    | string[] | -                          | Optional API keys; rotated like other providers |
| `base_url`    | string   | `https://api.firecrawl.dev`| Firecrawl API base URL                          |
| `max_results` | int      | 5                          | Maximum number of results                       |

```json
{
  "tools": {
    "web": {
      "provider": "firecrawl",
      "firecrawl": {
        "enabled": true,
        "max_results": 5
      }
    }
  }
}
```

To lift keyless limits, store a key in `.security.yml`:

```yaml
web:
  firecrawl:
    api_keys:
      - "YOUR_FIRECRAWL_API_KEY"
```

## Tavily

| Config        | Type   | Default | Description               |
|---------------|--------|---------|---------------------------|
| `enabled`     | bool   | false   | Enable Tavily search      |
| `api_key`     | string | -       | Tavily API key            |
| `base_url`    | string | -       | Custom Tavily API base URL |
| `max_results` | int    | 5       | Maximum number of results |

## SearXNG

| Config        | Type   | Default                 | Description               |
|---------------|--------|-------------------------|---------------------------|
| `enabled`     | bool   | false                   | Enable SearXNG search     |
| `base_url`    | string | `http://localhost:8888` | SearXNG instance URL      |
| `max_results` | int    | 5                       | Maximum number of results |

## GLM Search

| Config          | Type   | Default                                           | Description               |
|-----------------|--------|---------------------------------------------------|---------------------------|
| `enabled`       | bool   | false                                             | Enable GLM Search         |
| `api_key`       | string | -                                                 | GLM API key               |
| `base_url`      | string | `https://open.bigmodel.cn/api/paas/v4/web_search` | GLM Search API URL        |
| `search_engine` | string | `search_std`                                      | Search engine type        |
| `max_results`   | int    | 5                                                 | Maximum number of results |

## Additional Web Settings

| Config                   | Type     | Default | Description                                                              |
|--------------------------|----------|---------|--------------------------------------------------------------------------|
| `private_host_whitelist` | string[] | `[]`    | Private/internal hosts allowed by `web_fetch`; does not cover `exec`     |

### Private-host filtering and `exec`

`web_fetch` resolves every target host and refuses loopback, private, link-local, CGNAT and cloud metadata addresses unless the host matches `private_host_whitelist`. This filter belongs to `web_fetch`'s HTTP client only.

It does **not** cover `exec` (or other subprocesses). A command such as `exec`
`curl http://127.0.0.1:8081/` runs outside `web_fetch`, and exec's static command guards are not a network boundary. To block child-process access to loopback, the LAN and cloud metadata endpoints, enable subprocess isolation with `isolation.block_network: true` (see [Subprocess Isolation](../security/isolation.md#network-isolation)), or deny specific commands with `tools.exec.command_rules`.

## `web_search` Tool Parameters

At runtime, the `web_search` tool accepts the following parameters:

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `query` | string | yes | Search query string |
| `count` | integer | no | Number of results to return. Default: `10`, max: `10` |
| `range` | string | no | Optional time filter: `d` (day), `w` (week), `m` (month), `y` (year) |

If `range` is omitted, PicoClaw performs an unrestricted search.
For Kagi, `d`, `w`, and `m` map to Kagi lens `time_relative`; `y` maps to a lens `time_after` date one year before the current day.

Search results are normalized before they are returned: runs of blank lines in provider snippets are collapsed to a single newline, so repeated hard wraps cannot bloat the result layout or its large-result artifact. Single line breaks, tabs, indentation, and markdown structure are preserved.

## Example `web_search` Call

```json
{
  "query": "ai agent news",
  "count": 10,
  "range": "w"
}
```

## `web_fetch` Tool Parameters

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `url` | string | yes | URL to fetch |
| `maxChars` | integer | no | Maximum characters to extract (minimum `1500`). Defaults to the effective model-aware tool-result budget; a smaller value returns a shorter inline preview while the full page is still saved as an artifact. |

`maxChars` defaults to the effective model-aware budget used by the spill layer, so pages that fit stay inline. A per-call value may only lower that budget, which is useful when the model needs less context; values below the `1500` minimum are raised to it, unless the effective budget is already lower. The tool's requested preview stays inline as long as it fits the inline budget, and the full pre-truncation page is still saved as an artifact, even when the page is smaller than the effective budget.

A truncated preview is never the only copy. When `maxChars` cuts the page, the full pre-truncation text is saved as a workspace artifact and the result is front-loaded with a warning telling the model to read the artifact before answering. The artifact is capped server-side at `2,000,000` characters regardless of the requested preview size. If the page exceeds that cap, the artifact keeps a head+tail window with an `[ARTIFACT TRUNCATED - N chars omitted out of T total]` notice and the warning says the stored copy was truncated and points to a structured endpoint or a narrower source. This makes the benchmark failure mode — answering from a 1,500-character preview while the missing fact sat in the omitted page — explicit and recoverable.

When an intact `web_fetch` envelope is spilled to a workspace artifact (`<workspace>/.artifacts/tool/`), it is stored as its pageable text: the extracted content with real newlines, followed by a `<web-fetch-metadata>` block holding the other result fields (URL, status, extractor, truncation flag, length). This keeps the artifact usable with `read_file` (`offset`/`length`) and `search_files`. A payload is recognized only when it carries the full envelope shape (only known keys, a non-empty `url`, a numeric `status`, and a non-empty `text`); unrecognized JSON from other tools is stored verbatim. When `maxChars` did truncate the page, the artifact stores the full pre-truncation page text instead (up to the `2,000,000`-character cap, see above).

### Example `web_fetch` Call

```json
{
  "url": "https://go.dev/doc/devel/release",
  "maxChars": 12000
}
```

For "latest version" questions, prefer a structured endpoint when the source offers one instead of scraping a long release page. For example, `https://go.dev/VERSION?m=text` returns the current Go version in one line. This is cheaper, avoids truncation entirely, and removes the risk of anchoring on the first version listed in a page.

### Payment-required resources (HTTP 402)

`web_fetch` does not treat `402 Payment Required` as an opaque HTTP failure. When the server returns an [x402](https://x402.org) payment challenge, PicoClaw detects it and exposes the raw details to both the model and the user:

- x402 v2: base64-encoded JSON in the `PAYMENT-REQUIRED` response header.
- x402 v1: JSON in the 402 response body, when the body starts with an `x402Version` field (a UTF-8 BOM and whitespace after the opening brace are tolerated).

The result is a structured JSON object with `url`, `status` (`402`), an optional `payment_required` object holding the raw `header` and/or `body`, a bounded `body` snippet, and a message telling the model not to retry automatically. The detected body is truncated to 2048 bytes for display. PicoClaw does not decode or normalize the challenge: it only signals that payment is required and passes the server-provided text through for the user to act on.

PicoClaw never creates, signs, or sends a payment: it does not add `X-PAYMENT` or `PAYMENT-SIGNATURE` headers. A protected resource remains inaccessible until the payment is handled outside PicoClaw. A malformed or missing challenge still produces a clear "payment required" result instead of a generic request failure.
