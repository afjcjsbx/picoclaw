# FrontierHarness smoke test for PicoClaw

This directory contains a minimal Harbor adapter for running PicoClaw on
FrontierHarness tasks. It is meant for local smoke tests first: validate that
the binary runs headless, that tool calls work inside the task container, and
that token usage is recorded before spending on a full Arena or v1.1 run.

## What the adapter does

1. Installs the latest PicoClaw Linux release by default (resolved from
   GitHub's `releases/latest`), or a pinned tag when `PICOCLAW_VERSION` is set.
   A locally built Linux binary can be uploaded instead.
2. Renders `benchmark_config.json` into a per-trial `config.json` under
   `/tmp/picoclaw-home`. The JSON file is the source of truth for the
   benchmark profile: workspace, model entry, memory/web/cron/subagent/spawn
   switches, exec policy, iteration limit and log level. The adapter only
   substitutes the placeholders.
3. Runs `picoclaw agent --session bench -m "<instruction>"` with no TTY.
4. Collects `picoclaw usage --json --session bench` into
   `/logs/agent/picoclaw-usage.json` and maps it to Harbor's `AgentContext`.
   It also snapshots the PicoClaw `sessions/` directory to
   `/logs/agent/picoclaw-sessions/` periodically and before cleanup, preserving
   full tool arguments and outputs even if Harbor kills a timed-out agent. If
   the usage command did not run (for example on timeout), token counts are
   recovered from the streamed `agent.llm.response` events in `picoclaw.txt`.
5. Removes `sessions/` and `.artifacts/` that PicoClaw created in the task
   workspace, so the verifier sees the repository, not the agent state.

The benchmark profile sets a 600s wall-clock run budget with a 75% checkpoint
and caps a session at 500k reported tokens. At the ~75% iteration and time
checkpoints PicoClaw appends a notice asking the model to write or update every
required output file with its best current result before further exploration
or verification.

## Benchmark config template

`benchmark_config.json` is the auditable profile. The adapter loads it and
replaces these placeholders:

| Placeholder | Source |
| --- | --- |
| `{{WORKSPACE}}` | the task's working directory |
| `{{MODEL_ALIAS}}` | `bench` |
| `{{MODEL_PROVIDER}}` | `PICOCLAW_PROVIDER` or the provider from `--model` |
| `{{MODEL_ID}}` | `PICOCLAW_MODEL` or the model from `--model` |
| `{{API_KEY}}` | `PICOCLAW_API_KEY` (or the provider key alias) |
| `{{API_BASE}}` | `PICOCLAW_API_BASE`; removed from the JSON when empty |
| `{{SESSION_HEADER}}` | `PICOCLAW_SESSION_HEADER`; removed when empty |
| `{{MAX_TOKENS}}` | `PICOCLAW_MAX_TOKENS` (default `32768`) |
| `{{CONTEXT_WINDOW}}` | `PICOCLAW_CONTEXT_WINDOW` (default `200000`) |
| `{{EXEC_TIMEOUT}}` | `PICOCLAW_EXEC_TIMEOUT` (default `120`) |
| `{{THINKING_LEVEL}}` | `PICOCLAW_THINKING_LEVEL`; removed when empty |
| `{{EXTRA_BODY}}` | `PICOCLAW_EXTRA_BODY` JSON; removed when empty |

Optional placeholders are dropped from the rendered config when their value is
empty, so PicoClaw keeps its provider defaults. To use a different profile
without editing the adapter, point `PICOCLAW_BENCHMARK_CONFIG` at another JSON
file.

## Prerequisites

- Docker running locally (Docker Desktop on macOS is fine; amd64 images run
  under emulation on Apple Silicon).
- Harbor installed: `uv tool install harbor`
- An OpenAI-compatible API key. For OpenRouter:

  ```bash
  export OPENROUTER_API_KEY="sk-or-v1-..."
  ```

  For OpenCode Go:

  ```bash
  export OPENCODE_GO_API_KEY="oc_..."
  ```

  The adapter reads `PICOCLAW_API_KEY` first, then `OPENCODE_GO_API_KEY`,
  `OPENAI_API_KEY`, `OPENROUTER_API_KEY`, and `BASETEN_API_KEY`.

## Run one task

Create the jobs directory and run the `fix-git` task from the FrontierHarness
lite dataset:

```bash
cd /path/to/picoclaw
export PYTHONPATH=.

harbor run \
  -d frontier-harness-eval/frontier-harness-eval-lite@v1.0.0 \
  -i terminal-bench/fix-git \
  -a benchmarks.frontierharness.picoclaw_agent:PicoClawAgent \
  -m openrouter/z-ai/glm-5.3-flash \
  --ae PICOCLAW_API_KEY="$OPENROUTER_API_KEY" \
  --ae PICOCLAW_PROVIDER=openrouter \
  --ae PICOCLAW_MODEL=z-ai/glm-5.3-flash \
  --ae PICOCLAW_API_BASE=https://openrouter.ai/api/v1 \
  -y \
  --jobs-dir benchmarks/frontierharness/jobs
```

Or use the helper script:

```bash
./benchmarks/frontierharness/run_smoke.sh fix-git
```

Inspect the result:

```bash
harbor view jobs --jobs-dir benchmarks/frontierharness/jobs
# or
cat benchmarks/frontierharness/jobs/*/results.json
```

The trial log is in
`benchmarks/frontierharness/jobs/<job>/<trial>/agent/picoclaw.txt`; token
usage is in `.../agent/picoclaw-usage.json`. Full per-session message history
with tool arguments and results is snapshotted to
`.../agent/picoclaw-sessions/` before the workspace session directory is
removed.

## Smoke test results

Local run on 2026-12-03 with `opencode-go` unavailable and OpenRouter used as the
provider (`openrouter/z-ai/glm-5.3-flash`). The release rows used `v0.5.7`,
which was the latest release at the time; the adapter now resolves the latest
release by default. Set `PICOCLAW_VERSION=v0.5.7` to reproduce these rows, or
use `PICOCLAW_BINARY_PATH` for a local build.

| Task | Reward | Wall time | LLM requests | Input tokens | Output tokens | Tool calls |
| --- | ---: | ---: | ---: | ---: | ---: | --- |
| `terminal-bench/fix-git` | 1.0 | 2m 43s | 11 | 70,799 | 13,542 | exec, read_file, write_file |
| `terminal-bench/log-summary-date-ranges` | 1.0 | 2m 44s | 14 | 109,643 | 5,137 | 11x exec, list_dir, write_file, edit_file |
| `terminal-bench/fix-git` (HEAD build) | 1.0 | 1m 55s | 10 | 69,114 | 2,587 | exec, read_file, write_file |
| `terminal-bench/nginx-request-logging` (HEAD, workspace guard on) | 0.0 | 5m 43s | 37 | 245,997 | 38,161 | 35x exec, 10x write_file, 2x edit_file |
| `terminal-bench/nginx-request-logging` (HEAD, workspace guard off) | 1.0 | 2m 02s | 10 | 74,144 | 2,661 | 10x exec, 2x read_file, write_file |

The first three trials completed without adapter exceptions. The first nginx
trial also completed without exceptions and passed 6 of 8 verifier checks, but
the model had to stage configs in `/app` because the workspace boundary blocked
direct `/etc` and `/var` work; it then wrote HTML wrappers around the index and
404 pages while the verifier expects plain text. With the workspace boundary
disabled in the benchmark profile, the same task passed in 2m 02s. Harbor's
`agent_result` contains the token counts; `cost_usd` is null because PicoClaw's
OpenAI-compatible usage path does not parse OpenRouter's `usage.cost` field. Use
the provider dashboard or a local price table when cost matters.

## Recommended smoke sequence

1. `fix-git` (easy, fast, no network dependency).
2. `log-summary-date-ranges` (file processing, CSV output).
3. `nginx-request-logging` (package install / service configuration).

If all three get far enough to execute tool calls, the adapter is ready for an
Arena lite run. Smoke results are not leaderboard-comparable: the official
benchmark pins Baseten models at `effort: max`, 131,072 output tokens, and four
attempts per task.

## Configuration knobs

| Variable | Default | Meaning |
| --- | --- | --- |
| `PICOCLAW_BENCHMARK_CONFIG` | `benchmark_config.json` next to the adapter | JSON profile to render |
| `PICOCLAW_VERSION` | `latest` | Release tag to install; set e.g. `v0.5.7` to pin |
| `PICOCLAW_RELEASE_REPO` | `afjcjsbx/picoclaw` | GitHub repo that publishes the release |
| `PICOCLAW_BINARY_PATH` | empty | Host path to a Linux binary; skips the download |
| `PICOCLAW_PROVIDER` | from `--model` | PicoClaw provider name |
| `PICOCLAW_MODEL` | from `--model` | Model id |
| `PICOCLAW_API_BASE` | `https://opencode.ai/inference/go` | API base URL |
| `PICOCLAW_API_KEY` | empty | API key (aliases above) |
| `PICOCLAW_SESSION_HEADER` | `x-opencode-session` for OpenCode Go | Session header |
| `PICOCLAW_MAX_TOKENS` | `32768` | Max output tokens per request |
| `PICOCLAW_CONTEXT_WINDOW` | `200000` | Context window override |
| `PICOCLAW_EXEC_TIMEOUT` | `120` | Foreground exec timeout (seconds) |
| `PICOCLAW_THINKING_LEVEL` | empty | Optional thinking level |
| `PICOCLAW_EXTRA_BODY` | empty | JSON object merged into model `extra_body` |

## Testing a local build

Build a Linux binary and point the adapter at it:

```bash
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build \
  -trimpath -tags 'goolm,stdjson' \
  -o /tmp/picoclaw-linux ./cmd/picoclaw
export PICOCLAW_BINARY_PATH=/tmp/picoclaw-linux
export PICOCLAW_VERSION=v0.5.7-HEAD
```

The upload path is per trial, so the same binary is reused across tasks.

## Known limitations

- The adapter runs one turn. Tasks that need many hours may hit Harbor's agent
  timeout before PicoClaw's own run budget.
- PicoClaw's exec guard is disabled for the benchmark profile. The task
  container is the sandbox; do not reuse this config on a real host.
- Web tools are disabled to avoid online-solution lookups, which
  FrontierHarness counts as reward hacking.
