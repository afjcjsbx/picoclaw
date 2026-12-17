---
description: "The MCP tool enables integration with external Model Context Protocol servers."
---
# MCP tools

> **Build note:** builds made with the `no_mcp` tag do not include MCP support. See [Omit MCP and Plugins](../guides/custom-builds.md#omit-mcp-and-plugins).

The MCP tool enables integration with external Model Context Protocol servers. Every tool exposed by a connected server becomes an individual agent tool named `mcp_<server>_<tool>`; the components are sanitized into valid identifiers, and a short hash suffix keeps names distinct (and within the 64-character API limit) when sanitization or truncation would collide.

If you prefer not to edit JSON manually, PicoClaw also provides an MCP configuration manager CLI:

- `picoclaw mcp add` — add or update a server (supports `--deferred` / `--no-deferred`)
- `picoclaw mcp list` — list all configured servers with status and deferred state
- `picoclaw mcp show <name>` — show full details and the tool list for one server
- `picoclaw mcp test <name>` — connectivity check for one server
- `picoclaw mcp remove <name>` — remove a server entry
- `picoclaw mcp edit` — open `config.json` in `$EDITOR` for advanced edits

These commands manage the same `tools.mcp.servers` section documented below. See [MCP Server CLI](../reference/mcp-cli.md) for command syntax, examples, and behavior details.

The web dashboard also provides an MCP page with a **Servers** tab for adding, editing, monitoring, and reconnecting configured stdio/SSE/HTTP servers, a **Catalog** tab with one-click presets for popular servers, and a **Settings** tab for the global MCP integration and tool discovery options. The **Reconnect** and **Reconnect all** actions run inside the gateway and re-dial the live connection; they do not start a second server process from the launcher. Presets that require credentials prompt for them during installation.

## Tool Discovery (Lazy Loading)

When connecting to multiple MCP servers, exposing hundreds of tools simultaneously can exhaust the LLM's context window
and increase API costs. The **Discovery** feature solves this by keeping MCP tools *hidden* by default.

Instead of loading all tools, the LLM is provided with three lightweight bridge tools: `tool_search`,
`tool_describe`, and `tool_call`. When the LLM needs a specific capability, it searches the hidden library. The search
result contains the matching tool names, descriptions, and JSON parameter schemas. If a schema is missing from the
model's context (for example after history compaction) or a call fails argument validation, `tool_describe` reloads the
exact schema by name. The model then invokes a match with `tool_call`, passing the exact name and arguments. Deferred
schemas never enter the provider tool list, so discovery does not change `tools=` and does not invalidate the provider
prompt cache.

BM25 matching normalizes common English inflections (plurals, `-ing`, `-ed`) so a query such as
`searching repositories` matches `search repositories`. Tokens containing digits or non-ASCII characters are left unchanged.
Common English function words (`a`, `the`, `of`, `to`, `is`, ...) are ignored in both the tool index and the query, so a
sentence such as `how can I create an issue` is matched on `create` and `issue` only.

## Global Config

| Config                 | Type   | Default | Description                                  |
|------------------------|--------|---------|----------------------------------------------|
| `enabled`              | bool   | false   | Enable MCP integration globally              |
| `discovery`            | object | `{}`    | Configuration for Tool Discovery (see below) |
| `max_inline_text_chars`| int    | 16384   | Head+tail budget for MCP text: beyond this, the model keeps the first 40% and the last 60% of the sanitized text (with an omission notice) and the full payload is saved as a workspace artifact |
| `elicitation_timeout_seconds` | int | 300 | How long an MCP server input request waits for the originating user before it is automatically declined |
| `servers`              | object | `{}`    | Map of server name to server config          |

Oversized MCP text results are bounded, not dropped: the model keeps the first 40% and the last 60% of the sanitized text around an `[MCP RESULT TRUNCATED - N chars omitted out of T total]` notice, while the full raw payload is saved to `<workspace>/.artifacts/mcp/` and exposed via a `[file:...]` artifact path. When the text result is a JSON object shaped `{"result": <text>, ...}` with only known keys and a non-empty string `result`, it is unwrapped before the write: the artifact holds the wrapped text with real newlines plus a `<mcp-result-metadata>` block carrying siblings embedded in that text object, so `read_file`/`search_files` can page it instead of reading one escaped JSON line; anything unrecognized stays verbatim. The protocol-level `structuredContent` and `_meta` fields of `CallToolResult` are separate from the text content and are not included by this rewrite. If the artifact write fails, the bounded view stays inline and the payload is handed to the generic large-result spillover, which saves it under `<workspace>/.artifacts/tool/` instead (using the same pageable text for an unwrapped payload).

## Prompts, resources, roots and elicitation

Beyond tools, PicoClaw uses the MCP prompts, resources, roots and elicitation features without keeping extra processes or idle memory.

### Workspace roots

Native MCP connections advertise the agent workspace as a `file://` root (`name: "workspace"`). Servers that still use the roots feature can discover the project directory without an extra configuration field. Roots are deprecated in newer protocol versions, so servers may ignore them.

### Prompts

Prompt metadata (name, description and arguments) is cached alongside the tool schemas, including for lazy servers. Full prompt content is downloaded only when invoked:

```text
/mcp-prompts                 # list prompts across connected servers
/mcp-prompts github          # list prompts for one server
/mcp-prompt github review_pr pr_number=42 style=concise
```

`/mcp-prompt` expands into a normal user turn, just like a custom Markdown command. Arguments are `key=value` pairs; quote a value containing spaces (for example `title="Fix bug"`). Required prompt arguments are checked from the cached metadata before contacting the server. The prompt text is sanitized and bounded by `tools.mcp.max_inline_text_chars`; lazy stdio servers start on the first invocation.

### Resources

When at least one connected server allowed for an agent advertises the resources capability, PicoClaw registers two tools for that agent:

- `list_resources` — optional `server` argument; lists resources and resource templates.
- `read_resource` — required `server` and `uri` arguments; reads a resource.

Results are textual; binary resource contents are summarized instead of inlined. Large text is saved under `<workspace>/.artifacts/mcp/` with the same head+tail preview and `[file:...]` artifact path used by MCP tool results. If the last resource-capable server is disabled, the tools are removed.

### Elicitation

When a server asks the user for form input during a tool call, PicoClaw routes the request to the originating conversation:

- The Web UI receives an approval card with the server's message and form fields; submitting it sends the values back to the server.
- Other channels receive a text prompt listing the fields. Reply with one `field=value` line per field followed by `approve <token>`, or reply `deny <token>` to decline. A request with no fields accepts `approve <token>` directly. In the Web UI, values are sent as a JSON object after the `approve <token>` line.
- Input is validated against the requested schema (types, required fields, enum choices) and bounded (at most 32 fields, 4,000 characters per value and 32 KiB per reply). Invalid input is rejected with a notice and the request stays pending so the user can retry.
- The request waits `tools.mcp.elicitation_timeout_seconds` (default `300`). A timeout, a missing or stopped channel, an automated sender (`cron`, `heartbeat`), a headless/CLI origin or any non-interactive origin automatically declines the request. Only the requesting channel/account/chat/topic/space/sender can answer it.
- Approval replies are consumed by the agent loop before steering or the LLM, so they never enter the conversation history.

## Discovery Config (`discovery`)

| Config               | Type | Default | Description                                                                                                                       |
|----------------------|------|---------|-----------------------------------------------------------------------------------------------------------------------------------|
| `enabled`            | bool | false   | Global default: if `true`, all MCP tools are hidden and loaded on-demand via search; if `false`, all tools are loaded into context and discovery is off. Individual servers can only opt *out* with `deferred: false` while this is `true`; a per-server `deferred: true` has no effect when this is `false`. |
| `ttl`                | int  | 5       | Deprecated and ignored. Deferred tools stay callable through `tool_call` for the whole session.                  |
| `max_search_results` | int  | 5       | Maximum number of tools returned per search query                                                                                 |

Deferred MCP tools never enter model tool definitions. The model discovers them through `tool_search`, reloads their
JSON schemas with `tool_describe` when they are no longer in context, and invokes them through `tool_call`. A provider
that emits a tool call by exact name can still execute a registered deferred tool directly; this does not promote the
tool or expose its schema. Agent allowlists, turn profiles, approval hooks, and argument validation still apply to the
underlying tool name.

`tool_search` and `tool_describe` compact every matched schema before sending it: vendor annotations (descriptions,
examples, defaults) are dropped, tool descriptions are capped, and very large schemas are reduced to a structural
summary marked `schema_limited: true`. Discovery results are exempt from the large-result artifact spill so the compact
schema stays inline; the compactor bounds the payload. `tool_describe` accepts one or more exact names per call and
bounds both the batch size and each schema, so a recovery call cannot flood the context.

Because the model-facing `tools=` array contains only the stable bridge tools plus the eager core tools, adding,
removing, or discovering deferred tools does not change the provider tool prefix. The `tool_search` result is an ordinary
tool result in conversation history; on Anthropic it is covered by the rolling message breakpoints instead of forcing a
new tool-definition cache entry.

## Per-Server Config

| Config     | Type    | Required | Description                                                                                                                                                     |
|------------|---------|----------|-----------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `enabled`  | bool    | yes      | Enable this MCP server                                                                                                                                          |
| `deferred` | bool    | no       | Per-server override, effective only when `discovery.enabled` is `true`. `true` = tools are hidden and discoverable via search; `false` = tools are always visible in context. When omitted, the global `discovery.enabled` value applies. Ignored (tools always visible) when `discovery.enabled` is `false`, because the discovery search tool is not registered in that case. |
| `type`     | string  | no       | Transport type: `stdio`, `sse`, `http` (alias: `streamable-http`)                                                                                               |
| `command`  | string  | stdio    | Executable command for stdio transport                                                                                                                          |
| `args`     | array   | no       | Command arguments for stdio transport                                                                                                                           |
| `env`      | object  | no       | Environment variables for stdio process                                                                                                                         |
| `env_file` | string  | no       | Path to environment file for stdio process                                                                                                                      |
| `inherit_env` | bool | no | Pass the full PicoClaw process environment to this stdio server. Defaults to `false`. |
| `lazy` | bool | no | stdio only. Do not start the server process until its first tool call; tool schemas come from an on-disk cache. Defaults to `false`. See [Lazy start and idle shutdown](#lazy-start-and-idle-shutdown). |
| `idle_timeout_seconds` | int | no | With `lazy`, stop the process after this many seconds without a tool call; the next call starts it again. `0` (default) never stops it. Server state held in memory is lost when it stops. |
| `supports_parallel_tool_calls` | bool | no | Allow this server's tool calls to run concurrently when the model emits several in one response (up to `agents.defaults.max_parallel_tool_calls`). Defaults to `false`: calls run one by one. Per server, not global. |
| `allow_tools` | array | no | If non-empty, only register the listed raw MCP tool names for this server (case-insensitive); every other tool the server exposes is ignored. Empty/unset means "allow all". |
| `exclude_tools` | array | no | Do not register the listed raw MCP tool names for this server (case-insensitive). Applied after `allow_tools`, so an exclude always wins over an allow on the same name. |
| `url`      | string  | sse/http | Endpoint URL for `sse`/`http` transport                                                                                                                         |
| `headers`  | object  | no       | HTTP headers for `sse`/`http` transport                                                                                                                         |
| `oauth`    | object  | no       | Browser OAuth for remote servers; run `picoclaw mcp login <name>` before connecting. Cannot be combined with an `Authorization` header.                         |
| `agent_switchable` | bool | no | Explicitly opt this server into the opt-in extension manager (`search_available_extensions` / `manage_extensions`). Disabled by default. |

### Agent-switchable extensions

When at least one configured server has `"agent_switchable": true` (and MCP is enabled), root agents get two compact tools:

- `search_available_extensions` lists the switchable servers allowed for that agent, with their runtime `enabled` flag, connection state, and tool count. It never starts a server.
- `manage_extensions(action="enable"|"disable", name="...")` enables or disables only servers explicitly marked `agent_switchable`; servers without the flag are rejected. Toggling is in-memory only and never rewrites `config.json`, so the operator configuration is restored on restart. Enabling a disabled server connects it and registers its tools under the normal allow/exclude and discovery rules; disabling stops it and removes its tools and prompt note from agents.

Both tools are root-only: subagent tool registries drop them and execution from a subagent turn is rejected. Per-agent `AGENT.md` `mcpServers` allowlists still apply, and an agent cannot manage a server outside its allowlist. This feature is intentionally opt-in: leaving `agent_switchable` unset keeps all server lifecycle decisions with the operator.


### Tool filtering

`allow_tools` and `exclude_tools` narrow down which of a server's tools are registered, per server. The names are the **raw** tool names the server reports (for example `search`, `create_issue`), not the `mcp_<server>_<tool>` runtime names, and matching is case-insensitive. `allow_tools` acts as an allowlist when non-empty; `exclude_tools` then removes any matching survivors, so an exclude always wins on a name that appears in both. A tool removed here is never registered — hidden or otherwise — and never reaches any agent.

```json
{
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "github": {
          "enabled": true,
          "command": "npx",
          "args": ["-y", "@modelcontextprotocol/server-github"],
          "allow_tools": ["search_repositories", "create_issue"],
          "exclude_tools": ["create_issue"]
        }
      }
    }
  }
}
```

The CLI supports the same filters: `picoclaw mcp add github --allow-tools search_repositories --exclude-tools create_issue -- npx -y @modelcontextprotocol/server-github` (both flags are repeatable).

## Transport Behavior

- If `type` is omitted, transport is auto-detected:
    - `url` is set → `sse`
    - `command` is set → `stdio`
- `http` and `sse` both use `url` + optional `headers`, and both speak Streamable HTTP; the client negotiates the newest MCP protocol version the server supports and falls back to older ones. `streamable-http` is accepted as an alias for `http`.
    - `http` is request/response only. Use it for hosted servers that reject the optional GET listener.
    - `sse` also keeps the standalone GET stream open for server-initiated notifications (one extra socket per server).
- Remote requests are bound to the configured origin. A redirect must keep the same host and port; an `http` to `https` upgrade on the same host is allowed, and anything else fails the connection instead of being followed. Configured headers are never replayed to another origin.
- Headers generated by the client for the protocol (`Accept`, `Content-Type`, `Mcp-Session-Id`, and the OAuth authorization) take precedence over entries of the same name in `headers`. Every other configured header is applied to each request.
- `env`, `env_file`, and `inherit_env` are only applied to `stdio` servers.
- By default, stdio servers inherit only `PATH`, `HOME`, `USER`, `LANG`, `LC_ALL`, `TERM`, `SHELL`, `TMPDIR`, and `XDG_*` (plus basic Windows process variables on Windows). `env_file` adds variables, and `env` overrides both the file and inherited values. Set `inherit_env: true` only if the server needs the entire parent environment.
- `oauth: {}` enables browser login with dynamic client registration. Optional
  fields are `client_id`, `issuer`, `scopes`, and `callback_port`. See
  [MCP Server CLI](../reference/mcp-cli.md#picoclaw-mcp-login-and-logout).

## Lazy start and idle shutdown

By default every enabled stdio server is spawned when PicoClaw starts, even if the conversation never uses it. On small devices each Node or Python server costs tens of MB of RAM. With `"lazy": true` a stdio server is only started by its first tool call:

```json
"filesystem": {
  "enabled": true,
  "command": "npx",
  "args": ["-y", "@modelcontextprotocol/server-filesystem", "/data"],
  "lazy": true,
  "idle_timeout_seconds": 300
}
```

- The model still sees the server's tools from the first turn. The first start of a lazy server (or any change to its `command`, `args`, `env`, `env_file` or `inherit_env`) runs it once to discover the tools and prompt metadata plus the resources capability, saves them under `<picoclaw home>/cache/mcp/`, and stops it. Later starts read that file and spawn nothing.
- The cache is refreshed whenever the server really starts. If its tool list changed, the new list is saved and takes effect for the model after a restart.
- The first call to a cold server is slower: it includes the spawn, the MCP handshake and, for `npx -y`, any package download, all counted against that tool call. Cancelling the turn during the start kills the process; the next call retries.
- With `idle_timeout_seconds`, the process is stopped after that long without a call and restarted by the next one. In-memory state (an open browser page, a scratch database) is lost, so leave it at `0` for stateful servers.
- The dashboard shows a not-running lazy server as `idle`. **Reconnect** on it starts the process.
- `lazy` is ignored for `sse`/`http` servers (there is no process to save) and by the `picoclaw mcp test/show/list` commands, which always start the server.

## Configuration Examples

### 1) Stdio MCP server

```json
{
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "filesystem": {
          "enabled": true,
          "command": "npx",
          "args": [
            "-y",
            "@modelcontextprotocol/server-filesystem",
            "/tmp"
          ]
        }
      }
    }
  }
}
```

### 2) Remote SSE/HTTP MCP server

```json
{
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "remote-mcp": {
          "enabled": true,
          "type": "sse",
          "url": "https://example.com/mcp",
          "headers": {
            "Authorization": "Bearer YOUR_TOKEN"
          }
        }
      }
    }
  }
}
```

### 3) Massive MCP setup with Tool Discovery enabled

*In this example, the LLM sees the stable `tool_search`, `tool_describe`, and `tool_call` bridge tools. It discovers
GitHub or Postgres tools and their schemas dynamically, reloads a schema with `tool_describe` when needed, then invokes
them through `tool_call` only when requested by the user.*

```json
{
  "tools": {
    "mcp": {
      "enabled": true,
      "discovery": {
        "enabled": true,
        "ttl": 5,
        "max_search_results": 5
      },
      "servers": {
        "github": {
          "enabled": true,
          "command": "npx",
          "args": [
            "-y",
            "@modelcontextprotocol/server-github"
          ],
          "env": {
            "GITHUB_PERSONAL_ACCESS_TOKEN": "YOUR_GITHUB_TOKEN"
          }
        },
        "postgres": {
          "enabled": true,
          "command": "npx",
          "args": [
            "-y",
            "@modelcontextprotocol/server-postgres",
            "postgresql://user:password@localhost/dbname"
          ]
        },
        "slack": {
          "enabled": true,
          "command": "npx",
          "args": [
            "-y",
            "@modelcontextprotocol/server-slack"
          ],
          "env": {
            "SLACK_BOT_TOKEN": "YOUR_SLACK_BOT_TOKEN",
            "SLACK_TEAM_ID": "YOUR_SLACK_TEAM_ID"
          }
        }
      }
    }
  }
}
```

### 4) Mixed setup: per-server deferred override

*Discovery is enabled globally, but `filesystem` is pinned as always-visible while `context7` follows the global
default (deferred). `aws` explicitly opts in to deferred mode even though it is the same as the global default.*

```json
{
  "tools": {
    "mcp": {
      "enabled": true,
      "discovery": {
        "enabled": true,
        "ttl": 5,
        "max_search_results": 5
      },
      "servers": {
        "filesystem": {
          "enabled": true,
          "command": "npx",
          "args": ["-y", "@modelcontextprotocol/server-filesystem", "/workspace"],
          "deferred": false
        },
        "context7": {
          "enabled": true,
          "command": "npx",
          "args": ["-y", "@upstash/context7-mcp"]
        },
        "aws": {
          "enabled": true,
          "command": "npx",
          "args": ["-y", "aws-mcp-server"],
          "deferred": true
        }
      }
    }
  }
}
```

> **Note:** A per-server `deferred` value only takes effect when `discovery.enabled` is `true`.
> It can pin a server's tools as always-visible (`"deferred": false`) or hidden (`"deferred": true`),
> but it cannot enable discovery on its own: with `discovery.enabled: false` the search tool is
> not registered, so `"deferred": true` is ignored and the server's tools stay visible.

### 5) Browser automation with Playwright

Playwright MCP exposes a real Chromium browser as MCP tools. This example attaches to a headless Chromium already listening on loopback; omit `--cdp-endpoint` to let Playwright launch and manage its own browser. Install the server with `npm install -g @playwright/mcp` and use the absolute path printed by `command -v playwright-mcp`.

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
          "args": [
            "--cdp-endpoint",
            "http://127.0.0.1:9222",
            "--headless",
            "--isolated",
            "--user-agent",
            "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36",
            "--timeout-navigation",
            "45000",
            "--idle-timeout",
            "300000",
            "--output-dir",
            "/root/.picoclaw/workspace/browser"
          ],
          "deferred": false
        }
      }
    }
  }
}
```

`deferred` is optional and only matters when tool discovery is enabled. Keep `supports_parallel_tool_calls` at its default `false` because browser actions are stateful. See [Browser automation](browser-automation.md) for the Chromium CDP setup, the full flag reference, the browser workflow, security notes, and troubleshooting.
