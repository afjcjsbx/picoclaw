#!/usr/bin/env bash
# Measure the compiled picoclaw binary size for one target.
#
# Both revisions are built in temporary git worktrees with the release build
# tags and identical, fixed ldflags, so worktree paths, commit metadata, and
# build timestamps do not affect the comparison.
#
# Compile flags intentionally match the existing CI `make build-target` builds
# (no -trimpath) so Go's build cache from regular PR/main builds can be reused.
# -buildvcs=false and fixed ldflags keep the resulting size deterministic.
#
# Usage:
#   scripts/binary-size-diff.sh <base-ref> <head-ref> <goos/goarch> [output-json]
#   scripts/binary-size-diff.sh --measure <ref> <goos/goarch> <output-size-json>
#
# Optional environment variables for the diff mode:
#   BASE_SIZE_CACHE=<file>  read cached {"target","bytes"}, write it when built
#   HEAD_SIZE_CACHE=<file>  read cached {"target","bytes"}, write it when built

set -euo pipefail

usage() {
  cat >&2 <<'EOF'
usage:
  binary-size-diff.sh <base-ref> <head-ref> <goos/goarch> [output-json]
  binary-size-diff.sh --measure <ref> <goos/goarch> <output-size-json>
EOF
  exit 2
}

mode=diff
if [[ "${1:-}" == "--measure" ]]; then
  mode=measure
  shift
  if [[ $# -ne 3 ]]; then
    usage
  fi
  measure_ref=$1
  target=$2
  output_json=$3
else
  if [[ $# -lt 3 || $# -gt 4 ]]; then
    usage
  fi
  base_ref=$1
  head_ref=$2
  target=$3
  output_json=${4:-}
fi

if [[ ! "$target" =~ ^[a-z0-9_]+/[a-z0-9_]+$ ]]; then
  echo "error: target must be in <goos>/<goarch> form, got: $target" >&2
  exit 2
fi
goos=${target%%/*}
goarch=${target#*/}

repo_root=$(git rev-parse --show-toplevel)
tmp_root=${RUNNER_TEMP:-${TMPDIR:-/tmp}}
tmp_dir=$(mktemp -d "${tmp_root%/}/picoclaw-binary-size.XXXXXX")
base_dir=""
head_dir=""

cleanup() {
  if [[ -n "$base_dir" ]]; then
    git -C "$repo_root" worktree remove --force "$base_dir" >/dev/null 2>&1 || true
  fi
  if [[ -n "$head_dir" ]]; then
    git -C "$repo_root" worktree remove --force "$head_dir" >/dev/null 2>&1 || true
  fi
  rm -rf "$tmp_dir"
}
trap cleanup EXIT

ldflags="-s -w"
ldflags+=" -X github.com/afjcjsbx/picoclaw/pkg/config.Version=size-check"
ldflags+=" -X github.com/afjcjsbx/picoclaw/pkg/config.GitCommit=00000000"
ldflags+=" -X github.com/afjcjsbx/picoclaw/pkg/config.BuildTime=1970-01-01T00:00:00Z"
ldflags+=" -X github.com/afjcjsbx/picoclaw/pkg/config.GoVersion=size-check"

create_worktree() {
  local dir=$1
  local ref=$2
  git -C "$repo_root" worktree add --detach "$dir" "$ref" >/dev/null
}

build_binary() {
  local label=$1
  local src_dir=$2
  local out_file=$3

  echo "::group::Build $label ($target)"
  (
    cd "$src_dir"
    GOFLAGS="" go generate ./...
    GOFLAGS="" GOOS="$goos" GOARCH="$goarch" CGO_ENABLED=0 go build \
      -tags "goolm,stdjson" \
      -buildvcs=false \
      -ldflags "$ldflags" \
      -o "$out_file" \
      ./cmd/picoclaw
  )
  echo "::endgroup::"
}

file_size() {
  wc -c < "$1" | tr -d '[:space:]'
}

write_size_json() {
  local file=$1
  local bytes=$2
  mkdir -p "$(dirname "$file")"
  printf '{\n  "target": "%s",\n  "bytes": %s\n}\n' "$target" "$bytes" > "$file"
}

read_cached_size() {
  local file=$1
  [[ -f "$file" ]] || return 1
  python3 - "$file" "$target" <<'PY'
import json
import sys

path, expected_target = sys.argv[1], sys.argv[2]
try:
    with open(path, encoding="utf-8") as fh:
        data = json.load(fh)
except (OSError, ValueError):
    sys.exit(1)
if not isinstance(data, dict) or data.get("target") != expected_target:
    sys.exit(1)
try:
    size = int(data["bytes"])
except (KeyError, TypeError, ValueError):
    sys.exit(1)
if size <= 0:
    sys.exit(1)
print(size)
PY
}

if [[ "$mode" == "measure" ]]; then
  echo "Preparing worktree for $target: ref=$measure_ref"
  # Use the same "base" directory name as diff mode so the worktree path
  # length (and therefore the binary size) stays identical between modes.
  base_dir="$tmp_dir/base"
  create_worktree "$base_dir" "$measure_ref"
  bin="$tmp_dir/picoclaw"
  if [[ "$goos" == "windows" ]]; then
    bin="$bin.exe"
  fi
  build_binary measure "$base_dir" "$bin"
  bytes=$(file_size "$bin")
  write_size_json "$output_json" "$bytes"
  echo "$target size: ${bytes}B"
  exit 0
fi

base_bytes=""
if [[ -n "${BASE_SIZE_CACHE:-}" ]] && base_bytes=$(read_cached_size "$BASE_SIZE_CACHE"); then
  echo "Using cached base size for $target: ${base_bytes}B"
else
  echo "Preparing worktree for $target: base=$base_ref"
  base_dir="$tmp_dir/base"
  create_worktree "$base_dir" "$base_ref"
  base_bin="$tmp_dir/picoclaw-base"
  if [[ "$goos" == "windows" ]]; then
    base_bin="$base_bin.exe"
  fi
  build_binary base "$base_dir" "$base_bin"
  base_bytes=$(file_size "$base_bin")
  if [[ -n "${BASE_SIZE_CACHE:-}" ]]; then
    write_size_json "$BASE_SIZE_CACHE" "$base_bytes"
  fi
fi

head_bytes=""
if [[ -n "${HEAD_SIZE_CACHE:-}" ]] && head_bytes=$(read_cached_size "$HEAD_SIZE_CACHE"); then
  echo "Using cached head size for $target: ${head_bytes}B"
else
  echo "Preparing worktree for $target: head=$head_ref"
  head_dir="$tmp_dir/head"
  create_worktree "$head_dir" "$head_ref"
  head_bin="$tmp_dir/picoclaw-head"
  if [[ "$goos" == "windows" ]]; then
    head_bin="$head_bin.exe"
  fi
  build_binary head "$head_dir" "$head_bin"
  head_bytes=$(file_size "$head_bin")
  if [[ -n "${HEAD_SIZE_CACHE:-}" ]]; then
    write_size_json "$HEAD_SIZE_CACHE" "$head_bytes"
  fi
fi

delta=$((head_bytes - base_bytes))
echo "$target size: base=${base_bytes}B head=${head_bytes}B delta=${delta}B"

if [[ -n "$output_json" ]]; then
  mkdir -p "$(dirname "$output_json")"
  cat > "$output_json" <<EOF
{
  "target": "$target",
  "base_bytes": $base_bytes,
  "head_bytes": $head_bytes
}
EOF
fi
