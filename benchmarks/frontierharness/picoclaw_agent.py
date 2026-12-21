"""Harbor agent adapter for PicoClaw.

This is intentionally small and benchmark-oriented. It installs a pinned
PicoClaw release inside the task container, writes a clean per-trial config,
runs one non-interactive turn, and copies token usage back to the host.

Usage (local Docker):

    PYTHONPATH=. harbor run \
      -d frontier-harness-eval/frontier-harness-eval-lite@v1.0.0 \
      -i terminal-bench/fix-git \
      -a benchmarks.frontierharness.picoclaw_agent:PicoClawAgent \
      -m openrouter/z-ai/glm-5.3-flash \
      --ae PICOCLAW_API_KEY="$OPENROUTER_API_KEY" \
      --ae PICOCLAW_PROVIDER=openrouter \
      --ae PICOCLAW_MODEL=z-ai/glm-5.3-flash \
      --ae PICOCLAW_API_BASE=https://openrouter.ai/api/v1 \
      -y

Environment variables understood by the adapter:

    PICOCLAW_BENCHMARK_CONFIG Host path to the JSON benchmark profile
                              (default: benchmark_config.json next to this file)
    PICOCLAW_VERSION          Release tag to install; set a tag to pin, or
                              leave it unset / "latest" for the newest release
    PICOCLAW_RELEASE_REPO     GitHub repo for the release (default: afjcjsbx/picoclaw)
    PICOCLAW_BINARY_PATH      Host path to a Linux binary; skips the download
    PICOCLAW_PROVIDER         Provider name (default: parsed from --model)
    PICOCLAW_MODEL            Model id (default: parsed from --model)
    PICOCLAW_API_BASE         API base URL (default: https://opencode.ai/inference/go)
    PICOCLAW_API_KEY          API key (aliases: OPENCODE_GO_API_KEY, OPENAI_API_KEY,
                              OPENROUTER_API_KEY, BASETEN_API_KEY)
    PICOCLAW_SESSION_HEADER   Session header (default: x-opencode-session for opencode-go)
    PICOCLAW_MAX_TOKENS       Max output tokens per request (default: 32768)
    PICOCLAW_CONTEXT_WINDOW   Context window override (default: 200000)
    PICOCLAW_EXEC_TIMEOUT     Foreground exec timeout in seconds (default: 120)
    PICOCLAW_THINKING_LEVEL   Optional thinking level (off|low|medium|high|xhigh|adaptive)
    PICOCLAW_EXTRA_BODY       Optional JSON object merged into model extra_body
"""

from __future__ import annotations

import json
import re
import shlex
import threading
import urllib.parse
import urllib.request
from pathlib import Path
from typing import Any, override

from harbor.agents.installed.base import BaseInstalledAgent, with_prompt_template
from harbor.environments.base import BaseEnvironment
from harbor.models.agent.context import AgentContext, ModelUsage

_DEFAULT_VERSION = "latest"
_DEFAULT_RELEASES = "afjcjsbx/picoclaw"
_DEFAULT_API_BASE = "https://opencode.ai/inference/go"
_DEFAULT_PROVIDER = "opencode-go"
_DEFAULT_MODEL = "glm-5.3-flash"
_STATE_HOME = "/tmp/picoclaw-home"
_SESSION_KEY = "bench"
_USAGE_FILE = "picoclaw-usage.json"
_LOG_FILE = "picoclaw.txt"
_SESSIONS_DIR = "picoclaw-sessions"
_CONFIG_TEMPLATE = "benchmark_config.json"
_PLACEHOLDER = re.compile(r"\{\{([A-Z0-9_]+)\}\}")

# The latest tag is resolved once per Harbor process and shared by all trials,
# so a 100-trial run does not hammer GitHub's redirect endpoint.
_LATEST_LOCK = threading.Lock()
_LATEST_CACHE: dict[str, str] = {}


def _int_value(raw: str | None, default: int) -> int:
    if not raw or not raw.strip():
        return default
    try:
        return int(raw)
    except ValueError:
        return default


