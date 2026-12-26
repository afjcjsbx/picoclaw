---
description: "Schedule work in PicoClaw: cron expressions, one-shot reminders, agent turns, and shell commands stored in the workspace."
---
# Scheduled Tasks and Cron Jobs

> Back to [Reference](./)

PicoClaw stores scheduled jobs in the current workspace and can run them either as reminders, full agent turns, or shell commands.

## Schedule Types

PicoClaw currently uses three schedule forms in the cron tool:

- `at_seconds`: one-time job, relative to now. After it runs, the job is removed from the store.
- `every_seconds`: recurring interval, in seconds.
- `cron_expr`: recurring cron expression such as `0 9 * * *`.

By default, `cron_expr` is evaluated in the time zone of the PicoClaw process,
which is set by the `TZ` environment variable (for example `TZ=Europe/Rome`).
When `TZ` is unset, the system time zone is used, which is usually UTC in
containers and on servers, so `0 9 * * *` would fire at 09:00 UTC. Set `TZ`
before starting the gateway; changing it requires a restart.

A cron job can carry its own time zone instead. Pass `timezone` to the agent
tool or `--tz` to `picoclaw cron add`:

```json
{"action": "add", "message": "Morning summary", "cron_expr": "0 9 * * *", "timezone": "America/New_York"}
```

```bash
picoclaw cron add --name "Morning summary" --message "Daily report" --cron "0 9 * * *" --tz America/New_York
```

The zone is an IANA location name validated with `time.LoadLocation`. `add`,
`update`, and the CLI reject an unknown name; combine the zone only with
`--cron`/`cron_expr`, because `every` and `at` schedules are absolute intervals
and have no zone of their own. On `update`, pass `"timezone": ""` to clear a
per-job zone and fall back to the process time zone.

The same value can be set by editing `<workspace>/cron/jobs.json` directly. Add
a `tz` field to the job's `schedule` object:

```json
{
  "schedule": {
    "kind": "cron",
    "expr": "0 9 * * *",
    "tz": "America/New_York"
  }
}
```

When `tz` is set on a job, that job's expression is evaluated in the specified
zone regardless of the process `TZ` setting, and the times rendered by the
agent tool and `picoclaw cron list` use that zone. An invalid location name that
is already stored in the file is logged and the job is skipped on its next tick.

The agent sees the current date and the active zone in the `Current Date` line
of its prompt, for example `Thursday, October 15, 2026 (Europe/Rome, CEST,
UTC+02:00)`. The zone name is taken from `TZ`; when `TZ` is unset the name is
omitted and a warning is logged. The time of day is left out on purpose, so the
system prompt stays identical all day and LLM prompt caches keep hitting; the
agent has to look it up (for example with `date` through the exec tool) when it
needs it.

The CLI command `picoclaw cron add` currently supports recurring jobs only:

- `--every <seconds>`
- `--cron '<expr>'`
- `--tz <IANA zone>`: evaluate `--cron` in this zone (`--cron` only)

There is no CLI flag for a one-time `at` job today.

Examples:

```bash
picoclaw cron add --name "Daily summary" --message "Summarize today's logs" --cron "0 18 * * *"
picoclaw cron add --name "New York open" --message "Market opens" --cron "0 9 * * *" --tz America/New_York
picoclaw cron add --name "Ping" --message "heartbeat" --every 300
```

## Agent Tool Actions

The agent-facing `cron` tool supports these actions:

- `add`: create a new job.
- `list`: show accessible job names, ids, and schedules, with the last and next run as ISO 8601 timestamps when known.
- `get`: fetch one accessible persisted job by `job_id`, including its saved payload and derived ISO 8601 local times.
- `update`: partially update one accessible job by `job_id`; omitted fields are preserved.
- `run`: execute one accessible job right now by `job_id`, without waiting for its schedule.
- `remove`, `enable`, `disable`: existing management actions.

