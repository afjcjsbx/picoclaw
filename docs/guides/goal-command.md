---
description: "Use the persistent /goal command to keep PicoClaw working across turns until an objective is achieved, paused, blocked, or out of budget."
---
# Persistent Goals with `/goal`

`/goal` sets a standing objective for the current session. After each
completed turn, PicoClaw asks a small judge model whether the objective has been
achieved. If work remains, PicoClaw continues automatically with a normal
follow-up turn until the goal is completed, paused, cleared, blocked, or runs
out of turns.

Goals are stored as a compact JSON file per session, survive restarts and
session resume, and are evaluated only on `/goal` commands and completed
turns. Nothing runs while the agent is idle.

## Quick Start

Set a goal with the objective as the message:

```text
/goal fix the failing tests in pkg/agent and report the result
```

PicoClaw acknowledges the goal, runs a turn with that objective as a normal
user message, then evaluates the result after the response is delivered. While
work remains, it continues with follow-up turns like this:

```text
[Continuing toward your standing goal]
Goal: fix the failing tests in pkg/agent and report the result

Continue working toward this goal. Take the next concrete step.
If the goal is complete, state so explicitly with concrete evidence.
If you are blocked and need input from the user, say so clearly and stop.
```

Check progress, stop, or restart at any time:

```text
/goal
/goal pause
/goal resume 50
/goal clear
```

## Commands

| Command | Behavior |
| --- | --- |
| `/goal <text>` | Sets or replaces the goal and immediately starts a turn with `<text>` as the user message. |
| `/goal -- <text>` | Sets a literal goal even when `<text>` begins with a control word. |
| `/goal`, `/goal status`, `/goal show` | Shows the goal, status, turns used/budget, and any pause reason. |
| `/goal pause` | Pauses the goal without deleting it. |
| `/goal resume [N]`, `/goal continue [N]`, `/goal unpause` | Reactivates the goal, resets turns used to `0`, optionally sets the turn budget to `N` (1–1000), and immediately starts a continuation turn. Without `N`, the goal keeps its current budget. |
| `/goal clear` | Deletes the goal and its state file, and discards any pending continuation. |

`unpause` is an alias for `resume`. Exact arguments `clear`, `stop`, and `done`
are aliases for clearing the goal. If one of those words has trailing text, the
whole argument is treated as a new goal instead, so `/goal stop the server
after tests` sets a goal rather than clearing one.

Control verbs `status`, `show`, `pause`, `resume`, `continue`, and `unpause`
take precedence over trailing text; the extra text is ignored and noted in the
reply. Use `/goal -- <text>` when the goal itself starts with a control word,
for example `/goal -- pause the checkout flow after the failing step`.

Arguments are parsed case-insensitively for control words. Goal text is capped
by `agents.defaults.goal.max_goal_chars` (default 1024 bytes); an oversized goal
is rejected with an explicit error instead of being truncated. Media attached
to a `/goal <text>` message is kept for the kickoff turn, while `resume` starts
its continuation without that media.

`/goal` is a built-in command: it appears in `/help` and channel command menus
where built-in commands are registered, and it is blocked on channels where
commands are disabled.

## How the Loop Works

1. Setting a new goal or resuming an existing one immediately starts a normal
   agent turn. The `/goal ...` slash command itself is not stored in the
   conversation history.
2. After a completed root turn with a non-empty response, PicoClaw calls the
   goal judge with the goal and the latest response (truncated to 2048 bytes).
   The response is delivered before any goal notice or continuation.
3. The judge returns one of four verdicts:

| Verdict | Result |
| --- | --- |
| `done` | Marks the goal done and sends `✓ Goal achieved: <reason>`. No further turn starts. A done goal cannot be resumed; set a new goal instead. |
| `continue` | Counts the completed turn against the budget and starts another continuation turn if budget remains. If the budget is exhausted, the goal pauses instead. |
| `needs_user` | Pauses the goal and waits for the user. Your next reply is checked by the judge to see whether it answered what the goal was waiting on; the check does not consume a turn. If cleared, the goal resumes without resetting turns used; after 3 unsuccessful checks it stays paused until `/goal resume` or a new goal. |
| `blocked` | Pauses the goal because it appears unachievable as stated. Replying does not reactivate it; use `/goal resume` to retry or `/goal <new objective>` to replace it. |

Each completed turn under an active goal consumes one turn of the budget. A
`done`, `blocked`, or `needs_user` verdict on the final budgeted turn wins over
the budget pause.

Failed or empty turns are not judged. A turn interrupted with `/stop` pauses an
active goal as stopped without calling the judge. Context compaction does not
remove the goal; `/clear` does.

### Fail-Open Judge Behavior

The judge is lenient toward temporary failures so it does not stall work:
unparseable judge replies and provider/network/timeout errors are treated as
`continue`. Consecutive failures are counted separately:

