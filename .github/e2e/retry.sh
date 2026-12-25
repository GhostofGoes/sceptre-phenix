#!/usr/bin/env bash
# Runs a command that downloads something, up to 4 times, with a longer wait after each failure.
# Usage: retry.sh <command> [argument...]

set -uo pipefail

for wait in 5 15 45 0; do
  "$@" && exit 0
  status=$?

  if [ "$wait" -gt 0 ]; then
    echo "retry.sh: exit $status from: $*; the next try is in $wait s" >&2
    sleep "$wait"
  fi
done

echo "::error::4 tries failed: $*" >&2
exit "$status"
