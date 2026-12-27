---
title: "Migrating from OpenClaw, Hermes, or another agent"
description: "Guided migration to PicoClaw: give a coding agent both repositories and the real config paths, review its migration inventory, then verify the result."
---

# Migrating from OpenClaw, Hermes, or another agent

PicoClaw no longer ships a `picoclaw migrate` command. A fixed converter parses one snapshot of another agent's configuration, and that snapshot drifts as soon as either project changes a field, a default, a channel plugin, or a runtime state format. The result is a migration that looks successful but silently drops settings.

The supported approach is a **guided migration run by an AI coding agent**. You give the agent:

- the source agent's repository and exact version,
- the PicoClaw repository and exact version,
- the locations of the source configuration and data,
- the locations PicoClaw reads,
- the features you actually use.

The agent reads the current schemas and docs from both repositories, proposes a mapping, writes the new configuration, and reports what it could not map. You review and approve the result.

## Before you start

1. **Stop both agents.** Stop the source gateway and any running PicoClaw process so no file changes while you copy it.
2. **Back up both data directories.** Keep the source untouched until the new installation has been verified.

   ```bash
   # OpenClaw example. Use the Hermes or other agent home if that is your source.
   cp -a ~/.openclaw "$HOME/.openclaw.backup-$(date +%Y%m%d-%H%M%S)"

   # PicoClaw target
   cp -a ~/.picoclaw "$HOME/.picoclaw.backup-$(date +%Y%m%d-%H%M%S)"
   ```

3. **Record exact versions.** Use the source agent's `--version` output and, when available, the repository tag or commit. Do the same for PicoClaw. A migration written against a different release is guesswork.
4. **Inventory what you use.** List enabled model providers and fallbacks, channels, agents, tools, MCP servers, skills, scheduled jobs, heartbeat tasks, memory, plugins, and custom prompts. The agent cannot preserve what you do not tell it about.
5. **Keep live secrets out of the conversation.** Give the agent redacted copies of configuration files. Put real API keys and tokens into `~/.picoclaw/.security.yml` yourself after the migration, or use a local agent whose transcript never leaves the machine. Do not paste secrets into a cloud model chat.

## Give the agent both repositories and the real paths

The migration agent needs file access, not just a description. A general chat model cannot inspect a schema it was not given, and it will invent fields when the target schema is missing.

Provide all of the following:

| Input | Why it matters |
| --- | --- |
| Source repository URL + tag/commit | The agent must read the config loader, schema, docs, and migration notes for that exact release. |
| PicoClaw repository URL + tag/commit | The agent must read the current config structs, defaults, examples, and docs instead of relying on training data. |
| Source config path | Usually one file, but some agents split secrets and state into separate files. |
| Source data/workspace path | Prompt files, skills, memory, cron jobs, and plugins live here, not in the main config. |
| PicoClaw home and workspace | The default is `~/.picoclaw` with `~/.picoclaw/workspace`; confirm any `PICOCLAW_HOME` override. |
| Feature inventory | Tells the agent which parts deserve a careful mapping and which can be dropped. |
| Constraints | For example: keep Telegram working, do not lose memory, do not copy session history. |

If the agent cannot run locally, clone both repositories into a scratch directory and give it read access to the config copies. Do not let it edit the live source installation.

## Where the configuration lives

### PicoClaw (target)

| What | Default location |
| --- | --- |
| Main configuration | `~/.picoclaw/config.json` |
| Secrets | `~/.picoclaw/.security.yml` (set `chmod 600`) |
| Workspace | `~/.picoclaw/workspace/` |
| Agent instructions and persona | `workspace/AGENT.md` (legacy `AGENTS.md` is still read), `workspace/SOUL.md`, `workspace/IDENTITY.md` |
| User profile | `workspace/USER.md` |
| Long-term memory | `workspace/memory/MEMORY.md` and daily notes under `workspace/memory/YYYYMM/YYYYMMDD.md` |
| Skills | `workspace/skills/` |
| Custom prompt commands | `workspace/commands/` |
| Plugins | `workspace/plugins/` and `~/.picoclaw/plugins/` |
| Scheduled jobs | `workspace/cron/jobs.json` (managed with `picoclaw cron`) |
| Sessions and runtime state | `workspace/sessions/` and `workspace/state/` (not portable from another agent) |

