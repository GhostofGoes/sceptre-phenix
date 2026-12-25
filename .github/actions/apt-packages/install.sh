#!/usr/bin/env bash
# Installs packages from the .deb files in a directory. It downloads them there first when the directory has none, or when
# they do not install.
# Usage: install.sh <directory> <package>...
#        install.sh --key <package>...    prints the name of the cache entry for the directory

set -euo pipefail

# The packages to download depend on what the runner image has installed. So a new runner image, which comes out about
# weekly, gets a new cache entry.
if [ "$1" = --key ]; then
  shift
  list=$(printf '%s\n' "$@" | sort -u | sha256sum)
  echo "apt-packages-${ImageOS:-$(uname -m)}-${ImageVersion:-$(date -u +%G-%V)}-${list:0:16}"
  exit 0
fi

dir="$1"
shift
sudo=()
[ "$(id -u)" = 0 ] || sudo=(sudo)

# A mirror that drops a connection, or a package manager that the runner's own updates still hold, must not fail the job.
# The restart check and the manual page index take seconds and serve nobody here.
apt=("${sudo[@]}" env DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1 apt-get -q
  -o Acquire::Retries=5 -o DPkg::Lock::Timeout=300)
"${sudo[@]}" rm -f /var/lib/man-db/auto-update

download() {
  mkdir -p "$dir/partial"
  "${apt[@]}" update
  "${apt[@]}" install -y --no-install-recommends --download-only -o Dir::Cache::archives="$dir" "$@"
  "${sudo[@]}" chown -R "$(id -u):$(id -g)" "$dir"
  rm -rf "$dir/partial" "$dir/lock"
}

install() {
  local debs lists
  mapfile -t debs < <(find "$dir" -maxdepth 1 -name '*.deb')
  # none: the runner has all the packages
  [ "${#debs[@]}" -gt 0 ] || return 0
  # Without package lists, apt knows no mirror and must use the files.
  lists=$(mktemp -d)
  "${apt[@]}" install -y --no-install-recommends -o Dir::State::lists="$lists" "${debs[@]}"
}

if [ -n "$(find "$dir" -maxdepth 1 -name '*.deb' 2> /dev/null)" ]; then
  install && exit 0
  echo "::warning::The cached packages did not install; downloading them again."
  rm -rf "$dir"
fi

download "$@"
install
