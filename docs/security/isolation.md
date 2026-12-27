---
description: "Subprocess isolation in PicoClaw: enable OS-level sandboxing for exec, CLI providers, hooks, MCP servers and plugins; configure expose_paths and block_network on Linux, macOS and Windows."
---
# Subprocess Isolation

PicoClaw can run the child processes it spawns inside an OS-level sandbox. The feature is optional and controlled by the top-level `isolation` block in `config.json`.

Isolation applies to child processes only. The main `picoclaw` process keeps running with the host user's permissions.

## What Is Covered

- `exec` tool commands
- CLI providers such as `claude-cli` and `codex-cli`
- process hooks
- MCP `stdio` servers
- plugin subprocesses
- the Delta Chat RPC server
- the Weixin SILK voice decoder

Known exception: the Linux USB device monitor spawns `udevadm` directly because it only observes host devices; it is outside the child-process isolation scope.

## Quick Start

On Linux, install bubblewrap first:

```bash
sudo apt install bubblewrap   # Debian/Ubuntu
sudo dnf install bubblewrap   # Fedora
sudo pacman -S bubblewrap     # Arch
sudo apk add bubblewrap       # Alpine
```

Then enable isolation in `config.json`:

```json
{
  "isolation": {
    "enabled": true
  }
}
```

Restart PicoClaw after changing the block. There is no automatic fallback when the platform backend is missing or unusable: startup fails instead of silently running without isolation.

## Configuration

```json
{
  "isolation": {
    "enabled": false,
    "backend": "auto",
    "expose_paths": [],
    "docker": {
      "image": "afjcjsbx/picoclaw-isolation:latest",
      "host": "",
      "remote_root": "",
      "network": "",
      "user": "",
      "pull": "missing",
      "extra_args": []
    },
    "block_network": false
  }
}
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `enabled` | bool | `false` | Enables subprocess isolation |
| `backend` | string | `"auto"` | `auto` selects the native backend for the platform (`bubblewrap`, `seatbelt`, `windows`); or choose `bubblewrap`, `seatbelt`, `windows`, or `docker` explicitly |
| `expose_paths` | array | `[]` | Explicit host paths made visible inside the isolated environment; only used when `enabled` is `true` |
| `block_network` | bool | `false` | Keeps child processes off the host network: a network namespace on Linux, `--network none` on Docker. Preflight rejects it on the native macOS and Windows backends |
| `docker.image` | string | `""` | Required for `backend: "docker"`: image providing the command runtime and `/bin/sh` |
| `docker.mcp_image` | string | `""` | Optional Docker image override for MCP stdio servers; empty uses `docker.image`. A per-server `tools.mcp.servers.<name>.isolation_image` overrides it |
| `docker.host` | string | `""` | Optional Docker daemon endpoint (`ssh://user@host`, `tcp://host:2376`, ...). Empty uses `DOCKER_HOST`, the active Docker context, or the default socket |
| `docker.remote_root` | string | `""` | Instance-root path on a remote Docker host when it differs from the local path; requires a shared filesystem mounted on both hosts |
| `docker.network` | string | `""` | Docker `--network` value. Empty keeps Docker's default network (enabled); `none` disables container networking |
| `docker.user` | string | host UID:GID | Container `--user` value |
| `docker.pull` | string | `"missing"` | Docker `--pull` policy: `always`, `missing`, or `never`. With `missing`, PicoClaw pulls an absent image once before the first command that needs it, so pull progress does not end up in tool output or count against the command timeout |
| `docker.extra_args` | array | `[]` | Additional trusted `docker run` arguments; lifecycle overrides (`--name`, `-d`, `--rm`, `--entrypoint`, `--tty`, `--attach`, `--sig-proxy`, ...) are rejected |

### `expose_paths`

Each entry describes one host path:

| Field | Description |
|-------|-------------|
| `source` | Host path |
| `target` | Path inside the isolated environment; defaults to `source` when empty |
| `mode` | `ro` or `rw` |

Rules:

