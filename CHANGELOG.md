# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- `cron` jobs can set `wake_session: true` (default `false`) on a one-time `at_seconds` schedule to wait in the current session without blocking with `exec sleep`, resuming the originating conversation instead of starting a fresh `agent:cron-...` session. The job stores the caller's `sessionKey`, `agentId`, `channel`, and `chat_id`, and when due injects a `system` message into that same session so the agent keeps its context and delivers the reply to the original chat. The option is rejected with `command` or recurring schedules, an explicit `update` can bind or clear it, and the wake turn keeps the `cron` tool available for chained non-blocking sleep/wake-up workflows. When the cron tool is enabled, standalone foreground `exec sleep` calls in an active conversation are rejected with instructions to use `wake_session`, and the exec description tells the model never to wait with `sleep`.
- Native audio passthrough: recorded clips and voice notes are sent directly to audio-capable models as inline audio instead of being transcribed. Known audio-capable model families (for example `openai/gpt-4o-audio-preview` and Gemini models) are detected automatically while `voice.model_name` is unset (a configured transcription model keeps winning), and any model entry can declare audio input with `input_modalities`. Text-only models keep using `voice.model_name` transcription. OpenAI-compatible chat completions and Gemini providers serialize the audio content part; OpenAI requests that carry audio use Chat Completions, and Azure OpenAI, OpenAI OAuth (Codex), and Responses-only routes keep transcribing.
- `tools.message.targets`: named destinations for the `message` tool. Each alias maps to a `channel`, a `chat_id` (string or number) and an optional `from` list of sessions allowed to use it. The model sends with `target: "<alias>"` and never handles the platform chat ID: results and errors name only the alias, the cause of a failed send goes to the gateway log, and the `self` snapshot redacts the chat IDs. A target is usable from internal channels, from the destination chat itself and from the sessions in `from`; any other session gets the same `unknown message target` error as for a missing alias. The config is validated on load and in the Web UI save path.
- `tool_describe` discovery bridge: when tool discovery is enabled, the model can reload the compact JSON parameter schema of one or more deferred MCP/plugin tools by exact name, without another search query. It covers the case where a schema was dropped by history compaction or a `tool_call` failed argument validation; the result stays inline and is bounded (at most 8 schemas, each already compacted). Argument-validation errors now list the accepted property names and point at `tool_describe`.
- `agents.defaults.auxiliary.subagent`: optional `model_list` entry that overrides the model used by subagents spawned through `spawn`, `subagent` and `delegate`. Each child SubTurn runs on that model with its own sampling, thinking and provider settings instead of the base agent's model; an unset, unknown or unusable slot keeps the agent's model. The Web UI `/config` auxiliary model section exposes the new slot next to compaction and vision.
- [External memory layers](docs/guides/memory-layers.md) documentation: verified Honcho, Hindsight and Supermemory MCP tool names, OAuth and bearer-token setup, ready-to-paste recall/capture hooks, and the operational limits of external memory (asynchronous retain, duplicate writes, bounded context).
- `picoclaw backup` and `picoclaw restore` commands: a manifest-verified `.tar.gz` snapshot of `PICOCLAW_HOME`, the workspace, sessions, memory, skills, cron jobs, auth files, config/`.security.yml` outside the home, and the credential SSH key. Caches, logs, temporary files and sandbox runtime directories are skipped. Archives can be encrypted with `--encrypt` (AES-256-GCM with a scrypt-derived key), report and enforce the config schema version, and restore over an existing installation only with `--force`, which creates a pre-restore safety archive.
- `picoclaw backup` reports scan and write progress on stderr: one updating line on a terminal, periodic log lines otherwise. The final summary stays on stdout.
- Anti-abuse quotas: channels accept an opt-in `inbound_rate_limit` block (`enabled`, `messages_per_minute`, `burst`) that drops messages from a sender over the per-channel limit before they reach the agent, and `agents.defaults.daily_session_token_budget` / `daily_sender_token_budget` cap provider-reported tokens per local calendar day for a conversation and for a sender across a channel. Budgets are checked before every turn and LLM call, send a notice on every blocked message, persist their counters in `state/token_budget.json`, and reset at local midnight.
- The Web UI activity panel now shows a model failover card when a candidate fails: which provider/model failed, why (auth, rate limit, timeout, context overflow, …) and the HTTP status, whether it was skipped because of a cooldown, and which fallback model answered instead. The agent sends the structured `model_failover` card only to the Pico channel and deduplicates identical failures per turn, so a broken primary is reported once per turn instead of once per LLM call.
- The Web UI Tools page now lists the `self` tool, with the main switch for `tools.self.enabled` and an **Allow model changes** switch for `tools.self.write`.
- The Web UI context popover now updates while a turn runs. Before each LLM call the agent pushes the prompt's context-window usage to the Pico channel as an ephemeral `context.usage` event, so the composer ring and its token breakdown grow with tool calls and reflect a mid-turn compaction without waiting for the turn to finish.
- The Web UI tool card now updates while a foreground `exec` command runs. The exec tool exposes its live bounded output and the agent pushes a throttled, deduplicated `tool_result` snapshot to the Pico channel (newest 4,000 characters, at most every 250 ms), then replaces it with the final result; other channels receive only the final result.
- The opt-in `self` tool returns a credential-redacted snapshot of the effective configuration and, when `tools.self.write` is enabled, lets the model switch the current session's model starting next turn. Overrides are in memory only and are reset by `/clear`, `/model`, a config reload or a restart.
- Telegram command usage replies (for example `/list`) now get inline-keyboard buttons for sub-commands that can run without arguments. Pressing a button executes the equivalent slash command through the normal pipeline, with callback-data validation and the existing allowlist.
- Telegram `/use` now shows a paginated inline keyboard with the installed skill names. Selecting a skill runs `/use <skill>` through the normal command pipeline and arms it for the next message.
- Telegram `/switch model` and `/list models` now show a paginated inline keyboard with the configured models. Selecting a model runs `/switch model <index>` through the normal command pipeline.
- Exec now breaks out of a retry loop on blocked commands: after three consecutive identical guard rejections in one conversation, the result carries a `HARD STOP` message telling the model to stop retrying, rewording or splitting the command and to report the blocker instead. The breaker is process-local and bounded (64 conversations, one 64-bit hash and a counter each), and resets on a different command, an allowed run or `/clear`.
- `/usage` (alias `/cost`) chat command and `picoclaw usage` CLI command that report provider-reported token usage and cost per session, with per-model and input cache breakdowns.
- Exec remembers the cwd where a foreground command ended and reuses it in later calls of the same conversation. On Unix a shell wrapper appends a `pwd -P` marker, so `cd` inside the command is observed; the path is reported as `cwd` in the `[exec]` header and stored only when it is inside the workspace and still exists. The model-side `env` argument was removed because environment variables are not visible to the command guard; operators still control the child environment with `tools.exec.env_set` and `tools.exec.env_allowlist`, and per-command values use an inline `FOO=bar command` assignment.