`list` renders run times as ISO 8601 (RFC 3339) timestamps with the UTC offset
of the zone used to evaluate the job (its own `timezone` when set, otherwise the
process time zone), for example `2026-10-19T09:00:00+02:00`; `get` and `update`
return the raw job JSON —
epoch fields `state.nextRunAtMs` and `state.lastRunAtMs` included — together
with a derived `localTimes` object (`lastRun`, `nextRun`) in that same format.
Rendered times are informational; scheduling and storage always use the raw
epoch fields.

When rescheduling an existing task, use `list -> get -> update`. Do not use
`remove -> add` just to change the schedule, because recreating a job can drop
the original prompt, delivery target, or command payload.

Remote channel access is scoped to the current `channel/chat_id`: remote callers
can only act on jobs whose saved `payload.channel` and `payload.to` match the
current conversation. This applies to `list`, `get`, `update`, `run`, `remove`,
`enable`, and `disable`. Single-owner channels are the exception: the Pico WebUI
is authenticated with one shared token and always sends as the fixed `pico-user`
sender, so its jobs are scoped to the whole channel — a job created in one WebUI
conversation remains visible and manageable from every other one. Because all of
its chats belong to the same owner, this does not widen access to anyone else.
Command jobs include a shell command payload, so they can only be listed,
inspected, updated, or run from internal channels or remote channels allowed by
`tools.cron.command_allowed_remotes`; that command gate applies on single-owner
channels as well.

Example tool calls:

```json
{"action":"get","job_id":"79095b2f5685a0f2"}
```

```json
{"action":"update","job_id":"79095b2f5685a0f2","cron_expr":"30 10 * * *"}
```

`update` accepts `name`, `message`, `command`, `timezone`, `wake_session`, and
at most one schedule field (`at_seconds`, `every_seconds`, or `cron_expr`).
Omit `command` to preserve it, set `command` to a non-empty string to replace
it, or set `command` to `""` to clear it. Setting or replacing a command
requires the same channel allowlist and confirmation gates as command
creation; clearing it does not. `timezone` follows the same pattern for cron
jobs: omit it to preserve the current zone, pass an IANA name to change it, or
pass `""` to clear it. A time zone on a non-cron schedule is rejected.
Updates are validated before they are stored: an invalid cron expression, an
unknown time zone, a one-time instant in the past, or a schedule that cannot
produce a next run is rejected and leaves the existing job unchanged. Enabling
a job with such a schedule fails the same way instead of leaving it enabled
with no next run.

### Running a job on demand

The agent tool's `run` action starts a job immediately and returns without
waiting for it to finish; output is delivered to the job's own channel, exactly
like a scheduled run.

- The schedule is not changed: an `every`/`cron` job keeps its next run time.
  A one-time `at` job is consumed like after any run (deleted, or disabled when
  `deleteAfterRun` is false).
- Disabled jobs can be run; they stay disabled.
- A job never runs concurrently with itself. If a manual `run` finds the job
  already executing, it fails with `job is already running`. If the scheduler
  finds the job due while a run is in flight, it skips that occurrence and
  advances the schedule. Whichever side claims the job first wins. This also
  means a recurring job whose run is slower than its interval no longer
  overlaps itself: the occurrences that fall during the run are skipped.

```json
{"action":"run","job_id":"79095b2f5685a0f2"}
```

## Execution Modes

Jobs are stored with a message payload. When a job fires, PicoClaw picks one of three execution paths based on the payload.

### `command`

When a cron-tool job includes `command`, PicoClaw runs that shell command through the `exec` tool and publishes the command output directly to the job's channel and recipient. The saved `message` becomes descriptive text only; the scheduled action is the shell command. Command jobs do not go through the agent.

The current CLI `picoclaw cron add` command does not expose a `command` flag.

### Wake session

`wake_session` defaults to `false`. When set to `true` on a one-time `at_seconds` job, it serves as a non-blocking wait in the current session instead of running a blocking `exec sleep`: the job resumes the conversation that created it instead of forking a new `agent:cron-...` session. The tool stores `payload.wakeSession`, the originating `payload.sessionKey` and `payload.agentId` alongside the existing `payload.channel` and `payload.to` target. When the timer fires, PicoClaw injects a `system` message into that same session; the agent loop serializes it with any turn already running in the session, keeps the full conversation history, and delivers the reply to the saved channel/chat. This pairs naturally with a persistent task that needs to pause and continue later.

