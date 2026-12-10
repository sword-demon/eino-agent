#!/usr/bin/env bash
# Coverage gate for the P1 core packages. Integration tests live in
# internal/httpx and exercise the other packages, so coverage is measured
# across ./internal/... rather than per test binary.
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"

# Keep the test output off stdout (the table below is the report) but not lost:
# a red test or an unreadable profile must say why instead of exiting silently.
TEST_LOG=$(mktemp "${TMPDIR:-/tmp}/eino-agent-coverage.XXXXXX")
trap 'rm -f "$TEST_LOG"' EXIT

if ! go test ./... -count=1 -coverpkg=./internal/... -coverprofile=cover.out >"$TEST_LOG" 2>&1; then
  echo "coverage gate: go test failed; output follows" >&2
  cat "$TEST_LOG" >&2
  exit 1
fi

python3 - <<'PY'
import collections
import sys

CORE = {
    "eino-agent/internal/agent",
    "eino-agent/internal/conversation",
    "eino-agent/internal/egress",
    "eino-agent/internal/store",
    "eino-agent/internal/telemetry",
    "eino-agent/internal/tool",
    "eino-agent/internal/httpx",
}
THRESHOLD = 80.0

blocks = {}
for line in open("cover.out", encoding="utf-8"):
    if line.startswith("mode:"):
        continue
    location, statements, count = line.rsplit(" ", 2)
    previous = blocks.get(location)
    blocks[location] = (int(statements), max(int(count), previous[1] if previous else 0))

per_package = collections.defaultdict(lambda: [0, 0])
for location, (statements, count) in blocks.items():
    package = location.split(":")[0].rsplit("/", 1)[0]
    per_package[package][0] += statements
    if count > 0:
        per_package[package][1] += statements

failed = False
print(f"{'package':<46} {'coverage':>9}  statements")
for package in sorted(per_package):
    total, covered = per_package[package]
    percent = covered / total * 100 if total else 0
    marker = ""
    if package in CORE:
        marker = " (core)"
        if percent < THRESHOLD:
            marker += " BELOW 80%"
            failed = True
    print(f"{package:<46} {percent:8.1f}%{marker}  {covered}/{total}")

if failed:
    print("\ncoverage gate failed: core packages must be >= 80%", file=sys.stderr)
    sys.exit(1)
print(f"\ncoverage gate passed: all core packages >= {THRESHOLD:.0f}%")
PY