def _json_value(raw: str | None) -> dict[str, Any] | None:
    if not raw or not raw.strip():
        return None
    try:
        value = json.loads(raw)
    except json.JSONDecodeError:
        return None
    return value if isinstance(value, dict) else None


def _usage_from_agent_log(text: str) -> tuple[int, int] | None:
    """Sum input/output tokens from streamed agent.llm.response events.

    Used as a partial-usage fallback when a timed-out trial never reaches the
    post-run `picoclaw usage` command. The runtime event log line contains
    ``input_tokens=N ... output_tokens=M`` for every completed LLM response.
    """
    input_tokens = 0
    output_tokens = 0
    seen = False
    for line in text.splitlines():
        if "Runtime event: agent.llm.response" not in line:
            continue
        input_match = re.search(r"\binput_tokens=(\d+)", line)
        output_match = re.search(r"\boutput_tokens=(\d+)", line)
        if not input_match or not output_match:
            continue
        input_tokens += int(input_match.group(1))
        output_tokens += int(output_match.group(1))
        seen = True
    return (input_tokens, output_tokens) if seen else None


class PicoClawAgent(BaseInstalledAgent):
    """Run PicoClaw headless inside a Harbor task environment."""

    @staticmethod
    @override
    def name() -> str:
        return "picoclaw"

    def _env(self, name: str, default: str = "") -> str:
        value = self._get_env(name)
        return value.strip() if value and value.strip() else default

    def _int_env(self, name: str, default: int) -> int:
        return _int_value(self._get_env(name), default)

    def _json_env(self, name: str) -> dict[str, Any] | None:
        return _json_value(self._get_env(name))

    @override
    def version(self) -> str | None:
        return self._version or self._env("PICOCLAW_VERSION", _DEFAULT_VERSION)

    @override
    def get_version_command(self) -> str | None:
        return "picoclaw version 2>/dev/null | head -n 1"

    def _provider_and_model(self) -> tuple[str, str]:
        provider = self._env("PICOCLAW_PROVIDER")
        model = self._env("PICOCLAW_MODEL")

        parsed_provider: str | None = None
        parsed_model: str | None = None
        if self.model_name:
            parsed_provider, parsed_model = self._parse_model_name(self.model_name)

        return (
            provider or parsed_provider or _DEFAULT_PROVIDER,
            model or parsed_model or _DEFAULT_MODEL,
        )

    def _api_key(self) -> str:
        for name in (
            "PICOCLAW_API_KEY",
            "OPENCODE_GO_API_KEY",
            "OPENAI_API_KEY",
            "OPENROUTER_API_KEY",
            "BASETEN_API_KEY",
        ):
            value = self._get_env(name)
            if value:
                return value
        raise ValueError(
            "PicoClaw needs an API key. Set PICOCLAW_API_KEY, "
            "OPENCODE_GO_API_KEY, or OPENROUTER_API_KEY."
        )

    def _resolve_latest_version(self, repo: str) -> str | None:
        """Return the release tag to install, or ``None`` to resolve in-container.

        ``PICOCLAW_VERSION`` wins when set to a concrete tag. Otherwise resolve
        GitHub's ``/releases/latest`` redirect on the host, cache it for the
        Harbor process, and fall back to an in-container ``curl`` if needed.
        """
        requested = self._version or self._env("PICOCLAW_VERSION", _DEFAULT_VERSION)
        requested = requested.strip() if requested else ""
        if requested and requested.lower() != "latest":
            return requested

        with _LATEST_LOCK:
            cached = _LATEST_CACHE.get(repo)
        if cached:
            return cached

        tag = self._latest_tag_from_redirect(repo)
        if not tag:
            tag = self._latest_tag_from_api(repo)
        if tag:
            with _LATEST_LOCK:
                _LATEST_CACHE[repo] = tag
        return tag

    def _latest_tag_from_redirect(self, repo: str) -> str | None:
        url = f"https://github.com/{repo}/releases/latest"
        request = urllib.request.Request(
            url,
            method="HEAD",
            headers={"User-Agent": "picoclaw-harbor-agent"},
        )
        try:
            with urllib.request.urlopen(request, timeout=15) as response:
                final_url = response.geturl()
        except (OSError, ValueError) as exc:
            self.logger.debug(f"Could not resolve latest release by redirect: {exc}")
            return None
        tag = urllib.parse.urlparse(final_url).path.rstrip("/").rsplit("/", 1)[-1]
        if not tag or tag == "latest":
            return None
        return tag

    def _latest_tag_from_api(self, repo: str) -> str | None:
        url = f"https://api.github.com/repos/{repo}/releases/latest"
        request = urllib.request.Request(
            url,
            headers={
                "Accept": "application/vnd.github+json",
                "User-Agent": "picoclaw-harbor-agent",
            },
        )
        try:
            with urllib.request.urlopen(request, timeout=15) as response:
                data = json.load(response)
        except (OSError, ValueError) as exc:
            self.logger.debug(f"Could not resolve latest release by API: {exc}")
            return None
        tag = data.get("tag_name") if isinstance(data, dict) else None
        return tag if isinstance(tag, str) and tag else None

    @override
    async def install(self, environment: BaseEnvironment) -> None:
        await self.ensure_system_dependencies(
            environment, ("curl", "tar", "ca_certificates")
        )

        local_binary = self._env("PICOCLAW_BINARY_PATH")
        if local_binary:
            host_path = Path(local_binary).expanduser()
            if not host_path.is_file():
                raise FileNotFoundError(f"PICOCLAW_BINARY_PATH not found: {host_path}")
            await environment.upload_file(host_path, "/tmp/picoclaw")
            await self.exec_as_root(
                environment,
                "install -m 0755 /tmp/picoclaw /usr/local/bin/picoclaw",
            )
            return

        repo = self._env("PICOCLAW_RELEASE_REPO", _DEFAULT_RELEASES)
        version = self._resolve_latest_version(repo) or "latest"
        install_script = f"""
set -euo pipefail
version={shlex.quote(version)}
repo={shlex.quote(repo)}
if [ "$version" = "latest" ] || [ -z "$version" ]; then
  version="$(curl -fsSL --retry 3 --retry-delay 2 -o /dev/null -w '%{{url_effective}}' "https://github.com/$repo/releases/latest" | sed 's#.*/##')"
  [ -n "$version" ] || {{ echo "could not resolve the latest PicoClaw release" >&2; exit 1; }}
fi
arch="$(uname -m)"
case "$arch" in
  x86_64|amd64) asset_arch="x86_64" ;;
  aarch64|arm64) asset_arch="arm64" ;;
  *) echo "unsupported architecture: $arch" >&2; exit 1 ;;
esac
url="https://github.com/$repo/releases/download/$version/picoclaw_Linux_${{asset_arch}}.tar.gz"
echo "Downloading $url"
curl -fsSL --retry 3 --retry-delay 2 -o /tmp/picoclaw.tar.gz "$url"
tar -xzf /tmp/picoclaw.tar.gz -C /tmp picoclaw
install -m 0755 /tmp/picoclaw /usr/local/bin/picoclaw
rm -f /tmp/picoclaw.tar.gz /tmp/picoclaw
echo "PICOCLAW_RESOLVED_VERSION=$version"
picoclaw version 2>/dev/null | head -n 1 || true
"""
        result = await self.exec_as_root(environment, install_script.strip())
        for line in (result.stdout or "").splitlines():
            if line.startswith("PICOCLAW_RESOLVED_VERSION="):
                self._version = line.split("=", 1)[1].strip()
                break

    def _config_template_path(self) -> Path:
        override = self._env("PICOCLAW_BENCHMARK_CONFIG")
        if override:
            return Path(override).expanduser()
        return Path(__file__).with_name(_CONFIG_TEMPLATE)

    def _load_config_template(self) -> dict[str, Any]:
        path = self._config_template_path()
        try:
            data = json.loads(path.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError) as exc:
            raise RuntimeError(
                f"could not load benchmark config template {path}: {exc}"
            ) from exc
        if not isinstance(data, dict):
            raise TypeError(f"benchmark config template {path} must contain an object")
        return data

    def _render_template(self, value: Any, variables: dict[str, Any]) -> Any:
        """Render ``{{NAME}}`` placeholders, preserving JSON value types."""
        if isinstance(value, str):
            exact = _PLACEHOLDER.fullmatch(value)
            if exact:
                return variables.get(exact.group(1))
            return _PLACEHOLDER.sub(
                lambda match: (
                    ""
                    if variables.get(match.group(1)) is None
                    else str(variables[match.group(1)])
                ),
                value,
            )
        if isinstance(value, dict):
            rendered: dict[str, Any] = {}
            for key, item in value.items():
                result = self._render_template(item, variables)
                if result is not None:
                    rendered[key] = result
            return rendered
        if isinstance(value, list):
            rendered_items: list[Any] = []
            for item in value:
                result = self._render_template(item, variables)
                if result is not None:
                    rendered_items.append(result)
            return rendered_items
        return value

    def _build_config(self, workspace: str) -> dict[str, Any]:
        provider, model = self._provider_and_model()
        api_base = self._env("PICOCLAW_API_BASE")
        if not api_base:
            api_base = _DEFAULT_API_BASE if provider == "opencode-go" else ""

        session_header = self._env("PICOCLAW_SESSION_HEADER")
        if not session_header and provider == "opencode-go":
            session_header = "x-opencode-session"

        variables: dict[str, Any] = {
            "WORKSPACE": workspace,
            "MODEL_ALIAS": "bench",
            "MODEL_PROVIDER": provider,
            "MODEL_ID": model,
            "API_KEY": self._api_key(),
            "API_BASE": api_base or None,
            "SESSION_HEADER": session_header or None,
            "MAX_TOKENS": self._int_env("PICOCLAW_MAX_TOKENS", 32768),
            "CONTEXT_WINDOW": self._int_env("PICOCLAW_CONTEXT_WINDOW", 200000),
            "EXEC_TIMEOUT": self._int_env("PICOCLAW_EXEC_TIMEOUT", 120),
            "THINKING_LEVEL": self._env("PICOCLAW_THINKING_LEVEL") or None,
            "EXTRA_BODY": self._json_env("PICOCLAW_EXTRA_BODY"),
        }
        return self._render_template(self._load_config_template(), variables)

    @override
    @with_prompt_template
    async def run(
        self,
        instruction: str,
        environment: BaseEnvironment,
        context: AgentContext,
    ) -> None:
        workdir_result = await self.exec_as_agent(environment, "pwd")
        workspace = (workdir_result.stdout or "/app").strip() or "/app"

        await self.exec_as_agent(environment, f"mkdir -p {shlex.quote(_STATE_HOME)}")
        config = self._build_config(workspace)
        await self._upload_config_text(
            environment,
            content=json.dumps(config, indent=2) + "\n",
            remote_path=f"{_STATE_HOME}/config.json",
            filename="config.json",
        )
        await self._upload_config_text(
            environment,
            content=instruction,
            remote_path=f"{_STATE_HOME}/instruction.txt",
            filename="instruction.txt",
        )

        preexisting = await self.exec_as_agent(
            environment,
            'for d in sessions .artifacts; do [ -e "$d" ] && echo "$d"; done; true',
        )
        keep = {line.strip() for line in (preexisting.stdout or "").splitlines() if line.strip()}
        cleanup = "; ".join(
            f'rm -rf "$PWD/{name}"' for name in ("sessions", ".artifacts") if name not in keep
        )

        command = f"""
set -o pipefail
export PICOCLAW_HOME={shlex.quote(_STATE_HOME)}
export PICOCLAW_CONFIG={shlex.quote(_STATE_HOME + "/config.json")}
mkdir -p /logs/agent
snapshot_sessions() {{
  if [ -d "$PWD/sessions" ]; then
    rm -rf /logs/agent/{_SESSIONS_DIR}.next
    if cp -R "$PWD/sessions" /logs/agent/{_SESSIONS_DIR}.next 2>/dev/null; then
      rm -rf /logs/agent/{_SESSIONS_DIR}
      mv /logs/agent/{_SESSIONS_DIR}.next /logs/agent/{_SESSIONS_DIR}
    fi
  fi
}}
snapshot_pid=""
stop_snapshot() {{
  if [ -n "$snapshot_pid" ]; then
    kill "$snapshot_pid" 2>/dev/null || true
  fi
}}
trap stop_snapshot EXIT
(
  while :; do
    snapshot_sessions
    sleep 2
  done
) &
snapshot_pid=$!
picoclaw agent --session {shlex.quote(_SESSION_KEY)} \\
  -m "$(cat {shlex.quote(_STATE_HOME + "/instruction.txt")})" \\
  2>&1 </dev/null | tee /logs/agent/{_LOG_FILE}
status=${{PIPESTATUS[0]}}
stop_snapshot
wait "$snapshot_pid" 2>/dev/null || true
snapshot_pid=""
snapshot_sessions
picoclaw usage --json --session {shlex.quote(_SESSION_KEY)} \\
  > /logs/agent/{_USAGE_FILE} 2>/dev/null || true
{cleanup}
exit "$status"
"""
        await self.exec_as_agent(environment, command.strip())

    def _actual_model_name(self) -> str:
        if self.model_name:
            return self._parse_model_name(self.model_name)[1] or self.model_name
        return "unknown"

    def _populate_partial_usage(self, context: AgentContext) -> None:
        log_path = self.logs_dir / _LOG_FILE
        try:
            text = log_path.read_text(encoding="utf-8", errors="replace")
        except OSError:
            return
        usage = _usage_from_agent_log(text)
        if usage is None:
            return
        input_tokens, output_tokens = usage
        actual_model = self._actual_model_name()
        context.n_input_tokens = input_tokens
        context.n_output_tokens = output_tokens
        context.n_cache_tokens = 0
        context.model_usage = {
            actual_model: ModelUsage(
                n_input_tokens=input_tokens,
                n_cache_tokens=0,
                n_output_tokens=output_tokens,
                cost_usd=None,
            )
        }

    @override
    def populate_context_post_run(self, context: AgentContext) -> None:
        usage_path = self.logs_dir / _USAGE_FILE
        if not usage_path.exists():
            self._populate_partial_usage(context)
            return
        try:
            report = json.loads(usage_path.read_text())
        except (OSError, json.JSONDecodeError) as exc:
            self.logger.debug(f"Could not parse PicoClaw usage: {exc}")
            self._populate_partial_usage(context)
            return

        totals = report.get("totals") if isinstance(report, dict) else None
        if not isinstance(totals, dict):
            self._populate_partial_usage(context)
            return

        def number(key: str) -> int:
            value = totals.get(key)
            return int(value) if isinstance(value, (int, float)) else 0

        input_tokens = number("input_tokens")
        output_tokens = number("output_tokens")
        cache_tokens = number("cache_read_tokens") + number("cache_creation_tokens")
        cost = totals.get("cost_usd")

        context.n_input_tokens = input_tokens
        context.n_output_tokens = output_tokens
        context.n_cache_tokens = cache_tokens
        if isinstance(cost, (int, float)) and cost > 0:
            context.cost_usd = float(cost)

        actual_model = self._actual_model_name()
        model_usage: dict[str, ModelUsage] = {}
        for session in report.get("sessions") or []:
            if not isinstance(session, dict):
                continue
            summary = session.get("usage") or {}
            models = summary.get("models") if isinstance(summary, dict) else None
            if not isinstance(models, list):
                continue
            for model in models:
                if not isinstance(model, dict):
                    continue
                name = str(model.get("model") or "unknown")
                if name in ("", "unknown", "bench"):
                    name = actual_model
                model_usage[name] = ModelUsage(
                    n_input_tokens=int(model.get("input_tokens") or 0),
                    n_cache_tokens=int(model.get("cache_read_tokens") or 0)
                    + int(model.get("cache_creation_tokens") or 0),
                    n_output_tokens=int(model.get("output_tokens") or 0),
                    cost_usd=model.get("cost_usd")
                    if isinstance(model.get("cost_usd"), (int, float))
                    else None,
                )
        if model_usage:
            context.model_usage = model_usage
