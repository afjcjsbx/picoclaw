#!/usr/bin/env bash
# Local FrontierHarness smoke test for PicoClaw.
#
# Usage:
#   ./benchmarks/frontierharness/run_smoke.sh [task-name] [provider/model]
#
# Examples:
#   ./benchmarks/frontierharness/run_smoke.sh
#   ./benchmarks/frontierharness/run_smoke.sh fix-git openrouter/z-ai/glm-5.3-flash
#   ./benchmarks/frontierharness/run_smoke.sh log-summary-date-ranges opencode-go/glm-5.3-flash
#
# API keys:
#   PICOCLAW_API_KEY      provider key (wins over everything)
#   OPENCODE_GO_API_KEY   default for opencode-go/...
#   OPENROUTER_API_KEY    default for openrouter/...
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd -- "$SCRIPT_DIR/../.." && pwd)"

TASK="${1:-fix-git}"
MODEL="${2:-}"

if [[ -z "$MODEL" ]]; then
  if [[ -n "${OPENCODE_GO_API_KEY:-}" ]]; then
    MODEL="opencode-go/glm-5.3-flash"
  elif [[ -n "${OPENROUTER_API_KEY:-}" ]]; then
    MODEL="openrouter/z-ai/glm-5.3-flash"
  else
    MODEL="opencode-go/glm-5.3-flash"
  fi
fi

if [[ "$TASK" != */* ]]; then
  TASK="terminal-bench/$TASK"
fi

PROVIDER="${MODEL%%/*}"
MODEL_ID="${MODEL#*/}"
if [[ "$PROVIDER" == "$MODEL" ]]; then
  PROVIDER="opencode-go"
  MODEL_ID="$MODEL"
fi

case "$PROVIDER" in
  opencode-go)
    API_KEY="${PICOCLAW_API_KEY:-${OPENCODE_GO_API_KEY:-}}"
    API_BASE="${PICOCLAW_API_BASE:-https://opencode.ai/inference/go}"
    ;;
  openrouter)
    API_KEY="${PICOCLAW_API_KEY:-${OPENROUTER_API_KEY:-}}"
    API_BASE="${PICOCLAW_API_BASE:-https://openrouter.ai/api/v1}"
    ;;
  *)
    API_KEY="${PICOCLAW_API_KEY:-${OPENAI_API_KEY:-}}"
    API_BASE="${PICOCLAW_API_BASE:-}"
    ;;
esac

if [[ -z "$API_KEY" ]]; then
  echo "error: set PICOCLAW_API_KEY, OPENCODE_GO_API_KEY, or OPENROUTER_API_KEY" >&2
  exit 1
fi

if ! command -v harbor >/dev/null 2>&1; then
  echo "error: harbor not found; run: uv tool install harbor" >&2
  exit 1
fi

JOBS_DIR="$SCRIPT_DIR/jobs"
mkdir -p "$JOBS_DIR"
export PYTHONPATH="$REPO_ROOT${PYTHONPATH:+:$PYTHONPATH}"

cd "$REPO_ROOT"
harbor run \
  -d frontier-harness-eval/frontier-harness-eval-lite@v1.0.0 \
  -i "$TASK" \
  -a benchmarks.frontierharness.picoclaw_agent:PicoClawAgent \
  -m "$MODEL" \
  --ae "PICOCLAW_API_KEY=$API_KEY" \
  --ae "PICOCLAW_PROVIDER=$PROVIDER" \
  --ae "PICOCLAW_MODEL=$MODEL_ID" \
  --ae "PICOCLAW_API_BASE=$API_BASE" \
  -y \
  --jobs-dir "$JOBS_DIR"

echo
echo "Jobs: $JOBS_DIR"
echo "Inspect: harbor view jobs --jobs-dir \"$JOBS_DIR\""
