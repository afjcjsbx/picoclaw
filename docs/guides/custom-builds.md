---
description: "Build PicoClaw yourself: channel selection tags, the seahorse, sqlite and no_mcp build options, and the measured binary size for each configuration."
---
# Custom Builds

PicoClaw's standard builds include the built-in channel set except deprecated
opt-in drivers such as VK, plus Seahorse, MCP and plugin support. Go build tags
let you produce a smaller `picoclaw` executable when you know at build time
which channels, context manager and integrations you will use.

These tags affect the executable being built. They do not remove packages from
the source tree or from `go.mod`, and they do not change other binaries such as
`cmd/membench`.

## The `goolm` and `stdjson` Tags

These two tags appear in every Makefile example. They are pass-through tags for
dependencies, not for PicoClaw's own packages:

| Tag | Dependency | Effect |
| --- | --- | --- |
| `goolm` | `maunium.net/go/mautrix` (Matrix) | Selects the pure-Go olm cryptography implementation instead of the system `libolm` C library. Required for `CGO_ENABLED=0` builds. Without it, Matrix E2EE falls back to `libolm` which needs CGO. |
| `stdjson` | `github.com/bytedance/sonic` | Disables sonic's SIMD-accelerated JSON parser and falls back to stdlib `encoding/json`. Required on architectures where sonic's native implementation is unavailable (mipsle, s390x, loong64, riscv64). |

Omit `goolm` only if you are building with CGO enabled and have `libolm` installed
on the target system. Omit `stdjson` only on amd64 or arm64 targets where sonic
runs. For any other target or a fully static build, keep both.

## Default Build

The regular Makefile targets use `GO_BUILD_TAGS=goolm,stdjson`. Without
`custom_channels`:

- All channel drivers supported by the target are registered, except opt-in
  drivers: Mail and deprecated VK.
- Mail is excluded. To include it, use a `custom_channels` build with the
  `channel_mail` tag.
- VK is excluded. To include it, use a `custom_channels` build with the
  `channel_vk` tag.
- Seahorse is included on supported targets.
- MCP and plugin support are included.
- Matrix may be unavailable on targets where its SQLite/crypto dependencies
  do not build.
- The native WhatsApp implementation is not included unless the separate
  `whatsapp_native` tag is set. The WhatsApp Native channel package otherwise
  provides a stub that reports this at runtime.

For the ordinary build, leave `GO_BUILD_TAGS` at its default:

```bash
make build
```

## Select Channels

Add `custom_channels` to switch from the default full set to an explicit set.
Then add one `channel_<name>` tag for every channel to include. For example:

```bash
make build GO_BUILD_TAGS='goolm,stdjson,custom_channels,channel_telegram,channel_discord'
```

Available channel tags:

| Tag | Channel |
| --- | --- |
| `channel_a2a` | A2A (Agent-to-Agent) |
| `channel_deltachat` | Delta Chat |
| `channel_dingtalk` | DingTalk |
| `channel_discord` | Discord |
| `channel_feishu` | Feishu |
| `channel_irc` | IRC |
| `channel_line` | LINE |
| `channel_mail` | Mail (IMAP/SMTP, opt-in) |
| `channel_matrix` | Matrix |
| `channel_maixcam` | MaixCam |
| `channel_mqtt` | MQTT |
| `channel_onebot` | OneBot |
| `channel_pico` | Pico |
| `channel_qq` | QQ |
| `channel_slack` | Slack |
| `channel_slack_webhook` | Slack Webhook |
| `channel_teams_webhook` | Teams Webhook |
| `channel_telegram` | Telegram |
| `channel_vk` | VK (deprecated, opt-in) |
| `channel_wecom` | WeCom |
| `channel_weixin` | Weixin |
| `channel_whatsapp` | WhatsApp Bridge |
| `channel_whatsapp_native` | WhatsApp Native |

If `custom_channels` is set without any `channel_<name>` tags, no built-in
channel drivers are registered. The channel configuration schema remains in
the binary, but an omitted driver cannot be enabled by changing configuration
at runtime.

### Opt-in Channels

Mail is not part of the default build. Include it by adding both
`custom_channels` and `channel_mail`, plus the tag of every other channel you
need. For example, a Telegram + Mail build:

