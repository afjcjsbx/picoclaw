---
description: "PicoClaw Gateway HTTP API: the two built-in servers, health and readiness endpoints, the chat WebSocket protocol, and authentication."
---
# Gateway HTTP API

PicoClaw exposes two HTTP servers:

- The **Gateway** (default `127.0.0.1:18790`, configured via `gateway.host`/`gateway.port`): health endpoints, webhook handlers for HTTP-based channels, and the Pico WebSocket endpoint.
- The **Launcher** (default `127.0.0.1:18800`, see the [Web UI & Launcher Guide](../guides/webui.md)): the dashboard's REST API and the authenticated Pico proxy.

There are no generic REST chat endpoints — chat traffic uses the Pico protocol described below.

## Private local transport / 本机私有传输

Run `picoclaw gateway --ipc` to serve the gateway over a local socket or pipe. Start the bundled launcher with the same OS account and PicoClaw home. It reads the PID record to discover the transport and keeps its normal browser URL. Keep the usual TCP mode for deployments that need inbound requests from other machines.

On Linux the socket is placed in a per-user directory with mode 0700 and the socket has mode 0600. On Windows the endpoint is a local named pipe restricted to the current user. Clients check the owner of the connected pipe. Protected routes still require the gateway bearer token.

启动 `picoclaw gateway --ipc` 后，网关使用本机套接字或命名管道。同一系统用户下的启动器根据同一数据目录内的 PID 记录发现网关，浏览器继续使用原来的面板地址。需要接收其他机器入站请求的部署可沿用默认 TCP 模式。

Linux 使用权限为 0700 的用户目录，套接字权限为 0600。Windows 只向当前用户开放本机命名管道，客户端在已连接的句柄上核对所有者。管理接口继续校验网关令牌。

## Gateway Endpoints

| Method | Path | Purpose | Auth |
| --- | --- | --- | --- |
| `GET` | `/health` | Liveness check; JSON `{status:"ok", uptime, pid}` | None |
| `GET` | `/ready` | Readiness check; returns 503 until the Gateway reports ready | None |
| `POST` | `/reload` | Schedule an asynchronous config reload; returns `202 {"status":"reload scheduled",...}` (503 when reload is unavailable, 405 for other methods) | Bearer token |
| `GET` | `/reload/status` | Latest reload state: `{generation, in_progress, last_error, started_at, finished_at}` (405 for other methods) | Bearer token |
| `GET` | `/pico/ws` | Pico channel WebSocket (only when the `pico` channel is enabled) | Pico token |
| `GET`/`HEAD` | `/pico/media/{id}` | Attachment download (`content-disposition: inline` for images) | Pico token |
| `POST` | `/webhook/line` | LINE channel webhook; path configurable via `LINE.webhook_path` | LINE signature |
| `POST` | `/webhook/sms` | Twilio SMS channel webhook; path configurable via `sms.settings.webhook_path` | `X-Twilio-Signature` |

Notes:

- **`/reload` auth**: the Gateway generates a token at startup and stores it in the PID file (`.picoclaw.pid`). Send it as `Authorization: Bearer <token>`. An empty token disables the check. `/reload/status` uses the same token.
- **Reload status**: `generation` increases when a reload starts. Callers that triggered a reload can poll `/reload/status` until `generation` advances and `in_progress` is `false`; a non-empty `last_error` means the reload failed and the previous configuration is still active.
- **Channel handlers**: HTTP-based channels register their own routes on the same server (for example the LINE webhook above). A channel that is not enabled does not expose its routes.
- **Docker**: the `gateway` compose profile exposes only webhooks and health endpoints; use the `launcher` profile (or `PICOCLAW_GATEWAY_HOST=0.0.0.0`) for host access. See the [Docker & Quick Start Guide](../guides/docker.md).

## Pico WebSocket Protocol

`/pico/ws` is the JSON protocol used by the Web UI chat, the `pico` channel clients, and channel proxies. When the `pico` channel is enabled:

- **Authentication**: `Authorization: Bearer <pico-token>`, or `Sec-WebSocket-Protocol: token.<token>` (echoed back on upgrade), or `?token=` only when `allow_token_query` is enabled.
- **Browser origins**: browser WebSocket handshakes include an `Origin` header and are accepted only when it matches an entry in the `pico` channel's `allow_origins` setting (or when `allow_origins` contains `*`). With `allow_origins` empty, browser origins are denied; non-browser clients that omit `Origin` remain accepted when authenticated.
- **Session**: pass `?session_id=<id>` on the URL to continue an existing session; otherwise the server generates one. The channel treats the conversation as `pico:<sessionID>`.
- **All-session observer**: pass `?all_sessions=1` to open a read-only observer connection that receives lightweight `session.activity` events for every session. Observer connections do not receive message content and reject `message.send`/`media.send` frames.
- **Limits**: the endpoint returns 503 when the channel is not running or the connection limit (`max_connections`, default 100) is exceeded.

Every frame is a JSON envelope:

```json
{
  "type": "message.send",
  "id": "optional-frame-id",
  "session_id": "optional-session-id",
  "timestamp": 0,
  "payload": {}
}
```

| Direction | `type` values |
| --- | --- |
| Client → server | `message.send`, `media.send`, `ping` |
| Server → client | `message.create`, `message.update`, `message.delete`, `media.create`, `typing.start`, `typing.stop`, `session.compaction`, `context.usage`, `session.activity`, `error`, `pong` |