`wake_session` requires an active explicit session key and is rejected with `command`, `every_seconds`, or `cron_expr`. Because the wake turn continues a normal conversation rather than a fresh cron run, it keeps the `cron` tool available and is treated as an automated sender for exec approval (unknown commands fail closed instead of prompting the user). The wake job's `state.lastStatus` records that the system message was handed to the agent loop, like a background task, rather than waiting for the resulting turn to finish.

When `tools.cron.enabled` is true, the `exec` tool also rejects standalone foreground `sleep` commands in an active conversation (including `&&` chains and subshells outside loops and cron command jobs) and tells the model to schedule a `wake_session` job and end its turn instead. This prevents the agent from blocking a turn with `exec sleep` when the same session can be resumed by the scheduler.

### Agent turn

Without a `command`, PicoClaw sends the saved message through the agent loop as a new agent turn. Use this for scheduled work that may need reasoning, tools, or a generated reply. This is the default for the cron tool.

A turn started by a cron job receives a tool registry without `cron`, so the agent cannot call it to manage jobs. This also applies to subagents spawned by that turn.

### Silent runs

A run that found nothing to report can suppress delivery:

- an agent turn is silent when its final reply is empty/whitespace-only or contains the `[SILENT]` marker;
- a command job is silent when it produces no output or its output is the `[SILENT]` marker.

The marker is case-insensitive and is recognized when it is the whole response, opens the response (`[SILENT] no changes`), or sits on its own first or last line; a marker inside a sentence is normal content and is delivered. A silent run records `state.lastStatus: "ok"` and `state.lastRunAtMs` like any successful run, but no message is sent to the job's channel. Every agent-turn cron run is told about `[SILENT]` automatically, so a monitor's message only needs to define what counts as nothing to report; quiet intervals then produce no chat noise.

## Config and Security Gates

### `tools.cron`

`tools.cron.enabled` controls whether the agent-facing `cron` tool is registered. Default: `true`.

If you disable `tools.cron`, users can no longer create or manage jobs through the agent tool. The gateway keeps the `CronService` available to the status and management endpoints, but does not start its scheduler and does not install the job execution callback. Pending jobs keep their stored `state.nextRunAtMs`: due occurrences are not advanced, one-time jobs are not deleted, and nothing is recorded as `skipped` while the tool is disabled. Re-enabling the tool (or restarting the gateway with it enabled) starts the scheduler, which recomputes next runs and finalizes one-time jobs whose scheduled time already elapsed. The CLI still uses the same job store, and job changes made through the status endpoints are persisted even while the scheduler is stopped.

`tools.cron.exec_timeout_minutes` sets the timeout used for scheduled command execution. Default: `5`. Set `0` for no timeout.

`tools.cron.max_concurrent` caps how many jobs execute at the same time. Default: `5`; `0` removes the cap. When a scheduler tick finds more due jobs than free slots, the extra occurrences are consumed and recorded with `state.lastStatus: "skipped"` and a `busy: concurrency limit N reached` reason. They are not queued, so the next occurrence follows the job's normal schedule. A one-time job skipped this way is finalized like a completed run: removed when `deleteAfterRun` is set, disabled otherwise. A manual `run` returns a busy error immediately when every slot is occupied. Keep this cap low on memory-constrained hosts: every non-command job is a full agent turn.

### `tools.exec`

Scheduled command jobs depend on `tools.exec.enabled`. Default: `true`.

If `tools.exec.enabled` is `false`:

- new command jobs are rejected by the cron tool
- existing command jobs publish a `command execution is disabled` error when they fire

`tools.exec.allow_remote` controls direct exec calls from remote channels. It is
independent from the cron command gate: scheduled command jobs are authorized by
`tools.cron.command_allowed_remotes` and do not require `allow_remote`. PicoClaw
re-checks that allowlist when a job fires, so removing a channel from the list
also stops already-scheduled jobs from that channel. In practice, reminder jobs
can be scheduled from every channel, while scheduled command jobs are limited to
internal channels and remote channels listed in `command_allowed_remotes`.

