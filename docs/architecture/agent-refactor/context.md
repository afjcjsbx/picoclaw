---
description: "This document makes explicit the boundaries of context management in the agent loop."
---
# Context

## What this document covers

This document makes explicit the boundaries of context management in the agent loop:

- what fills the context window and how space is divided
- what is stored in session history vs. built at request time
- when and how context compression happens
- how token budgets are estimated

These are existing concepts. This document clarifies their boundaries rather than introducing new ones.

---

## Context window regions

The context window is the model's total input capacity. Four regions fill it:

| Region | Assembled by | Stored in session? |
|---|---|---|
| System prompt | `BuildMessages()` — static + dynamic parts | No |
| Summary | `SetSummary()` stores it; `BuildMessages()` injects it | Separate from history |
| Session history | User / assistant / tool messages | Yes |
| Tool definitions | Provider adapter injects at call time | No |

`MaxTokens` (the output generation limit) must also be reserved from the total budget.

The available space for history is therefore:

```
history_budget = ContextWindow - system_prompt - summary - tool_definitions - MaxTokens
```

---

## ContextWindow vs MaxTokens

These serve different purposes:

- **MaxTokens** — maximum tokens the LLM may generate in one response. Sent as the `max_tokens` request parameter.
- **ContextWindow** — the model's total input context capacity.

These were previously set to the same value, which caused the summarization threshold to fire either far too early (at the default 32K) or not at all (when a user raised `max_tokens`).

Current default when not explicitly configured: `ContextWindow = MaxTokens * 4`.

---

## Session history

Session history stores only conversation messages:

- `user` — user input
- `assistant` — LLM response (may include `ToolCalls`)
- `tool` — tool execution results

Session history does **not** contain:

- System prompts — assembled at request time by `BuildMessages`
- Summary content — stored separately via `SetSummary`, injected by `BuildMessages`

This distinction matters: any code that operates on session history — compression, boundary detection, token estimation — must not assume a system message is present.

---

## Tool-result budgets

Tool results are part of session history, but they are bounded before they enter it. The budget is derived from the context window of the model serving the turn, not only from the agent's primary model.

- **Per-result budget.** `clamp(context_window * 3/8, 4 KiB, 64 KiB)`. The `3/8` converts 15% of the window to runes at the tokenizer's 2.5 runes/token estimate. An undeclared `context_window` keeps the historical 16 KiB budget; the `max_tokens * 4` fallback is not used for this budget. Results above it are replaced by a bounded head+tail preview and an artifact.
- **Per-turn aggregate.** `clamp(context_window * 3/4, 16 KiB, 128 KiB)`, i.e. 30% of the declared window in token-equivalent runes. The floors are capped at half of the window, so a very small window can have smaller floors. It applies only when `context_window` is declared. It is a **soft target**: when a batch exceeds it, the largest results are reduced to previews first; results below 6 KiB, already-spilled previews and pages read from an artifact are not reduced, so a turn can remain above the target. It counts the tool results the turn still carries, so compaction or eviction frees budget.
- **`read_file` and `search_files` paging.** `read_file` pages the original file and is never spilled by the per-result or per-turn budget. Its page budget is a byte cap derived from the effective inline budget, minus a header reserve (up to 512 bytes, at most a quarter of a small budget), with `tools.read_file.max_read_file_size` as the hard upper bound. `search_files` content results are self-paged too: their output cap follows the effective inline budget and pagination uses `offset`. Neither tool creates a spill artifact, including when it reads a spill artifact back.
- **Artifact naming and reads.** Artifacts written by the tool layer (result normalization and MCP text artifacts) and by context eviction are content-addressed (`<tool>_<16-hex-sha256>.txt`, `tool_result_<16-hex-sha256>.txt`, `tool_args_<16-hex-sha256>.json`); identical bytes reuse the file and refresh its retention mtime. The streaming exec spill (`exec_*.log`, with `<tmp>/picoclaw-artifacts/tool` as fallback) is not content-addressed, because the file is created while the command runs. `read_file` deduplicates identical reads of the same file version: the first repeat returns an "unchanged" stub and the second is blocked. The cache is bounded to 32 entries per read mode (the default auto tool holds up to 64), expires lazily after two minutes, and stores no content. Compaction, eviction, trimming, `/compact`, `/clear` and the post-turn compaction forget the session's entries.

