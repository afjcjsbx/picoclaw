---
description: "Subagent tools let an agent hand work to isolated sub-turns or to other named agents."
---
# Subagent tools

Subagent tools let an agent hand work to isolated sub-turns or to other named agents. Sub-turns run with their own ephemeral session history, so their intermediate steps never pollute the parent conversation, and they share the same workspace sandbox and path policies as the parent.

| Tool | Style | What it does | Switch (default) |
|------|-------|--------------|------------------|
| `spawn` | async | Start a subagent in the background; returns immediately | `tools.spawn.enabled` (`true`) |
| `subagent` | sync | Run a sub-task and wait for the result | `tools.subagent.enabled` (`true`) |
| `spawn_status` | inspect/control | List, stop or steer the subagents running in the conversation | `tools.spawn_status.enabled` (`false`) |
| `delegate` | sync | Hand a task to a named peer agent and wait | always registered (multi-agent setups) |

For the workflow perspective (heartbeat integration, background reporting), see [Spawn & Async Tasks](../guides/spawn-tasks.md). For execution internals, see the [Sub-turn architecture](../architecture/subturn.md) notes.

## Registration rules

The switches interact, and some tools depend on others:

- `spawn` is registered when `tools.spawn.enabled` **and** `tools.subagent.enabled` are true.
- `spawn_status` is registered when `tools.spawn_status.enabled` **and** `tools.subagent.enabled` are true.
- The synchronous `subagent` tool is registered whenever the subagent tooling is active, that is when `tools.subagent.enabled` is true and at least one of `spawn` or `spawn_status` is enabled. It has no dedicated sub-switch beyond that.
- If `spawn` or `spawn_status` is enabled while `tools.subagent.enabled` is `false`, PicoClaw logs `spawn/spawn_status tools require subagent to be enabled` and registers neither.
- `delegate` has no config switch: it is registered automatically for every agent whenever more than one agent exists in the configuration.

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

Large output is written under `.artifacts/subagent/`, the result is reduced to a bounded head/tail preview, and the header points at the full artifact path. Partial output is always kept when a child fails, times out or is canceled.

### Output schema

`output_schema` is a deliberately small JSON Schema subset: `type`, `properties`, `required`, `items`, `enum`, `minItems`, `maxItems`, `minLength`, `maxLength` and `additionalProperties: false`. A schema failure does not discard the result; it is delivered with `schema_valid=false` and bounded `schema_errors`.

## `subagent`

Executes one subagent goal synchronously and returns the result. Use it for bounded work that the parent needs before continuing. It accepts `task`, `context`, `label`, `timeout_seconds`, `inactivity_timeout_seconds` and `output_schema`.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `task` | string | yes | The goal for the subagent |
| `context` | string | no | Background the child needs to understand the goal |
| `label` | string | no | Short label for display |
| `timeout_seconds` | number | no | Wall-clock limit; `0` uses the configured default |
| `inactivity_timeout_seconds` | number | no | Cancel after this much inactivity; `0` disables it |
| `output_schema` | object | no | Lightweight JSON schema for the final result |

## `spawn_status`

Lists and controls the subagents that are still running in the current conversation. `action=list` (the default) lists every live subagent, or one when `task_id` is set. Completed subagents disappear from the list, so there is no task history to page through.

`action=stop` hard-aborts a live child, including its descendants. `action=steer` queues a message for the child; the child consumes it after the current LLM/tool step, like user steering on a normal turn. Both actions are scoped to the caller's own turn tree.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `action` | string | no | `list` (default), `stop` or `steer` |
| `task_id` | string | for stop/steer | `child_id` returned by `spawn` (for example `subturn-3`) |
| `message` | string | for steer | Message to inject into the child turn |

## `delegate`

Delegates a goal to another agent by ID and waits for the result. The target runs with its own workspace, model, tools and system prompt. It accepts the same `context`, `timeout_seconds`, `inactivity_timeout_seconds` and `output_schema` options as `subagent`.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `agent_id` | string | yes | ID of the target agent |
| `task` | string | yes | Clear description of the goal to delegate |
| `context` | string | no | Background the target needs to understand the goal |
| `timeout_seconds` | number | no | Wall-clock limit; `0` uses the configured default |
| `inactivity_timeout_seconds` | number | no | Cancel after this much inactivity; `0` disables it |
| `output_schema` | object | no | Lightweight JSON schema for the final result |

Delegation and targeted spawning are restricted by the caller's subagent allowlist: an agent can only target peers listed in its `agents.list[].subagents.allow_agents` configuration. When the subagents block is absent or `allow_agents` is unset, no peer can be targeted; `["*"]` allows all peers.

## Agent configuration

Which peers are visible and spawnable is controlled by the multi-agent configuration:

| Config | Type | Default | Description |
|--------|------|---------|-------------|
| `agents.list[].subagents.allow_agents` | string[] | unset (none) | Peer agent IDs this agent may spawn or delegate to; `["*"]` allows all peers |
| `agents.list[].subagents.model` | object | — | Optional model override (`primary` / `fallbacks`) when this agent runs as a subagent |

Each peer's identity comes from its `AGENT.md` frontmatter (`name`, `description`, `tools`, `skills`, and optional model overrides). When an agent has `spawn` and at least one allowed peer, PicoClaw injects the eligible peers into the system prompt automatically, so `spawn(..., agent_id="research")` and `delegate` work without a separate discovery call.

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
