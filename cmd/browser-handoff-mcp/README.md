# browser-handoff-mcp

A standalone MCP server that exposes one tool, `browser_handoff`, for handing a
browser step that requires a human (payment/3-D Secure, sign-in/2FA/OTP,
CAPTCHA, identity verification, consent, or similar) to the user through an
isolated browser with a live private view.

It does not change PicoClaw core or any channel: PicoClaw launches it as a
regular stdio MCP server from `tools.mcp.servers`.

## How it works

1. The model calls `browser_handoff` with `action=start` (the default) and the
   step details. The server launches a separate Chromium/Chrome process with a
   fresh temporary profile, minimal environment, and a private CDP channel.
2. When `--source-cdp` is configured, the server reads the current page URL and
   origin-scoped session state from the agent browser over CDP. Otherwise the
   model supplies `page_url` (HTTPS, or HTTP on a loopback host you listed).
   Either way the page host must match `--allowed-hosts`.
3. The tool returns immediately with `action="forward_url"`, a private `url`,
   and `handoff_id`. The model sends that URL to the user in the chat, as it
   would any other link.
4. The handoff page streams JPEG frames of the isolated browser over WebSocket
   and forwards mouse, touch, scroll, text/IME, and key input. The user types
   credentials, OTP codes, or card data only inside that isolated view. The page
   reconnects by itself if the connection drops (for example when the user
   switches to the SMS app for a code), and the server drops a viewer that stops
   answering pings so the reconnect is not refused.
5. The page has Done/Cancel buttons. When the user confirms, session changes
   made in the isolated browser are copied back to the agent browser (when
   `--source-cdp` was used) and the isolated browser is closed. The model can
   call `browser_handoff` with `action=status` or `action=cancel` using the
   `handoff_id`. There is deliberately no `confirm` action: only the user, with
   the Done button on the page, can confirm.

## Build

```bash
go build -o bin/browser-handoff-mcp ./cmd/browser-handoff-mcp
```

## PicoClaw configuration

Add the server under `tools.mcp.servers` in your PicoClaw configuration. No core
or channel changes are required.

```json
{
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "handoff": {
          "enabled": true,
          "type": "stdio",
          "command": "/usr/local/bin/browser-handoff-mcp",
          "args": [
            "--listen", "127.0.0.1:18791",
            "--source-cdp", "http://127.0.0.1:19222",
            "--allowed-hosts", "cinema.example.com"
          ]
        }
      }
    }
  }
}
```

The tool is exposed to the model as `mcp_handoff_browser_handoff` when the
server key is `handoff`. Use `browser_handoff` with `page_url` when no source
CDP endpoint is configured (for example if the agent browser is not shared over
CDP).

The handoff page server binds `--listen` when the first handoff starts, not at
launch, so `picoclaw mcp list`/`show` probes and restarts never collide on the
port. A bind error is returned to the model as the tool error and is retried on
the next `start`.

`lazy: true` is fine, but do not set `idle_timeout_seconds` on this server (or
set it above `--timeout-seconds`): a pending handoff lives in this process, and
PicoClaw's idle stop does not count it as an in-flight call, so it would close
the isolated browser while the user is still typing.

### Source browser CDP

`--source-cdp` must be a loopback CDP endpoint (for example
`http://127.0.0.1:9222`). When using Playwright MCP with
`--cdp-endpoint http://127.0.0.1:19222`, pass the same endpoint here so the tool
can read the current page and copy confirmed session changes back without the
model supplying URLs or cookies.

### Remote access

By default the handoff HTTP server listens on `127.0.0.1:18791` and links are
`http://127.0.0.1:18791/browser/handoff/<token>`. For a remote PicoClaw host,
expose that listener through a tunnel or reverse proxy and set `--public-url`
to the externally reachable origin, for example:

```bash
tailscale serve --bg http://127.0.0.1:18791
browser-handoff-mcp --listen 127.0.0.1:18791 \
  --public-url https://host.tailXXXX.ts.net \
  --source-cdp http://127.0.0.1:19222 \
  --allowed-hosts cinema.example.com
```

The returned link becomes
`https://host.tailXXXX.ts.net/browser/handoff/<token>`. The proxy must support
WebSocket upgrades on `/browser/handoff/<token>/ws`. Keep the endpoint
restricted to the intended user (`tailscale serve`, not public Funnel); the
only page protection is the secret token in the link. The link is not
single-use: it works until the handoff is confirmed, canceled or expires, but
only one viewer can be connected at a time.

The proxy may rewrite the `Host` header: the WebSocket origin check accepts the
`--public-url` origin as well as the request's own host. (Without `--public-url`
the proxy must preserve `Host`, because the check compares the page's `Origin`
with it.)

## Flags and environment

