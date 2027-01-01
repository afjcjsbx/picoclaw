---
description: "Browser handoff MCP server: hand payment, sign-in/2FA, CAPTCHA or consent steps to a user in an isolated browser with a live private view, without putting credentials in the model context."
---
# Browser handoff

Some browser tasks reach a step that only a person should complete: payment or 3-D Secure, sign-in, 2FA/OTP, CAPTCHA, identity verification, or consent. Passing those inputs through the model or chat would expose credentials and card data, while aborting the task loses progress.

The standalone `browser-handoff-mcp` server exposes one MCP tool, `browser_handoff`. The agent forwards the user a private link; the page streams a separate, disposable Chromium/Chrome browser and forwards the user's pointer, touch, scroll, text and key input to it. Passwords, OTP codes and card data are entered only in that isolated browser view, never in tool arguments or chat.

The server is a regular stdio MCP process launched from `tools.mcp.servers`. It does not require PicoClaw core, channel, gateway or frontend changes, and any channel can carry the returned link through the model's normal messaging path.

## When to use it

Use `browser_handoff` when an automated task hits a step that needs the user:

| Step | Example |
|------|---------|
| Payment / 3-D Secure | Confirm an order or complete a bank challenge |
| Sign-in / 2FA / OTP | Log in, register, or enter a one-time code |
| CAPTCHA | Complete a human-verification challenge |
| Identity verification | Upload or confirm identity documents |
| Consent | Accept terms, permissions or a required confirmation |
| Other | Any short step the user must perform in the browser |

Do not use it for ordinary browsing or form filling the agent can do itself, and do not ask the user to paste passwords, OTP codes or card numbers into chat. The model should call `browser_handoff`, send the returned URL to the intended user in a private conversation, then wait for the user to press the confirm button on the handoff page.

## How it works

1. The model calls `browser_handoff` with `action=start` (the default) and the step details (`kind`, `service`, `summary`, and optionally `instructions`, `amount`, `currency`, `page_url`).
2. The server launches a separate headless Chromium/Chrome process with a fresh temporary profile, a minimal environment, and a private CDP control channel. When `--source-cdp` is configured, it reads the current page URL and origin-scoped session state from the agent browser over loopback CDP; otherwise the model supplies `page_url`. Either way the page host must match `--allowed-hosts`.
3. The tool returns immediately with `action="forward_url"`, a private `url`, and a `handoff_id`. The model sends that URL to the user in its normal chat.
4. The handoff page streams bounded JPEG frames of the isolated browser over a WebSocket and forwards pointer, touch, scroll, text/IME and key input. The page reconnects by itself if the connection drops (for example when the user switches apps for an OTP code), and the server drops a viewer that stops answering pings. Only one viewer can be connected at a time.
5. The page has a confirm button (labelled by `kind`, for example **I paid** or **I signed in**) and a **Cancel** button. Only the user can confirm, with that button; there is deliberately no `confirm` action in the tool, so a model holding `handoff_id` cannot attest for the user. The page only reports a decision after the server acknowledges it.
6. On confirmation, origin-scoped cookie and storage changes from the isolated browser are copied back to the tab they were read from in the source browser (when `--source-cdp` was used), then the isolated browser is closed. If any of it cannot be copied, the confirmed result carries a warning so the model does not assume the user is signed in.
7. The model can call `browser_handoff` with `action=status` or `action=cancel` using `handoff_id`. The handoff also expires after `--timeout-seconds` without a decision.

`start` never waits for the user: it returns as soon as the isolated browser is ready and the link exists. A pending handoff stays in the MCP server process until it is confirmed, canceled, or expires.

## Requirements

- **Go** (to build the server) and **Chromium or Chrome** on the PicoClaw host. Edge is also auto-detected. Use `--browser-path` to point at a specific executable.
- **PicoClaw MCP support** enabled in configuration (see [MCP tools](mcp.md)).
- A **loopback CDP endpoint** only if you want the handoff to start from the current agent browser page and sync the session back (`--source-cdp`). Without it, the model must pass `page_url` and there is no state to copy back.
- A way for the user to reach the handoff listener: direct loopback access on a desktop host, or a tunnel/reverse proxy with `--public-url` for a remote host.