### `allow_command`

`tools.cron.allow_command` defaults to `true`.

This is not a hard disable switch. If you set `allow_command` to `false`, PicoClaw still allows a command job when the caller explicitly passes `command_confirm: true`.

Command jobs also require either an internal channel or a remote channel allowed by `tools.cron.command_allowed_remotes`. That gate is independent of `tools.exec.allow_remote`, which controls direct exec calls. Non-command reminders do not have that restriction.

### `command_allowed_remotes`

`tools.cron.command_allowed_remotes` defaults to an empty list. With the default empty list, remote channels cannot schedule command jobs.

Entries can be either a channel name or a channel plus chat id:

- `telegram` allows command jobs from any Telegram chat.
- `telegram:1234567890` allows command jobs only from that exact Telegram chat id.
- `*` allows command jobs from every non-empty channel.

Warning: `*` is potentially dangerous because any remote channel that can talk
to PicoClaw can schedule shell commands. Use it only when every enabled remote
channel and chat is trusted to request command execution.

This setting only controls the cron command channel gate. It is independent of
`tools.exec.allow_remote`: remote command jobs do not need `allow_remote`, and
enabling `allow_remote` does not widen this allowlist. The gate does not bypass
`tools.cron.allow_command`, `command_confirm`, `tools.exec.enabled`, or the exec
tool's command safety checks (deny patterns, hardline rules, and risk checks).

Example:

```json
{
  "tools": {
    "cron": {
      "enabled": true,
      "exec_timeout_minutes": 5,
      "allow_command": true,
      "command_allowed_remotes": [
        "telegram:1234567890"
      ]
    },
    "exec": {
      "enabled": true
    }
  }
}
```

`allow_remote` is omitted here: this example allows Telegram command jobs through
the cron allowlist while direct exec from Telegram remains blocked.

## Persistence and Location

Cron jobs are stored in:

```text
<workspace>/cron/jobs.json
```

By default, the workspace is:

```text
~/.picoclaw/workspace
```

If `PICOCLAW_HOME` is set, the default workspace becomes:

```text
$PICOCLAW_HOME/workspace
```

Both the gateway and `picoclaw cron` CLI subcommands use the same `cron/jobs.json` file.

The last successfully saved store is also kept in `cron/jobs.json.bak`. If the primary file is corrupt at startup (for example after a power loss or a bad manual edit), it is moved to `cron/jobs.json.corrupt-<timestamp>`, the backup is restored when usable, and the gateway otherwise starts with an empty job store instead of failing to start. The recovery is logged and reported as a startup warning.

The running gateway watches this file (a `stat` every 2 seconds, scaled up in low-power mode). Hand edits and `picoclaw cron add/remove/enable/disable` take effect without a restart:

- the file replaces the in-memory job list; jobs whose schedule and enabled flag are unchanged keep their next run time, all others are rescheduled
- an invalid JSON file is logged once and ignored; the gateway keeps its current jobs until the next valid edit
- a deleted file is ignored; the gateway keeps its jobs and recreates the file on the next change
- a job removed from the file while it is running finishes, but is not written back
- one-time jobs already in the past are dropped or disabled, same as at startup

Notes:

- one-time `at_seconds` jobs are deleted after they run
- one-time jobs whose scheduled time elapsed while the gateway was down are dropped on the next startup (or disabled when they are not marked for deletion), instead of lingering as enabled jobs that never fire
- recurring jobs stay in the store until removed
- disabled jobs stay in the store and still appear in `picoclaw cron list`
- each run records its outcome in the job state: `state.lastStatus` is `"ok"` on success, `"error"` with the reason in `state.lastError` when the agent turn failed, a scheduled command was disabled or failed, or the result could not be delivered to the job's channel, and `"skipped"` when a due occurrence is dropped because `tools.cron.max_concurrent` is saturated, or defensively if the handler disappears mid-run
- failure text is capped at 1 KiB and passed through the shared credential redactor before it is written to `jobs.json`, so a provider error that echoes a request URL, header, or token cannot grow the store or persist the credential; the same bounded text appears in `runHistory` and the cron tool's `get` output
