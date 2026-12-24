---
description: "The cron tool lets the agent schedule jobs. A job fires as a reminder, as a full agent turn, as a system-message wake-up in the current session, or, when it carries a command, as a shell command."
---
# Cron tool

The `cron` tool lets the agent schedule jobs. A job fires as a reminder, as a full agent turn, as a system-message wake-up in the current conversation session, or — when it carries a `command` — as a shell command. Jobs are stored in the current workspace; see [Scheduled tasks and cron jobs](../reference/cron.md) for schedule types, time zone handling, execution modes, and storage.

| Config | Type | Default | Description |
|--------|------|---------|-------------|
| `tools.cron.enabled` | bool | `true` | Enable the agent-facing `cron` tool and the job scheduler; when `false`, pending jobs are kept but not executed |
| `tools.cron.allow_command` | bool | `true` | Allow command jobs; when `false`, scheduling one still works if the call passes `command_confirm=true` |
| `tools.cron.command_allowed_remotes` | string[] | `[]` | Remote channels (or `channel:chat_id` values) allowed to schedule and run command jobs, independent of `tools.exec.allow_remote`; `*` allows every remote channel |
| `tools.cron.exec_timeout_minutes` | int | `5` | Execution timeout in minutes for command jobs; `0` means no timeout |
| `tools.cron.max_concurrent` | int | `5` | Maximum number of jobs executing at the same time; `0` means unlimited. A due occurrence that finds every slot busy is skipped and recorded with `lastStatus: "skipped"` and a `busy` reason |

Environment overrides use the `PICOCLAW_TOOLS_CRON_` prefix, for example `PICOCLAW_TOOLS_CRON_EXEC_TIMEOUT_MINUTES=10`.

Command jobs must also pass the exec guards: they are rejected when `tools.exec.enabled` is `false`, and scheduling them is restricted to internal channels (`cli`, `system`, `subagent`) or channels listed in `command_allowed_remotes`. The cron allowlist is independent of `tools.exec.allow_remote`, which only controls direct exec calls; PicoClaw re-checks the allowlist when the job fires. Non-command reminders remain available on every channel.

## Tool arguments

| Argument | Type | Required for | Description |
|----------|------|--------------|-------------|
| `action` | string | every call | `add`, `list`, `get`, `update`, `remove`, `enable`, `disable`, or `run` |
| `message` | string | `add` | Reminder/task message shown when the job fires; with `command`, it describes what the command does |
| `job_id` | string | `get`, `update`, `remove`, `enable`, `disable`, `run` | Identifier of the target job |
| `name` | string | — | Optional job display name (used by `add` and `update`) |
| `at_seconds` | int | one-time | Fire once, this many seconds from now (`600` = 10 minutes); the job is removed after it runs |
| `every_seconds` | int | recurring | Recurring interval in seconds (`7200` = every 2 hours) |
| `cron_expr` | string | recurring | Cron expression for complex schedules (`0 9 * * *`) |
| `timezone` | string | — | IANA time zone for `cron_expr` (`Europe/Rome`, `America/New_York`); omitted means the process time zone. On `update`, pass `""` to clear a per-job zone |
| `wake_session` | bool | `false` | Use only for a non-blocking wait in the current session instead of `exec sleep`. With `at_seconds`, when `true` the job resumes the current conversation session with a system message instead of starting a fresh cron session. Rejected with a `command`, `every_seconds`, or `cron_expr` |
| `command` | string | — | Shell command to execute instead of just showing the message (for example `df -h`) |
| `command_confirm` | bool | — | Explicit confirmation for scheduling or modifying a command job; required when `tools.cron.allow_command` is `false` |

