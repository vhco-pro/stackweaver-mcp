#!/usr/bin/env bash
# Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.
#
# Writes the licence and notice files of everything a Go command links to standard output: each
# third-party module on any released platform, and the Go standard library. It fails on a module
# without a licence file, so that a release never leaves one out.
#
#   scripts/release/third-party-notices.sh ./cmd/mcp > THIRD_PARTY_NOTICES

set -euo pipefail

if [[ $# != 1 ]]; then
  echo "Usage: $0 PACKAGE" >&2
  exit 2
fi
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
cd -- "$root/backend"

# One line per linked package: module, version, module directory, package directory.
packages=$(
  for os in linux darwin windows; do
    for arch in amd64 arm64; do
      # shellcheck disable=SC2016 # a Go template, not shell variables
      CGO_ENABLED=0 GOOS=$os GOARCH=$arch go list -deps -f \
        '{{$dir := .Dir}}{{with .Module}}{{if not .Main}}{{.Path}}{{"\t"}}{{.Version}}{{"\t"}}{{.Dir}}{{"\t"}}{{$dir}}{{end}}{{end}}' "$1"
    done
  done | awk 'NF && $1 !~ "^github.com/michielvha/stackweaver/"' | LC_ALL=C sort -u
)

licence_files() {
  find "$1" -maxdepth 1 -type f \( -iname 'licen[sc]e*' -o -iname 'copying*' -o -iname 'notice*' -o -iname 'patents*' \) \
    ! -name '*.go' | LC_ALL=C sort
}

entry() { # title, files
  local title=$1 file
  shift
  printf '\n%s\n%s\n' "================================================================================" "$title"
  for file in "$@"; do
    printf '\n--- %s ---\n\n' "$(basename -- "$file")"
    cat -- "$file"
    echo
  done
}

goroot=$(go env GOROOT)
if [[ ! -f $goroot/LICENSE ]]; then
  echo "No licence file for the Go standard library in $goroot" >&2
  exit 1
fi
echo "This program includes the following third-party software. The source of each Go module is published under the path and version named here."
mapfile -t files < <(licence_files "$goroot")
entry "The Go standard library ($(go env GOVERSION))" "${files[@]}"

while IFS=$'\t' read -r module version directory; do
  [[ -n $module ]] || continue
  mapfile -t files < <(licence_files "$directory")
  if ! printf '%s\n' "${files[@]}" | grep -qiE '/(licen[sc]e|copying)[^/]*$'; then
    echo "No licence file for $module $version" >&2
    exit 1
  fi
  # A linked package below the module's root can carry a licence of its own.
  while IFS= read -r package; do
    while [[ $package == "$directory"/* ]]; do
      mapfile -t nested < <(licence_files "$package")
      files+=("${nested[@]}")
      package=$(dirname -- "$package")
    done
  done < <(awk -F'\t' -v m="$module" '$1 == m { print $4 }' <<< "$packages")
  mapfile -t files < <(printf '%s\n' "${files[@]}" | awk 'NF && !seen[$0]++')
  entry "$module $version" "${files[@]}"
done < <(cut -f1-3 <<< "$packages" | LC_ALL=C sort -u)
