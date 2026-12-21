#!/usr/bin/env bash
# Measure the compiled picoclaw binary size for one target at two git revisions.
#
# Both revisions are built in temporary git worktrees with the release build
# tags, -trimpath and identical, fixed ldflags. That keeps worktree paths, VCS
# metadata, commit hashes and build timestamps from affecting the comparison,
# so the delta reflects only code and dependency changes between the revisions.
#
# Usage: scripts/binary-size-diff.sh <base-ref> <head-ref> <goos/goarch> [output-json]

set -euo pipefail

if [[ $# -lt 3 || $# -gt 4 ]]; then
  echo "usage: $0 <base-ref> <head-ref> <goos/goarch> [output-json]" >&2
  exit 2
fi

base_ref=$1
head_ref=$2
target=$3
output_json=${4:-}

goos=${target%%/*}
goarch=${target#*/}
if [[ "$goos" == "$target" || -z "$goos" || -z "$goarch" || "$goarch" == */* ]]; then
  echo "error: target must be in <goos>/<goarch> form, got: $target" >&2
  exit 2
fi

repo_root=$(git rev-parse --show-toplevel)
tmp_root=${RUNNER_TEMP:-${TMPDIR:-/tmp}}
tmp_dir=$(mktemp -d "${tmp_root%/}/picoclaw-binary-size.XXXXXX")
base_dir="$tmp_dir/base"
head_dir="$tmp_dir/head"
base_bin="$tmp_dir/picoclaw-base"
head_bin="$tmp_dir/picoclaw-head"
if [[ "$goos" == "windows" ]]; then
  base_bin="$base_bin.exe"
  head_bin="$head_bin.exe"
fi

cleanup() {
  git -C "$repo_root" worktree remove --force "$base_dir" >/dev/null 2>&1 || true
  git -C "$repo_root" worktree remove --force "$head_dir" >/dev/null 2>&1 || true
  rm -rf "$tmp_dir"
}
trap cleanup EXIT

echo "Preparing worktrees for $target: base=$base_ref head=$head_ref"
git -C "$repo_root" worktree add --detach "$base_dir" "$base_ref" >/dev/null
git -C "$repo_root" worktree add --detach "$head_dir" "$head_ref" >/dev/null

ldflags="-s -w"
ldflags+=" -X github.com/afjcjsbx/picoclaw/pkg/config.Version=size-check"
ldflags+=" -X github.com/afjcjsbx/picoclaw/pkg/config.GitCommit=00000000"
ldflags+=" -X github.com/afjcjsbx/picoclaw/pkg/config.BuildTime=1970-01-01T00:00:00Z"
ldflags+=" -X github.com/afjcjsbx/picoclaw/pkg/config.GoVersion=size-check"

build() {
  local label=$1
  local src_dir=$2
  local out_file=$3

  echo "::group::Build $label ($target)"
  (
    cd "$src_dir"
    GOFLAGS="" go generate ./...
    GOFLAGS="" GOOS="$goos" GOARCH="$goarch" CGO_ENABLED=0 go build \
      -tags "goolm,stdjson" \
      -trimpath \
      -buildvcs=false \
      -ldflags "$ldflags" \
      -o "$out_file" \
      ./cmd/picoclaw
  )
  echo "::endgroup::"
}

build base "$base_dir" "$base_bin"
build head "$head_dir" "$head_bin"

file_size() {
  wc -c < "$1" | tr -d '[:space:]'
}

base_bytes=$(file_size "$base_bin")
head_bytes=$(file_size "$head_bin")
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
