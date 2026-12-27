#!/usr/bin/env bash

set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

DEADCODE_VERSION="${DEADCODE_VERSION:-v0.53.0}"
ALLOWLIST="scripts/deadcode-allowlist.txt"

stdout_file="$(mktemp)"
stderr_file="$(mktemp)"
new_findings_file="$(mktemp)"
trap 'rm -f "$stdout_file" "$stderr_file" "$new_findings_file"' EXIT

set +e
go run "golang.org/x/tools/cmd/deadcode@${DEADCODE_VERSION}" \
	-tags goolm,stdjson -test ./... >"$stdout_file" 2>"$stderr_file"
status=$?
set -e

if [[ "$status" -ne 0 ]]; then
	cat "$stderr_file" >&2
	cat "$stdout_file" >&2
	echo "deadcode failed with exit status ${status}" >&2
	exit "$status"
fi

if [[ -s "$stderr_file" ]]; then
	cat "$stderr_file" >&2
fi

is_allowed() {
	local key="$1"
	local entry

	if [[ ! -f "$ALLOWLIST" ]]; then
		return 1
	fi

	while IFS= read -r entry || [[ -n "$entry" ]]; do
		entry="${entry%$'\r'}"
		if [[ -z "$entry" || "$entry" == \#* ]]; then
			continue
		fi
		if [[ "$entry" == "$key" ]]; then
			return 0
		fi
	done <"$ALLOWLIST"

	return 1
}

allowed_count=0
while IFS= read -r line || [[ -n "$line" ]]; do
	line="${line%$'\r'}"
	if [[ -z "$line" ]]; then
		continue
	fi

	if [[ "$line" =~ ^([^:]+):[0-9]+:[0-9]+:\ unreachable\ func:\ (.+)$ ]]; then
		path="${BASH_REMATCH[1]}"
		func="${BASH_REMATCH[2]}"
		if is_allowed "${path} ${func}"; then
			allowed_count=$((allowed_count + 1))
			continue
		fi
	fi

	printf '%s\n' "$line" >>"$new_findings_file"
done <"$stdout_file"

if [[ -s "$new_findings_file" ]]; then
	echo "Unreachable functions detected:" >&2
	sed 's/^/  /' "$new_findings_file" >&2
	echo "Remove the dead code, or update ${ALLOWLIST} only for verified build-tag/platform false positives." >&2
	exit 1
fi

echo "Dead code check passed (${allowed_count} allowlisted finding(s))."
