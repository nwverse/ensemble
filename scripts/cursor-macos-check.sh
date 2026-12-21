#!/bin/bash
# Read-only, attended guest check. Run from the approved checkout after launch.
# No network, environment dump, installer, pairing material or filesystem writes.
set -eu
if [ "$(/usr/bin/uname -s)" != Darwin ] || [ "$(/usr/bin/uname -m)" != arm64 ]; then
  echo "Expected a native Darwin arm64 guest. Stop before pairing." >&2
  exit 1
fi
version=$(/usr/bin/sw_vers -productVersion)
head=$(/usr/bin/git rev-parse --verify HEAD)
case "$head" in
  ''|*[!0-9a-f]*) echo "Cannot verify the checkout." >&2; exit 1 ;;
esac
printf 'Darwin arm64 macOS %s HEAD %s\n' "$version" "$head"