### Changed

- The VK channel is deprecated and excluded from the default build. It remains available as an opt-in channel in custom builds with the `custom_channels` and `channel_vk` build tags; existing configs that enable VK without those tags now log that the channel factory is not registered.
- Tool loop detection now counts identical calls (same tool, arguments and result) anywhere in the sliding window instead of only consecutive runs, so interleaved repeats still trigger the warning and critical thresholds while pollers remain exempt.
- Tool loop detection now explicitly recognizes periodic cycles of two to four calls (`A-B-A-B`, `A-B-C-A-B-C`, `A-B-C-D-A-B-C-D`): a repeated pattern warns after two full repetitions and stops the turn at `critical_threshold` repetitions. Cycle tracking lives outside the sliding window, so period-four loops can now reach the critical threshold even though six copies of each call no longer fit in the default 20-call window.
- Tool results now use a model-aware inline budget: about 15% of the declared context window per result (4–64 KiB) and, when the window is declared, a 30% per-turn target (16–128 KiB, with the floor capped at half of a very small window), spilling the largest results first. The per-turn target is soft: results below 6 KiB, already-spilled previews and artifact pages are not reduced, so a turn can stay above it. The budgets follow the model serving each turn, including a routing light model or a fallback candidate, and the same window drives mid-turn context compaction and trimming. The pre-turn proactive check still uses the agent's window before routing, and the post-turn compaction keeps the agent's own window because the session outlives the turn. The per-turn budget counts only the tool results the turn still carries, so compaction or eviction frees it. `read_file` is not spilled by the per-result budget, pages the original file within the budget, and deduplicates identical unchanged reads; the per-turn aggregate can still force a regular-file page into an artifact. Tool-result spill artifacts are content-addressed (streaming exec `exec_*.log` spills are not), and their notices include exact byte offsets and a safe page size.
- Exec now asks the originating user to approve commands the AST risk classifier cannot resolve. The new `tools.exec.unknown_command_policy` accepts `ask` (default), `allow` and `block`; `ask` sends a token-bound prompt to the requester and denies on timeout (`tools.exec.approval_timeout_seconds`, default 300), a missing channel or an automated sender. A bare `approve` or `deny` answers the single pending request, so the token is only needed when several are pending. Known commands above `risk_threshold` stay blocked and approval does not raise the threshold.
- Exec on Unix now treats the AST risk classifier as the single source of truth for command danger. The default deny set only covers shell constructs the AST cannot inspect (command substitution, pipe-to-shell, shell heredocs) and reads them from the parse, so quoted text such as `echo '$(date)'` and arithmetic `$((1+2))` no longer match; text patterns remain the fallback for commands that do not parse. Command patterns such as `sudo`, `chmod`, `git push` and `rm -rf` now follow `risk_threshold`. Windows keeps the equivalent generic command patterns in its Windows-only regex floor because the classifier is POSIX-only.
- The exec tool description is about 40% shorter and renders the OS and shell in its first line. Windows gets PowerShell-specific chaining guidance and omits the Unix-only trailing-`&`, `nohup`, `setsid` and `disown` notes, so the model is not taught commands the platform rejects.
- Exec (Unix): a trailing `&` now starts a tracked background session instead of leaving an untracked process whose output pipe is closed. A foreground command that times out now points the model at `background=true` for servers, daemons, and watch processes. Other detaching forms — an inner `&` (`a & b`, `a & # comment`) and `nohup`/`setsid`/`disown` in a foreground run — are rejected with guidance to use `background=true`, so no process escapes session tracking.
- Background sessions now keep only a 100 KB rolling window in memory; the complete stream spills to an artifact (up to 5,000,000 bytes) as soon as the window overflows. `poll`, `wait`, `read` and `kill` return `artifactPath`/`artifactCapped`, so earlier output stays readable without 1 MB of RAM per session.
- A background run without `notify=true` now says that no completion message will be sent and points at `wait`/`poll`/`read`/`kill`, so the model no longer assumes it will be woken when a bounded job ends.
- Foreground results now include an `exitNote` for well-known non-error statuses: `grep`/`rg` exit 1 (no matches), `diff` exit 1 (files differ), `test`/`[` exit 1 (false) and `git` exit 1 (often normal). This avoids turns spent investigating expected results.
- The exec guard now parses a command once and shares the AST for quoted-heredoc stripping, canonical deny forms, workspace validation and risk classification. Fixed rewrites such as `$IFS` use a normalized risk parse, so an obfuscated command name cannot fall back to an allowed unknown.

