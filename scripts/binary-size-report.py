#!/usr/bin/env python3
"""Aggregate binary size JSON results into a Markdown PR comment."""

from __future__ import annotations

import json
import re
import sys
from pathlib import Path

EXPECTED_TARGETS = (
    "linux/amd64",
    "linux/arm64",
    "darwin/arm64",
    "windows/amd64",
)
TARGET_RE = re.compile(r"^[a-z0-9_]+/[a-z0-9_]+$")


def format_size(value: int | float, *, signed: bool = False) -> str:
    if signed:
        sign = "+" if value > 0 else "-" if value < 0 else ""
    else:
        sign = ""
    magnitude = abs(value)
    if magnitude >= 1024**2:
        text = f"{magnitude / 1024**2:.2f} MB"
    elif magnitude >= 1024:
        text = f"{magnitude / 1024:.1f} KB"
    else:
        text = f"{magnitude:.0f} B"
    return f"{sign}{text}"


def format_percent(value: float) -> str:
    if value == 0:
        return "0.000%"
    return f"{value:+.3f}%"


def load_results(results_dir: Path) -> list[dict[str, int | float | str]]:
    by_target: dict[str, dict[str, int | float | str]] = {}
    json_files = sorted(results_dir.glob("*.json"))
    if not json_files:
        raise SystemExit(f"no JSON result files found in {results_dir}")
    for path in json_files:
        try:
            data = json.loads(path.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError) as exc:
            raise SystemExit(f"invalid result file {path}: {exc}") from exc
        if not isinstance(data, dict) or "target" not in data:
            # Metadata artifacts (e.g. pr.json) share the directory.
            continue
        target = str(data["target"])
        if not TARGET_RE.fullmatch(target):
            raise SystemExit(f"unexpected target {target!r} in {path}")
        if target in by_target:
            raise SystemExit(f"duplicate result for target {target!r}")
        try:
            base_bytes = int(data["base_bytes"])
            head_bytes = int(data["head_bytes"])
        except (KeyError, TypeError, ValueError) as exc:
            raise SystemExit(f"invalid byte counts in {path}: {exc}") from exc
        if base_bytes <= 0 or head_bytes <= 0:
            raise SystemExit(f"non-positive byte counts in {path}")
        delta = head_bytes - base_bytes
        pct = delta / base_bytes * 100.0
        by_target[target] = {
            "target": target,
            "base": base_bytes,
            "head": head_bytes,
            "delta": delta,
            "pct": pct,
        }
    if not by_target:
        raise SystemExit(f"no binary size results found in {results_dir}")
    order = {target: index for index, target in enumerate(EXPECTED_TARGETS)}
    return sorted(
        by_target.values(),
        key=lambda row: (
            order.get(str(row["target"]), len(order)),
            str(row["target"]),
        ),
    )


def main() -> int:
    if len(sys.argv) != 3:
        print(f"usage: {sys.argv[0]} <results-dir> <output-md>", file=sys.stderr)
        return 2

    results_dir = Path(sys.argv[1])
    output_path = Path(sys.argv[2])
    rows = load_results(results_dir)
    count = len(rows)

    avg_base = round(sum(int(row["base"]) for row in rows) / count)
    avg_head = round(sum(int(row["head"]) for row in rows) / count)
    avg_delta = round(sum(int(row["delta"]) for row in rows) / count)
    avg_pct = sum(float(row["pct"]) for row in rows) / count

    noun = "target" if count == 1 else "targets"
    lines = [
        "## 📦 Binary size impact",
        "",
        f"Average change across **{count} {noun}**: "
        f"**{format_size(avg_delta, signed=True)} ({format_percent(avg_pct)})**",
        "",
        "| Target | Base | PR | Δ size | Δ % |",
        "| --- | ---: | ---: | ---: | ---: |",
    ]
    for row in rows:
        lines.append(
            f"| `{row['target']}` | {format_size(int(row['base']))} "
            f"| {format_size(int(row['head']))} "
            f"| {format_size(int(row['delta']), signed=True)} "
            f"| {format_percent(float(row['pct']))} |"
        )
    lines.append(
        f"| **Average** | **{format_size(avg_base)}** | **{format_size(avg_head)}** "
        f"| **{format_size(avg_delta, signed=True)}** | **{format_percent(avg_pct)}** |"
    )
    lines += [
        "",
        "<sub>Raw uncompressed binary size. Both base and PR are built with identical flags "
        "(`-tags goolm,stdjson`, `-trimpath`, fixed ldflags) and the same Go toolchain.</sub>",
        "",
    ]

    report = "\n".join(lines)
    output_path.write_text(report, encoding="utf-8")
    print(report)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