| Flag | Environment | Default | Description |
|------|-------------|---------|-------------|
| `--listen` | `BROWSER_HANDOFF_LISTEN` | `127.0.0.1:18791` | Loopback host:port for handoff pages and the live view WebSocket. |
| `--public-url` | `BROWSER_HANDOFF_PUBLIC_URL` | derived from `--listen` | Externally reachable `http`/`https` origin used in returned links. No path, query, or fragment. |
| `--source-cdp` | `BROWSER_HANDOFF_SOURCE_CDP` | empty | Loopback CDP endpoint of the agent browser. |
| `--browser-path` | `BROWSER_HANDOFF_BROWSER_PATH` | auto-detect | Chromium/Chrome executable for the isolated browser. |
| `--browser-arg` | `BROWSER_HANDOFF_BROWSER_ARGS` | empty | Extra Chromium/Chrome argument for the isolated browser. Repeatable; the env variable is whitespace-separated. Any `--browser-arg` replaces the environment list rather than adding to it. Use `--browser-arg --no-sandbox` when PicoClaw runs as root on Linux or in a container. |
| `--allowed-hosts` | `BROWSER_HANDOFF_ALLOWED_HOSTS` | **required** | Comma-separated hosts a handoff may target, subdomains included. Applies to `page_url` and to the page read from `--source-cdp`. `*` allows any HTTPS host (never plain-HTTP loopback). Plain-HTTP loopback hosts such as `127.0.0.1` work only when listed by name. |
| `--timeout-seconds` | `BROWSER_HANDOFF_TIMEOUT_SECONDS` | `300` | How long a handoff stays pending before expiring. |
| `--max-sessions` | `BROWSER_HANDOFF_MAX_SESSIONS` | `2` | Maximum concurrent isolated browsers. |

Flags override environment variables.

## Tool input

All fields are optional at the schema level; required fields are validated per
action.

| Field | Description |
|-------|-------------|
| `action` | `start` (default), `status`, or `cancel`. |
| `handoff_id` | Token returned by `start`; required for `status` and `cancel`. |
| `kind` | Required for `start`: `payment`, `login`, `verification`, `consent`, or `other`. |
| `service` | Required for `start`: site, merchant, or organization shown in the handoff header. |
| `summary` | Required for `start`: concise description of the order/step. No secrets or card data. |
| `instructions` | Optional short instructions shown in the handoff view. |
| `amount`, `currency` | Optional payment total and three-letter ISO code; both required when `kind=payment`. |
| `page_url` | Optional HTTPS target page on an allowed host; required when `--source-cdp` is not configured. Ignored when `--source-cdp` is set. |

Never pass passwords, OTP codes, card numbers, CVV, expiry dates, or banking
credentials in any tool argument. They must only be entered in the isolated
browser view.

## Tool output

Every successful call returns a JSON object as MCP text content. `action`
describes what the model should do next:

| Situation | `status` | `action` | `url` |
|-----------|----------|----------|-------|
| `start` | `pending` | `forward_url` | Private handoff link to send to the user. |
| `status` while pending | `pending` | `wait_for_user` | Handoff link. |
| `status` after user confirmed | `confirmed` | `continue` | Handoff link (now closed). |
| `cancel` or page cancel button | `canceled` | `stop` | Handoff link (now closed). |
| Timeout without confirmation | `expired` | `stop` | Handoff link (now closed). |

Other fields include `handoff_id`, `kind`, `service`, `summary`,
`instructions`, `amount`, `currency`, `expires_at` (RFC3339), and a short
`message` with usage guidance. `cancel` is idempotent for already-finished
handoffs. Confirmation only ever comes from the page button: a model that has
the `handoff_id` cannot attest for the user. (An agent with shell access could
still open the link itself, which is why the link must only be sent to the user
and the agent should not have untrusted code execution on the same host.)

## Security model

- The model receives the private URL and `handoff_id` by design so it can
  forward the link through any channel; send it only to the intended user in a
  private conversation. The URL is a bearer capability for the duration of the
  handoff.
- `--allowed-hosts` is required and fails closed. The handoff page is shown to
  the user under a trusted origin, so a prompt-injected model must not be able
  to wrap an arbitrary site in it. `service`, `summary`, `amount` and
  `instructions` are written by the model and cannot be verified against the
  remote page; the handoff page says so and shows the real page address, and
  bidi/zero-width characters are rejected so the text cannot be visually
  reordered. Prefer a short, specific allowlist over `*`.
- The isolated browser uses a fresh temporary profile, no saved cards,
  passwords, or extensions, a minimal environment that excludes PicoClaw
  secrets, and process-group cleanup on exit. On Linux and macOS it is
  controlled over a private pipe (`--remote-debugging-pipe`): no TCP port exists,
  so no other local process can attach to it, and the browser exits on its own if
  this server is killed. On Windows pipe handles cannot be passed to the
  browser, so it falls back to a loopback-only CDP port that other processes of
  the same machine can reach. Handoff frames and input are memory-only; nothing
  is logged or persisted. If this server is killed (SIGKILL, OOM) it cannot
  clean up: on Linux and macOS the browser exits by itself, but its disposable
  profile (`picoclaw-handoff-*` in the system temp directory) stays until
  removed, and on Windows the browser keeps running.
- Session state is copied only between loopback CDP browsers after explicit
  confirmation and never through tool arguments. Cookies and storage are read
  and written directly over CDP.
- On confirmation the origin-scoped cookie and storage changes from the
  isolated browser are applied to the source browser before the isolated
  browser is destroyed, so login/verification handoffs can continue. State goes
  back to the tab it was read from, cookies are applied one by one, and the
  copy is best-effort: if a cookie is rejected, the tab was closed, or the user
  finished on a different origin than the one that was opened, the
  confirmed result carries a warning so the model does not assume it is signed
  in. The result is user attestation, not a merchant/PSP webhook: verify the
  outcome with the service before claiming success.
- Expiry, cancellation, and failures never trigger automatic retries or
  charges. The handoff page is served with a strict CSP, `no-store`,
  `no-referrer`, and single-viewer enforcement.

## Test

```bash
go test ./pkg/handoff ./cmd/browser-handoff-mcp
PICOCLAW_REAL_BROWSER_TEST=1 go test ./pkg/handoff -run TestDefaultLauncherRealBrowserHandoff -count=1
```