### Removed

- The separate MCP tool-discovery engines are gone: `tool_search_tool_regex` and the `tools.mcp.discovery.use_bm25` / `use_regex` switches are removed. Discovery now always exposes the BM25 search tool as `tool_search` whenever `tools.mcp.discovery.enabled` is true; existing `use_bm25` / `use_regex` config keys and their `PICOCLAW_TOOLS_DISCOVERY_USE_*` environment variables are ignored.
- `tools.max_inline_result_chars` and `PICOCLAW_TOOLS_MAX_INLINE_RESULT_CHARS` are gone. The per-result budget now always follows the model's declared context window (4–64 KiB, with the historical 16 KiB fallback when it is undeclared), so a result no longer spills early because of a lower configured ceiling. Existing config keys are ignored, and artifact persistence can no longer be disabled from the config.

### Fixed

- The `message` and `reaction` tools no longer pair a channel with the current conversation's chat ID on another transport. A call with a `channel` other than the current one now needs an explicit `chat_id` and fails with `chat_id is required when targeting channel "<channel>" from a different conversation`; before, the foreign ID reached the platform and failed with a confusing `invalid chat ID`, or silently fell back to the default target on webhook channels. `reaction` also defaults `message_id` to the inbound message only inside the current conversation.
- Plugin `turn_completed` hooks now run before plugin MCP servers close. A one-shot `picoclaw agent -m "..."` turn previously lost its final capture hook with `MCP tool returned an error`, so memory writes from Mem0, Honcho, Hindsight and Supermemory plugins could be missing after every CLI call.
- The Web UI now opens assistant image attachments in an in-app viewer instead of navigating to the temporary `/pico/media/...` URL. The media file expires with `tools.media_cleanup` (30 minutes by default) and the in-memory mapping is recreated on a gateway reload or restart, so the cached thumbnail stayed visible while opening its URL in a new tab returned 404.
- Telegram now applies the group trigger filter before downloading attachments, so media posted in a group without addressing the bot is never fetched. This avoids wasted bandwidth and disk, and prevents the bot from pulling attachments it was never meant to process.
- `pico_client` no longer forwards the remote agent's tool cards (`tool_calls`, `tool_result`, `tool_feedback`) into the local agent loop as if they were user messages. This also prevents the live exec output updates from being replayed as inbound turns.
- A tool call denied by the turn profile, a hook, an approval request or a per-turn cap now goes through loop detection. The first denial tells the model the action will not succeed if retried and what would unblock it; a second denial of the same tool stops the turn with the last denial reason and the unblock step in the final response. A successful call of the same tool clears the count, and denied calls do not use the failure thresholds.
- Configs written before the MCP discovery consolidation now load again: `tools.mcp.discovery.use_bm25` and `use_regex` are accepted as removed keys instead of failing the unknown-field check.
- Existing configs that still contain the removed `tools.web.sogou` or `tools.web.duckduckgo` blocks now load again instead of failing the unknown-field check and preventing the gateway from starting after the Keenable/Firecrawl migration.

