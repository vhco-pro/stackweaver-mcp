#!/usr/bin/env bash
# Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

set -euo pipefail

if [[ $# != 2 || ! ${1-} =~ ^[A-Za-z0-9][A-Za-z0-9.+-]*$ ]]; then
  echo "Usage: $0 VERSION OUTPUT_DIRECTORY" >&2
  exit 2
fi

version=$1
mkdir -p -- "$2"
output=$(cd -- "$2" && pwd)
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
staging=$(mktemp -d "$output/.mcp.XXXXXXXX")
trap 'rm -r -- "$staging"' EXIT

# The monorepo keeps the licence files of every satellite in licenses/; the satellite has its own at its root.
if [[ -f $root/licenses/stackweaver-mcp.NOTICE ]]; then
  cp -- "$root/licenses/Apache-2.0.LICENSE" "$staging/LICENSE"
  cp -- "$root/licenses/stackweaver-mcp.NOTICE" "$staging/NOTICE"
else
  cp -- "$root/LICENSE" "$root/NOTICE" "$staging/"
fi
"$root/scripts/release/third-party-notices.sh" ./cmd/mcp > "$staging/THIRD_PARTY_NOTICES"
legal=(LICENSE NOTICE THIRD_PARTY_NOTICES)

assets=()
for os in linux darwin windows; do
  for arch in amd64 arm64; do
    binary=stackweaver-mcp
    if [[ $os == windows ]]; then
      binary+=.exe
    fi
    (
      cd -- "$root/backend"
      CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -buildvcs=false \
        -ldflags "-X main.version=$version" -o "$staging/$binary" ./cmd/mcp
    )
    name="stackweaver-mcp_${version}_${os}_${arch}"
    if [[ $os == windows ]]; then
      asset="$name.zip"
      (cd -- "$staging" && python3 -m zipfile -c "$asset" "$binary" "${legal[@]}")
    else
      asset="$name.tar.gz"
      tar -C "$staging" -czf "$staging/$asset" "$binary" "${legal[@]}"
    fi
    assets+=("$asset")
  done
done
(cd -- "$staging" && sha256sum -- "${assets[@]}" > SHA256SUMS)
for asset in "${assets[@]}" SHA256SUMS; do
  mv -- "$staging/$asset" "$output/$asset"
done