- Only one final rule may exist for the same `target`.
- Later-loaded config overrides earlier rules for the same `target`.
- Linux supports real `source -> target` remapping.
- macOS requires `target` to match `source` because Seatbelt cannot remap paths.
- Windows does not currently support `expose_paths`; configuring it fails instead of pretending the paths were exposed.

Example:

```json
{
  "isolation": {
    "enabled": true,
    "expose_paths": [
      {
        "source": "/opt/toolchains/go",
        "target": "/opt/toolchains/go",
        "mode": "ro"
      },
      {
        "source": "/data/shared-assets",
        "target": "/opt/picoclaw-instance-a/workspace/assets",
        "mode": "rw"
      }
    ]
  }
}
```

### Network isolation

By default (`block_network: false`) bubblewrap runs without `--unshare-net`, so child processes share the host network namespace. The sandbox sees the same interfaces, addresses, routes and loopback as the host. Host-local services (`127.0.0.1`), the LAN, the router, sidecar daemons, local databases and cloud-instance metadata endpoints such as `http://169.254.169.254/` are all reachable from inside the sandbox. Any network-capable runtime (`curl`, `python`, `node`, and so on) can use them; the exec tool's command guards are not a network boundary.

> ⚠️ **Warning**: `block_network: false` leaves the entire host network attack surface open to anything that can run a command inside the sandbox, including a prompt-injected or otherwise compromised agent. A child process can:
>
> - reach loopback-only services that are not exposed to the internet, such as the host SSH daemon, admin panels and local databases;
> - scan and connect to other LAN hosts, including the router;
> - brute-force credentials against the host or neighbouring devices;
> - read cloud-instance metadata credentials;
> - exfiltrate any data it can read inside the sandbox to an external host.

A concrete observation on a Raspberry Pi with isolation enabled and `block_network: false`:

- `/proc/self/ns/net` reports `net:[4026531833]`, the same network namespace as the host.
- `wlan0` with `192.168.1.219/24` is visible inside the sandbox.
- `127.0.0.1:22` answers with `SSH-2.0-OpenSSH_10.0p2 Raspbian-7+deb13u`.
- The router at `192.168.1.1:80` is reachable.

From that sandbox an attacker can therefore brute-force SSH against the Pi itself and scan the whole LAN.

Setting `block_network: true` passes `--unshare-net` to bubblewrap when the kernel supports network namespaces and places child processes in a fresh network namespace with only a loopback interface (`lo`). Connections to host services, the LAN or the internet fail with "connection refused" or "network unreachable". If the kernel rejects `--unshare-net`, PicoClaw omits it with a warning and child processes keep sharing the host network.

#### Deciding whether the sandbox needs network

Set `block_network: true` unless the commands and services running inside the sandbox actually need outbound access. `--unshare-net` closes loopback, LAN and internet in one step, so no additional firewall rules are required.

Network access is required when the sandbox must run:

- `curl`, `wget` and other HTTP clients;
- `git fetch`, `git clone`, `git push` and other network operations;
- package managers that download packages (`pip`, `npm`, `apt`, and so on);
- MCP `stdio` servers that call remote APIs;
- CLI providers, hooks or plugins that call remote services;
- any agent tool that relies on outbound network calls from child processes.

If the agent only edits files, runs local builds and tests, or executes local scripts, `block_network: true` costs nothing and removes a direct path from the sandbox to the host and the LAN.

When only some spawn sites need network, prefer an egress proxy, or a separate PicoClaw instance with its own isolation settings, over leaving every child process on the host network. If agents need filtered outbound internet but must not reach host-local services, route their traffic through that proxy rather than relying on a shared host namespace.

## Platforms

| Platform | Backend | Notes |
|----------|---------|-------|
| Linux | `bwrap` (bubblewrap) | Required. Namespace flags unsupported by the kernel are omitted with warnings while mount namespace and filesystem view remain active. Optional network namespace. |
| macOS | Seatbelt via `/usr/bin/sandbox-exec` | Same-path access only. Network remains available. |
| Windows | Restricted token, low integrity, `Job Object` | Process-level restrictions. `expose_paths` is not supported. |
| Any POSIX host (Linux, macOS, ...) | `docker` | Requires the Docker CLI and a reachable local or remote Docker daemon. Each child process runs in a container from `isolation.docker.image`. Not available when PicoClaw runs on Windows: host paths and `powershell` cannot be mapped into a Linux container, so preflight rejects it. |
| Other | None (unless `backend: "docker"`) | Enabling isolation fails instead of pretending it succeeded. |

