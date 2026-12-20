---
description: "Reference for the tools block of config.json: global tool switches, path policy, sandbox limits, and the environment variable overrides."
---
# Tools Configuration

PicoClaw's tool settings live under the `tools` field of `config.json`. This page is the reference for global tool behavior, path policy, and the master tool-switch table. Every tool family has a dedicated page under [docs/tools](../tools/).

## Tool switches

Every built-in tool is enabled or disabled individually through `tools.<key>.enabled` unless noted otherwise. Most switches also accept an environment override following the pattern `PICOCLAW_TOOLS_<KEY>_ENABLED` (for example `PICOCLAW_TOOLS_EXEC_ENABLED=false`); the exception is `read_file`, whose settings are JSON-only.

| Tool | Switch | Default | Notes |
|------|--------|---------|-------|
| `read_file` | `tools.read_file.enabled` | `true` | Mode and size limit under `tools.read_file`; see [Filesystem tools](../tools/filesystem.md) |
| `write_file` | `tools.write_file.enabled` | `true` | [Filesystem tools](../tools/filesystem.md) |
| `edit_file` | `tools.edit_file.enabled` | `true` | [Filesystem tools](../tools/filesystem.md) |
| `append_file` | `tools.append_file.enabled` | `true` | [Filesystem tools](../tools/filesystem.md) |
| `delete_file` | `tools.delete_file.enabled` | `true` | Moves one regular file to the workspace trash; see [Filesystem tools](../tools/filesystem.md#delete_file) |
| `list_dir` | `tools.list_dir.enabled` | `true` | [Filesystem tools](../tools/filesystem.md) |
| `search_files` | `tools.search_files.enabled` | `true` | [Filesystem tools](../tools/filesystem.md) |
| `load_image` | `tools.load_image.enabled` | `true` | [Media tools](../tools/media.md) |
| `load_video` | `tools.load_video.enabled` | `false` | Needs a video-capable model (`tools.load_video.model_name`); see [Media tools](../tools/media.md) |
| `send_file` | `tools.send_file.enabled` | `true` | [Media tools](../tools/media.md) |
| `send_tts` | `tools.send_tts.enabled` | `false` | Registered only when a TTS provider is configured; see [Media tools](../tools/media.md) |
| `image_generate` | `tools.image_generate.enabled` | `false` | Needs an image model under `tools.image_generate.model_name`; see [Image generation](../tools/image-generation.md) |
| `web_search` | `tools.web.enabled` | `true` | Search providers and settings under `tools.web`; see [Web tools](../tools/web.md) |
| `web_fetch` | `tools.web_fetch.enabled` | `true` | Fetch settings under `tools.web`; see [Web tools](../tools/web.md) |
| `exec` | `tools.exec.enabled` | `true` | See [Exec tool](../tools/exec.md); `env_set` (object, JSON-only) and `env_allowlist` (string[], env `PICOCLAW_TOOLS_EXEC_ENV_ALLOWLIST`) extend the child-process environment, `command_rules` (object[], JSON-only) is the unified allow/deny list, and `risk_overrides` (object[], JSON-only) extends the command risk table — see [Environment sanitization](../tools/exec.md#environment-sanitization), [Command rules](../tools/exec.md#command-rules) and [Risk overrides](../tools/exec.md#risk-overrides) |
| `cron` | `tools.cron.enabled` | `true` | See [Cron tool](../tools/cron.md) |
| `todo` | `tools.todo.enabled` | `false` | See [Todo planning tool](../tools/todo.md) |
| `self` | `tools.self.enabled` | `false` | Read-only configuration snapshot; `tools.self.write` additionally allows per-session model switching. See [Self tool](../tools/self.md) |
| `message` | `tools.message.enabled` | `true` | Media attachments gated by `tools.message.media_enabled` (`false`); see [Messaging tools](../tools/messaging.md) |
| `reaction` | `tools.reaction.enabled` | `false` | Fails gracefully on channels without reaction support; see [Messaging tools](../tools/messaging.md) |
| `spawn` | `tools.spawn.enabled` | `true` | Async by default; `wait=true` for synchronous work. Requires `tools.subagent.enabled`; see [Subagent tools](../tools/subagents.md) |
| subagent runtime | `tools.subagent.enabled` | `true` | Legacy runtime switch required by `spawn`; no standalone `subagent` tool |
| `spawn_status` | `tools.spawn_status.enabled` | `false` | Control plane for live subagents (`list`/`stop`/`steer`); requires `tools.subagent.enabled` |
| `fork` | `tools.fork.enabled` | `true` | Spawns a separate PicoClaw gateway process with the same config, controllable over A2A; see [Forked PicoClaw processes](../tools/fork.md) |
| `kill` | `tools.kill.enabled` | `true` | Stops a child process previously spawned by `fork`; see [Forked PicoClaw processes](../tools/fork.md) |
| `find_skills` | `tools.find_skills.enabled` | `true` | Requires `tools.skills.enabled`; see [Skills tools](../tools/skills.md) |
| `install_skill` | `tools.install_skill.enabled` | `true` | Requires `tools.skills.enabled`; see [Skills tools](../tools/skills.md) |
| `i2c`, `spi`, `serial` | `tools.i2c.enabled`, `tools.spi.enabled`, `tools.serial.enabled` | `false` | Platform-specific; see [Hardware tools](../tools/hardware.md) |
| MCP tools | `tools.mcp.enabled` | `false` | Servers under `tools.mcp.servers`; see [MCP tools](../tools/mcp.md) |
| MCP discovery | `tools.mcp.discovery.enabled` | `false` | Registers the stable `tool_search`/`tool_describe`/`tool_call` discovery bridge; see [Tool discovery](../tools/mcp.md#tool-discovery-lazy-loading) |
| `memory` | `agents.defaults.memory.memory_enabled` | `true` | Injects MEMORY.md into the system prompt and registers the `memory` tool; see [Memory tool](../tools/memory.md) and [Memory options](#memory) |
| `session_search`, `session_history` | `tools.session_search.enabled` | `true` | One switch for both; registered only with the legacy context manager (seahorse has `short_grep`). `tools.session_search.visibility` is `chat` (default, isolates users), `channel` (other chats of the same channel) or `agent` (all sessions; trusted single-user only); see [Session recall tools](../tools/session-recall.md) |

Two related settings sit outside the pattern:

- `tools.media_cleanup.*` prunes stored media and uses the `PICOCLAW_MEDIA_CLEANUP_` environment prefix; see [Media tools](../tools/media.md#media-cleanup).
- `tools.skills.registries` configures the registries used by `find_skills` and `install_skill`; see [Skills tools](../tools/skills.md).

Browser automation is not a separate built-in switch: it is provided by an MCP server such as Playwright, configured under `tools.mcp.servers`. See [Browser automation](../tools/browser-automation.md).

Agents can see a narrower tool set than the global switches allow: an `AGENT.md` frontmatter `tools:` list acts as an allowlist per agent, and `turn_profile` can narrow the exposed tools further for specific requests (see [Configuration](../guides/configuration.md)).

Tool parameter schemas are adapted per provider. Native Google Gemini endpoints receive full JSON Schema through `parametersJsonSchema`, while Vertex AI and Gemini-compatible proxies receive sanitized OpenAPI-style schemas. No tool setting is required; see [Provider tool schema compatibility](../guides/providers.md#tool-schema-compatibility).

## Path access

All filesystem-facing tools share one sandbox model:

| Config | Type | Default | Description |
|--------|------|---------|-------------|
| `allow_read_paths` | string[] | `[]` | Regular expressions of absolute paths that read-only filesystem tools may access even when the workspace restriction would deny them (for example `^/srv/data(?:/|$)`). `exec` does not inherit this list. |
| `allow_write_paths` | string[] | `[]` | Regular expressions of absolute paths that write tools (`write_file`, `edit_file`, `append_file`, `delete_file`) and `exec` may modify or delete outside the workspace |

These allowlists extend the workspace boundary defined by `agents.defaults.restrict_to_workspace` (default `true`) and `agents.defaults.allow_read_outside_workspace` (default `false`, read-only). They never override the [protected local files](#protected-local-files) policy, so credentials and system files stay denied. The agent's own media directory is always appended to the read allowlist automatically and is also explicitly available to `exec` for attachment processing; it is not part of the configured read allowlist.

## Directory Structure

```json
{
  "tools": {
    "web": {
      ...
    },
    "mcp": {
      ...
    },
    "exec": {
      ...
    },
    "cron": {
      ...
    },
    "skills": {
      ...
    }
  }
}
```

## Sensitive Data Filtering

Before tool results are sent to the LLM, PicoClaw can redact exact sensitive values (API keys, tokens, secrets) from the output. This is a defense-in-depth control, not a data-loss-prevention (DLP) boundary.

> **Defense in depth, not DLP.** Only exact configured values are replaced. Base64, hex, character-spaced, reversed, compressed, chunked, or model-reconstructed forms bypass the filter. It also does not cover artifacts on disk, logs, channel messages, or the final model response. Do not rely on it to prevent credential exfiltration.

See [Sensitive Data Filtering](../security/sensitive_data_filtering.md) for full documentation.

| Config | Type | Default | Description |
|--------|------|---------|-------------|
| `filter_sensitive_data` | bool | `true` | Enable/disable filtering |
| `filter_min_length` | int | `8` | Minimum content length to trigger filtering |

Tool call logs record only the argument **keys** and count, never the argument values, so secrets passed to a tool are not written to log files. The filter above applies to the content exchanged with the LLM, not to logs.

## Large tool results

Tool results larger than the effective tool-result budget (counted in Unicode characters, not bytes; the budget is derived from the model's context window) are not injected into the model context in full. PicoClaw saves the full text as a local artifact in the agent workspace (`<workspace>/.artifacts/tool/`) and keeps a bounded **head+tail preview** inline: an honest, front-loaded truncation notice with the real number of omitted characters, then the first and last few kilobytes of the output, then a pointer to the full artifact. Keeping useful content inline means the model can usually answer without re-reading the artifact. When `read_file` reads byte ranges (`bytes` and `auto` modes), the spill message also gives the exact byte offset where the omitted section starts, the offset of its last page (the tail is already inline) and a safe page size, and points at `search_files` or `exec` (grep/sed) for very large results, so the model does not guess a length that spills again. In `lines` mode, which rejects `offset`/`length`, it names the tool's own paging arguments instead, and without `read_file` it points at `search_files` or `exec`. `read_file` and `search_files` content results, like `session_search` and `session_history` results, are self-paged: each page is bounded to the effective inline budget, and neither the per-result budget nor the per-turn aggregate reduces one, because spilling them would send the model to a formatted copy where each oversized page spills again. `search_files` sizes its output cap from the same model-aware budget and pages with `offset`. It also deduplicates identical reads of the same file version: the first repeat returns an "unchanged" stub and the second is blocked, while a different range or a modified file proceeds. The artifact path is also exposed as a structured `[file:...]` tag so the model can read it (via `read_file` with `offset`/`length`) or forward it with `send_file`. The preview never removes a tool's own truncation guidance (for example `read_file`'s "call again with offset=…" hint stays in the head). Recognized JSON envelopes — `web_fetch`'s `{url, status, extractor, truncated, length, text}` result and an MCP tool's text payload shaped `{"result": <text>, ...}` — are saved as the pageable text they wrap: the wrapped content with real newlines, followed by a `<web-fetch-metadata>` or `<mcp-result-metadata>` block carrying the siblings embedded in that object. MCP text payloads are recognized only for tools whose name starts with `mcp_`; the protocol-level `structuredContent` and `_meta` fields of `CallToolResult` are separate from the text and are not included by this rewrite. That keeps the artifact pageable by `read_file`/`search_files` instead of one giant line with escaped newlines; any unrecognized JSON payload (for example from `exec`) is saved verbatim. This mirrors the large-text handling already used for MCP tools and applies to every tool except self-paged `read_file` pages, `search_files` content results and `session_search`/`session_history` results, including results produced or replaced by an `AfterTool` hook; artifacts are pruned automatically (older than `tools.artifact_max_age_hours`, default 24 hours, or beyond the newest `tools.artifact_max_files` files per directory, default 128). Pruning is best-effort and throttled per directory: a directory is rescanned at most once per minute, and a burst of writes forces a rescan after 8 writes that skipped it, so a spill-heavy turn cannot rescan the directory on every write.

| Config | Type | Default | Description |
|--------|------|---------|-------------|
| `artifact_max_files` | int | `128` | Maximum number of files kept in each artifact directory (`.artifacts/tool`, `.artifacts/mcp`, and exec spill directories) after age-based pruning. Set to `0` or a negative value to disable the count bound. |
| `artifact_max_age_hours` | int | `24` | Maximum age of an artifact file, in hours, before it is pruned. Set to `0` or a negative value to disable age-based pruning. |

Artifacts written by the tool layer (result normalization and MCP text artifacts) and by context eviction are content-addressed (`<tool>_<16-hex-sha256>.txt`, `tool_result_<16-hex-sha256>.txt`, `tool_args_<16-hex-sha256>.json`): persisting identical bytes reuses the same file instead of creating a duplicate, refreshes its retention mtime, and the same content produces the same path so the loop detector can recognize it. The streaming exec spill is the exception: `exec_*.log` is created with `os.CreateTemp` while the command runs, so identical exec output still gets a new path. Its `<tmp>/picoclaw-artifacts/tool` fallback is not under a `.artifacts` segment, so a read of one of those files is not recognized as an artifact page either.

Budgets are resolved for the model serving each turn, not only once for the agent's primary model. If model routing selects the light model, or the fallback chain moves to another candidate, the tool-result budgets and the mid-turn compaction/trim window follow that model. Two paths deliberately keep the agent's configured window: the pre-turn proactive budget check runs before routing has selected a model, and the post-turn compaction sizes to the agent's window because the session outlives the turn. Changing the default model through the config reload rebuilds the agent and recomputes its starting values.

The effective per-result budget is `clamp(15% of context_window in token-equivalent runes, 4 KiB, 64 KiB)`. PicoClaw's token estimator uses 2.5 runes/token, so 15% of the window is `context_window * 0.375` runes: 32k tokens gives 12k runes, 128k gives 48k and 200k reaches the 64 KiB ceiling. When the model does not declare `context_window`, the historical 16 KiB budget is used instead of trusting the `max_tokens * 4` fallback. A second, aggregate budget targets all tool results in one turn at `clamp(30% of context_window in token-equivalent runes, 16 KiB, 128 KiB)`, with the floors never above half of the window, so a very small window can have floors below 4 KiB and 16 KiB; it applies only when `context_window` is declared, because a window guessed from `max_tokens` must not start reducing results that the per-result budget keeps inline; it counts the tool results the turn still carries, so compaction or eviction that frees context also frees budget; when a batch exceeds it, the largest results are reduced to previews first; results below 6 KiB, already-spilled previews, and self-paged `read_file`/`search_files`/`session_search`/`session_history` results are not reduced, so the aggregate is a soft target rather than a hard cap. The aggregate never reduces a self-paged `read_file` or `search_files` result; their own page caps keep them inline, so reading a file or running a search never creates an artifact.

A second artifact directory, `<workspace>/.artifacts/evicted/`, is used by the **context compaction** layer, not by the runtime spillover above. When the context window fills up, old tool outputs that fall outside the protected conversation tail are archived there as `tool_result_*.txt` files (or reused from an existing spill artifact if one already exists), and each evicted result is replaced in the prompt by a compact stub like `[Old tool output archived at /path/to/file; exec "cmd" exit=0 1.2 KB; read_file it, or re-run the tool]`. Oversized tool-call arguments outside the protected region are similarly archived as `tool_args_*.json`. Identical results share one content-addressed archive (or the tool's existing spill artifact); a later evicted copy points at that path. `read_file` and `search_files` results are not archived: they are replaced by a source stub that names the file or search to re-run, so eviction does not write a numbered copy. `session_search` and `session_history` results are treated the same way, so eviction never copies private transcripts to disk a second time. These files are bounded by the same `artifact_max_age_hours` / `artifact_max_files` retention policy as the runtime artifacts (the directory is pruned at most once per minute after a write); they are a recovery aid, not a permanent backup. See [Context Compression](../architecture/agent-refactor/context.md) for the full compaction policy.

Truncation is separate from spillover. Some tools bound their own raw output before it reaches this layer: `exec` keeps the first 40% and the last 60% of foreground output beyond `tools.exec.max_output_chars` (default `50000`) around an `[OUTPUT TRUNCATED - N chars omitted out of T total]` notice, line-mode `read_file` clamps `max_lines` requests to `tools.read_file.max_lines` while cutting lines longer than `tools.read_file.max_line_length` with a ` ... [truncated]` marker, and MCP text results keep the first 40% and the last 60% of the sanitized text beyond `tools.mcp.max_inline_text_chars` around an `[MCP RESULT TRUNCATED - N chars omitted out of T total]` notice while persisting the full raw payload to their own `.artifacts/mcp` artifact.

When a tool cut its own output (`exec`, `web_fetch`, or an MCP text result whose own artifact write failed), the spillover saves the **pre-truncation text** rather than the truncated view, and the inline preview shows the real head and tail of the full output — so the omitted middle stays readable from the artifact. Results under the effective budget are normally not spilled. `web_fetch` defaults `maxChars` to that same effective budget and may only lower it per call; when a smaller value cuts the preview, the full page is persisted **even when it fits the inline budget**, up to a server-side cap of `2,000,000` characters, and a front-loaded warning points the model at the artifact. If the page exceeds that cap, the artifact keeps a head+tail window plus an `[ARTIFACT TRUNCATED - N chars omitted out of T total]` notice, and the warning points to a structured endpoint or a narrower source.

> **Security note — artifacts are not filtered.** The artifact file is written from the raw tool result inside result normalization, which runs **before** `filter_sensitive_data` is applied. The filter only redacts the content that is later injected into the model context, so the artifact on disk keeps the **unfiltered** payload (this was already true for MCP large-text artifacts; it now applies to every tool). A large `exec` result, for example, can persist raw secrets to the workspace (or the `<tmp>/picoclaw-artifacts/tool` fallback) even when filtering is enabled. The directory (`0700`) and files (`0600`) are permission-restricted, but their contents are not redacted, and the artifact path is exposed to the model — which can read it or forward it with `send_file`, delivering the raw file. Treat workspace artifacts as sensitive data. See [Sensitive Data Filtering](../security/sensitive_data_filtering.md#large-tool-result-artifacts).

## Protected local files

Filesystem read tools deny `.env`, `.env.*`, `.envrc`, `.security.yml` (including its backups), `.netrc`, `.npmrc`, `.pypirc`, `.pgpass`, `.git-credentials`, and files inside `.ssh`, `.aws`, `.kube`, `.gnupg`, `.docker`, `.azure`, `.config/gh`, or `.config/gcloud` directories. Under `PICOCLAW_HOME`, reads are also denied for `auth.json`, `auth/mcp`, and `channels/weixin/context-tokens`; the default `plugin-data` root is hidden because it may contain MCP bearer-token files. Reads of `CODEX_HOME/auth.json` (default `~/.codex/auth.json`) are denied as well. Windows NT/device-namespace paths are rejected before path resolution. The check follows symlinks, hides protected entries from directory listings and file searches, and applies to local files attached through `send_file`, `load_image`, or `message`. Read allow paths do not override it.

Filesystem writes are denied for those same credential paths, except that `write_file` may write `.env.example`; `edit_file` and `append_file` still cannot read it. `delete_file` refuses symbolic links instead of following them. Writes and deletions of `/etc/sudoers`, `/etc/passwd`, `/etc/shadow`, `/etc/sudoers.d`, `/etc/systemd`, and the workspace `sessions` directory are also denied. The workspace `.picoclaw-trash` directory is hidden from listings and refused by both the read and write policies, so the agent cannot read or modify trashed files; the `exec` safety guard also blocks commands that reference the trash path and rejects it as a working directory. The write check follows symlinks and runs for `write_file`, `edit_file`, `append_file`, and `delete_file`; write allow paths do not override it. The default `plugin-data` directory is protected, but a custom `plugins.data_dir` is not discovered by this policy.

Apart from the trash-path block in `exec`, this is a guard for PicoClaw's filesystem tools. Shell commands and external MCP tools run outside this policy; use process or container isolation when they must not access workspace secrets.

## Image Generation

The optional `image_generate` tool uses an image-capable OpenAI, Gemini, or OpenRouter model configured in `model_list` and sends generated images to the current chat. See the [image generation guide](../tools/image-generation.md) for configuration and supported arguments.

## Environment Variables

All configuration options can be overridden via environment variables with the format `PICOCLAW_TOOLS_<SECTION>_<KEY>`:

For example:

- `PICOCLAW_TOOLS_WEB_BRAVE_ENABLED=true`
- `PICOCLAW_TOOLS_EXEC_ENABLED=false`
- `PICOCLAW_TOOLS_EXEC_ENABLE_DENY_PATTERNS=false`
- `PICOCLAW_TOOLS_CRON_EXEC_TIMEOUT_MINUTES=10`
- `PICOCLAW_TOOLS_CRON_MAX_CONCURRENT=2`
- `PICOCLAW_TOOLS_MCP_ENABLED=true`
- `PICOCLAW_TOOLS_MCP_MAX_INLINE_TEXT_CHARS=16384`
- `PICOCLAW_TOOLS_ARTIFACT_MAX_FILES=128`
- `PICOCLAW_TOOLS_ARTIFACT_MAX_AGE_HOURS=24`

Note: Nested map-style config (for example `tools.mcp.servers.<name>.*`) is configured in `config.json` rather than
environment variables.

## Concurrency

`agents.defaults.max_parallel_tool_calls` (env `PICOCLAW_AGENTS_DEFAULTS_MAX_PARALLEL_TOOL_CALLS`, default `4`) controls how many tool calls from a single LLM response may run at the same time. `0` or `1` runs all calls sequentially. See [Parallel tool calls](../architecture/parallel-tool-calls.md) for which tools are parallel-eligible and how conflicts are resolved.

## Memory

The `memory` tool and its companion prompt injections are configured under `agents.defaults.memory` (not under `tools`). Limits are counted in Unicode characters (Go runes). A non-positive value falls back to its default.

| Config | Env | Type | Default | Description |
|--------|-----|------|---------|-------------|
| `agents.defaults.memory.memory_enabled` | `PICOCLAW_AGENTS_DEFAULTS_MEMORY_ENABLED` | bool | `true` | Inject MEMORY.md into the system prompt and register the `memory` tool. USER.md is injected regardless of this setting |
| `agents.defaults.memory.memory_char_limit` | `PICOCLAW_AGENTS_DEFAULTS_MEMORY_CHAR_LIMIT` | int | `2200` | Character cap for MEMORY.md; the `memory` tool refuses writes that would exceed it |
| `agents.defaults.memory.user_char_limit` | `PICOCLAW_AGENTS_DEFAULTS_MEMORY_USER_CHAR_LIMIT` | int | `1375` | Character cap for USER.md, enforced the same way |
| `agents.defaults.memory.daily_notes_enabled` | `PICOCLAW_AGENTS_DEFAULTS_MEMORY_DAILY_NOTES_ENABLED` | bool | `true` | Inject the most recent daily notes (`memory/YYYYMM/YYYYMMDD.md`) into the system prompt |
| `agents.defaults.memory.recent_daily_notes_count` | `PICOCLAW_AGENTS_DEFAULTS_MEMORY_RECENT_DAILY_NOTES_COUNT` | int | `3` | How many days of daily notes to inject |
| `agents.defaults.memory.daily_notes_char_limit` | `PICOCLAW_AGENTS_DEFAULTS_MEMORY_DAILY_NOTES_CHAR_LIMIT` | int | `1000` | Character cap per injected daily note; newest lines win when trimming |

See [Memory tool](../tools/memory.md) for the tool's arguments and limit-exceeded behavior.

For MCP tools, `tools.mcp.max_inline_text_chars` controls how much text result is kept inline in model context. The threshold is counted in Unicode characters (Go runes), not bytes. For example, `16384` means up to 16,384 characters inline, which may occupy more than 16 KB for multibyte text such as CJK. Above this threshold, PicoClaw keeps the first 40% and the last 60% of the sanitized MCP text around an `[MCP RESULT TRUNCATED - N chars omitted out of T total]` notice and saves the full raw payload as a local artifact in the agent workspace, with a short note plus a structured `[file:...]` artifact path pointing at it. If the artifact write fails, the bounded view stays inline and the full payload is handed to the spillover above, which can still save it under a different artifact directory.