Schedule fields are mutually exclusive and at least one is required for `add`; if several are supplied, priority is `at_seconds` > `every_seconds` > `cron_expr`. `timezone` is accepted only with a `cron_expr` schedule: combining it with `at_seconds` or `every_seconds` is rejected instead of silently ignored. `wake_session` defaults to `false` and is meant only for waiting in the current session without blocking a turn with `exec sleep`. It is accepted only with `at_seconds` and cannot be combined with `command`; it stores the caller's `sessionKey`, `agentId`, `channel`, and `chat_id`, and when the timer fires it injects a system message into that same session so the next agent turn keeps the conversation history. When `tools.cron.enabled` is true, standalone foreground `exec sleep` calls in an active conversation are rejected with guidance to use this option instead. On `update`, explicit `wake_session: true` binds the job to the caller's current conversation, `wake_session: false` clears the binding, and omitting it preserves the existing one. Use `get` before editing and `update` to change a job without losing its payload. `run` triggers a job on demand without waiting: execution is asynchronous (same path as the scheduler), the service guarantees it cannot overlap a concurrent scheduled run, and output is delivered to the job's own channel/chat. If every execution slot is occupied, `run` returns a busy error immediately instead of waiting. On remote channels the tool can only list, get, update, run, remove, enable, and disable jobs bound to the current channel/chat. The Pico WebUI channel is single-owner — one shared token and the fixed `pico-user` sender — so its jobs are scoped to the whole channel: a job created in one WebUI conversation remains visible and manageable from every other conversation. Command jobs still require the channel to be allowed by `tools.cron.command_allowed_remotes`.

## Examples

Reminder in 10 minutes:

```json
{"action": "add", "message": "Check the oven", "at_seconds": 600}
```

Wait 10 minutes in this conversation without blocking with `exec sleep`, then resume it:

```json
{"action": "add", "message": "Continue checking the deployment", "at_seconds": 600, "wake_session": true}
```

Hourly command job (with confirmation when `allow_command` is off):

```json
{"action": "add", "message": "Report disk usage", "command": "df -h", "command_confirm": true, "every_seconds": 3600}
```

Reschedule a job while keeping its payload:

```json
{"action": "update", "job_id": "79095b2f5685a0f2", "cron_expr": "30 10 * * *"}
```

Daily job evaluated in New York time regardless of the process time zone:

```json
{"action": "add", "message": "Send the daily report", "cron_expr": "0 9 * * *", "timezone": "America/New_York"}
```

Change only the time zone of an existing cron job, or clear it to fall back to the process zone:

```json
{"action": "update", "job_id": "79095b2f5685a0f2", "timezone": "Europe/Rome"}
```

```json
{"action": "update", "job_id": "79095b2f5685a0f2", "timezone": ""}
```

## Output

`list` shows each job with its schedule and, when known, the last and next run as ISO 8601 timestamps (RFC 3339) carrying the schedule's UTC offset. For cron jobs the offset is the job's own time zone when `timezone` is set, otherwise the process time zone. The schedule line includes the zone name when the job has one:

```text
- Daily report (id: 79095b2f5685a0f2, 0 9 * * * (America/New_York), last run: 2026-10-18T09:00:00-04:00 (ok), next run: 2026-10-19T09:00:00-04:00)
```

One-time jobs show `one-time at <time>`. `get` and `update` return the raw job JSON — including `state.nextRunAtMs` and `state.lastRunAtMs` as epoch milliseconds — plus a derived `localTimes` object with `lastRun` and `nextRun` in the same ISO 8601 format, rendered in the job's time zone when one is set:

```json
{"id": "79095b2f5685a0f2", "localTimes": {"lastRun": "2026-10-18T09:00:00+02:00", "nextRun": "2026-10-19T09:00:00+02:00"}}
```

Rendered times are informational; scheduling and storage always use the raw epoch fields, and the agent does not need shell `date` conversions to report them.

## Silent runs

Monitor jobs can run without posting a message when there is nothing to report. An agent turn suppresses delivery when its final reply is empty (or whitespace-only) or the silence marker `[SILENT]`; a command job suppresses delivery when its output is empty or `[SILENT]`. Every agent-turn cron run is told automatically that `[SILENT]` is available, so the job message only needs to describe what counts as nothing to report. The marker is case-insensitive, may be the whole reply or its own first or last line, and tolerates a short note after it (`[SILENT] no changes`); a marker inside a sentence is treated as normal content. A silent run is still recorded as `ok` in the job state.

```json
{"action": "add", "message": "Check the disk and report only significant changes.", "every_seconds": 3600}
```
