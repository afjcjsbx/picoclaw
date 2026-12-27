---
description: "Subagent tools let an agent hand work to isolated sub-turns or to other named agents."
---
# Subagent tools

Subagent tools let an agent hand work to isolated sub-turns or to other named agents. Sub-turns run with their own ephemeral session history, so their intermediate steps never pollute the parent conversation, and they share the same workspace sandbox and path policies as the parent.

| Tool | Style | What it does | Switch (default) |
|------|-------|--------------|------------------|
| `spawn` | async/sync | Start one or more subagents; `wait=true` returns their result | `tools.spawn.enabled` (`true`) |
| `spawn_status` | control | List, stop or steer the subagents running in the conversation | `tools.spawn_status.enabled` (`false`) |

`subagent` and `delegate` are no longer separate model-facing tools. Use `spawn(wait=true)` for synchronous work and `spawn(agent_id=..., wait=true)` to target a peer agent.

For the workflow perspective (heartbeat integration, background reporting), see [Spawn & Async Tasks](../guides/spawn-tasks.md). For execution internals, see the [Sub-turn architecture](../architecture/subturn.md) notes.

## Registration rules

- `spawn` is registered when `tools.spawn.enabled` **and** `tools.subagent.enabled` are true. `tools.subagent.enabled` remains the legacy runtime switch for subagent execution; there is no standalone `subagent` tool.
- `spawn_status` is registered when `tools.spawn_status.enabled` **and** `tools.subagent.enabled` are true.
- If `spawn` or `spawn_status` is enabled while `tools.subagent.enabled` is `false`, PicoClaw logs `spawn/spawn_status tools require subagent to be enabled` and registers neither.

## Delegation guidance

When `spawn` is available, PicoClaw adds a short orchestration note to the system prompt: split work with two or more independent parts into `spawn` tasks instead of running them sequentially, and keep one- or two-step mechanical work local. The note is omitted for leaf sub-turns and for turn profiles that hide `spawn`, so it never advertises a tool the agent cannot call.

## `spawn`

Starts one or more subagents in the background. The call returns immediately; results arrive later as follow-ups. Several separate `spawn` calls in one step still run in parallel, and `tasks[]` starts a whole batch with one call.

The acknowledgement returns a `child_id` (for example `subturn-3`) for every task, its initial `status: running`, and the label/agent/group when present. Pass a `child_id` to `spawn_status` to inspect a live child.

### Context and goal

`context` is the shared background; `task` is the concrete goal. The child receives them as its first user message:

```text
Context:
<context>

Goal:
<task>
```

The child system prompt stays stable and never contains the task or label. The goal and label travel as request metadata, not prompt text.

### Batch

`tasks[]` accepts one object per goal. The batch is capped at the configured per-parent `max_concurrent` (`agents.defaults.subturn.max_concurrent`, default `3`; the tool returns an explicit error above it).

Each task supports the same fields as a single spawn plus `group`. Tasks with the same `group` produce one consolidated follow-up; tasks without a group produce one follow-up each.

### Arguments

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `task` | string | one of `task`/`tasks` | Goal for a single task |
| `tasks` | object[] | one of `task`/`tasks` | Batch of goals; each item has `task`, optional `context`, `label`, `group`, `agent_id`, `timeout_seconds`, `inactivity_timeout_seconds`, `output_schema` |
| `context` | string | no | Shared background for the goal, or the default for batch tasks without their own context |
| `label` | string | no | Short label for display in status output |
| `agent_id` | string | no | Target a specific peer agent instead of a generic child turn |
| `wait` | boolean | no | Wait for the result instead of returning immediately. `spawn(wait=true)` replaces the old `subagent`; add `agent_id` to replace `delegate`. |
| `group` | string | no | Group name used to consolidate batch results |
| `timeout_seconds` | number | no | Wall-clock limit; `0` uses `default_timeout_minutes` |
| `inactivity_timeout_seconds` | number | no | Cancel the child if it makes no progress for this long; `0` disables it |
| `output_schema` | object | no | Lightweight JSON schema for the final result |

### Structured results

Every child result starts with a structured header, for example:

```text
[Subagent result] child_id=subturn-3 status=completed duration_ms=1240 truncated=false label="report"
Goal:
write the report

Result:
...
```

Fields:

- `status`: `completed`, `failed`, `canceled` or `timeout`.
- `reason`: timeout/cancel/error reason when relevant.
- `duration_ms`: wall-clock duration, including queue wait.
- `child_id`: the handle returned by `spawn`.
- `truncated`: `true` when the output exceeded the inline budget.
- `timeout_phase` and `last_event_age_ms`: set on inactivity/deadline timeouts.
- `schema_valid` and `schema_errors`: set when `output_schema` was provided.
- `outstanding`: background work still running in the child (for example a tracked `exec` session or a descendant subagent).

Large output is written under `.artifacts/subagent/`, the result is reduced to a bounded head/tail preview, and the header points at the full artifact path. Partial output is always kept when a child fails, times out or is canceled.

`outstanding` lists tracked background `exec` sessions still running when the child answers. The CLI and gateway persist those sessions under `$PICOCLAW_HOME/state/exec-sessions/`; if PicoClaw exits first, the next start restores the session as `interrupted` with its recorded PID instead of forgetting it. An explicitly stopped child does not send a canceled follow-up: its stop acknowledgement is the only delivery, and its `status=canceled` entry stays in the recent roster.