### Security

- The `self` configuration snapshot now redacts `channel_list.*.allow_from` entries and `channel_list.*.reasoning_channel_id`, so the model no longer reads the user and chat IDs configured on channels. The `*` wildcard and an empty list stay visible. Identifiers inside channel-specific `settings` (for example Discord `channel_ids`) are not covered.
- Provider responses and transport errors can echo the credentials used for a request. Log messages and every structured field, runtime event payloads, outbound chat messages and media captions, streaming updates, and provider error bodies now pass through a shared redaction layer: configured `.security.yml` values plus well-known token formats, credential assignments, auth headers and URL credentials are replaced with `[FILTERED]`.
- Exec hardline now also blocks recursive deletion of `/etc`, `/usr`, `/home`, `/root` and the other top-level system directories, plus `kill -1` and `kill -9 1`; these commands are always rejected.
- `tools.exec.custom_allow_patterns` is now anchored to the full command and exempts only the default regex deny set. Commands the AST risk classifier rejects must be allowed by raising `risk_threshold`; `custom_allow_patterns` no longer bypasses the risk layer.
- Exec hardline and custom deny matching now normalizes `$IFS`/`${IFS}`, ANSI-C `$'...'` quoting, backslash-newline continuations and AST-resolved quote splicing, so obfuscated critical commands such as `r''m -rf /` or `rm${IFS}-rf${IFS}/` cannot bypass the floor when the risk classifier is disabled.
- Exec (Unix) workspace restriction now validates the constructs the absolute-path regex cannot see: `~`/`$HOME` expansion, bare `..` in `cd`/`pushd`/`-C` targets, `cd`/`pushd` changes (including symlink escapes), dynamic redirection targets, and nested scripts reached through `sh -c`, heredocs, `exec` and `find -exec`. `env -C`, `eval` and `trap` are rejected under workspace restriction; assignments or unsets of `HOME`, `PWD`, `OLDPWD` and `CDPATH` are rejected, and `file:` URIs are rejected fail-closed. `cd -`, bare `cd` and dynamic `cd` targets are rejected when they cannot be validated statically. Relative operands are resolved against every directory the command entered, so a chained `cd`, a relative operand such as `cd sub; cat link/secret.txt`, or a bare filename that resolves to an outside-pointing symlink under the new directory is also rejected. This is a static best-effort layer; OS isolation remains the hard boundary for untrusted workloads.
- Exec (Unix) workspace restriction resolves backslash escapes before checking paths, so `cat \/etc/passwd` is rejected like `cat /etc/passwd`, and it now follows the command strings of `flock -c`, `runuser -c` and `capsh --` instead of treating them as one operand. A working directory that cannot be resolved blocks the command instead of skipping the workspace check.
- `install` and `mkswap` are classified by the risk table; they were unclassified and therefore allowed.
- Exec now has a self-protection hardline floor: it refuses to kill the PicoClaw process or service, delete the state directory (`~/.picoclaw`, `$HOME/.picoclaw`, `$PICOCLAW_HOME` or the resolved `PICOCLAW_HOME`), or delete the running executable, even when default deny patterns are disabled or a broad custom allow rule is configured.
- Exec (Unix) now parses commands with an AST-based risk classifier before execution and blocks commands above `tools.exec.risk_threshold` (default `medium`). It catches variable indirection and quoting that the regex deny list cannot resolve, parses literal `sh -c` scripts recursively, and inspects common wrapper commands. Known commands keep their low/medium/high/critical base level, argument modifiers cover the destructive verbs of `rm`, `git`, `systemctl`, `service`, the disk tools, the container tools, `find`, `kill` and the AWS CLI, and commands not in the table are unknown. It is part of the built-in guard set and is disabled with `enable_deny_patterns: false`.
- Exec (Unix) now recognizes `runuser`, `setpriv`, `capsh`, `machinectl`, `lxc`, `incus`, `busybox`, `flock`, `chrt` and `taskset` as wrappers, so the command they launch is classified; `runuser -c` and `flock -c` command strings are parsed as scripts.
- Exec on Windows now blocks PowerShell and Windows management commands that recursively delete data, wipe or reformat disks, delete shadow copies, change boot configuration, delete registry keys, grant Everyone access, download and execute code, or force-kill processes, in addition to the existing encoding-obfuscation patterns.
- Exec child processes now receive a sanitized environment instead of inheriting every PicoClaw process variable. Only safe variables (PATH, HOME, locale, proxies, and similar) are inherited; `tools.exec.env_allowlist` extends that set and `tools.exec.env_set` injects fixed values. Workflows that relied on inherited credentials must allowlist the variable name or set the value explicitly. Per-command values use an inline `FOO=bar command` assignment, which the guard can inspect.