Payload keys of interest: `content`, `message_id`, `kind` (`thought`, `tool_calls`, `tool_result`, `tool_feedback`, `approval`, `approval_notice`, `model_failover`), `tool_calls`, `tool_call_id`, `model_name`, `usage`, `final`, and the legacy `thought` boolean. `typing.start` events carry `started_at` (epoch milliseconds) so clients can render an accurate elapsed time. When a client connects while a turn is already running, the server replays the active `typing.start` state with `started_at`; all-session observers receive the equivalent `session.activity` snapshot. `session.compaction` carries `phase: "running"` while the agent is summarizing older context, `phase: "completed"` when a compaction changed the stored context, and `phase: "idle"` when a compaction attempt produced no summary; clients use it to render an in-conversation compaction indicator. `context.usage` is an ephemeral per-session snapshot, sent before each LLM call during a turn, whose `context_usage` payload has the same shape as the one attached to final messages (`used_tokens`, `total_tokens`, `history_tokens`, `compress_at_tokens`, `summarize_at_tokens`, `used_percent`); clients use it to refresh the composer context ring while the turn grows. It is delivered only to the session connection and does not emit `session.activity`. `session.activity` events carry the originating `session_id` and an `event` payload equal to the underlying event type (for example, `typing.start` or `message.create`). The activity payload includes `final: true` when the underlying message is the turn's final response; observers use that flag to set unread state only after a completed answer, while non-final message activity and `typing.start` indicate a running turn. Tool call and tool result card updates are delivered only to their session connection and do not emit `session.activity` events. While a foreground `exec` command is running, the server pushes repeated `tool_result` messages for the same `tool_call_id` (throttled to four per second and deduplicated); clients replace the call's output each time, and the final `tool_result` replaces it with the complete bounded result. Observers never receive message content.

## Launcher API

The launcher serves the dashboard SPA and a REST API for everything the UI does. All routes require the dashboard session cookie except the public login/setup pages and `/api/auth/*`.

| Group | Representative endpoints | Purpose |
| --- | --- | --- |
| Auth | `POST /api/auth/setup`, `POST /api/auth/login`, `POST /api/auth/logout`, `GET /api/auth/status` | Dashboard password lifecycle (public) |
| Pico proxy | `GET /api/pico/info`, `POST /api/pico/token`, `POST /api/pico/setup`, `GET /pico/ws`, `GET /pico/media/{id}` | Chat proxy to the Gateway; frontend never talks to the Gateway directly |
| Config | `GET`/`PUT`/`PATCH /api/config`, `/api/config/reset`, `/api/config/test-command-patterns` | Read and edit `config.json` |
| Gateway lifecycle | `/api/gateway/status`, `/logs`, `/logs/clear`, `/start`, `/stop`, `/restart` | Manage the `picoclaw gateway` subprocess and its log buffer |
| Models | `/api/models*` (CRUD, `/default-chain`, `/catalog`, `/{index}/test`, `/test-inline`) | Model list management |
| Channels | `/api/channels/catalog`, `/api/channels/{name}/config` | Channel configuration catalog |
| Sessions | `/api/sessions`, `/api/sessions/{id}`, `/api/sessions/{id}/fork`, `GET /api/sessions/search` | Chat history; `/search` returns ranked message snippets matching a text query |
| Files | `GET /api/files/preview` | Return a text preview of a workspace file; `?path=` required; truncated at 384 KB |
| Skills | `/api/skills*` | Browse, import, and remove skills |
| Commands | `GET /api/commands` | Slash command metadata (built-in and custom) for the chat composer slash palette |
| Tools | `/api/tools`, `/api/tools/{name}/state`, `/api/tools/web-search-config` | Tool availability and settings |
| Subagents | `/api/agents/subagents`, `/api/agents/subagents/active` | Agent roster, delegation permissions, sub-turn limits, and live subagent tasks |
| MCP | `GET /api/agents/mcp` | MCP server connection status, tools, and config; reconciled against the live gateway snapshot |
| OAuth | `/api/oauth/providers`, `/login`, `/flows/{id}`, `/flows/{id}/poll`, `/logout`, `/oauth/callback` | Provider OAuth flows |
| QR flows | `/api/weixin/flows*`, `/api/wecom/flows*` | WeChat/WeCom QR binding |
| System | `/api/system/launcher-config`, `/api/system/autostart`, `/api/system/version`, `POST /api/update` | Launcher settings and self-update |

Unauthenticated requests behave as follows: dashboard pages redirect to `/launcher-login`, `/api/*` returns `401` JSON, and the `/pico/ws` proxy returns `401` plain text. The proxy injects the Pico token into upstream connections, so browser clients never handle it directly.

## Availability Summary

| Surface | Endpoints | Condition |
| --- | --- | --- |
| Gateway health | `/health`, `/ready` | Always |
| Gateway reload | `/reload`, `/reload/status` | Always (requires the PID-file token when set) |
| Pico | `/pico/ws`, `/pico/media/{id}` | `pico` channel enabled with a non-empty token (the launcher auto-enables it) |
| Channel webhooks | `/webhook/*` | The respective channel enabled |
| Launcher API | `/api/*`, `/pico/*` proxy | Launcher running; dashboard cookie required (503 when the Gateway is down for the Pico proxy) |
