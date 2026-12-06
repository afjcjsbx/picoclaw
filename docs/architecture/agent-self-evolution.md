---
description: "Agent self-evolution lets PicoClaw learn from completed turns and turn repeated successful behavior into skill improvements."
---
# Agent Self-Evolution

Agent self-evolution lets PicoClaw learn from completed turns and turn repeated successful behavior into skill improvements. The runtime is controlled by the top-level `evolution` config block.

## Flow

The hot path runs at the end of an agent turn. When `evolution.enabled` is true, it records a slim learning record with the turn summary, success state, the used skill names (the final successful path when available, otherwise the skills pulled from successful tool executions), and session/workspace metadata. Raw tool executions, attempt-trail snapshots, and tool kinds are not persisted in the record; they are read only during the turn to derive the used skill names. Separately, every skill the turn touched (active, attempted, final path, snapshot, and tool-execution skills) has its skill profile updated with a new use count, last-used time, and retention score. Heartbeat turns are skipped.

The cold path groups related task records, checks the configured success threshold, and prepares skill drafts for patterns that have enough evidence. Drafts can target new skills or append/replace/merge existing workspace skills.

Drafts are shaped as reusable procedural memory, not as session logs: they prefer class-level umbrella skills, put the procedure first, state each pitfall as a generalizable rule plus its mechanism, omit PR/issue numbers and dates, merge repeated lessons into one rule, and fix existing guidance in place instead of appending corrections.

The apply path validates generated `SKILL.md` content before writing. Invalid drafts are rejected before a skill directory or file is created.

LLM use is bounded. `model` routes evolution work to an optional auxiliary model, `max_input_chars` truncates oversized prompts while preserving their head and tail, and `max_calls_per_run` stops a cold path after a fixed number of provider calls. When another cold path is already using the provider, `skip_when_busy` makes the new run fall back to the heuristic clusterer, judge, and draft generator instead of queueing.

The draft review also applies a deterministic capture policy. A draft is quarantined when it asserts that a tool or feature is broken, records an environment failure without its fix, promotes a transient failure without the retry pattern, narrates a one-off incident, or presents an unresolved failure as guidance. The policy runs on prose only; fenced code blocks are ignored so an error string in an example does not quarantine a valid skill.

## Safety Considerations

Evolution creates a persistent feedback loop: user input can become a task record, task records can be clustered into an LLM-generated draft, and an accepted draft can become `SKILL.md` content that is loaded into future agent prompts. Treat generated skill content as prompt-sensitive material, especially in `apply` mode.

The current local scanner is a narrow guardrail, not a complete safety boundary. It rejects structurally invalid drafts and a small set of obvious secret-like substrings, but it does not reliably detect prompt injection, unsafe instructions, or every form of sensitive data. Use `observe` or `draft` when human review is required before skill changes reach disk.

In `apply` mode, accepted drafts can update workspace skills automatically. Existing skills are backed up before replacement, but recovery is manual: an operator must restore the desired backup if an applied skill should be rolled back.

## Modes

| Mode | Behavior |
|------|----------|
| `observe` | Record learning data only. No cold-path draft generation runs automatically. |
| `draft` | Record learning data and generate candidate skill drafts when the cold path runs. |
| `apply` | Generate drafts and allow accepted drafts to update workspace skills. |

When `evolution.enabled` is false, `mode` is treated as disabled at runtime.

## Cold Path Trigger

`cold_path_trigger` only matters in `draft` and `apply` modes.

| Trigger | Behavior |
|---------|----------|
| `after_turn` | Run the cold path after the cadence thresholds are met and the workspace has been idle for `min_idle_minutes`. |
| `scheduled` | Run the cold path at configured `cold_path_times`. |
| `manual` | Do not run automatically. Use `/learn [focus]` for an explicit review, or call `Runtime.RunColdPathOnce` from code. |

`cold_path_times` uses `HH:MM` strings and is ignored unless the trigger is `scheduled`.

In `after_turn` mode the cold path no longer runs after every turn. It waits until `review_every_turns` completed turns or `review_every_tool_calls` tool executions have accumulated, then until the workspace has been idle for `min_idle_minutes`, and never more often than `interval_hours`. Setting a threshold to `0` disables that threshold; setting both to `0` restores a run on every eligible turn, still subject to the idle window and interval. Cadence state is stored with the evolution state as `cadence.json`, so a restart does not trigger an immediate review.

An explicit review can be requested at any time with `/learn [focus]` in chat (for a one-shot CLI invocation, `picoclaw agent -m "/learn <focus>"`). The focus prioritizes task records that mention it and is included in the clustering and draft prompts; it does not change which records are eligible. Explicit reviews require `draft` or `apply` mode and bypass the after-turn cadence.

## State

By default, evolution state is stored under the workspace. `state_dir` can redirect that state to another directory. The state includes learning records, clustered pattern records, drafts, and skill profiles.

For user-facing configuration fields, see the [Configuration Guide](../guides/configuration.md#agent-self-evolution).