### Changed

- The exec tool strips ANSI escape sequences (colors, cursor movement, OSC/DCS/APC strings) from foreground and background output as it is read. Stripping happens in place before truncation and spilling, so escape bytes neither consume the output budget nor reach the model or an artifact.

### Fixed

- The exec tool accepts a call that supplies only `command`: `action` defaults to `run`, so models that omit the action no longer fail argument validation. Session actions still require an explicit `action`.
- The exec tool schema now declares `background` and `pty` as booleans, matching their documentation and the values the tool already accepted; string `"true"`/`"false"` arguments are still tolerated for models that emit the previous form.
- Background `spawn` no longer drops requests above `agents.defaults.subturn.max_concurrent`: the tool reserves a concurrency slot before acknowledging, and CLI one-shot turns join their spawned children before answering.

### Changed

- The opt-in gateway config watcher now polls every 60 seconds instead of every 2 seconds (still scaled by `power.poll_interval_multiplier`), reducing its idle wake-ups from 43,200 to 1,440 per day when hot reload is enabled.

## [0.5.1] - 2026-10-18

### Added

- Configurable head+tail truncation for oversized tool output: `tools.exec.max_output_chars` (default 50,000), `tools.read_file.max_lines` (default 2,000) and `tools.read_file.max_line_length` (default 2,000), plus a 40/60 head+tail window for `web_fetch` and MCP text results.
- Large tool results above `tools.max_inline_result_chars` (default 16,384) are spilled to `<workspace>/.artifacts/` with a bounded inline preview; recognized `web_fetch` and MCP JSON envelopes are rewritten as pageable text.
- `/compact [focus]` command to compact the current session on demand, with an optional priority hint for the summarizer.
- Cron tool `run` action to execute a job immediately without changing its schedule, and hot-reload of `cron/jobs.json` while the gateway is running.
- `opencode-go` provider with per-model-family routing across OpenAI Chat Completions, OpenAI Responses, Anthropic Messages and Google Gemini endpoints.
- `picoclaw plugin` CLI with `list`, `show`, `add`, `remove`, `enable`, `disable`, `edit`, `validate`, `init` and `test`, plus `plugins.Validate` for package linting.
- BytePlus (`byteplus`) as an OpenAI-compatible provider, including `thinking_level: "off"` support.
- Additive tool-definition injection in `before_llm` plugin hooks.
- Configurable per-stream message-bus backpressure budgets, including the audio chunk stream, and `HealthCheckWithThreshold` for readiness checks.
- Runtime memory tuning via `PICOCLAW_MEMORY_LIMIT_MB` and `PICOCLAW_GOGC`, with transient heap release after large media payloads.