- 3 consecutive unparseable replies, or
- 5 consecutive transport failures

pause the goal with a judge-error message asking you to check
`agents.defaults.auxiliary.goal_judge`. A parseable reply resets the failure
counters. A verdict outside the four supported values is treated as `continue`.

### Examples of Replies

```text
⊙ Goal set (250-turn budget): fix the failing tests
⊙ Goal (active, 3/250 turns): fix the failing tests
⏸ Goal paused — 250/250 turns used. Use /goal continue for 250 more turns (or /goal continue <N>), or /goal clear to stop.
▶ Goal resumed: fix the failing tests
50 more turns before it pauses again.
✓ Goal achieved: all tests pass
✓ Goal cleared.
```

When `notify_continuations` is enabled, each queued continuation also sends a
short notice such as `↻ Continuing toward goal (3/250): work remains`.

## While a Turn Is Running

`/goal` respects PicoClaw's active-turn command rules:

- Allowed without interrupting the running turn: `/goal`, `/goal status`,
  `/goal show`, `/goal pause`, and `/goal clear`. Pause and clear take effect
  for the running turn, so it will not be judged or continued afterward.
- Rejected until the running turn is stopped: `/goal <new text>`,
  `/goal -- <text>`, and `/goal resume`/`continue [N]`. PicoClaw replies that
  the command is unavailable while a task is running and asks you to use
  `/stop` first.
- `/stop` cancels the running turn and pauses an active goal as stopped.
- `/clear` deletes the session's goal along with the conversation.

Continuations are never injected as steering messages into an active user turn.
Real user messages keep priority. At most one judge call runs per session, and
at most one continuation is pending; if a newer turn finishes while a judge is
in flight, the stale verdict is discarded and only the newer turn is evaluated.

## Configuration

Configure the goal loop under `agents.defaults` in `config.json`:

```json
{
  "agents": {
    "defaults": {
      "goal": {
        "enabled": true,
        "max_turns": 250,
        "judge_timeout_seconds": 30,
        "judge_max_tokens": 256,
        "max_goal_chars": 1024,
        "notify_continuations": false
      },
      "auxiliary": {
        "goal_judge": "cheap-judge-model"
      }
    }
  }
}
```

| Field | Default | Description |
| --- | --- | --- |
| `goal.enabled` | `true` | Enables `/goal` and post-turn evaluation. When `false`, `/goal` replies `Goals are disabled in config.` and no goal files are read after turns. |
| `goal.max_turns` | `250` | Default turn budget for new goals. Values above 1000 are capped at 1000; non-positive values use 250. |
| `goal.judge_timeout_seconds` | `30` | Timeout for one judge request. Non-positive values use 30. |
| `goal.judge_max_tokens` | `256` | Maximum output tokens for the judge request. Non-positive values use 256. |
| `goal.max_goal_chars` | `1024` | Maximum accepted goal length in bytes; values below 64 are raised to 64. Stored goal text is also bounded to 1024 bytes. |
| `goal.notify_continuations` | `false` | When `true`, sends a status notice before each automatic continuation. |
| `auxiliary.goal_judge` | `""` | Optional `model_list` entry used as the judge. Leave empty to use the agent's own model. |

The judge request uses temperature `0` and a compact prompt containing the goal
and the latest agent response, so a small auxiliary model is usually enough. If
`auxiliary.goal_judge` is empty, unresolvable, or names the agent's primary
model, the agent's own model is used.

Existing goals keep the turn budget saved in their state file; new goals use the
current configuration. No extra environment variables are required.

## State and Storage

Each session's goal is stored at:

```text
<workspace>/state/goals/<sha256(session-key)>.json
```

- One compact JSON file per session, keyed by a hash of the canonical session
  key. No global goal index is loaded at startup.
- The state directory is created with `0700` permissions and files with `0600`;
  writes are atomic and respect `session.durable_writes` for reduced syncing on
  flash-constrained devices.
- Reads are capped at 4096 bytes. Corrupt or oversized state files are logged
  and treated as absent; setting a new goal overwrites a corrupt file.
- State is read on demand, only when a session has a goal. There are no goal
  timers, tickers, or goroutines while idle.
- `/goal clear` and `/clear` remove the file. Deleting a session's conversation
  with `/clear` also clears its goal; `/resume` and process restarts keep the
  goal under the same session key.

## Current Limitations

- The goal loop works only at turn boundaries; it does not run shell quality
  gates, subgoals, `/goal draft`, timed waits, background-process wait barriers,
  or Kanban goal mode.
- A completed (`done`) goal must be replaced with a new `/goal <text>`; it cannot
  be resumed.
- The judge sees the goal text and a bounded excerpt of the latest assistant
  response. If you configure `auxiliary.goal_judge`, that data is sent to the
  configured model provider just like other model requests.
- The command requires commands to be enabled for the channel. On channels with
  commands disabled, `/goal` is rejected like any other built-in command.