### Docker

Set `backend` to `docker` to run every isolated child process in a
container. The image must provide the command and its runtime dependencies;
for the `exec` tool it must contain `/bin/sh` (the Unix host shell path is
mapped to the image's `/bin/sh`, `bash`, `dash`, `zsh`, or `ksh`). The
repository provides a minimal Alpine image via `docker/Dockerfile.isolation`
(busybox utilities plus `bash`, `curl`, `jq`, `ripgrep`, and `fd`; no language
toolchains) and `make docker-isolation` builds it. Set `isolation.docker.image`
to a custom image when sandboxed commands need Go, Python, Node, or other
runtimes.

```json
{
  "isolation": {
    "enabled": true,
    "backend": "docker",
    "docker": {
      "image": "afjcjsbx/picoclaw-isolation:latest"
    }
  }
}
```

How the container is started:

- `docker run --rm --init --interactive --name picoclaw-<uuid> --label picoclaw.isolation=true`
- Like the Linux backend, only `workspace` (rw), `runtime-user-env` (rw) and
  `skills` (ro) under the instance root are bind-mounted, at the same absolute
  paths; `config.json`, `.security.yml` and the rest of the root stay out of
  the container. `expose_paths` rules add `ro`/`rw` bind mounts (with optional
  target remapping); a rule whose target is the instance root re-exposes it.
  The working directory and absolute path arguments are added
  read-only when they are outside existing mounts; broad paths (`/`, direct
  children of `/`, the home directory), system paths and shell strings with
  metacharacters are never auto-mounted. Use `expose_paths` for those.
- Working directory, command and arguments keep their host paths inside the
  container. The image's `PATH` is used; host `PATH` is not forwarded.
- The sanitized child environment is forwarded (`-e NAME`), except `PATH`,
  `SSH_AUTH_SOCK` and `DOCKER_*` connection variables that merely mirror the
  host's. A `DOCKER_*` variable configured for the child with a different value
  (for example in an MCP server's `env`) is forwarded as given. The redirected `HOME` and
  `USERPROFILE` values are passed explicitly.
- The container runs as the host UID:GID by default (`docker.user`
  overrides it).
- Networking uses Docker's default network unless `docker.network` is set
  (for example `none`) or `block_network: true` is set, which forces
  `--network none`. Combining `block_network: true` with a non-`none`
  `docker.network` fails preflight instead of silently ignoring one setting.
- Containers are removed on normal exit by `--rm`. When a command is killed,
  times out, or a stdio transport is force-closed, PicoClaw calls
  `docker rm -f <name>` once the Docker CLI has been killed, because killing
  the CLI alone leaves the container running. Forced MCP shutdown cleans up
  all servers in parallel. Containers carry a
  `picoclaw.isolation.owner=<hostname>:<pid>` label; when PicoClaw itself dies
  without cleaning up (SIGKILL, OOM, crash), the next PicoClaw start on the same
  host removes the containers whose owner process no longer exists (once per
  daemon, in the background).
- Preflight checks the Docker CLI, runs `docker info` to verify the daemon is
  reachable, validates the configuration and checks that local mount sources
  exist.

#### MCP server image override

Shell commands and MCP stdio servers can use different images. `exec` commands
use `isolation.docker.image` (the minimal runtime image); if an MCP server needs
Node, Python, Go, or other toolchains, build a specialized image starting from
the isolation image (or point to any image with the required command) and select
it with `isolation.docker.mcp_image`:

```dockerfile
FROM afjcjsbx/picoclaw-isolation:latest
RUN apk add --no-cache python3
```

```json
{
  "isolation": {
    "enabled": true,
    "backend": "docker",
    "docker": {
      "image": "afjcjsbx/picoclaw-isolation:latest",
      "mcp_image": "my-picoclaw-isolation-python:latest"
    }
  }
}
```

To give individual servers different images, set `isolation_image` on the
server entry under `tools.mcp.servers`:

```json
{
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "playwright": {
          "enabled": true,
          "command": "npx",
          "args": ["-y", "@playwright/mcp@latest"],
          "isolation_image": "my-picoclaw-isolation-node:latest"
        }
      }
    }
  }
}
```

Image precedence for an MCP stdio server is:
`isolation_image` (per server) → `isolation.docker.mcp_image` →
`isolation.docker.image`. The override applies only to the Docker backend and
does not change the image used for `exec` commands. If `image` is the only
field set, all isolated child processes use the same image as before.

#### Remote Docker

The Docker daemon can run on another machine. Set `isolation.docker.host`
(for example `ssh://pi@buildbox` or `tcp://builder:2376`) or leave it empty and
use Docker's own `DOCKER_HOST`, `DOCKER_CONTEXT`, and current context. For the
Docker CLI, PicoClaw preserves the host `HOME`/`USERPROFILE`, `DOCKER_HOST`,
`DOCKER_CONTEXT`, `DOCKER_TLS_VERIFY`, `DOCKER_CERT_PATH`, `DOCKER_CONFIG`,
`PATH`, and `SSH_AUTH_SOCK`; these never enter the container. An explicit
`docker.host` overrides `DOCKER_HOST` and ignores `DOCKER_CONTEXT`.

Bind mounts are resolved by the Docker daemon, not by the machine running
PicoClaw. Therefore the instance root must exist on the Docker host too:

- If the same shared filesystem is mounted at the same absolute path on both
  machines, no extra configuration is needed.
- If the shared copy has a different path on the Docker host, set
  `docker.remote_root` to that path (absolute POSIX path). Mount sources under
  the local instance root are translated to `remote_root`, while container
  targets keep the original local paths, so commands and arguments work
  unchanged. For example, local `/home/pi/.picoclaw` with remote_
  root `/srv/picoclaw` mounts `/srv/picoclaw` at `/home/pi/.picoclaw` inside
  the container.
- Paths in `expose_paths` outside the instance root must exist at the same
  path on the Docker host unless they are under `remote_root`.

A fully remote daemon without any shared filesystem is not supported: bind
mounts cannot copy files, and per-command copying would break background
processes and MCP stdio servers and cost too much I/O on constrained hardware.
Use an NFS/SMB/SSHFS mount, a Docker context served by a machine that shares
the workspace, or keep the daemon local. The container itself always sees the
image's own system userland; host system paths are not mounted.

### Linux

The Linux backend depends on `bwrap` (bubblewrap). It provides:

- a minimal filesystem view via a mount namespace
- PID namespace isolation when supported by the kernel (the sandbox has its own PID table and `/proc` only describes its own processes; otherwise the flag is omitted with a warning)
- IPC namespace isolation when supported by the kernel
- a redirected child-process user environment
- `source -> target` read-only or read-write mounts
- all Linux capabilities dropped (`--cap-drop ALL`)
- a new session (`--new-session`) with no controlling terminal, blocking TIOCSTI-based terminal injection (CVE-2017-5226)
- an ephemeral `/tmp` tmpfs per sandbox; the host `/tmp` is not exposed
- optional network namespace isolation (`block_network: true`) when supported by the kernel

#### Instance root and default mounts

The instance root follows `config.GetHome()`: `PICOCLAW_HOME` when set, otherwise `~/.picoclaw`.

Default mounts inside the instance root are intentionally narrow:

| Path | Mode | Purpose |
|------|------|---------|
| `<root>/workspace` | rw | Agent working area |
| `<root>/runtime-user-env` | rw | Redirected `HOME`, `TMPDIR` and XDG directories |
| `<root>/skills` | ro | Skill scripts the sandbox may execute |

`config.json` (API keys), `.security.yml`, `logs`, `cache`, `state` and all other instance-root files are **not mounted**. A sandboxed command cannot read or modify the host configuration.

Minimum runtime system paths (`/usr`, `/bin`, `/lib`, `/lib64`, `/etc/resolv.conf`, and so on) are mounted read-only.

At runtime PicoClaw also adds the executable path, its directory, the effective working directory and absolute path arguments when needed. The working directory is mounted read-only unless it is already covered by a writable rule (`workspace`, `runtime-user-env` or an explicit `rw` `expose_paths` rule), so a remembered `cwd` outside the writable boundary cannot turn into a writable hole. Symlinked working directories are resolved to their canonical path before mounting so bubblewrap 0.12 and later accept them as bind-mount targets.

Absolute path arguments follow these rules:

- An argument is treated as a path only when it is a plain absolute token with no whitespace, control characters or shell metacharacters (`;`, `&`, `|`, `<`, `>`, `(`, `)`, `$`, backtick, quotes, `\`, `*`, `?`, `[`, `]`, `{`, `}`). Shell command strings passed to `sh -c` are therefore never treated as paths.
- Paths under `/proc`, `/sys` and `/dev` are never auto-mounted from the host. The sandbox provides its own `/proc` and `/dev`.
- Existing paths are exposed **read-only**. Directories passed on the command line do not become writable holes; writable locations come from `expose_paths` or the effective working directory.
- Non-existent paths expose their parent directory **read-write** so the command can create output files. This supports tools such as the Weixin SILK voice decoder that write to a not-yet-existing output path.
- Broad paths are **refused**: `/`, any path directly under `/` (for example `/home`, `/etc`, `/tmp`, `/proc`), the invoking user's home directory and every ancestor of that home directory. A single warning is logged per distinct refused path. Use `isolation.expose_paths` to grant access explicitly.
- If the mount plan already covers the path (an exact match or an ancestor), no additional rule is added, preventing conflicting mode stacking.

#### Re-exposing the instance root

An operator who needs the full root visible can add an `expose_paths` rule whose target is the instance root:

```json
{
  "isolation": {
    "enabled": true,
    "expose_paths": [
      { "source": "/home/alice/.picoclaw", "target": "/home/alice/.picoclaw", "mode": "rw" }
    ]
  }
}
```

That rule merges in after the defaults and restores the full root view. The sandbox boundary notice in the agent system prompt reflects the change.

#### Spawn sites that need extra paths

Some channels and hooks store data under the instance root and need an explicit `expose_paths` rule when isolation is enabled:

| Spawn site | Path needed | Suggested rule |
|------------|-------------|----------------|
| Delta Chat RPC server | `~/.picoclaw/deltachat/<channel>` (rw) | Add that directory to `expose_paths` |
| Process hook with a script under the instance root | Hook script directory (ro or rw as needed) | Add the hook directory to `expose_paths` |
| Plugin MCP stdio server with a working directory under the instance root | Plugin directory (ro) | Add it to `expose_paths` |

The Weixin SILK voice decoder uses the OS temp directory (`/tmp`), not the instance root, so no extra rule is needed.

#### `PICOCLAW_CONFIG`

When isolation is enabled on Linux, `PICOCLAW_CONFIG` is not passed to `exec` child processes because `config.json` is not mounted and the path would point to a non-existent file. `PICOCLAW_HOME` is still set.

#### bubblewrap requirements

There is no automatic fallback when `bwrap` is missing. PicoClaw probes bubblewrap namespace flags once at startup.

Kernel-supported namespace flags are used normally. When the kernel rejects a flag with `Creating new namespace failed`, PicoClaw omits that flag with a warning and continues with bubblewrap's mount namespace and filesystem view:

- `--unshare-pid` unavailable: PID namespace isolation is skipped; host processes remain visible through `/proc`.
- `--unshare-user` unavailable: user namespace isolation is skipped; `--cap-drop ALL` still clears capability sets for root.
- `--unshare-ipc` unavailable: IPC namespace isolation is skipped.
- `--unshare-net` unavailable with `block_network: true`: network namespace isolation is skipped with a warning; child processes share the host network.

If a non-namespace probe fails, for example because `/proc` is masked in Docker, startup fails with a clear error naming the fix:

- Docker: add `--security-opt systempaths=unconfined`
- Kubernetes: set `procMount: Unmasked`

To opt out entirely, set `"isolation.enabled": false` (risk: no filesystem isolation).

Supported bubblewrap versions:

| Version range | Support status |
|---------------|----------------|
| < 0.3.3 | **Refused at startup.** 0.1.x and 0.2.x lack the `--` argument separator PicoClaw always passes; they fail with `Unknown option --`. |
| >= 0.3.3, < 0.12.0 | Accepted with a one-time warning. CVE-2026-87766 (symlink traversal during sandbox setup can create files outside the sandbox) is not fixed. Distro packages may carry a backport; upgrading or using such a build is recommended. |
| >= 0.12.0 | Fully supported and recommended. CVE-2026-87766 is fixed. |

Setuid bubblewrap binaries are **always refused** regardless of version. The setuid execution model is the attack surface of privilege-escalation CVEs such as CVE-2026-41163. bubblewrap 0.12+ no longer uses setuid; remove the setuid bit or install a 0.12+ package.

Linux also rejects any `expose_paths` rule whose `target` passes through a symlink inside an earlier writable mount. This prevents a sandboxed agent from planting a symlink in its workspace and redirecting a mount to an arbitrary host path (CVE-2026-87766 on bwrap < 0.12.0). System-level symlinks such as Debian's `/bin -> usr/bin` are not affected because they sit under read-only mounts. Remove the symlink or choose a target path that does not traverse it.

#### Do not run as root

When the effective uid is 0, bwrap does not create a user namespace automatically, so the sandboxed process would otherwise keep the full host capability set even after `--cap-drop`. PicoClaw passes `--unshare-user` for root callers when the kernel supports user namespaces, which creates a new user namespace where capabilities are reset to zero; when user namespaces are unavailable, the flag is omitted with a warning and `--cap-drop ALL` still clears the capability sets. Running as root still leaves a wider attack surface than a dedicated unprivileged user.

### macOS

The macOS backend uses `/usr/bin/sandbox-exec` with a Seatbelt default-deny profile. It allows writes under the PicoClaw instance root and explicit `rw` paths, while exposing system files, the command, its configured working directory and absolute path arguments as needed.

- A read-only `expose_paths` rule under the instance root is rejected: Seatbelt rules are additive, so a later read-only allow cannot revoke the root's write access.
- `source -> target` remapping is not supported; `target` must equal `source`.
- Network access remains available, matching Linux with `block_network: false`.
- Apple deprecated `sandbox-exec`; when it is missing, isolation fails closed.

### Windows

Windows isolation applies process-level restrictions:

- a restricted primary token
- low integrity level
- a `Job Object`
- redirected child-process user-environment directories (`USERPROFILE`, `HOME`, `TEMP`, `TMP`, `APPDATA`, `LOCALAPPDATA`)

It does not implement true `source -> target` filesystem remapping, and `expose_paths` is not supported. The sandbox boundary notice in the agent prompt has no path list on Windows.

### Other platforms

When isolation is explicitly enabled on an unsupported platform, PicoClaw reports it as an unsupported configuration instead of pretending isolation succeeded.

## Instance Root and Directories

The instance root follows `config.GetHome()`:

- If `PICOCLAW_HOME` is set, use it.
- Otherwise use the default `~/.picoclaw` directory under the user home.

If `config.GetHome()` falls back to `.` while isolation is enabled, startup fails.

Default instance directories include:

- the instance root
- `skills`
- `logs`
- `cache`
- `state`
- `runtime-user-env`

`workspace` comes from `cfg.WorkspacePath()` when configured, otherwise from the default workspace rule.

Windows also prepares `runtime-user-env/AppData/Roaming` and `runtime-user-env/AppData/Local`.

When isolation is enabled, child processes receive a redirected per-instance user environment:

- Linux and macOS: `HOME`, `TMPDIR`, `XDG_CONFIG_HOME`, `XDG_CACHE_HOME`, `XDG_STATE_HOME`
- Windows: `USERPROFILE`, `HOME`, `TEMP`, `TMP`, `APPDATA`, `LOCALAPPDATA`

These paths point into `runtime-user-env` under the instance root.

## Environment Inheritance

When isolation is **enabled**, child processes inherit only a narrow base set of environment variables from the parent. All other variables — including API keys and other secrets set in the parent shell — are excluded.

The base set covers runtime necessities: `PATH`, `HOME`, `USER`, `LANG`, `LC_ALL`, `TERM`, `SHELL`, `TMPDIR` and variables with the `XDG_` prefix. Windows includes a broader set of Windows-specific variables.

Each spawn site may declare additional variables or vendor-namespace prefixes:

- **`claude-cli` provider**: `ANTHROPIC_*`, `CLAUDE_*`, proxy variables (`HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY` and lower-case variants), `SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS`
- **`codex-cli` provider**: `OPENAI_*`, `CODEX_*`, the same proxy and TLS variables
- **MCP `stdio` servers**: base set only, unless `inherit_env: true` is set in the server config, which passes the full parent environment
- **Process hooks**: base set plus variables declared in the hook configuration (`Env` field)
- **Delta Chat RPC server**: base set plus `DC_ACCOUNTS_PATH`
- **Weixin voice decoder** (ffmpeg / silk): base set only

CLI providers have no environment setting of their own: a variable outside the lists above (for example `AWS_*` for a Bedrock-backed `claude` CLI) is not forwarded while isolation is enabled.

When isolation is **disabled**, every child process inherits the full parent environment unchanged.

## Prompt Boundary Notice

When isolation is enabled and supported, the agent system prompt includes a `Sandbox Boundaries` section. It is generated from `DescribeBoundary` when the agent is created and lists:

- the workspace and the PicoClaw instance root
- the scratch directory (`$TMPDIR`)
- user-configured `expose_paths`, split into writable and read-only targets
- whether subprocess network access remains available

The notice tells the model that a `Read-only file system`, missing path or permission error at the boundary is not a broken host. The model should report it and ask the user to add the path to `isolation.expose_paths` instead of retrying with `sudo`, another absolute path or another tool.

The notice describes child-process isolation only. File tools follow `restrict_to_workspace` and `allow_read_outside_workspace` independently. Config reload rebuilds the agent registry, so a changed isolation configuration is reflected in the next system prompt.

## Logs and Troubleshooting

When isolation is enabled, PicoClaw logs the generated isolation plan:

- Linux: `linux isolation mount plan`
- Windows: `windows isolation access rules`
- macOS: debug log `macOS Seatbelt profile prepared`

If you suspect isolation is ineffective, check those logs for unexpected host paths.

## Relationship To `restrict_to_workspace`

- `restrict_to_workspace` limits the paths an agent is normally allowed to access.
- Subprocess isolation limits what a child process can see and where its user environment points.

They complement each other and do not replace each other.

## Current Limits

- Linux isolation uses `bwrap`, not a custom in-process isolation runtime.
- Linux uses a mount namespace and filesystem view by default; optional namespaces (PID, user, IPC, network) are used when the kernel supports them and omitted with warnings otherwise. Docker containers must add `--security-opt systempaths=unconfined` when `/proc` is masked.
- Windows does not yet implement full host ACL enforcement for every allowed or denied path.
- macOS Seatbelt does not support `source -> target` path remapping and relies on Apple's deprecated `sandbox-exec`.
- Isolation covers child processes, not the main `picoclaw` process.
- `block_network` is supported on Linux bubblewrap and the Docker backend; native macOS and Windows backends reject it.
- The Docker backend requires shared storage (or same-path mounts) between PicoClaw and the Docker host when the daemon is remote, and relies on the configured image for the runtime userland and tools. `docker.extra_args` is trusted configuration and can weaken isolation (for example `--privileged` or extra mounts).

## Implementation Reference

The package-level implementation notes, covering the startup path and the code reading order, are in [`pkg/isolation/README.md`](https://github.com/afjcjsbx/picoclaw/blob/main/pkg/isolation/README.md).

Related documentation:

- [Configuration Guide](../guides/configuration.md): all `config.json` blocks, including `isolation`
- [Exec Tool](../tools/exec.md): command guard, risk classification and exec limitations
- [Tools Configuration](../reference/tools_configuration.md): tool switches and filesystem access policy