```bash
make build GO_BUILD_TAGS='goolm,stdjson,custom_channels,channel_telegram,channel_mail'
```

### Deprecated Channels

VK is deprecated and excluded from the default build. Existing configurations
can keep using it by adding both `custom_channels` and `channel_vk` to the
build tags. Because `custom_channels` switches to an explicit channel set, list
every other channel you need as well. For example, a Telegram + VK build:

```bash
make build GO_BUILD_TAGS='goolm,stdjson,custom_channels,channel_telegram,channel_vk'
```

### Platform and WhatsApp Notes

Matrix is not compiled on `mipsle`, NetBSD, Android, or FreeBSD/ARM because of
upstream SQLite and crypto dependency limitations. Selecting `channel_matrix`
does not make it available on those targets.

In a `custom_channels` build, the native WhatsApp implementation requires
**both** `channel_whatsapp_native` and `whatsapp_native`. The first includes
its channel registration; the second selects the real `whatsmeow`
implementation instead of the lightweight stub. In the standard full-channel
build, registration is already included, so only `whatsapp_native` is needed
to select the real implementation. For example:

```bash
make build GO_BUILD_TAGS='goolm,stdjson,custom_channels,channel_telegram,channel_whatsapp_native,whatsapp_native'
```

## Omit Seahorse

Seahorse is PicoClaw's built-in memory system. The `seahorse` context manager
(enabled with `context_manager: seahorse` in the agent defaults) keeps a local
SQLite database, `sessions/seahorse.db`, with an FTS5 index over the session
history, so the agent can retrieve and compact older context. See
[Seahorse Memory](../architecture/seahorse-memory.md) for how the index,
compaction, and retrieval work, and
[Session Startup Cost and Automatic Pruning](../architecture/session-startup-and-pruning.md)
for startup cost and pruning operations.

The `no_seahorse` tag excludes the Seahorse context manager from the main
`picoclaw` executable. This also removes the `pkg/seahorse` import and its
`modernc.org/sqlite` dependency from that executable when no other selected
feature needs SQLite.

For a Telegram-only build without Seahorse:

```bash
make build GO_BUILD_TAGS='goolm,stdjson,custom_channels,channel_telegram,no_seahorse'
```

