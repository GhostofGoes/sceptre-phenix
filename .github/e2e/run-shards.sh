#!/usr/bin/env bash
# Runs the E2E test shards of one runner, one after the other. Each shard is its own test process and starts with a
# new minimega, an empty phenix store and only the recipe images, so no shard depends on one that ran before it, and
# a shard that fails does not stop the next one.
#
# SHARDS         the shards, a JSON array of objects from shards.json
# SMOKE_IMAGES   the recipes the smoke shard boots, a JSON array
# E2E_TEST       the compiled test binary
# LOGS           the directory that gets one directory of logs per shard

set -uo pipefail

: "${SHARDS:?}" "${SMOKE_IMAGES:?}" "${E2E_TEST:?}" "${LOGS:?}"
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
base=/tmp/minimega
images=/phenix/images
recipes=$(sudo ls -A "$images")
failed=()

# clean_host removes what a shard left: VMs, taps and bridges, the phenix store, experiments and logs, and every disk
# image that is not a recipe's. It then starts a new minimega.
clean_host() {
  local name left

  sudo pkill -x phenix
  # nuke also ends the daemon, and with it this client's connection.
  sudo timeout 60 minimega -base "$base" -e nuke >/dev/null 2>&1

  for _ in $(seq 1 40); do
    pgrep -x minimega >/dev/null || break
    sleep 0.25
  done

  # A shard that failed can leave a daemon that does not answer, or QEMU processes of a daemon that was killed.
  sudo pkill -KILL -x minimega
  sudo pkill -KILL -f '^[^ ]*qemu-system-'
  sudo rm -rf "$base" /etc/phenix/store.bdb /phenix/experiments /var/log/phenix
  sudo mkdir -p /phenix/experiments

  mapfile -t left < <(sudo ls -A "$images")

  for name in "${left[@]}"; do
    if ! grep -qxF -- "$name" <<<"$recipes"; then
      sudo rm -rf -- "${images:?}/$name"
    fi
  done

  "$here/../actions/minimega/start.sh"
}

# collect copies the logs of a shard and leaves the disk images out.
collect() {
  local dir=$1

  sudo cp "$base/minimega.log" "$base/minimega.stdout" "$dir/" 2>/dev/null
  sudo cp -r /var/log/phenix "$dir/phenix" 2>/dev/null
  sudo find "$dir" -name '*.qc2' -delete
  sudo chown -R "$(id -u):$(id -g)" "$dir"
}

# run_shard <name> <pattern> <apps>: runs one shard and returns its exit status.
run_shard() {
  local name=$1 pattern=$2 dir="$LOGS/$1" status
  mkdir -p "$dir"

  sudo -E env E2E_WORK_DIR="$dir/work" E2E_APPS="$3" E2E_SMOKE_IMAGES="$(jq -r 'join(" ")' <<<"$SMOKE_IMAGES")" \
    "$E2E_TEST" -test.run "$pattern" -test.v -test.timeout 30m 2>&1 | tee "$dir/e2e.log"
  status=${PIPESTATUS[0]}

  # A pattern that matches no test passes ("no tests to run").
  if ! grep -q '^=== RUN' "$dir/e2e.log"; then
    echo "::error::-test.run '$pattern' selected no test"
    status=1
  fi

  return "$status"
}

first=true
# Not a "while read" loop: the tests would read the rest of the list from standard input.
mapfile -t shards < <(jq -c '.[]' <<<"$SHARDS")

for shard in "${shards[@]}"; do
  name=$(jq -r .name <<<"$shard")

  if [ "$(jq -r '.smoke // false' <<<"$shard")" = true ] && [ "$(jq length <<<"$SMOKE_IMAGES")" -eq 0 ]; then
    echo "The image jobs of this run built and tested every image: the $name shard has nothing to do."
    continue
  fi

  if [ "$first" = false ]; then
    clean_host || { failed+=("$name"); echo "::error::the runner could not be reset for the $name shard"; break; }
  fi

  first=false
  start=$SECONDS
  echo "::group::$name"
  run_shard "$name" "$(jq -r .run <<<"$shard")" "$(jq -r .apps <<<"$shard")"
  status=$?
  collect "$LOGS/$name"
  echo '::endgroup::'
  result="E2E $name: $([ "$status" -eq 0 ] && echo passed || echo FAILED) in $((SECONDS - start)) s"

  if [ "$status" -ne 0 ]; then
    failed+=("$name")
    echo "::error::$result"
    # The group above is folded: repeat which tests failed.
    grep -E '^ *--- FAIL|^panic:' "$LOGS/$name/e2e.log"
  else
    echo "$result"
  fi

  {
    echo "### $result"
    echo '```'
    grep -E '^(--- (PASS|FAIL|SKIP)|    --- (PASS|FAIL|SKIP)|PASS|FAIL|ok )' "$LOGS/$name/e2e.log" | head -200
    echo '```'
  } >> "${GITHUB_STEP_SUMMARY:-/dev/null}"
done

if [ "${#failed[@]}" -gt 0 ]; then
  echo "failed shards: ${failed[*]}"
  exit 1
fi