### Changed

- Default SubTurns per parent turn lowered from 5 to 3 to reduce memory use on low-RAM devices; set `agents.defaults.subturn.max_concurrent` to restore 5. Values above 32 are clamped to 32.
- Per-model `rpm` is now enforced for single-candidate calls and configured streaming and image-model candidates, not only inside the fallback chain. Existing configs that set `rpm` on a model without fallbacks are now throttled; waits of one second or more are logged.
- Cron: a job no longer runs concurrently with itself. A scheduled occurrence that falls due while the previous run of the same job is still executing is skipped while the schedule still advances.
- Cron `cron_expr` schedules honor the process time zone (`TZ`); the agent prompt now shows the zone, and the docs explain that there is no per-job time zone.
- Tool feedback is merged per LLM response on channels that cannot edit messages, so repeated tool updates do not flood the chat.
- Vision: inline images are downscaled, EXIF orientation is baked in, and pixel/size limits are enforced before decoding; image generation streams decoded images to disk.
- Providers stream JSON request bodies instead of buffering them.
- Seahorse bounds its SQLite connection pool, applies pragmas to every connection and moves temporary storage to disk; MCP server startup concurrency is bounded and isolation preflight is cached per configuration generation.
- Media cleanup uses an idle-based TTL and rejects invalid cleanup policies.
- Documentation restructured with a new landing page and Web UI guide, reorganized navigation and dedicated tool pages; README sections trimmed.
- Updated dependencies, including `openai-go` v3.77.0, `anthropic-sdk-go`, `slack-go` v0.30.1, `copilot-sdk` v1.0.19, `aws-sdk-go-v2` v1.47.3, Lark SDK v3.12.0, Pion RTP v1.10.5, `golang.org/x/net` v0.61.0, `golang.org/x/sync` v0.24.0 and `golang.org/x/oauth2` v0.37.0, plus frontend dependencies.
- Documented that round-robin load balancing is applied when a model is resolved (agent startup or `/model` switch), not per request.

