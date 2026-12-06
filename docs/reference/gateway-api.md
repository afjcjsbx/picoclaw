---
description: "PicoClaw Gateway HTTP API: local IPC, health and readiness endpoints, the chat WebSocket protocol, and authentication."
---
# Gateway HTTP API

The core gateway serves HTTP over local IPC scoped to the current OS user and PicoClaw home. Windows uses a named pipe. Supported Unix platforms use a Unix domain socket. Go clients connect with `gatewayipc.Transport(home)` and use `gatewayipc.BaseURL` as the HTTP origin for that transport.

The separate workbench owns the dashboard REST API and the browser's authenticated Pico proxy. [Workbench guide](../guides/webui.md)

## Private local transport / 本机私有传输

Start `picoclaw gateway` under the same OS account and with the same data home as the client. Go clients use `http.Client{Transport: gatewayipc.Transport(home)}`. A request to `http://gateway.local/health` writes an HTTP/1.1 request to the local endpoint. Linux uses a mode-0600 socket inside a mode-0700 user directory. Windows uses a named pipe restricted to the current user and clients verify its owner. The gateway management bearer and the Pico channel token have separate scopes.

For example, the workbench schedules a reload with the following HTTP message. Each line ends in CRLF and a blank line terminates the headers.

```http
POST /reload HTTP/1.1
Host: gateway.local
Authorization: Bearer <gateway-management-token>
Content-Length: 0

```

A successful request returns HTTP 202. Poll `GET /reload/status` with the same credential to check the outcome. For chat the client sends an HTTP Upgrade to `/pico/ws` with its Pico channel credential. After the 101 response, messages and events use WebSocket framing and Pico JSON envelopes as described below.

客户端与 Core 使用同一系统账号和数据目录。命名管道或 Unix 域套接字承载标准 HTTP/1.1 请求与响应。`gateway.local` 是逻辑主机名。管理操作使用 HTTP 方法、路径、状态码和网关令牌，聊天则通过 `/pico/ws` 握手升级为 WebSocket，随后使用 Pico JSON 消息帧。浏览器登录和面板会话由独立的工作台后端处理。

## Connection and contract evolution

This revision has a single local IPC listener. The workbench uses a channel token for the chat WebSocket and a gateway management bearer for protected control routes. The public browser API is implemented separately. A browser-facing backend that holds both credentials must enforce its own authorization before forwarding requests.

The proposed next protocol separates **chat connections** from **trusted local control connections**. A chat connection should only route session messages, their events, and authorized attachments. A client holding a chat credential must be unable to invoke a control operation through that connection, even by changing its HTTP method or path. The trusted control service would accept IPC connections and verify an independent control identity. A network-facing proxy must never grant that identity merely because its own connection to Core is local. The same workbench can use both connections when independently authorized. Trust provisioning and wire negotiation are future protocol work.

For versioning, an OpenAPI description can cover the HTTP operations, and a separately versioned message schema can describe Pico WebSocket frames. Generating typed clients checks build-time usage. CI can compare the published and proposed contracts for incompatible changes, then pair independently built client and Core binaries for a wire-level test. Runtime capability negotiation is still needed for installations upgraded at different times.

目前聊天与管理共用一个本机监听器，分别使用渠道凭据和管理凭据。下一版的目标是分离连接、路由和凭据，同一个工作台可在分别获授权后使用两条连接。聊天连接应无法调用控制操作；受信控制仅接受本机 IPC 并单独校验身份。计划用 OpenAPI 描述 HTTP 操作，用单独的消息 schema 描述 WebSocket 帧，由生成客户端、CI 契约比较和跨版本实测共同维护兼容性。受信身份签发和运行时协商留待后续实现。

## Gateway Endpoints

| Method | Path | Purpose | Auth |
| --- | --- | --- | --- |
| `GET` | `/health` | Liveness check; JSON `{status:"ok", uptime, pid}` | None |
| `GET` | `/ready` | Readiness check; returns 503 until the Gateway reports ready | None |
| `POST` | `/reload` | Schedule an asynchronous config reload; returns `202 {"status":"reload scheduled",...}` (503 when reload is unavailable, 405 for other methods) | Bearer token |
| `GET` | `/reload/status` | Latest reload state: `{generation, in_progress, last_error, started_at, finished_at}` (405 for other methods) | Bearer token |
| `GET` | `/pico/ws` | Pico channel WebSocket (only when the `pico` channel is enabled) | Pico token |
| `GET`/`HEAD` | `/pico/media/{id}` | Attachment download (`content-disposition: inline` for images) | Pico token |
| `POST` | `/_ipc/line` | Forward a LINE webhook from the configured external path with its channel instance | LINE signature |

Notes:

- **`/reload` auth**: the Gateway generates a token at startup and stores it in the PID file (`.picoclaw.pid`). Send it as `Authorization: Bearer <token>`. An empty token disables the check. `/reload/status` uses the same token.
- **Reload status**: `generation` increases when a reload starts. Callers that triggered a reload can poll `/reload/status` until `generation` advances and `in_progress` is `false`; a non-empty `last_error` means the reload failed and the previous configuration is still active.
- **Channel handlers**: HTTP-based channels register their own routes on the same server (for example the LINE webhook above). A channel that is not enabled does not expose its routes.
- **Health probe** can run inside the gateway container. Use `picoclaw gateway health` to request `/health` over IPC. [Docker guide](../guides/docker.md)

### Private Weixin QR control

The workbench backend uses `POST /internal/weixin/qr` over private IPC with the PID-file bearer token. The browser calls the workbench backend's authenticated QR flow
routes and receives display data and status. Core keeps the polling continuation
on the trusted local side and writes the bot token to the private security store.

## Pico WebSocket Protocol

`/pico/ws` is the JSON protocol used by the Web UI chat, the `pico` channel clients, and channel proxies. When the `pico` channel is enabled:

- **Authentication**: `Authorization: Bearer <pico-token>`, or `Sec-WebSocket-Protocol: token.<token>` (echoed back on upgrade), or `?token=` only when `allow_token_query` is enabled.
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