### Output schema

`output_schema` is a deliberately small JSON Schema subset: `type`, `properties`, `required`, `items`, `enum`, `minItems`, `maxItems`, `minLength`, `maxLength` and `additionalProperties: false`. A schema failure does not discard the result; it is delivered with `schema_valid=false` and bounded `schema_errors`.

## `spawn_status`

Lists and controls the subagents in the current conversation. `action=list` (the default) lists every running subagent plus recently completed children, or one when `task_id` is set. The recent roster is bounded (10 per session, 30 minutes) and stores a short result preview plus a bounded child history.

`action=continue` resumes a completed child with a new message, reusing its retained session and the same `child_id`. Use `wait=true` to get the new result synchronously; otherwise it arrives as a follow-up.

`action=stop` hard-aborts a live child, including its descendants. The stop acknowledgement is the only result the parent receives: the canceled child is not queued as a second follow-up, but it remains visible in the recent roster with `status=canceled`. `action=steer` queues a message for a live child; the child consumes it after the current LLM/tool step, like user steering on a normal turn. All actions are scoped to the caller's own turn tree.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `action` | string | no | `list` (default), `continue`, `stop` or `steer` |
| `task_id` | string | for continue/stop/steer | `child_id` returned by `spawn` (for example `subturn-3`) |
| `message` | string | for continue/steer | Follow-up message for `continue`, steering message for `steer` |
| `wait` | boolean | no | For `continue`, wait for the new result instead of returning immediately |

Continuation replays at most the last 20 retained messages, not the full tool trace, so it stays cheap on low-RAM devices. The child keeps its agent, label, goal history and result summary; the new round's result replaces the roster entry when it finishes.

## Compaction roster

When the parent context is compacted, PicoClaw appends a small `<subagents>` block to the summary:

```text
<subagents>
- subturn-7 (helper, running): pricing research
- subturn-6 (main, idle): report summary
</subagents>
```

It lists at most 10 direct children: running first, then recently completed ones. The block is added only when a summary already exists, so normal turns pay no extra tokens. It is assembled for the next model call, so the roster reflects the children present at that moment; the stored summary itself is not rewritten.

## Agent configuration

Which peers are visible and spawnable is controlled by the multi-agent configuration:

| Config | Type | Default | Description |
|--------|------|---------|-------------|
| `agents.list[].subagents.allow_agents` | string[] | unset (none) | Peer agent IDs this agent may spawn; `["*"]` allows all peers |
| `agents.list[].subagents.model` | object | — | Optional model override (`primary` / `fallbacks`) when this agent runs as a subagent |
| `agents.defaults.auxiliary.subagent` | string | — | Optional `model_list` entry used by every spawned SubTurn instead of the agent's own model |

When `agents.defaults.auxiliary.subagent` is set, each child SubTurn runs on that model (with the entry's own `max_tokens`, `thinking_level`, `api_base` and related settings) and ignores light-model routing. If the slot names a model that is not in `model_list`, matches the agent's primary model, or has no initialized provider, the child falls back to the agent's own model with a warning.

Each peer's identity comes from its `AGENT.md` frontmatter (`name`, `description`, `tools`, `skills`, and optional model overrides). When an agent has `spawn` and at least one allowed peer, PicoClaw injects the eligible peers into the system prompt automatically, so `spawn(..., agent_id="research")` works without a separate discovery call.

## Runtime limits

Sub-turn execution is bounded by the global SubTurn settings under `agents.defaults.subturn`:

| Config | Type | Default | Description |
|--------|------|---------|-------------|
| `max_depth` | int | `1` | Maximum nested sub-turn depth: `1` allows direct children but rejects grandchildren |
| `max_concurrent` | int | `3` | Concurrent sub-turns per parent turn; values above the hard cap of `32` are clamped |
| `concurrency_timeout_sec` | int | `30` | How long a sub-turn waits for a concurrency slot before failing |
| `default_timeout_minutes` | int | `5` | Default per-sub-turn timeout |
| `default_token_budget` | int | `0` (none) | Token budget applied to a sub-turn when greater than zero |

Environment variables use the `PICOCLAW_AGENTS_DEFAULTS_SUBTURN_` prefix (for example `PICOCLAW_AGENTS_DEFAULTS_SUBTURN_MAX_CONCURRENT`).

Operational behavior that matters:

- `spawn` reserves one concurrency slot per task before acknowledging. A batch can wait for existing children, but never acknowledges a task that the parent would drop; `concurrency_timeout_sec` bounds the wait.
- CLI one-shot turns join their spawned children before answering; gateway and chat channels keep the fire-and-forget follow-up behavior.
- Subagents share the parent's workspace security boundary; they do not bypass sandbox or path restrictions.
- `spawn` acknowledges only after reserving a concurrency slot, and its `child_id` is the handle used by `spawn_status`.
- `spawn_status` reads the live turn registry and is scoped to the caller's session, so it never lists, stops or steers subagents from another conversation.
- Spawned background tasks are marked critical so they survive graceful parent completion; hard aborts (including `/stop` on a root turn) cascade to child and grandchild sub-turns.
- In chat channels, `/subagents` shows the active subagent tree for the current session.
