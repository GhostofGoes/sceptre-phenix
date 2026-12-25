#!/usr/bin/env bash
# Starts one minimega daemon as root and waits until it answers.
# Used by the minimega action, and by .github/e2e/run-shards.sh to start a new daemon for each shard.
# Reads MM_BASE, MM_FILEPATH, MM_LEVEL and MM_ABSSNAPSHOT; the defaults are those of the action.

set -euo pipefail

base=${MM_BASE:-/tmp/minimega}
filepath=${MM_FILEPATH:-/phenix/images}
minimega=/usr/local/bin/minimega

sudo mkdir -p "$base" "$filepath"

args=(-nostdin -force -base "$base" -filepath "$filepath"
  -level "${MM_LEVEL:-info}" -logfile "$base/minimega.log")

if [ "${MM_ABSSNAPSHOT:-true}" = true ]; then
  args+=(-abssnapshot)
fi

# The daemon must run as root (taps, OVS, QEMU, nbd). One root shell also does the redirection into the root-owned
# base directory, and setsid and nohup keep the daemon alive after this script. The arguments reach the daemon as an
# argument vector, never as shell text.
sudo bash -c 'out=$1; shift; setsid nohup "$@" >"$out" 2>&1 &' bash "$base/minimega.stdout" "$minimega" "${args[@]}"

for _ in $(seq 1 60); do
  if version=$(sudo "$minimega" -base "$base" -e version 2>/dev/null) && [ -n "$version" ]; then
    echo "minimega: $(tail -1 <<<"$version")"
    exit 0
  fi

  sleep 0.5
done

echo "::error::minimega did not answer on $base/minimega"
sudo cat "$base/minimega.stdout" "$base/minimega.log" || true
exit 1