### Removed

- Unused channel settings fields (`discord.settings.mention_only`, `onebot.settings.group_trigger_prefix`, `pico.settings.write_timeout`); group triggering is configured through `group_trigger`.
- Android section from the documentation and Android library builds from CI.
- `ROADMAP.md` and its dangling references.

### Fixed

- Gateway hot-reload: changed channels no longer lose their worker, the config race is fixed and the watcher is repaired.
- Agent routing now scores real history and media and hardens attachment detection; the self-evolution runtime is aligned with the documented spec.
- Agent surfaces token-limit truncation instead of a generic empty response, clarifies compaction feedback and releases inbound media after the consuming turn completes.
- Cron: one-time jobs that expired while the service was down are finalized, due jobs run concurrently, recurring runs are anchored to the scheduled time to avoid drift, `wakeChan` is buffered, `ListJobs`/`EnableJob` return deep copies, the job handler is read under lock, and Pico jobs are scoped to the channel instead of a single chat.
- MCP: case-only server names stay distinct in tool identifiers, discovery TTL advances once per turn, the closed flag is set under lock to drain in-flight calls, and large-text artifacts are bounded.
- Plugin hooks: the `turn_completed` alias is honored for process hooks, hooks are closed outside the manager lock, the effective observer timeout is logged, a `respond` hook that bypasses approval for registered tools logs a warning, hook text is truncated safely and the plugin MCP hook turn cache is bounded.
- Plugins: `read_resource` is exposed for references-only plugins.
- Seahorse and media: the session cursor is drained before per-session queries, fallback summaries truncate without splitting UTF-8 runes, and DeltaChat/Weixin subprocesses are routed through isolation.
- Isolation: absolute path arguments are exposed read-only.
- Security: writes to sensitive files are protected; filesystem reads block case variants of protected paths, resolved credential symlink targets and Windows extended drive paths; large tool-result artifacts are documented as unfiltered.
- Providers: a model written with a leading slash (for example `/gpt-4o`) resolves to the default provider instead of failing with `unknown protocol ""`; streamed JSON request bodies are replayable; serialization context is preserved on JSON encoding errors; the encoder goroutine stops when request build fails; image generation caps the provider error body kept in messages.
- Web search: oversized responses return an explicit error, SearXNG decoding is bounded, and upstream error bodies are truncated.
- Channels: Telegram retries media downloads and reports failed attachments instead of dropping them; QQ auth is restored with a pinned botgo fork; Weixin treats only `ret=-2` as a final failure, reserves reply slots for the final answer and does not retry API-rejected messages.
- Heartbeat: synchronous responses are delivered, state is reloaded before resolving the last channel, startup is only announced when enabled and the first-run timer is canceled on service stop.
- Events: the `Crash` panic policy is honored and recovered panics are counted; `bus.message.dropped` is documented.
- Netbind: partial listener binds are reported instead of silently dropping an IP family.
- Web UI: cron run sessions no longer shadow Pico chats in the session list.
- Installer: the latest release tag is resolved from the redirect.
- Frontend: vulnerable transitive dependencies are patched.
- Config migration preserves the default `tools.max_inline_result_chars` for migrated configs.
- Providers guide: the Z.AI Coding Plan provider id is `zai`, not `zai-coding`.

## [0.5.0] - 2026-10-11

### Added