The budgets follow the model that actually serves the turn. The initial routing choice (including the light model), image routing, a hook-selected model and a successful fallback candidate update the context window, the `MaxTokens` reserve, the per-result and per-turn budgets. Mid-turn threshold compaction and head/tail protection use the active model's window. Two paths deliberately keep the agent's configured window:

- the pre-turn proactive budget check runs before routing has selected a model, so it uses `agent.ContextWindow`/`agent.MaxTokens`;
- the post-turn compaction sizes to `usableContextTokens(agent)` and the agent's protection, because the session it reshapes outlives the turn.

---

## Turn

A **Turn** is one complete cycle:

> user message -> LLM iterations (possibly including tool calls) -> final assistant response

This definition comes from the agent loop design (#1316). In session history, Turn boundaries are identified by `user`-role messages.

Turn is the atomic unit for compression. Cutting inside a Turn can orphan tool-call sequences — an assistant message with `ToolCalls` separated from its corresponding `tool` results. Compressing at Turn boundaries avoids this by construction.

`parseTurnBoundaries(history)` returns the starting index of each Turn.
`findSafeBoundary(history, targetIndex)` snaps a target cut point to the nearest Turn boundary.

---

## Compression paths

Three automatic compression paths exist, in order of preference. A fourth, user-triggered path (`/compact`) is described after them.

### 1. Threshold compaction (synchronous, before every LLM call)

`Pipeline.CompactBeforeLLM` runs before each LLM call of a turn, so it covers both the start of a turn and the middle of a tool loop. It only runs for turns with history and `EnableSummary` (not heartbeat, background or sub-turns).

It estimates the prompt about to be sent (`exec.messages` plus tool definitions) and compares it with `summarize_token_percent` of the serving model's usable window, i.e. `(exec.contextWindow - exec.maxTokens) * summarize_token_percent / 100`. For the same model, the soft threshold sits at or below the hard budget. The separate pre-turn proactive budget check below still uses the agent's configured window, because it runs before routing selects the model. Message count is not a trigger (`summarize_message_threshold` is deprecated and ignored). The agent's configured value is the one reported as `SummarizeAtTokens` in `/context` and the UI; mid-turn, `CompactBeforeLLM` uses the active model's value.

When the provider reported `prompt_tokens` on an earlier call in the session, the prompt size comes from the session's [usage anchor](#usage-anchor-provider-reported-prompt-size) plus the messages appended since, not from the full heuristic. The heuristic remains the fallback: first call of a session, a changed model, a rebuilt prompt, or a report that cannot describe the full prompt.

When the threshold is reached it calls `ContextManager.Compact` with `Reason: ContextCompressReasonThreshold`, **blocking the turn** until it returns. If the session changed, it re-reads history and summary through `Assemble` and rebuilds `exec.messages` around the active turn (the same rebuild as the context-error retry, via `reassembleActiveTurn`; the active turn's messages are never dropped). The turn then carries on from the compacted context. `ErrNothingToCompact` means nothing changed and the prompt is kept. Compaction is best effort: any failure leaves the prompt as is, and the hard checks below remain the safety net.

Before falling back to that blocking path, `CompactBeforeLLM` asks an optional `CompactionPreparer` (implemented by the legacy manager) for a prepared summary:
- The manager starts at most one background pass when the prompt is in the band below the threshold (12% by default). The pass is triggered at turn end and before tool batches; it summarizes a snapshot without mutating the live session, summary, health state or failure cooldowns.
- A ready summary is spliced only if the covered message prefix (role, content, tool calls/results, media), baseline summary and head-protection boundary still match. Newer messages remain in the tail. Mismatches discard the prepared entry.
- If the pass is still running and the next request plus output reserve still fits the context window, compaction is deferred and the request goes out uncompressed. If the request no longer fits, the pass is canceled and the synchronous path runs.
- `prepare_compaction` (default `true`) controls background preparation for the legacy manager.

- **legacy**: compaction runs synchronously on the turn's context, so a hard abort cancels it and a canceled summarization is never applied. It works in this order, stopping at the first step that changes the session:
  1. `summarizeSession` summarizes the **middle** between the protected head and tail. The cut point is a Turn boundary (`findSafeBoundary`), so the active turn stays whole. The head is kept verbatim (see [Head and tail protection](#head-and-tail-protection-legacy)); the tail is selected by token budget and message/user-message floors, not by a fixed four-message count. Completed Turns are rendered with their assistant tool calls and tool results, so the checkpoint keeps the files, commands, and errors the tools produced.

  2. `summarizeActiveTurn` summarizes the **middle of the active turn**. The turn's opening user message and its newest two tool rounds (an assistant message plus its tool results, never split) stay verbatim; the rounds in between, with their tool calls and bounded tool outputs, are folded into the session summary on top of the existing one. The newest round is never summarized because the model has not seen its results yet. It is skipped when the middle would reclaim less than a tenth of the threshold, so an LLM call is never spent on a few hundred tokens.
  3. Old tool outputs are archived (`pruneSessionToolResults`) when neither step applies. The configurable head/tail bounds replace the fixed four-message tail. Each evicted result points at the tool's existing spill artifact when it has one, or is written under `<workspace>/.artifacts/evicted`; it is then replaced by a per-tool stub that names the command/path/query, the size and the file. `read_file` and `search_files` are source-backed: their results are replaced by a stub that names the file or search to re-run instead of archiving the line-numbered text. Identical outputs share one archive: the newest archived copy (or its content-addressed path) stays canonical, and older copies point at it. A copy still in the protected tail is not used as a dedupe target because it may be summarized later. Oversized historical tool-call arguments outside the protected region are archived and replaced by a compact, valid JSON object with a recovery pointer. If the protected tail itself exceeds `tail_token_budget`, its old tool outputs are archived too, as far as pruning can help: only tool results large enough to be prune candidates are evicted, so a tail made of user/assistant messages can stay above the budget. The head is never touched. If no archive can be written (empty workspace, write failure, or a stub that would not be shorter), the old placeholder is used.

  `CompactBeforeLLM` chains up to three passes per LLM call, so one call can both summarize earlier Turns and the turn's own middle. The turn then continues with the kept rounds, the summary in the system prompt, and its original user message first. The post-turn `Compact(summarize)` is a no-op for legacy: the work moved here, and being synchronous it can no longer race with messages appended while the summary is generated. Instead, legacy `Finalize` and the tool-delivery finalize path start the background prepared pass at turn end when `prepare_compaction` is enabled.

  Automatic threshold compaction is throttled per session. A failed attempt (an error or no progress) arms an escalating cooldown (1m, 5m, then 15m). Two consecutive attempts that leave the prompt at or above the threshold disable automatic threshold compaction for that session. Manual `/compact` bypasses both and resets the state; `/clear` and a naturally below-threshold prompt also clear it. The state is scoped to the turn that produced it: the first threshold check of a new turn clears the cooldown and the breaker, because the previous turn's protected tail is ordinary history by then and can be summarized. The turn ID is the signal, so compaction shrinking the active-turn message count within one turn does not reset the state. A successful hard-budget recovery clears only the failure cooldown, leaving the ineffective breaker for the next threshold measurement. The proactive and context-error retry paths bypass the throttle because they are the hard safety net.
- **seahorse**: unchanged policy. A leaf compaction pass runs through `Engine.Compact`; if it creates no summary, `ErrNothingToCompact` is returned. Seahorse still compacts after the turn as before.

#### Head and tail protection (legacy)

The legacy manager never summarizes the first configured messages or the newest tail. The policy is resolved per agent at construction time from `agents.defaults`, and mid-turn compaction re-resolves it for the serving model's window:

| Key | Default | Meaning |
|---|---|---|
| `protect_first_n` | `1` | Leading conversation messages kept verbatim (system prompt excluded). `0` disables. |
| `protect_last_n` | `4` | Minimum trailing messages kept verbatim. The token budget can keep more. `0` disables the count floor. |
| `min_tail_user_messages` | `1` | Minimum real `user` messages guaranteed in the tail. `0` disables. |
| `tail_token_budget` | auto | Tokens walked backwards from the newest message. Auto is 10% of the serving model's usable window (`exec.contextWindow - exec.maxTokens`) for mid-turn compaction; the post-turn pass resolves it against the agent's window. Clamped to 2,000-32,000 and to half the window. `0` disables the token budget. |

The tail is the union of the three minimums: the manager walks backwards accumulating `estimateMessageTokensForProvider` until the token budget is met, then keeps extending until the user-message guarantee is met. `protect_last_n` is a floor, not a cap. The resulting cut is snapped back to the nearest Turn boundary so a tool-call sequence is never split; the protected head is aligned forward over tool results for the same reason. When the only safe Turn boundary is later than the token/message target, the cut follows that boundary, so the kept tail can be shorter than the configured floor.

The tail is resolved against the full history, then capped at the active-turn boundary. A long active turn therefore does not cause older turns to be over-protected just because they fall inside the last N messages: the active turn is already protected whole.

The same bounds drive tool-output pruning: mid-turn with the active model's bounds, and the post-turn pass with the agent's bounds. Outputs outside the head and tail are archived under `<workspace>/.artifacts/evicted/` and replaced by a stub pointing at the file. If the protected tail itself exceeds `tail_token_budget`, its old tool outputs are archived too, as far as pruning can help: the tail may stay above the budget when it is made of user/assistant messages or of results too small to be prune candidates. The head is never touched. This keeps one huge tool result from making `forceCompression` drop half the conversation.

Emergency compression (`forceCompression`) keeps the protected head and the newest half where possible, dropping the middle; it falls back to dropping the head only when there is no room for a middle.

The summary is stored via `SetSummary`; `BuildMessages` injects it into the system prompt.

Legacy checkpoints use a fixed structure (`Goal`, `Constraints & Preferences`, `Progress`, `Key Decisions`, `Relevant Files`, `Commands and Tool Results`, `Errors`, `Next Steps`, `Critical Context`). A multi-batch compaction feeds each batch the checkpoint produced by the previous one, so the summary is rewritten iteratively instead of being restarted. The checkpoint is capped at `min(ContextWindow / 20, 12_000)` tokens (and never above the agent's own `MaxTokens`); an auxiliary compaction model can lower the request budget further, while stored text remains bounded by the agent's checkpoint cap in case a provider ignores `max_tokens`. Credential-looking values are redacted before rendering and again before storing, including in the deterministic fallback used when the summarizer call fails.

Summarization requests (legacy and seahorse) retry transient failures (rate limits, 5xx, timeouts, network errors: the `transientLLMRetryReason` classification the main loop uses) with the same `max_llm_retries` and `llm_retry_backoff_secs` backoff, and stop waiting when the turn is canceled. Other failures are not retried this way: legacy keeps its short retries and then falls back to a structured, redacted transcript checkpoint, and a failed seahorse pass leaves the turn to continue uncompacted.

### 2. Proactive budget check

`isOverContextBudget` runs before each LLM call.

Uses the full budget formula: `message_tokens + tool_def_tokens + MaxTokens > ContextWindow`. If over budget, triggers `forceCompression` and rebuilds messages before calling the LLM. The proactive path uses the same least-destructive recovery as the reactive one, so it can also prune and summarize (including a summarizer LLM call) before dropping turns.

This prevents wasted (and billed) LLM calls that would otherwise fail with a context-window error.

### 3. Emergency compression (reactive)

`forceCompression` runs from the proactive budget check or when the LLM returns a context-window error despite it. It reduces the context least destructively first, and counts the bounded attempts it makes:

1. `pruneSessionToolResults` applies the same active-turn-aware pruning as threshold compaction: it keeps the turn's newest tool rounds verbatim and keeps the turn's persisted-message record in sync with the session, so the retry rebuild and later summarization see the same active-turn boundary. It archives old tool outputs and replaces them with per-tool stubs; no LLM call and no message loss.
2. `summarizeSession` summarizes earlier Turns at a Turn boundary.
3. `summarizeActiveTurn` summarizes the middle of the Turn in progress, keeping its opening user message and newest tool rounds.
4. Only when neither summarization can make progress does it drop turns. Before dropping, it writes the full pre-compression transcript to `<workspace>/.artifacts/context/session_overflow_*.json` and puts that path in the session summary. If the archive cannot be written, it refuses to drop and leaves the transcript intact. Cancellation is re-checked immediately before each mutation. A failed summary write also keeps the transcript, and a failed history write rolls the summary back, so the archive pointer cannot outlive a drop that never happened, and the summary cannot announce one. It then keeps the protected head and the newest ~50% of Turns where possible, dropping the middle rather than the opening instruction. The cut is capped at the active-turn boundary so older history is dropped instead of splitting the turn in progress. If there is no room for a middle it drops the head. If the history is a single Turn with no safe split point (e.g. one user message followed by a massive tool response), it falls back to keeping only the most recent user message — breaking Turn atomicity as a last resort to avoid a context-exceeded loop.

The summary note (not a history message) records how many messages were dropped and where the original transcript was archived, so `BuildMessages` can include it in the next system prompt and the model can read the archive with `read_file`.

This is the fallback for when the token estimate undershoots reality. The `agent.context.compress` event carries `summarized_messages`, `attempts`, `fallback`, and `archived_path` alongside the existing drop/remaining counts.

### 4. Manual compaction (`/compact`)

`/compact [--force] [focus]` calls `ContextManager.Compact` with `Reason: ContextCompressReasonManual`. Unlike the automatic paths it runs synchronously inside the command turn, so the reply can report the outcome. The optional `focus` text travels in `CompactRequest.Instructions` and is added to the summarizer prompts as a priority hint. `--force` sets `CompactRequest.Force`, which makes Seahorse ignore its budget target and run the condensed loop until no further progress is possible.

Manual requests receive a `CompactOutcome` with a reason (`compacted`, `below_target`, `too_short`, `no_candidates`, `in_progress`), before/after history tokens, the target, and created summary counts. When nothing was summarized, the command explains the specific reason and the measured tokens; it suggests `/compact --force` for an already-fitting session instead of replying with a generic "Nothing to compact yet." Other errors are reported as "Failed to compact context: ...".

- **legacy**: runs `summarizeSession` directly, so the cut point, the configurable protected head/tail and the `agent.session.summarize` event match threshold compaction. It takes the same per-session dedup key; if a summarization is already in flight the command fails with "a summarization is already in progress" instead of racing it.
- **seahorse**: calls `Engine.CompactNowWithBudget` by default, or `Engine.CompactNow` with `--force`, which runs one leaf pass followed by the condensed loop synchronously (the automatic path runs the condensed loop in a background goroutine). The fresh tail stays protected. It shares the `condensing` dedup map with the async loop and reports `in_progress` when that slot is busy.

Both implementations leave the automatic prompts unchanged when no focus is given.

---

## Token estimation

Estimation uses a heuristic of ~2.5 characters per token (`chars * 2 / 5`).

`estimateMessageTokens` counts:

- `Content` (rune count, for multibyte correctness)
- `ReasoningContent` (extended thinking / chain-of-thought)
- `ToolCalls` — ID, type, function name, arguments
- `ToolCallID` (tool result metadata)
- Per-message overhead (role label, JSON structure)
- `Media` items — flat per-item token estimate, added directly to the final count (not through the character heuristic, since actual cost depends on resolution and provider-specific image tokenization)

`estimateToolDefsTokens` counts tool definition overhead: name, description, JSON schema of parameters.

These are deliberately heuristic. The proactive check handles the common case; the reactive path catches estimation errors.

### Usage anchor (provider-reported prompt size)

The heuristic is reasonable for prose but undershoots code, JSON, tool output and images, where the real tokenizer can use far more tokens per character. Most providers already report the true prompt size as `prompt_tokens`, which `turnState.AddUsage` exposes as `turnUsage.ContextTokens`. The agent stores that value as a per-session **usage anchor** (`pkg/agent/context_usage_anchor.go`) the first time a call reports it.

- The anchor records the reported `prompt_tokens`, the number of messages in that prompt, a cheap fingerprint of the non-system prefix, the heuristic size of the system/tool envelope, and the heuristic size of the non-system messages.
- On the next `CompactBeforeLLM`, the prompt is estimated as `anchor.prompt_tokens - anchor.overhead_tokens + current_overhead + delta_tokens`, where `delta_tokens` covers only the messages appended after the anchored prompt. The delta carries the session's observed real/heuristic ratio, so a large JSON or code tool result is not counted at prose density.
- The prefix fingerprint only reads roles and sizes (never message content), so validating an anchor over a large history stays cheap. The system message is excluded because its dynamic sections (time, session, summary) change every turn; its size is adjusted separately instead.
- The anchor is ignored, and the full heuristic is used, when there is no report yet, the model changed (different tokenizer), the prompt no longer starts with the anchored messages (compaction, eviction, pruning, steering), or the report is at or below the estimated non-history overhead.
- The store is memory-only, bounded to 64 sessions with LRU eviction, and stores no message content. After a restart the first call per session falls back to the heuristic and rebuilds the anchor from real usage.
- Compaction invalidates the reported prompt baseline (the old prompt no longer describes the stored context) but keeps the observed real/heuristic ratio for seahorse calibration. `/clear` drops the entry entirely.

Seahorse uses the anchor's real/heuristic ratio to calibrate its own heuristic accounting (`ContextTokenReporter.ContextTokens`) and to convert real-token assembly/compaction budgets into its heuristic units. Sessions heavy in code, JSON or images therefore compact at the right time instead of after the heuristic has undershot the window.

`/context` and the usage metadata attached to outbound messages estimate the prompt returned by `ContextManager.Assemble`, not the raw session store. This matters for seahorse: compaction folds old messages into summaries in its SQLite context while the JSONL history stays untouched, so reading the session store directly would keep reporting the pre-compaction size. If assembly fails, the estimate falls back to session history.

---

## Interface boundaries

Context budget functions (`parseTurnBoundaries`, `findSafeBoundary`, `estimateMessageTokens`, `isOverContextBudget`) are **pure functions**. They take `[]providers.Message` and integer parameters. They have no dependency on `AgentLoop` or any other runtime struct.

`BuildMessages` is the sole assembler of the final message array sent to the LLM. Budget functions inform compression decisions but do not construct messages.

`forceCompression` and `summarizeSession` mutate session state (history and summary). `BuildMessages` reads that state to construct context. The flow is:

```
budget check --> compression decision --> mutate session --> BuildMessages reads session --> LLM call
```

---

## Known gaps

These are recognized limitations in the current implementation, documented here for visibility:

- **The newest tool rounds are never summarized.** A turn whose last two rounds alone exceed the threshold stays over it until those rounds age out; the context-error retry remains the safety net. Summarizing a turn needs more than two rounds.

- **Token estimation is heuristic until the provider reports usage.** The usage anchor corrects the prompt size for sessions whose provider returns `prompt_tokens`, but the first call of a session, providers that omit usage, and the image estimate (a flat 256 tokens per item) still use the `chars * 2 / 5` fallback. The two-path design (proactive + reactive) tolerates the remaining imprecision.

- **Reactive retry does not preserve media.** When the reactive path rebuilds context after compression, it currently passes empty values for media references. This is a pre-existing issue in the main loop, not introduced by the budget system.

- **Evicted outputs are retained, not permanent.** Archived tool outputs live under `.artifacts/evicted`, reused spills live under the tool's artifact directory (for example `.artifacts/tool` or `.artifacts/mcp`), and the emergency drop fallback archives the full pre-compression transcript under `.artifacts/context`. All are bounded by the artifact retention policy; a spill capped by the tool is not a complete copy, and the context archive is a recovery aid, not a permanent backup. Normal summarization still replaces old turns with a summary rather than archiving the originals. Outputs dropped together with their messages by summarization or forced compression are not archived.

- **The per-turn tool-result budget is a soft target.** Results below 6 KiB, already-spilled previews and artifact pages are not reduced, so a turn made of many small results or artifact reads can exceed the aggregate target.

- **The pre-turn proactive budget check is not model-aware.** It runs before routing selects a model and uses `agent.ContextWindow`/`agent.MaxTokens`; only the mid-turn threshold and the context-error retry use the active model's window.

- **Post-turn compaction uses the agent's window.** The end-of-turn pass deliberately sizes to `usableContextTokens(agent)` and the agent's protection because the session outlives the turn.

- **Exec streaming spills are not content-addressed.** `exec_*.log` is created with `os.CreateTemp` while the command runs, so identical output still gets a new path; only the tool-layer artifacts (normalization and MCP) are content-addressed. The `<tmp>/picoclaw-artifacts/tool` fallback also does not contain a `.artifacts` segment, so a read of one of those files is not exempt from the aggregate budget.

---

## What this document does not cover

- How `AGENT.md` frontmatter configures context parameters — that is part of the Agent definition work
- How the context builder assembles context in the new architecture — that is upcoming work
- How compression events surface through the event system — that is part of the event model (#1316)
- Subagent context isolation — that is a separate track