## Build and install

Build the standalone binary:

```bash
go build -o bin/browser-handoff-mcp ./cmd/browser-handoff-mcp
```

Place it where PicoClaw can execute it, for example:

```bash
install -m 0755 bin/browser-handoff-mcp /usr/local/bin/browser-handoff-mcp
```

## PicoClaw configuration

Add the server under `tools.mcp.servers` in `config.json`. No core or channel changes are required.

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
            "--source-cdp", "http://127.0.0.1:9222",
            "--allowed-hosts", "cinema.example.com"
          ]
        }
      }
    }
  }
}
```

With the server key `handoff`, the tool is exposed to the model as `mcp_handoff_browser_handoff` (plus a short hash suffix if the sanitized name would collide). The model calls it by the raw tool name `browser_handoff` through discovery (`tool_call`) when MCP discovery is enabled.

Notes on this configuration:

- **`--allowed-hosts` is required.** The server refuses to start without it. List the hosts a handoff may target, comma-separated; subdomains are included. Use `*` to allow any HTTPS host (it never covers plain-HTTP loopback, which must be listed by name). Prefer a short, specific allowlist.
- **`--source-cdp` is optional.** When it is set, pass the same loopback CDP endpoint your agent browser uses (for example Playwright MCP's `--cdp-endpoint`), and `page_url` is ignored. When it is absent, the model must pass `page_url` on every `start`.
- **`lazy: true` is fine**, but do not set `idle_timeout_seconds` on this server (or set it above `--timeout-seconds`): a pending handoff lives in this process and PicoClaw's idle stop does not count it as an in-flight call, so it could stop the server while the user is still typing.
- Leave `supports_parallel_tool_calls` at its default (`false`): calls for the same handoff are stateful and order-dependent.
- `deferred` works as for any MCP server; hiding the tool behind tool discovery is fine because it is called occasionally.

The page listener binds `--listen` when the first handoff starts, not at process launch. That way `picoclaw mcp list`, `show`, and `test` probes or restarts do not collide on the port. A bind error is returned to the model as the tool error and is retried on the next `start`.

### Using a source browser over CDP

`--source-cdp` must be a loopback CDP endpoint (`http://127.0.0.1:<port>` or another loopback host). It reads the current page URL, cookies for that URL, and `localStorage`/`sessionStorage` for the page origin from the agent browser. When using [Playwright MCP](browser-automation.md) with `--cdp-endpoint http://127.0.0.1:9222`, pass the same endpoint here so the tool can start from the page the agent is working on and copy confirmed session changes back to the same tab.

```json
{
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "playwright": {
          "enabled": true,
          "type": "stdio",
          "command": "/usr/local/bin/playwright-mcp",
          "args": ["--cdp-endpoint", "http://127.0.0.1:9222", "--isolated"]
        },
        "handoff": {
          "enabled": true,
          "type": "stdio",
          "command": "/usr/local/bin/browser-handoff-mcp",
          "args": [
            "--source-cdp", "http://127.0.0.1:9222",
            "--allowed-hosts", "cinema.example.com"
          ]
        }
      }
    }
  }
}
```

When no `--source-cdp` is configured, pass `page_url` on `start`:

```json
{
  "action": "start",
  "kind": "payment",
  "service": "Example Cinema",
  "summary": "Pay for 2 tickets (order #1234)",
  "amount": "17.00",
  "currency": "EUR",
  "page_url": "https://cinema.example.com/checkout"
}
```

The isolated browser starts with a fresh temporary profile and only the origin-scoped state for that page; it does not reuse the agent browser process. Without a source CDP endpoint, nothing is copied back after confirmation.

### Remote access

By default the handoff HTTP server listens on `127.0.0.1:18791` and returns links like `http://127.0.0.1:18791/browser/handoff/<token>`. For a remote PicoClaw host, expose that listener through a private tunnel or reverse proxy and set `--public-url` to the externally reachable origin, for example with Tailscale:

