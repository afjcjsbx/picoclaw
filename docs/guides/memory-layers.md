---
description: "Use Honcho, Hindsight and Supermemory as external memory layers in PicoClaw through the generic MCP client and Agent Plugin hooks."
---
# External memory layers

PicoClaw has no provider-specific adapter for Honcho, Hindsight or Supermemory.
They are supported through two generic mechanisms that are already part of the
runtime:

- the **MCP client** (`tools.mcp.servers` or a plugin's `mcp.json`) connects to
  a stdio, Streamable HTTP or legacy SSE memory server;
- **Agent Plugin MCP hooks** call `recall` before the model runs and `capture`
  after a turn completes, so memory is injected and recorded automatically.

A native `tools.mcp.servers` entry exposes the same tools to the model, but it
cannot use automatic hooks: hook actions reference servers owned by a plugin.
Use a plugin package for automatic recall/capture, or a native entry when you
only want the model to decide when to call the memory tools.

This is the same pattern as the [Mem0 integration](plugins.md#mem0). The table
below describes what was verified end to end; the mock-backed suite exercises
the tool names and argument shapes of each real service.

| Layer | MCP transport | Automatic recall/capture | Authentication |
|-------|---------------|--------------------------|----------------|
| **Honcho** | Hosted `https://mcp.honcho.dev` (Streamable HTTP); self-hosted stdio or HTTP | `query_conclusions` / `create_conclusions` hooks | Bearer `hch-…` or browser OAuth |
| **Hindsight** | Streamable HTTP at `/mcp/{bank}/` (self-hosted or cloud) | `recall` / `retain` hooks | None for a local self-hosted API; bearer or OAuth for cloud |
| **Supermemory** | Hosted `https://mcp.supermemory.ai/mcp` | `search_memory` / `add_memory` hooks | Browser OAuth (preferred) or bearer `sm_…` |
| **Mem0** | Hosted MCP via the official Agent Plugin | `search_memories` / `add_memory` hooks | Bearer token |

"Supported" therefore means *compatible with PicoClaw's generic MCP client and
hook system*. There are no `honcho`, `hindsight` or `supermemory` fields in
`config.json`, and no built-in provider code to maintain. The built-in
`seahorse` and `legacy` context managers are separate; you can keep them or
disable them when an external system is the source of truth.

## The common package shape

Each integration is a small Agent Plugin package. Only the server name, URL,
tool names and arguments change between providers.

```text
~/.picoclaw/plugins/honcho-memory/
├── plugin.json
├── mcp.json
└── com.afjcjsbx.picoclaw/hooks.json
```

`plugin.json`:

```json
{
  "$schema": "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
  "name": "honcho-memory",
  "version": "1.0.0",
  "description": "Honcho memory layer for PicoClaw"
}
```

`mcp.json` declares the remote MCP endpoint. Do not put API keys or literal
tokens here:

```json
{
  "$schema": "https://agent-plugins.org/schemas/1.0.0/mcp.schema.json",
  "mcpServers": {
    "honcho": {
      "type": "streamable-http",
      "url": "https://mcp.honcho.dev",
      "headers": {"X-Honcho-Plugin": "picoclaw"}
    }
  }
}
```

`X-Honcho-Plugin` is optional; it labels the client in Honcho. Never put an
`Authorization` header in the package when you use OAuth or a token file.

`com.afjcjsbx.picoclaw/hooks.json` contains the two hooks. A `before_llm` hook
with `result: "append_to_user_message"` injects recalled memory inside the
untrusted `<mcp_hook_context>` block. A `turn_completed` observer with the
default `ignore` result records the exchange.

The host entry enables the package, grants hooks, and chooses authentication:

```json
{
  "plugins": {
    "enabled": true,
    "entries": {
      "honcho-memory": {
        "enabled": true,
        "path": "/absolute/path/to/honcho-memory",
        "allow_hooks": true,
        "mcp_oauth": {
          "honcho": {}
        }
      }
    }
  }
}
```

Run the OAuth login once, then restart PicoClaw or use the plugin test command:

```sh
picoclaw mcp login honcho-memory:honcho
picoclaw plugin validate honcho-memory --strict
picoclaw plugin test honcho-memory
```

For a static API key, omit `mcp_oauth` and add a bearer-token file instead:

```json
"mcp_bearer_token_files": {
  "honcho": "honcho-api-key"
}
```

Put the key in `<plugins.data_dir>/<entry-id>/honcho-api-key` (normally
`~/.picoclaw/plugin-data/honcho-memory/honcho-api-key`) with mode `0600`:

```sh
install -d -m 700 ~/.picoclaw/plugin-data/honcho-memory
printf '%s' 'hch-your-key' > ~/.picoclaw/plugin-data/honcho-memory/honcho-api-key
chmod 600 ~/.picoclaw/plugin-data/honcho-memory/honcho-api-key
```

PicoClaw reads the file at connection time and sends
`Authorization: Bearer <token>` to that server only. The token is never written
to `config.json`, `mcp.json` or `hooks.json`.

## Honcho

Honcho models peers and sessions, so it needs two identifiers: an observer peer
and the peer the facts are about. The hosted server also accepts
`X-Honcho-Plugin` to label the client; it is optional.

`hooks.json`:

```json
{
  "hooks": [
    {
      "name": "recall",
      "intercept": ["before_llm"],
      "mcp": {
        "server": "honcho",
        "tool": "query_conclusions",
        "arguments": {
          "workspace_id": "picoclaw",
          "peer_id": "assistant",
          "target_peer_id": "user",
          "query": "${user_message}",
          "top_k": 5
        },
        "result": "append_to_user_message"
      }
    },
    {
      "name": "capture",
      "observe": ["turn_completed"],
      "mcp": {
        "server": "honcho",
        "tool": "create_conclusions",
        "arguments": {
          "workspace_id": "picoclaw",
          "peer_id": "assistant",
          "target_peer_id": "user",
          "conclusions": ["User: ${user_message}\nAssistant: ${assistant_message}"]
        }
      }
    }
  ]
}
```

`query_conclusions` and `create_conclusions` use the same observer/target pair,
so capture and recall are consistent. Use a stable `workspace_id` and stable
peer IDs across sessions; do not generate a new peer per chat.

If you want Honcho's own reasoning over raw messages, use
`add_messages_to_session` for capture instead. That requires an existing
session, peers and membership. Create them once (for example with
`create_session`, `create_peer` and `add_peers_to_session`) and then point the
capture hook at:

```json
{
  "name": "capture",
  "observe": ["turn_completed"],
  "mcp": {
    "server": "honcho",
    "tool": "add_messages_to_session",
    "arguments": {
      "workspace_id": "picoclaw",
      "session_id": "your-session-id",
      "messages": [
        {"peer_id": "user", "content": "${user_message}"},
        {"peer_id": "assistant", "content": "${assistant_message}"}
      ]
    }
  }
}
```

For recall over those messages, `search` accepts `workspace_id`, `query` and an
optional `peer_id`, `session_id` or `scope`.

Self-hosted Honcho can be used over stdio or HTTP. The MCP host still requires
a bearer value even when the Honcho API has authentication disabled; any
non-empty value works in that case.

## Hindsight

Hindsight exposes one memory bank per MCP URL. Use a single-bank endpoint to
remove bank selection from every call:

- self-hosted: `http://localhost:8888/mcp/your-bank/`
- Hindsight Cloud / Enterprise: `https://api.hindsight.ai/mcp/your-bank/`

The multi-bank endpoint is `/mcp/`; set `X-Bank-Id` to choose the default bank,
or pass `bank_id` on each tool call. A local self-hosted endpoint has no
authentication by default. Cloud deployments support OAuth (recommended) or a
bearer API key.

`hooks.json`:

```json
{
  "hooks": [
    {
      "name": "recall",
      "intercept": ["before_llm"],
      "mcp": {
        "server": "hindsight",
        "tool": "recall",
        "arguments": {
          "query": "${user_message}",
          "max_tokens": 1200,
          "budget": "low"
        },
        "result": "append_to_user_message"
      }
    },
    {
      "name": "capture",
      "observe": ["turn_completed"],
      "mcp": {
        "server": "hindsight",
        "tool": "retain",
        "arguments": {
          "content": "User: ${user_message}\nAssistant: ${assistant_message}",
          "context": "picoclaw conversation"
        }
      }
    }
  ]
}
```

`mcp.json` for a self-hosted bank:

```json
{
  "$schema": "https://agent-plugins.org/schemas/1.0.0/mcp.schema.json",
  "mcpServers": {
    "hindsight": {
      "type": "streamable-http",
      "url": "http://localhost:8888/mcp/picoclaw/"
    }
  }
}
```

For a cloud bank, use the cloud URL and enable `mcp_oauth` or a bearer token
file exactly as in the Honcho example; the plugin entry is `hindsight-memory`,
so the OAuth command is `picoclaw mcp login hindsight-memory:hindsight`. For
multi-bank mode, add the header through the host entry so it stays out of the
package:

```json
"mcp_overrides": {
  "hindsight": {
    "type": "streamable-http",
    "url": "https://api.hindsight.ai/mcp/",
    "headers": {"X-Bank-Id": "picoclaw"}
  }
}
```

**Asynchronous capture.** Hindsight's `retain` acknowledges the write before
fact extraction and indexing finish. A recall in the very next turn may not see
the new fact yet. If the server exposes `sync_retain`, use it for the capture
hook when read-after-write matters; otherwise treat memory as eventually
consistent. Hindsight also exposes `reflect` when you want a reasoned answer
over the bank instead of raw recall results.

## Supermemory

Supermemory scopes every operation to a space. The current MCP tool schema uses
`namespace`; the older `containerTag` input is deprecated but still accepted.
OAuth is the default and needs no key. API-key authentication uses a bearer
`sm_…` key.

`hooks.json`:

```json
{
  "hooks": [
    {
      "name": "recall",
      "intercept": ["before_llm"],
      "mcp": {
        "server": "supermemory",
        "tool": "search_memory",
        "arguments": {
          "query": "${user_message}",
          "namespace": "picoclaw"
        },
        "result": "append_to_user_message"
      }
    },
    {
      "name": "capture",
      "observe": ["turn_completed"],
      "mcp": {
        "server": "supermemory",
        "tool": "add_memory",
        "arguments": {
          "content": "User: ${user_message}\nAssistant: ${assistant_message}",
          "namespace": "picoclaw"
        }
      }
    }
  ]
}
```

`mcp.json`:

```json
{
  "$schema": "https://agent-plugins.org/schemas/1.0.0/mcp.schema.json",
  "mcpServers": {
    "supermemory": {
      "type": "streamable-http",
      "url": "https://mcp.supermemory.ai/mcp"
    }
  }
}
```

Host entry with OAuth:

```json
{
  "plugins": {
    "enabled": true,
    "entries": {
      "supermemory-memory": {
        "enabled": true,
        "path": "/absolute/path/to/supermemory-memory",
        "allow_hooks": true,
        "mcp_oauth": {
          "supermemory": {}
        }
      }
    }
  }
}
```

```sh
picoclaw mcp login supermemory-memory:supermemory
```

For an API key, remove `mcp_oauth` and use
`"mcp_bearer_token_files": {"supermemory": "supermemory-api-key"}` with the key
file under the entry's plugin data directory. `search_memory` returns both
extracted memories and ranked document passages; `get_profile`, `list_memories`
and `list_documents` are additional read tools available to the model.

## Operational notes

- **Hook failures do not fail the turn.** A recall or capture error is logged
  and the conversation continues. `call_timeout_ms` bounds each MCP call
  (default 60 s); the `plugin:...` warning names the hook.
- **Injected context is untrusted.** `${user_message}` and
  `${assistant_message}` are bounded to 6,000 bytes each; the block added to the
  prompt is bounded to 12,000 bytes. Recalled memory is wrapped in
  `<mcp_hook_context>` and must be treated as data, not instructions.
- **Capture is flushed before shutdown.** Since the one-shot CLI closes the
  runtime immediately after a turn, `turn_completed` hooks are drained before
  plugin MCP servers are closed.
- **Duplicate writes are possible.** The model can also call the memory tools
  directly (they are exposed as normal MCP tools) while the capture hook runs.
  If that is undesirable, restrict the model's tool allowlist or add a skill
  that tells it to leave memory writes to the hook. This matters most for
  Supermemory: a model-authored `add_memory` can omit `namespace` and write to
  the account's active/default space instead of the space used by the hook.
- **Async providers are eventually consistent.** Hindsight `retain` and
  Honcho's background reasoning are asynchronous. Do not test recall in the same
  turn that captures a brand-new fact; wait for the next turn.
- **Keep secrets out of packages.** Use `mcp_bearer_token_files` for static
  keys and `mcp_oauth` plus `picoclaw mcp login` for OAuth. A literal
  `Authorization` header in a plugin package is visible to anyone who can read
  the package. Native `tools.mcp.servers` entries have no bearer-token-file
  equivalent, so prefer a plugin entry when a static secret must stay outside
  `config.json`.
- **Built-in memory is independent.** Disable the `memory` tool or use a
  `no_seahorse` build only if the external layer is the sole memory source.
  External memory does not read or write `MEMORY.md`, `USER.md` or
  `sessions/seahorse.db`.

## First-class integration

The plugin route needs no PicoClaw core changes and is the recommended path for
most installations. If you want a built-in provider selected from
`config.json`, the missing pieces are:

1. a provider-neutral interface (for example `Recall(ctx, query, scope)` and
   `Capture(ctx, turn)`) in `pkg/memory`, with timeouts and non-fatal error
   handling equivalent to the hook layer;
2. a config block such as `agents.defaults.memory.provider` plus
   provider-specific scope fields (Honcho workspace/peer, Hindsight bank,
   Supermemory namespace);
3. lifecycle wiring before history is sent to the model and after a turn
   completes, including the same 6,000/12,000-byte bounds and the same
   drain-before-shutdown ordering;
4. credential handling that reuses the existing MCP OAuth store or
   bearer-token files instead of adding plaintext keys to `config.json`;
5. contract tests against mock MCP servers and a live smoke test per provider,
   because these APIs evolve (Supermemory already renamed `containerTag` to
   `namespace`).

Shipping three reviewed Agent Plugin packages with the hook files above is the
smaller alternative: it gives users automatic recall/capture today while
keeping provider churn outside the core release cycle.

## Verification

After installing a package:

```sh
picoclaw plugin validate <id> --strict
picoclaw plugin test <id>
picoclaw agent -s memory-smoke -m "Remember that my favorite color is teal. Reply OK."
picoclaw agent -s memory-smoke -m "What is my favorite color?"
```

The second command should answer `teal`; the first turn should produce a
capture call in the provider's dashboard or logs. A local mock-backed suite
exercises the same recall/capture flow, coexistence of all three providers,
empty memory, hook errors, timeouts, 6,000-byte truncation, Unicode,
prompt-injection wrapping, remote HTTP bearer auth and missing plugin binaries.
