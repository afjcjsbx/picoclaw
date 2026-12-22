---
description: "The optional evolution plugin lets PicoClaw learn from completed turns without adding cost to the core binary."
---
# Evolution Plugin

Self-evolution is an optional, out-of-process PicoClaw plugin. It is **not**
compiled into the default `picoclaw` binary and is disabled until the plugin is
installed, enabled, and granted `allow_hooks: true`.

The plugin lives in [`plugins/evolution`](../../plugins/evolution/README.md).

## Flow

PicoClaw emits `agent.turn.end` runtime events. The plugin's process hook reads
those events, records a slim learning case, and updates skill profiles. Raw tool
executions, attempt-trail snapshots, and tool kinds are used only to derive the
used skill names and are not persisted.

The cold path groups related task records, checks the configured success
threshold, and prepares skill drafts for patterns that have enough evidence.
Drafts can target new skills or append/replace/merge existing workspace skills.

Drafts are shaped as reusable procedural memory, not as session logs: they
prefer class-level umbrella skills, put the procedure first, state each pitfall
as a generalizable rule plus its mechanism, omit PR/issue numbers and dates,
merge repeated lessons into one rule, and fix existing guidance in place instead
of appending corrections. Deterministic draft review quarantines credentials,
negative tool claims, environment failures captured without their fix, and
incident narration.

The apply path validates generated `SKILL.md` content before writing. Invalid
drafts are rejected before a skill directory or file is created. LLM use is
bounded by `max_input_chars`, `max_calls_per_run`, and `skip_when_busy`; when
the plugin has no OpenAI-compatible endpoint configured it uses the heuristic
clusterer, judge, and template draft generator.

## Modes

| Mode | Behavior |
|------|----------|
| `observe` | Record learning data only. No cold-path draft generation runs automatically. |
| `draft` | Record learning data and generate candidate skill drafts when the cold path runs. |
| `apply` | Generate drafts and allow accepted drafts to update workspace skills. |

When `enabled` is false inside the plugin, `mode` is treated as disabled.

## Cold Path Trigger

`cold_path_trigger` only matters in `draft` and `apply` modes.

| Trigger | Behavior |
|---------|----------|
| `after_turn` | Run the cold path after eligible turns. |
| `scheduled` | Run the cold path at configured `cold_path_times` using one timer, not a poll loop. |
| `manual` | Do not run automatically. Use `/learn [focus]` in chat, or `evolution-hook --cold-path <workspace>` for a one-shot CLI run. |

`cold_path_times` uses `HH:MM` strings and is ignored unless the trigger is
`scheduled`.

In `after_turn` mode the cold path no longer runs after every turn. It waits until `review_every_turns` completed turns or `review_every_tool_calls` tool executions have accumulated, then until the workspace has been idle for `min_idle_minutes`, and never more often than `interval_hours`. Setting a threshold to `0` disables that threshold; setting both to `0` restores a run on every eligible turn, still subject to the idle window and interval. Cadence state is stored with the evolution state as `cadence.json`, so a restart does not trigger an immediate review.

An explicit review can be requested at any time with `/learn [focus]` in chat (for a one-shot CLI invocation, `picoclaw agent -m "/learn <focus>"`). The focus prioritizes task records that mention it and is included in the clustering and draft prompts; it does not change which records are eligible. Explicit reviews require `draft` or `apply` mode and bypass the after-turn cadence.

## State

State is stored under the plugin data directory (`PLUGIN_DATA/state/<workspace
hash>`), not inside the agent workspace. This keeps learning records, patterns,
drafts, and skill profiles out of the writable prompt-injection surface. The
location is not configurable.

## Migrating from the core runtime

Moving evolution out of the binary is a breaking change for embedders:

- `pkg/evolution` and the agent evolution bridge no longer exist.
- `config.EvolutionConfig` is removed. `Config.Evolution` is now a
  `json.RawMessage` tombstone: the old top-level `evolution` block still loads
  but its values are ignored.
- Runtime behavior moved to `plugins.entries.evolution`; set
  `plugins.entries.evolution.enabled` and `allow_hooks: true` to opt in.
- The old runtime's `cold_path_trigger`, `cold_path_times`, and manual
  `--cold-path` workflow are preserved inside the plugin configuration and CLI.
- `state_dir` is not supported. State always lives under `PLUGIN_DATA`. The
  optional LLM key can be supplied inline through `llm_api_key`, or preferably
  through `llm_api_key_file` inside `PLUGIN_DATA` with mode `0600`.
- On first use for a workspace, the plugin copies the default
  `<workspace>/state/evolution` directory into `PLUGIN_DATA/state/<hash>` when
  the new location is empty. A custom old `state_dir` must be copied manually.

## Resource Profile

- **Disabled (default):** the core binary contains no evolution code, config
  block, goroutine, or timer.
- **Enabled:** one child process with a single worker goroutine and a bounded
  32-turn queue. Event handling is a JSON decode plus an enqueue. Cold-path runs
  are one goroutine per workspace.
- **LLM calls:** only the cold path calls the optional OpenAI-compatible
  endpoint. `observe` mode makes no LLM calls.

## Safety Considerations

Evolution creates a persistent feedback loop: user input can become a task
record, task records can be clustered into an LLM-generated draft, and an
accepted draft can become `SKILL.md` content that is loaded into future agent
prompts. Treat generated skill content as prompt-sensitive material, especially
in `apply` mode.

The local scanner is a narrow guardrail, not a complete safety boundary. It
rejects structurally invalid drafts and a small set of obvious secret-like
substrings, but it does not reliably detect prompt injection, unsafe
instructions, or every form of sensitive data. Use `observe` or `draft` when
human review is required before skill changes reach disk.

In `apply` mode, accepted drafts can update workspace skills automatically.
Existing skills are backed up before replacement, but recovery is manual: an
operator must restore the desired backup if an applied skill should be rolled
back.

For user-facing configuration fields, see the
[Configuration Guide](../guides/configuration.md#agent-self-evolution-plugin)
and the [plugin README](../../plugins/evolution/README.md).