```bash
tailscale serve --bg http://127.0.0.1:18791
browser-handoff-mcp --listen 127.0.0.1:18791 \
  --public-url https://host.tailXXXX.ts.net \
  --source-cdp http://127.0.0.1:9222 \
  --allowed-hosts cinema.example.com
```

The returned link becomes `https://host.tailXXXX.ts.net/browser/handoff/<token>`. Requirements for the proxy:

- Support WebSocket upgrades on `/browser/handoff/<token>/ws`.
- Keep the endpoint restricted to the intended user (for example `tailscale serve`, not public Funnel). The only page protection is the secret token in the link.
- Accept the request `Origin` matching `--public-url` when rewriting the `Host` header. Without `--public-url`, the proxy must preserve `Host`, because the WebSocket origin check compares the page's `Origin` with it.

The link is not single-use: it works until the handoff is confirmed, canceled or expires, but only one viewer can be connected at a time. Send it only to the intended user in a private conversation.

## Flags and environment variables

Flags override environment variables. Run `browser-handoff-mcp --help` for the built-in summary.

| Flag | Environment | Default | Description |
|------|-------------|---------|-------------|
| `--listen` | `BROWSER_HANDOFF_LISTEN` | `127.0.0.1:18791` | Host:port for handoff pages and the live view WebSocket. Binds on the first handoff, not at launch. |
| `--public-url` | `BROWSER_HANDOFF_PUBLIC_URL` | derived from `--listen` | Externally reachable `http`/`https` origin used in returned links. No path, query, fragment, or credentials. |
| `--source-cdp` | `BROWSER_HANDOFF_SOURCE_CDP` | empty | Loopback CDP endpoint of the agent browser, for example `http://127.0.0.1:9222`. |
| `--browser-path` | `BROWSER_HANDOFF_BROWSER_PATH` | auto-detect | Chromium/Chrome/Edge executable for the isolated browser. |
| `--browser-arg` | `BROWSER_HANDOFF_BROWSER_ARGS` | empty | Extra argument for the isolated browser. Repeatable; the environment variable is whitespace-separated. Any `--browser-arg` replaces the environment list rather than adding to it. |
| `--allowed-hosts` | `BROWSER_HANDOFF_ALLOWED_HOSTS` | **required** | Comma-separated hosts a handoff may target, subdomains included. Applies to `page_url` and to the page read from `--source-cdp`. `*` allows any HTTPS host (never plain-HTTP loopback). |
| `--timeout-seconds` | `BROWSER_HANDOFF_TIMEOUT_SECONDS` | `300` | How long a handoff stays pending before expiring. Positive integer. |
| `--max-sessions` | `BROWSER_HANDOFF_MAX_SESSIONS` | `2` | Maximum concurrent isolated browsers (including launches in progress). Positive integer. |

If PicoClaw runs as root on Linux or inside a container, Chromium needs `--no-sandbox`:

```json
"args": [
  "--allowed-hosts", "cinema.example.com",
  "--browser-arg", "--no-sandbox"
]
```

Only do this where the Chromium sandbox cannot run; it weakens isolation.

## Tool input

All fields are optional at the schema level; required fields are validated per action. Never pass passwords, OTP codes, card numbers, CVV, expiry dates, or banking credentials in any argument.

| Field | Description |
|-------|-------------|
| `action` | `start` (default), `status`, or `cancel`. |
| `handoff_id` | Token returned by `start`; required for `status` and `cancel`. |
| `kind` | Required for `start`: `payment`, `login`, `verification`, `consent`, or `other`. |
| `service` | Required for `start`: site, merchant, or organization shown in the handoff header. Single line, at most 120 characters. |
| `summary` | Required for `start`: concise description of the order or step. Single line, at most 500 characters. No secrets or card data. |
| `instructions` | Optional short instructions shown in the handoff view. Single line, at most 320 characters. |
| `amount`, `currency` | Optional payment total (for example `17.00`) and three-letter ISO code (for example `EUR`). Provide both together; both are required when `kind=payment`. |
| `page_url` | Optional HTTPS target page on an allowed host; required when `--source-cdp` is not configured. Ignored when `--source-cdp` is set. Plain HTTP is accepted only for loopback hosts listed by name. |

