---
description: "Fork and kill tools spawn real PicoClaw gateway processes that share the current configuration and are controlled over A2A."
---
# Forked PicoClaw processes

The `fork` tool starts a **new PicoClaw gateway process**, not an in-process subagent. The child loads the same configuration file as the parent (models, tools, agents, workspace, security store) and exposes its own loopback A2A endpoint. The parent controls it through the existing A2A tools (`a2a_call`, `a2a_discover`, `a2a_poll`, `a2a_cancel`).

| Tool | Switch (default) | What it does |
|------|------------------|--------------|
| `fork` | `tools.fork.enabled` (`true`) | Start a child process and register it as a dynamic A2A agent |
| `kill` | `tools.kill.enabled` (`true`) | Stop a child process and remove its A2A agent |

## `fork`

Arguments:

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `name` | string | no | Unique A2A agent name for the child (1-64 chars: letters, digits, `.`, `_`, `-`). Defaults to `fork-<id>` |

Example flow:

```text
fork(name="researcher")
→ Forked PicoClaw child_id=a1b2c3d4 pid=4242 agent=researcher url=http://127.0.0.1:41234

a2a_call(agent="researcher", message="Summarize these logs")
→ [researcher] state=completed ... answer ...

kill(child_id="a1b2c3d4")
→ Killed fork child child_id=a1b2c3d4 pid=4242 agent=researcher
```

`fork` waits until the child's A2A endpoint is ready (and its bearer token is accepted) before returning. The child's bearer token is generated per child, kept in the parent's A2A hub, and never returned to the model. Each child gets its own A2A port and its own gateway health port on `127.0.0.1`.

## `kill`

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `child_id` | string | yes | `child_id` returned by `fork` |

`kill` unregisters the A2A agent first, sends `SIGTERM` to the child process tree, waits for a graceful exit, and falls back to `SIGKILL`. If the child had already exited, `kill` cleans up the stale entry and reports that it had already exited.

## What the child shares and what it overrides

The child is started as `picoclaw gateway` with `PICOCLAW_CONFIG` and `PICOCLAW_HOME` pointing at the parent's configuration and home, so providers, tools, agents, skills, credentials and the workspace are the same. Only the runtime-only pieces that would conflict with the parent are overridden in memory:

- `channel_list` is replaced with a single enabled `a2a` channel on `127.0.0.1` with the child's port and bearer token (other channels such as Telegram/Discord are not started in the child);
- the gateway health listener uses a free loopback port;
- config hot reload is disabled in the child;
- the cron scheduler, heartbeat and device monitor are not started (they share the parent's workspace);
- the child uses `<PICOCLAW_HOME>/forks/<child_id>/` for its logs and exec-session journal, and does not touch the parent's PID file.

Forked children are removed automatically when their parent process exits. Their runtime directory is removed by `kill`.

## Configuration

```json
{
  "tools": {
    "fork": { "enabled": true },
    "kill": { "enabled": true }
  }
}
```

Both tools are enabled by default and can be disabled individually (`PICOCLAW_TOOLS_FORK_ENABLED`, `PICOCLAW_TOOLS_KILL_ENABLED`). When `fork` is enabled, the `a2a_*` tools are registered even if `a2a_agents` is empty, because forked children are added as A2A peers at runtime.