`PICOCLAW_HOME` relocates the PicoClaw data directory. `PICOCLAW_CONFIG` points at a specific configuration file. See the [Configuration Guide](../guides/configuration.md) for the full layout and the [Providers & Models Guide](../guides/providers.md) for `model_list`.

### OpenClaw (source)

- Main configuration: `~/.openclaw/openclaw.json`. It is JSON5, so it may contain comments and trailing commas; PicoClaw expects strict JSON.
- Workspace: normally `~/.openclaw/workspace/`, containing the agent's prompt files, memory, and skills.
- Other state (sessions, credentials, plugins, devices) also lives under `~/.openclaw/`.
- OpenClaw environment overrides exist, so ask the agent to confirm the active paths from the source repository instead of assuming the defaults.
- Source repository: <https://github.com/openclaw/openclaw>. Documentation: <https://docs.openclaw.ai>.

### Hermes (source)

- Main configuration: `~/.hermes/config.yaml`.
- Secrets: `~/.hermes/.env`.
- Other state (memories, skills, sessions, cron, tools, profiles) lives under `~/.hermes/`; profiles use `~/.hermes/profiles/`.
- `HERMES_HOME` can relocate the home directory.
- Source repository: <https://github.com/NousResearch/hermes-agent>.

### Other agents

Find the configuration entry point in the source repository or its documentation, then pass the repository, version, and path to the agent. Typical names are `config.json`, `config.yaml`, or a TOML file under `~/.<agent>/`. Ask the source agent's CLI for a config path when one exists, for example `openclaw config get` or `hermes config`.

## Prompt to give the migration agent

Paste this prompt into a coding agent that has access to both repositories and the configuration copies. Replace every `<...>` placeholder before sending it.

```text
You are performing a guided migration to PicoClaw. Work from the source and target repositories, not from memory or assumptions.

Source agent: <name and version>
Source repository: <URL> at <tag or commit>
Source config file: <path>
Source data/workspace directory: <path>

Target agent: PicoClaw
Target repository: <URL> at <tag or commit>
Target home: <path> (default ~/.picoclaw)
Target config file: <path> (default ~/.picoclaw/config.json)

Features I use: <models/providers and fallbacks, channels, agents, tools, MCP servers, skills, cron jobs, heartbeat, memory, plugins, custom prompts>
Constraints: <for example: keep Telegram working, preserve memory and skills, do not copy chat history>

Rules:
1. Read the source repository's config loader, schema, defaults, examples, and docs for the exact source version. Read PicoClaw's current config structs, defaults, examples, and docs for the target version. Cite the files you used.
2. Before writing anything, produce an inventory table with one row per meaningful setting: source setting, current value, proposed PicoClaw target, status (direct, adapted, unsupported, or decision needed), and evidence paths. Stop and ask me about every row marked "decision needed".
3. Never invent a PicoClaw field. Use only fields that exist in the target repository. Validate the final JSON.
4. Preserve behavior, not syntax. Map model providers and fallbacks, enabled channels, agent prompts and personas, tool policies, MCP servers, skills, scheduled jobs, heartbeat tasks, memory, and workspace files. Do not copy a setting just because both sides have a field with the same name.
5. Do not copy secrets into config.json, Markdown files, logs, or this conversation. Use placeholders in the plan; I will put the real values into ~/.picoclaw/.security.yml with chmod 600. Never print a secret value.
6. Copy prompt files and skills only after comparing them with PicoClaw's expected filenames, frontmatter, and limits. Keep a backup of every file you replace.
7. Do not convert chat sessions, SQLite state, OAuth tokens, credential stores, or plugin binaries. List them as manual or unsupported and leave the source installation untouched.
8. Write proposed files to a staging directory first, show me the diff, and wait for my approval before changing anything under ~/.picoclaw.
9. After applying the migration, run `picoclaw status`, `picoclaw agent -m "Reply with OK"`, `picoclaw cron list`, `picoclaw skills list`, and `picoclaw mcp list`. Report each result.
10. Finish with a report: files changed, settings migrated, settings intentionally skipped, manual follow-ups, verification results, and rollback steps.

Ask me for anything you cannot determine from the repositories or the configuration copies.
```