Field validation rejects control characters, bidi overrides, and zero-width characters that could visually reorder model-written text. Whitespace is collapsed to single-spaced lines. Invalid fields return a tool error before any browser is launched.

## Tool output

Every successful call returns a JSON object as MCP text content. `action` tells the model what to do next:

| Situation | `status` | `action` | `url` |
|-----------|----------|----------|-------|
| `start` | `pending` | `forward_url` | Private handoff link to send to the user. |
| `status` while pending | `pending` | `wait_for_user` | Handoff link. |
| `status` after the user confirmed | `confirmed` | `continue` | Handoff link (now closed). |
| `cancel`, page Cancel, or `status` after cancel | `canceled` | `stop` | Handoff link (now closed). |
| `status` after `cancel` on an already confirmed handoff | `confirmed` | `continue` | Handoff link (canceling is refused). |
| Timeout without confirmation | `expired` | `stop` | Handoff link (now closed). |

Other fields include `handoff_id`, `kind`, `service`, `summary`, `instructions`, `amount`, `currency`, `expires_at` (RFC3339, UTC), and a short `message` with usage guidance. `cancel` is idempotent for already-finished handoffs. A confirmed result carries a warning in `message` when session state could not be fully copied back to the source browser. While sync-back is running after the user confirms, `status` can briefly remain `pending` with a message that the handoff is being finalized. Final records are retained for about ten minutes after a decision or expiry so `status` can report the outcome; after that the `handoff_id` is unknown.

There is no `confirm` action. Confirmation only ever comes from the confirm button on the handoff page; a model that has the `handoff_id` cannot attest for the user.

## Security model

- **The handoff link is a bearer capability.** The model receives the private URL and `handoff_id` by design so it can forward the link through any channel. Send it only to the intended user in a private conversation, never in a group chat. The URL is valid until the handoff is confirmed, canceled, or expires. An agent with shell access on the same host could still open the link itself; keep untrusted code execution off the host if that matters.
- **`--allowed-hosts` fails closed.** The handoff page is presented under a trusted origin, so a prompt-injected model must not be able to wrap an arbitrary site in it. The allowlist applies to `page_url` and to the page read from `--source-cdp`. `service`, `summary`, `amount` and `instructions` are written by the model and cannot be verified against the remote page; the handoff page says so and shows the real page address. Prefer a short, specific allowlist over `*`.
- **The isolated browser is isolated.** It uses a fresh temporary profile with no saved cards, passwords, or extensions, a minimal environment that excludes PicoClaw secrets, and process-group cleanup on exit. Handoff frames and input are memory-only; nothing is logged or persisted.
- **Private control channel on Linux and macOS.** The isolated browser is controlled over `--remote-debugging-pipe`: no TCP port exists, so no other local process can attach to the browser the user types credentials into, and the browser exits on its own if the server is killed. On Windows pipe handles cannot be passed to the child process, so the server falls back to a loopback-only CDP port that other processes on the same machine can reach.
- **Session state moves only between loopback CDP browsers and never through tool arguments.** On confirmation, origin-scoped cookie and storage changes from the isolated browser are applied to the source tab before the isolated browser is destroyed. Cookies are applied one by one. The copy is best-effort: a rejected cookie, a closed source tab, or finishing on a different origin than the one opened produces a warning in the confirmed result so the model does not assume it is signed in. Storage sync-back covers the origin of the isolated page's final page; a mismatch with the source tab is reported, not fixed.
- **User attestation, not a payment webhook.** A confirmed result means the user pressed the confirm button, not that a merchant or payment provider verified the outcome. Verify the result with the service before claiming success.
- **No automatic retries or charges.** Expiry, cancellation, and failures never trigger automatic retries or charges. The handoff page is served with a strict CSP, `no-store`, `no-referrer`, and single-viewer enforcement. A viewer that stops answering pings is dropped so the page can reconnect.

## Known limits

