#!/usr/bin/env bash
# Downloads a disk image that its project publishes in a container registry, and checks its digest.
# Usage: pull-image.sh <registry>/<repository>:<tag> <file>

set -euo pipefail

ref=$1 file=$2
registry=${ref%%/*}
name=${ref#*/}
repository=${name%:*}
tag=${name##*:}

# A stalled connection fails, so that the caller can try again.
get() { curl -fsSL --connect-timeout 30 --speed-limit 100000 --speed-time 60 "$@"; }

token=$(get "https://$registry/token?scope=repository:$repository:pull" | jq -er .token)
manifest=$(get -H "Authorization: Bearer $token" -H 'Accept: application/vnd.oci.image.manifest.v1+json' \
  "https://$registry/v2/$repository/manifests/$tag")
digest=$(jq -r '[.layers[]? | select(.annotations["org.opencontainers.image.title"] // "" | endswith(".qc2")) | .digest]
  | if length == 1 then .[0] else "" end' <<<"$manifest")

if ! [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "pull-image.sh: $ref does not hold exactly one .qc2 file" >&2
  exit 1
fi

echo "$ref: $digest"
mkdir -p "$(dirname "$file")"
get -H "Authorization: Bearer $token" -o "$file" "https://$registry/v2/$repository/blobs/$digest"
sha256sum --quiet -c <<<"${digest#sha256:}  $file"
