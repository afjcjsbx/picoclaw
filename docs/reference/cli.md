---
description: "PicoClaw CLI reference: chat, Gateway, model and credential management, channels, skills, MCP servers, and scheduled tasks."
---
# CLI Reference

`picoclaw` is the main binary: chat with the agent, start the Gateway, and manage models, credentials, channels, skills, MCP servers, and scheduled tasks from the command line. The browser-based Web UI is served by a separate binary — see the [Web UI & Launcher Guide](../guides/webui.md).

```text
picoclaw [command]
```

Every command accepts the global `--no-color` flag, which disables ANSI colors in the output. Run `picoclaw <command> --help` to see the authoritative flags for your build.

| Group | Purpose |
| --- | --- |
| [`onboard`](#onboard) | Initialize configuration and workspace |
| [`config reset`](#config-reset) | Reset configuration to factory defaults |
| [`status`](#status--version--update) / [`version`](#status--version--update) / [`update`](#status--version--update) | Inspect and update the installation |
| [`usage`](#usage) | Show token usage and cost per session |
| [`backup`](#backup) / [`restore`](#restore) | Create and restore portable snapshots |
| [`agent`](#agent) | Interact with the agent directly |
| [`acp`](#acp) | Run PicoClaw as an Agent Client Protocol stdio agent |
| [`gateway`](#gateway) | Start the Gateway service |
| [`model`](#model) / [`model add`](#model-add) | Show, set, and add models |
| [`auth`](#auth) | OAuth login, credentials, and QR channel setup |
| [`skills`](#skills) | Install and manage skills |
| [`cron`](#cron) | Manage scheduled tasks |
| [`plugin`](#plugin) | Manage agent plugins |
| [`mcp`](#mcp) | Manage MCP servers |

PicoClaw does not include a configuration migration command. Moving from OpenClaw, Hermes, or another agent is a guided process run by a coding agent with access to both repositories; see [Migrating from OpenClaw, Hermes, or another agent](../migration/from-other-agents.md).

## Onboard

Initializes a fresh configuration file and workspace. On first install, run this before anything else. Alias: `o`.

| Flag | Description |
| --- | --- |
| `--enc` | Enable credential encryption (generates an SSH key and prompts for a passphrase) |

```bash
picoclaw onboard
picoclaw onboard --enc
```

## Config reset

Resets the configuration to factory defaults.

| Flag | Description |
| --- | --- |
| `-f, --force` | Skip the confirmation prompt |

```bash
picoclaw config reset --force
```

## Status / version / update

```bash
picoclaw status    # Show configuration, model, and runtime status (alias: s)
picoclaw version   # Show version information (alias: v)
picoclaw update    # Check for a newer release and ask before applying it
```

`update` queries the latest GitHub release first and prints the current and
latest versions. When no newer release exists, it exits without downloading.
When one exists, it asks for confirmation before downloading and replacing the
binary; a non-interactive stdin (for example in a script) applies the update
without prompting. Development builds created by the Makefile (`v0.5.4-128-g…`)
are compared by the tag they are based on. Do not restart or power off the
device while the update is downloading or being applied.

`update` flags:

| Flag | Description |
| --- | --- |
| `--platform` | Target platform (default: current `GOOS`) |
| `--arch` | Target architecture (default: current `GOARCH`) |
| `-u, --url` | Direct URL to a release asset or release page |
| `--check` | Only check for a newer release; never download or apply it |
| `-y, --yes` | Apply the update without asking for confirmation |

## Usage

Reports the provider-reported token usage and cost recorded for each session under `<workspace>/sessions`.

```bash
picoclaw usage                 # Top 20 sessions by total tokens
picoclaw usage --limit 0       # All sessions
picoclaw usage -s cli:default  # One session, with the per-model breakdown
picoclaw usage --json          # Machine-readable output
```

| Flag | Description |
| --- | --- |
| `-s, --session` | Session key or alias to inspect. An alias must name one session; pass the key when several sessions share it. |
| `-n, --limit` | Maximum sessions to list (default 20, `0` shows all). Also applies to `--json`. |
| `--json` | Emit JSON instead of a table. Log lines go to stderr, so stdout stays parseable. |

Each session keeps running totals in its metadata, updated as messages are written. Truncating, compacting, or clearing a session's history does not reduce its totals. The command only reads metadata, so it can run while the gateway is active. Pruning a session also deletes its totals. Sessions written before this version have no totals yet: the gateway counts them from their files when it starts, and `picoclaw usage` counts them on the fly until then.

Input tokens are split into fresh prompt tokens, cache reads, and cache writes, each shown with its percentage of all input tokens. Percentages are rounded to one decimal and may not add up to exactly 100%. Costs are the amounts providers report; a session whose provider reports no cost shows `-` in tables.

## Agent

Interact with the agent directly. Without `-m`, it starts an interactive terminal session.

| Flag | Description |
| --- | --- |
| `-m, --message` | Send a single message (non-interactive mode) |
| `--model` | Model to use for this run |
| `-s, --session` | Session key (default `cli:default`) |
| `-d, --debug` | Enable debug logging |

```bash
picoclaw agent
picoclaw agent -m "Summarize today's cron output" --model claude-sonnet-4.6
picoclaw agent -s my-project -m "What changed in the workspace?"
```

## ACP

Runs PicoClaw as a standalone [Agent Client Protocol](https://agentclientprotocol.com/protocol/overview) agent. The command speaks newline-delimited JSON-RPC 2.0 over stdin/stdout and is intended for clients such as Paseo and Zed. stdout contains only ACP messages; logs and errors go to stderr.

> This command is only available in builds compiled with the `acp` build tag.
> Default builds do not include it. See [Enable ACP](../guides/custom-builds.md#enable-acp).

| Flag | Description |
| --- | --- |
| `--cwd` | Workspace root; defaults to the current directory |
| `--model` | Initial model alias for new sessions |
| `--max-sessions` | Maximum ACP sessions in the process (default 32) |
| `--max-message-bytes` | Maximum incoming ACP message size (default 1 MiB) |
| `-d, --debug` | Enable debug logging on stderr |

```bash
picoclaw acp --cwd /path/to/workspace
```

The current implementation supports initialization, session creation and loading with history replay, prompt turns, message/thought/tool updates, cancellation, permission requests, slash-command advertisement, and per-session model/mode selection. Session-scoped MCP servers are accepted and ignored; additional workspace roots and client-provided system prompts are not supported yet.

Exit codes are `0` for a clean client disconnect, `2` for configuration/startup failures, and `3` for unrecoverable runtime failures.

## Gateway

Starts the long-running service that owns channels, tools, cron, and the HTTP endpoints. Alias: `g`. See the [Gateway HTTP API](gateway-api.md) for endpoints and the [Debugging guide](../operations/debug.md) for log details.

| Flag | Description |
| --- | --- |
| `-E, --allow-empty` | Continue starting even when no default model is configured |
| `-d, --debug` | Enable debug logging |
| `-T, --no-truncate` | Disable string truncation in debug logs |
| `--host` | Host address for gateway binding (overrides `gateway.host` for this run) |

```bash
picoclaw gateway
picoclaw gateway --debug
picoclaw gateway -E --host 0.0.0.0
```

## Model

Shows or changes the default model.

- `picoclaw model` — show the current default model.
- `picoclaw model <model_name>` — set the default model.
- `picoclaw model local-model` — special value for a local vLLM server (default `localhost:8000`, no API key required).

```bash
picoclaw model                      # Show current default
picoclaw model gpt-5.2              # Set default model
picoclaw model local-model          # Use a local vLLM server
```

### Model add

Adds a model entry by querying an OpenAI-compatible endpoint (`GET <api-base>/models`) and sets it as default. If `--model` is omitted, available models are listed and you pick one interactively; when provided, the entry is written without contacting the server.

| Flag | Description |
| --- | --- |
| `-b, --api-base` | API base URL (required), e.g. `https://api.openai.com/v1` |
| `-k, --api-key` | API key (required) |
| `-m, --model` | Model id; skips the interactive picker and the network call |
| `-n, --name` | Local alias written to `model_list` and used as the default model name (default `custom-prefer`) |
| `--type` | Endpoint type; only `openai-compatible` is supported today |

```bash
picoclaw model add --api-base https://api.openai.com/v1 --api-key sk-...
picoclaw model add -b http://localhost:8000/v1 -k dummy -m my-model -n local
```

## Auth

Manages credentials and channel QR flows. Providers and `model_list` setup are covered in [Providers & Model Configuration](../guides/providers.md).

| Subcommand | Purpose |
| --- | --- |
| `auth login` | Login via OAuth or paste a token |
| `auth logout` | Remove stored credentials (`-p, --provider` for one provider; empty = all) |
| `auth status` | Show current auth status |
| `auth models` | Show available models for the authenticated providers |
| `auth wecom` | Scan a WeCom QR code and configure `channels.wecom` (`--timeout`, default 5m) |
| `auth weixin` | Connect a WeChat personal account via QR code |

`auth login` flags:

| Flag | Description |
| --- | --- |
| `-p, --provider` | Provider to login with (`openai`, `anthropic`, `google-antigravity`, `antigravity`) |
| `--device-code` | Use the device code flow (for headless environments) |
| `--no-browser` | Do not auto-open a browser during OAuth login |
| `--setup-token` | Use the setup-token flow for Anthropic (from `claude setup-token`) |

`auth weixin` flags:

| Flag | Default | Description |
| --- | --- | --- |
| `--timeout` | `300` | Login timeout in seconds |
| `--proxy` | *(none)* | HTTP proxy URL (e.g. `http://localhost:7890`) |
| `--base-url` | `https://ilinkai.weixin.qq.com/` | iLink API base URL |

```bash
picoclaw auth login --provider anthropic
picoclaw auth login --provider openai --device-code
picoclaw auth wecom
picoclaw auth weixin --timeout 300
picoclaw auth weixin --proxy http://localhost:7890
```

## Skills

Manages installed skills, builtin skills, and registry installs. See the [Skills Authoring Guide](../guides/skills-authoring.md) for the `SKILL.md` format and [Skills tools](../tools/skills.md) for registry settings.

| Subcommand | Purpose |
| --- | --- |
| `skills list` | List installed skills |
| `skills show <name>` | Show skill details |
| `skills search [query]` | Search available skills |
| `skills install <owner>/<repo>/<path>` | Install a skill from GitHub, or `--registry <name> <slug>` from a configured registry |
| `skills remove <name>` | Remove an installed skill (aliases: `rm`, `uninstall`) |

```bash
picoclaw skills list
picoclaw skills install sipeed/picoclaw-skills/weather
picoclaw skills install --registry clawhub github
```

## Cron

Manages scheduled tasks that deliver agent-generated messages to a channel. Alias: `c`. Job behavior, delivery modes, and storage are documented in [Scheduled Tasks and Cron Jobs](cron.md).

| Subcommand | Purpose |
| --- | --- |
| `cron add` | Add a new scheduled job |
| `cron list` | List all scheduled jobs |
| `cron enable <id>` / `cron disable <id>` | Enable or disable a job |
| `cron remove <id>` | Remove a job by ID |

`cron add` flags:

| Flag | Description |
| --- | --- |
| `-n, --name` | Job name |
| `-m, --message` | Message for the agent |
| `-c, --cron` | Cron expression (e.g. `'0 9 * * *'`) |
| `--tz` | IANA time zone for `--cron` (e.g. `Europe/Rome`); defaults to the process time zone |
| `-e, --every` | Run every N seconds |
| `--channel` | Channel for delivery |
| `--to` | Recipient for delivery |

```bash
picoclaw cron add --name "Morning brief" --message "Summarize my calendar" --cron "0 9 * * *" --channel telegram --to 123456789
picoclaw cron add --name "NY open" --message "Market opens" --cron "0 9 * * *" --tz America/New_York
picoclaw cron list
picoclaw cron disable 1
```

## Plugin

Manages agent plugin entries in `config.json`. Full reference: [Plugin CLI](plugins-cli.md).

| Subcommand | Purpose |
| --- | --- |
| `plugin list` | List installed plugins |
| `plugin show <name>` | Show plugin details |
| `plugin add <name> <path-or-url>` | Add or update a plugin |
| `plugin remove <name>` | Remove a plugin (alias: `rm`) |
| `plugin enable <name>` / `plugin disable <name>` | Enable or disable a plugin |
| `plugin edit` | Open the plugin config in `$EDITOR` |
| `plugin init` | Scaffold a new plugin package |
| `plugin validate <path>` | Validate a plugin package |
| `plugin test <name>` | Test a plugin |

## MCP

Manages MCP server entries in `config.json`. The dedicated workflow with examples lives in [MCP Server CLI](mcp-cli.md).

| Subcommand | Purpose |
| --- | --- |
| `mcp add <name> <command-or-url> [args...]` | Add or update an MCP server |
| `mcp list` | List configured servers (`--status` pings enabled servers) |
| `mcp show <name>` | Show details and tools for a server |
| `mcp test <name>` | Test connectivity |
| `mcp edit` | Open the PicoClaw config in `$EDITOR` |
| `mcp remove <name>` | Remove a server from config |
| `mcp login <name>` / `mcp logout <name>` | Manage browser OAuth credentials for a server |

`mcp add` highlights: `-t, --transport` (`stdio`, `http`/`streamable-http`, `sse`; default `stdio`), `-e, --env KEY=value` (repeatable), `--env-file`, `-H, --header`, `--inherit-env`, `--deferred`/`--no-deferred`, `-f, --force`.

```bash
picoclaw mcp add filesystem npx -y @modelcontextprotocol/server-filesystem ~/notes
picoclaw mcp add remote https://example.com/mcp --transport http
picoclaw mcp list --status
```

## Backup

Creates a portable snapshot of the migratable PicoClaw state: home, workspace, sessions, memory, skills, cron jobs, auth files, config/`.security.yml` outside the home, and the credential SSH key. Caches, logs, temporary files, and sandbox runtime directories are skipped. A `MANIFEST.json` with per-file SHA-256 hashes and the config schema version is stored inside the archive. Scan and write progress is printed to stderr; the final summary goes to stdout. See [Backup and restore](../operations/backup-restore.md).

| Flag | Description |
| --- | --- |
| `-o, --output` | Output archive (default: `picoclaw-backup-<timestamp>.tar.gz` in the current directory) |
| `--home` | PicoClaw home to archive (default: `PICOCLAW_HOME` or `~/.picoclaw`) |
| `--config` | Config file path (default: `<home>/config.json` or `PICOCLAW_CONFIG`) |
| `--ssh-key` | Credential SSH key path (default: `PICOCLAW_SSH_KEY_PATH` or `~/.ssh/picoclaw_ed25519.key`) |
| `--encrypt` | Encrypt with a passphrase (AES-256-GCM + scrypt) |
| `--passphrase-file` | Read the passphrase from a file instead of the terminal |
| `--allow-running` | Best-effort backup while the gateway runs (not recommended) |
| `-f, --force` | Overwrite an existing output archive |
| `--dry-run` | Show what would be archived without writing |

The passphrase can also come from `PICOCLAW_BACKUP_PASSPHRASE`. It is never accepted as a command-line flag and never stored in the archive.

```bash
picoclaw backup
picoclaw backup --encrypt -o /media/usb/picoclaw.tar.gz
PICOCLAW_BACKUP_PASSPHRASE='a-long-enough-passphrase' picoclaw backup --encrypt
picoclaw backup --dry-run
```

## Restore

Restores a snapshot created by `picoclaw backup`. The archive is verified against its manifest before anything is written to the target.

| Flag | Description |
| --- | --- |
| `--home` | Target PicoClaw home (default: `PICOCLAW_HOME` or `~/.picoclaw`) |
| `--config` | Target config file path |
| `--ssh-key` | Target credential SSH key path |
| `--passphrase-file` | Read the archive passphrase from a file |
| `-f, --force` | Restore over an existing installation; creates a pre-restore safety archive |
| `--allow-running` | Best-effort restore while the gateway runs (not recommended) |
| `--no-ssh-key` | Keep the target SSH key instead of restoring the archived one |
| `--no-safety-backup` | Do not create the automatic pre-restore archive |
| `--dry-run` | Read the manifest and check the target without writing |

```bash
picoclaw restore picoclaw-backup.tar.gz
picoclaw restore backup.tar.gz.enc
picoclaw restore backup.tar.gz --force
picoclaw restore backup.tar.gz --dry-run
```

A newer config schema is refused unless `--force` is given. An older schema is restored and migrated on the next start. Absolute JSON config paths under the source home are rewritten to the target home. Files already present in the target are preserved unless the archive contains the same path.