- If the server is killed with SIGKILL or dies from OOM, it cannot clean up: on Linux and macOS the browser exits by itself but its disposable profile (`picoclaw-handoff-*` in the system temp directory) stays until removed; on Windows the browser keeps running as well.
- Do not set `idle_timeout_seconds` on this MCP server: a pending handoff lives in the process and PicoClaw's idle stop does not count it as an in-flight call.
- Storage sync-back covers the origin of the isolated page's final page; a mismatch with the source tab is reported, not fixed.
- Only one viewer can be connected at a time. The handoff page reconnects automatically after a dropped connection; closing the tab does not cancel or confirm the handoff, so the link remains usable until the decision or expiry.

## Troubleshooting

| Symptom | Check |
|---------|-------|
| Tool does not appear or server fails to start | `tools.mcp.enabled` is `true`, the server entry has `"enabled": true`, `command` points to the built binary, and `--allowed-hosts` is set. Run `picoclaw mcp test handoff` and check the gateway log. |
| `allowed-hosts is required` | Pass `--allowed-hosts` or set `BROWSER_HANDOFF_ALLOWED_HOSTS`. List the target hosts (subdomains are included) or `*` for any HTTPS host. |
| `listen 127.0.0.1:18791: address already in use` | Another process (often a second instance of this server) bound the port. Use a different `--listen` port or stop the other instance. The failed bind is not cached and is retried on the next `start`. |
| `no Chromium/Chrome binary found` | Install Chromium/Chrome/Edge on the PicoClaw host, or set `--browser-path` / `BROWSER_HANDOFF_BROWSER_PATH`. |
| Chromium fails immediately as root or in a container | Add `--browser-arg --no-sandbox` (or set `BROWSER_HANDOFF_BROWSER_ARGS=--no-sandbox`). Understand that this weakens the browser sandbox. |
| Link works on the server but not on a phone | The listener defaults to loopback. Expose it through a private tunnel/proxy, set `--public-url`, support WebSocket upgrades on `/browser/handoff/<token>/ws`, and keep the endpoint restricted to the intended user. |
| Live view reconnects or refuses to open | Another tab already holds the single viewer slot. Close it and let the server drop stale viewers (missing pongs after about 25 seconds), then reload the page. Many reverse proxies require explicit WebSocket upgrade support. |
| User says they are done but status stays `pending` | The user must press the confirm button on the handoff page. Closing the page does not confirm or cancel the handoff. Check the returned `handoff_id` and ask the user to press the button. |
| Confirmed, but the source page is not signed in | Read the warning in the result `message`. A cookie may have been rejected, the source tab may have closed, or the user finished on a different origin. Reload the source page, check the service, and ask the user if needed. |
| Handoff expires while the user is still working | Increase `--timeout-seconds`. Make sure `idle_timeout_seconds` is not set on this MCP server. |

## Verify the setup

```bash
picoclaw mcp list
picoclaw mcp test handoff
picoclaw mcp show handoff
```

`mcp test` starts the server for a probe without binding the page port. Then start the gateway and ask for a handoff on a test page:

> The checkout needs a 3-D Secure step. Use `browser_handoff` to start a payment handoff for Example Cinema, summary "2 tickets, order #1234", amount 17.00 EUR, and send me the link.

Open the returned link in a private chat, complete the step in the isolated view, press the confirm button, then ask the agent to check status and continue.

## Tests

```bash
go test -race ./pkg/handoff ./cmd/browser-handoff-mcp
PICOCLAW_REAL_BROWSER_TEST=1 go test -race ./pkg/handoff ./cmd/browser-handoff-mcp
```

The real-browser tests require Chrome and are gated by `PICOCLAW_REAL_BROWSER_TEST=1`.

For the implementation notes and source-level details, see [`cmd/browser-handoff-mcp/README.md`](https://github.com/afjcjsbx/picoclaw/blob/main/cmd/browser-handoff-mcp/README.md). For general MCP configuration, transports and tool discovery, see [MCP tools](mcp.md); for the agent browser that can provide the source page, see [Browser automation](browser-automation.md).