- Agent Plugins 1.0.0 support, including MCP-backed lifecycle hooks and OAuth login for MCP servers.
- Filesystem search tool (`search_files`).
- Image generation tool, including OpenRouter generation support.
- Voice mode command with synthesized final chat replies.
- Session-scoped todo planning tool with enforced single `in_progress` task.
- Conversation forks and history labels in the Web UI.
- Cross-platform Web UI installers.
- macOS Seatbelt isolation backend.
- Configurable automatic session pruning with DB size, age and count guards.
- Repeated tool-call loop detection.
- Bounded log rotation via gateway log size/backup settings.
- Configurable low-power profile.
- Opt-in custom channel build tags and optional Seahorse in custom builds.
- `/list plugins` command and a readable `/subagents` task tree.
- Summarization and compaction reporting on channels.
- Pruning of old tool results before context compression.
- Five parallel turns by default.
- Protection of workspace secret files from filesystem reads.

### Changed

- Exec tool: improved shell guidance, per-run timeout support and float64-only timeout argument.
- Renamed protected read files.
- Refactored cron enable/disable commands and dropped the unused payload kind field.
- Consolidated shared helpers for paths, strings, MIME extension mapping and inline content sanitization.
- Indexed `message_parts` by `message_id` for faster lookups.
- Lowered the recommended session prune `max_db_size_mb` to 128.
- DeltaChat channel: safer credentials handling, more configuration options and improved documentation.
- Bumped Go to 1.27.2 and `golang.org/x/net` to v0.60.0.

### Removed

- `/btw` side-question command.
- Compatibility facades, tool path forwarding wrappers and unused CLI version wrappers.
- DeltaChat config keys `password`, `imap_server`, `imap_port`, `smtp_server`, `smtp_port`; `invite_link` was renamed to `join_invite_link`.

### Fixed

- SeaHorse: delete `messages_fts` rows by rowid to avoid O(n^2) clears, batch-load message parts in `GetMessages`, apply `busy_timeout` to every connection and avoid needless `VACUUM`s.
- Session pruning: keep session config on save, never age-prune on an untrustworthy clock, always keep the most recently active session, and prune every agent's session store.
- Agent: invalidate prompt cache when daily notes change, serialize concurrent daily-note appends, and make SeaHorse `Close` wait for the prune loop.
- Isolation: probe optional bubblewrap (`bwrap`) namespaces so the sandbox still works when optional namespaces are unavailable.
- Channel manager: fix a send-on-closed-channel race.
- HTTP server: do not exit the process on a shared HTTP server error.
- Agent: omit the cron tool from scheduled turns.
- Commands: correct `/model` list behavior.
- Plugins: secure plugin data directories and escape plugin hook context.
- Web UI: paginate long chat history and constrain the fallback chain dialog.
- Frontend: override the vulnerable `lodash-es` dependency.
- Providers: support `openai-go` v3.70.0.
- SubTurn: remove send-on-closed-channel race and finish turns gracefully on natural completion.
- Cron: allow clearing a scheduled command without confirmation and mark jobs skipped when no handler is configured.
- Search tool: stop directory traversal, skip special files before opening and paginate only displayed results.
- Agent: preserve loop-detection warnings and allow status polling.
- Providers: canonicalize the Keenable API header.
- Steering: inject post-response messages only once and let steering interrupt critical loop termination.
- Tools: route `AsyncExecutor` tools through `ExecuteAsync`, allow `timeout=0` on background exec runs, and avoid logging tool argument values and guard media store reads.
- Plugins: omit the plugin usage hint without a resource tool, reject package FIFOs before opening, restrict resource reads and MCP header env expansion, and hide plugin host paths from skill prompts.
- Image/voice: pin downloads to public IP addresses, scale response limits with media size and synchronize TTS provider reload.
- MCP: limit inherited stdio environment, allow OAuth store loading on Windows and accept case-insensitive localhost endpoints.
- Authentication: use configured scopes when refreshing OAuth tokens and adapt the Copilot provider to SDK v1.
- Updater: use fork releases for self-update and select the matching arch asset.

[0.5.1]: https://github.com/afjcjsbx/picoclaw/compare/v0.5.0...v0.5.1
[0.5.0]: https://github.com/afjcjsbx/picoclaw/compare/v0.4.0...v0.5.0