The staging step matters. It lets you review the proposed `config.json`, workspace files, and secret placeholders before the agent touches the live installation.

## Feature mapping checklist

Use this table to sanity-check the agent's inventory. The final authority is the current PicoClaw schema and documentation in the target repository.

| Area | PicoClaw destination | Notes |
| --- | --- | --- |
| Model providers, models, fallbacks | `model_list` plus `agents.defaults.model` | Use the [Providers & Models Guide](../guides/providers.md). API keys belong in `.security.yml`. |
| Chat channels | `channel_list` | Enable only the channels you use and re-enter tokens securely. See [Chat Apps](../guides/chat-apps.md). |
| Agent identity and instructions | `workspace/AGENT.md`, `workspace/SOUL.md`, `workspace/IDENTITY.md` | `AGENTS.md` is accepted as a legacy name; prefer `AGENT.md`. Frontmatter controls per-agent tools and skills. |
| User profile | `workspace/USER.md` | PicoClaw injects it through the memory block and enforces a character limit. |
| Long-term memory | `workspace/memory/MEMORY.md` and `workspace/memory/YYYYMM/YYYYMMDD.md` | Rewrite entries into PicoClaw's memory format; do not copy a foreign memory database. |
| Skills | `workspace/skills/<name>/SKILL.md` | Keep or adapt the frontmatter; see [Authoring Skills](../guides/skills-authoring.md). |
| Tool policies and sandboxing | `tools` in `config.json` | PicoClaw tool names and policy fields differ from other agents. See [Tools Configuration](../reference/tools_configuration.md). |
| MCP servers | `tools.mcp.servers` | `picoclaw mcp add` is the safest way to create entries. See [MCP Server CLI](../reference/mcp-cli.md). |
| Scheduled jobs | `workspace/cron/jobs.json` via `picoclaw cron` | Schedule syntax and delivery targets may need translation. See [Cron & Scheduled Tasks](../reference/cron.md). |
| Heartbeat tasks | `workspace/HEARTBEAT.md` | PicoClaw reads tasks after the marker line; rewrite the content instead of copying another agent's format. |
| Plugins and extensions | `workspace/plugins/`, `~/.picoclaw/plugins/`, `plugins` config | Plugin binaries and packages are not portable; reinstall or rewrite. See [Installing Plugins](../guides/plugins.md). |
| Chat history and sessions | None | PicoClaw stores its own sessions under `workspace/sessions/`. Archive the source history and start fresh. |
| Credentials and OAuth tokens | None | Re-authenticate with `picoclaw auth login`; never copy another agent's token store. |

## Verify the migration

With the source stopped and the new configuration in place:

```bash
picoclaw status
picoclaw agent -m "Reply with OK"
picoclaw cron list
picoclaw skills list
picoclaw mcp list
```

Then start the gateway and test each enabled channel with a real message:

```bash
picoclaw gateway
```

Also check:

- `config.json` is valid JSON (`jq . ~/.picoclaw/config.json`).
- `~/.picoclaw/.security.yml` has `chmod 600` and is excluded from version control.
- The default model answers, and each configured fallback is reachable.
- Scheduled jobs appear in `picoclaw cron list` and use the intended timezone.
- Skills load without frontmatter errors.
- MCP servers connect with `picoclaw mcp test <name>`.
- Logs under `~/.picoclaw/logs/` show no channel or provider startup errors.

## Roll back

If anything is wrong, stop the gateway, restore the PicoClaw backup, and restart the previous agent from its untouched home directory.

```bash
# Stop PicoClaw first.
BACKUP_DIR="$HOME/.picoclaw.backup-20261203-120000"  # use your actual backup
test -d "$BACKUP_DIR" && rm -rf "$HOME/.picoclaw" && mv "$BACKUP_DIR" "$HOME/.picoclaw"
```

Keep the source agent's backup until the new installation has passed verification. Do not delete source sessions or credentials as part of the migration.

## Related documentation

- [Configuration Guide](../guides/configuration.md)
- [Providers & Models](../guides/providers.md)
- [Chat Apps](../guides/chat-apps.md)
- [Tools Configuration](../reference/tools_configuration.md)
- [Skills Authoring](../guides/skills-authoring.md)
- [Cron & Scheduled Tasks](../reference/cron.md)
- [Migration notes](README.md)