Building without Seahorse also lowers the runtime footprint: the agent skips
the SQLite bootstrap of every known session at startup, and no `seahorse.db`
has to be written or maintained. This is the right choice when an external
system provides memory instead, for example the [Mem0 plugin](plugins.md#mem0).

When Seahorse is omitted, PicoClaw still recognizes `context_manager: seahorse`
as a configured manager, but its factory reports that Seahorse is absent from
the build. The existing context-manager resolver logs a warning and falls back
to the legacy context manager. This avoids silently behaving as if the
SQLite-backed Seahorse manager were active.

The default build does not set `no_seahorse` and keeps the current behavior.
The tag does not delete the Seahorse package or remove SQLite from `go.mod`;
other packages and tools in the repository still use them.

## SQLite Dependencies

`no_seahorse` removes SQLite only when Seahorse is the remaining SQLite user in
the selected executable. The standard full-channel build still includes
Matrix, which uses SQLite independently. WhatsApp Native also uses SQLite when
its real implementation is built.

To omit SQLite from the main executable, use a custom channel set without
Matrix or the real WhatsApp Native implementation, and add `no_seahorse`. For
example:

```bash
make build GO_BUILD_TAGS='goolm,stdjson,custom_channels,channel_telegram,no_seahorse'
```

If Matrix is selected, or if the real WhatsApp Native implementation is
enabled, SQLite remains linked even when `no_seahorse` is set.

You can inspect the main executable's dependency list for a given build profile:

```bash
go list -deps -tags 'goolm,stdjson,custom_channels,channel_telegram,no_seahorse' ./cmd/picoclaw \
  | rg 'pkg/seahorse|modernc.org/sqlite'
```

For the example above, the command should produce no output. `go.mod` still
declares SQLite because the default build and other repository targets need it.

## Omit MCP and Plugins

The `no_mcp` tag builds `picoclaw` without MCP and without Agent Plugins. The
two are removed together because plugins deliver their tools and hooks through
MCP servers. The tag removes:

- the MCP client SDK (`github.com/modelcontextprotocol/go-sdk`) and the JSON,
  schema and OAuth code it pulls in, together with the MCP runtime: server
  connections, `mcp_<server>_<tool>` tools, tool discovery for deferred
  servers, lazy start, reconnect and MCP OAuth;
- the plugin runtime, including plugin MCP tools, hooks and published skills;
- the working `picoclaw mcp` and `picoclaw plugin` commands. Both stay as
  hidden placeholders that fail with a message saying the build excludes them,
  and the `/list plugins` chat command replies that it is unavailable.

What stays the same:

- `tools.mcp` and `plugins` remain valid in `config.json`, so one configuration
  file works with both kinds of build. The agent logs a single warning at
  startup when MCP servers or plugins are enabled but ignored.
- The gateway still serves `/internal/mcp/status` and `/internal/mcp/reconnect`.
  The status endpoint reports the MCP runtime as unavailable, and the Web UI
  lists configured servers as not running. A reconnect request fails with an
  explanatory error.
- Workspace and global skills work as before. Only skills published by plugins
  are missing.

For a Telegram-only build without MCP and plugins:

```bash
make build GO_BUILD_TAGS='goolm,stdjson,custom_channels,channel_telegram,no_mcp'
```

The tag combines with `custom_channels` and `no_seahorse`; the three are
independent. As with the other tags, the packages stay in the source tree and
the modules stay in `go.mod`. To confirm the SDK and plugin runtime are not
linked into a given build profile:

```bash
go list -deps -tags 'goolm,stdjson,no_mcp' ./cmd/picoclaw \
  | rg 'modelcontextprotocol/go-sdk|pkg/plugins'
```

The command should produce no output. Tests that exercise MCP servers or
plugins are excluded from `no_mcp` test runs.

## Measured Binary Sizes

These reference measurements use Go 1.27.5 on macOS ARM64, with
`CGO_ENABLED=0`, `-trimpath`, and linker flags `-s -w` to strip symbols and
DWARF debug data. All profiles were built from the same revision. The
`custom_channels` profiles select only the listed channel tags; "No channels"
uses `custom_channels` without any `channel_<name>` tag and is the smallest
profile the documented tags can produce. The full default profile predates VK
becoming opt-in, so current default builds are slightly smaller.

| Profile | Build tags | Size | Saved vs full |
| --- | --- | ---: | ---: |
| Full default (all channels, Seahorse, MCP and plugins) | `goolm,stdjson` | 32,862,642 bytes (31.34 MiB) | — |
| Full default, without Seahorse | `goolm,stdjson,no_seahorse` | 32,476,466 bytes (30.97 MiB) | 386,176 bytes (0.37 MiB, 1.2%) |
| Full default, without MCP and plugins | `goolm,stdjson,no_mcp` | 30,368,578 bytes (28.96 MiB) | 2,494,064 bytes (2.38 MiB, 7.6%) |
| Full default, without Seahorse, MCP and plugins | `goolm,stdjson,no_seahorse,no_mcp` | 29,965,778 bytes (28.58 MiB) | 2,896,864 bytes (2.76 MiB, 8.8%) |
| Telegram only, with Seahorse, MCP and plugins | `goolm,stdjson,custom_channels,channel_telegram` | 24,743,970 bytes (23.60 MiB) | 8,118,672 bytes (7.74 MiB, 24.7%) |
| Telegram only, without Seahorse | `goolm,stdjson,custom_channels,channel_telegram,no_seahorse` | 20,538,882 bytes (19.59 MiB) | 12,323,760 bytes (11.75 MiB, 37.5%) |
| Telegram only, without MCP and plugins | `goolm,stdjson,custom_channels,channel_telegram,no_mcp` | 22,221,122 bytes (21.19 MiB) | 10,641,520 bytes (10.15 MiB, 32.4%) |
| Telegram only, without Seahorse, MCP and plugins | `goolm,stdjson,custom_channels,channel_telegram,no_seahorse,no_mcp` | 18,001,458 bytes (17.17 MiB) | 14,861,184 bytes (14.17 MiB, 45.2%) |
| No channels, without Seahorse, MCP and plugins | `goolm,stdjson,custom_channels,no_seahorse,no_mcp` | 16,801,874 bytes (16.02 MiB) | 16,060,768 bytes (15.32 MiB, 48.9%) |

Selecting Telegram alone reduces the binary by 7.74 MiB (24.7%). Omitting
Seahorse from that profile saves a further 4.01 MiB (17.0% of the Telegram
build), and adding `no_mcp` on top saves another 2.42 MiB (12.4%), bringing the
Telegram-only build to 17.17 MiB — 14.17 MiB (45.2%) smaller than the full
default build. Dropping channels entirely reaches the floor at 16.02 MiB,
15.32 MiB (48.9%) below the default; Telegram adds only 1.14 MiB over that
floor.

In the full default profile, `no_seahorse` alone saves only 0.37 MiB (1.2%)
because Matrix still links SQLite. `no_mcp` saves 2.38 MiB (7.6%) there, and
both together save 2.76 MiB (8.8%).

The full profile is about 2.0 MiB smaller than the same revision built with
`github.com/github/copilot-sdk/go`, because the GitHub Copilot provider now
uses a built-in JSON-RPC client.

`-trimpath` keeps local filesystem paths out of the binary and is a prerequisite
for reproducible builds. On the full profile it saves about 0.20 MiB compared
with the same build without it. The release builds in `.goreleaser.yaml` pass
the same flag.

Sizes vary with Go version, operating system, architecture, linker settings,
and selected features. Use these figures as a reproducible reference, not as a
size guarantee for other targets.

Every profile can be reproduced with the same command by changing the tags from
the table. For example:

```bash
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build \
  -trimpath -tags 'goolm,stdjson' -ldflags '-s -w' \
  -o /tmp/picoclaw-full ./cmd/picoclaw

CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build \
  -trimpath -tags 'goolm,stdjson,custom_channels,channel_telegram,no_seahorse' -ldflags '-s -w' \
  -o /tmp/picoclaw-telegram-no-seahorse ./cmd/picoclaw

CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build \
  -trimpath -tags 'goolm,stdjson,custom_channels,channel_telegram,no_seahorse,no_mcp' -ldflags '-s -w' \
  -o /tmp/picoclaw-telegram-no-seahorse-no-mcp ./cmd/picoclaw

CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build \
  -trimpath -tags 'goolm,stdjson,custom_channels,no_seahorse,no_mcp' -ldflags '-s -w' \
  -o /tmp/picoclaw-no-channels ./cmd/picoclaw
```

### MCP and plugin support (Linux ARM64)

The `no_mcp` measurements use Go 1.27.5 on Linux ARM64 (`GOOS=linux
GOARCH=arm64`), with `CGO_ENABLED=0`, `-trimpath` and `-ldflags '-s -w'`. Both
pairs were built from the same revision, so each pair differs only in `no_mcp`.
The "No channels" profile uses `custom_channels` without any `channel_<name>`
tag.

| Profile | Build tags | Size |
| --- | --- | ---: |
| Full default | `goolm,stdjson` | 32,112,800 bytes (30.63 MiB) |
| Full default, without MCP and plugins | `goolm,stdjson,no_mcp` | 29,687,968 bytes (28.31 MiB) |
| No channels, without Seahorse | `goolm,stdjson,custom_channels,no_seahorse` | 18,874,528 bytes (18.00 MiB) |
| No channels, without Seahorse, MCP and plugins | `goolm,stdjson,custom_channels,no_seahorse,no_mcp` | 16,449,696 bytes (15.69 MiB) |

In both pairs `no_mcp` saves 2,424,832 bytes (2.31 MiB): 7.6% of the full
default build and 12.8% of the build without channels and Seahorse. Reproduce
a pair with:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build \
  -trimpath -tags 'goolm,stdjson' -ldflags '-s -w' \
  -o /tmp/picoclaw-full ./cmd/picoclaw

CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build \
  -trimpath -tags 'goolm,stdjson,no_mcp' -ldflags '-s -w' \
  -o /tmp/picoclaw-full-no-mcp ./cmd/picoclaw
```
