#!/usr/bin/env bash
# Main-only ancestry guard for weather-firmware build/flash and galah scripts.
#
# usage: main-guard.sh <repo-root> [commit]
# Fetches origin first, then requires the commit to be an ancestor of
# origin/main. Refuses an unmerged commit with:
#   refusing: <short-sha> is not on origin/main; merge it first
set -euo pipefail

if [[ $# -lt 1 || $# -gt 2 ]]; then
  echo "usage: $0 <repo-root> [commit]" >&2
  exit 2
fi

REPO="$(cd "${1:?}" && pwd)"
SHA="${2:-HEAD}"

if ! git -C "$REPO" fetch --quiet --prune origin; then
  echo "refusing: cannot fetch origin for main-only check" >&2
  exit 1
fi
if ! git -C "$REPO" rev-parse --verify --quiet "${SHA}^{commit}" >/dev/null 2>&1; then
  echo "refusing: $SHA is not a commit" >&2
  exit 1
fi
SHA="$(git -C "$REPO" rev-parse --verify "${SHA}^{commit}")"

if ! git -C "$REPO" rev-parse --verify --quiet "origin/main^{commit}" >/dev/null 2>&1; then
  echo "refusing: origin/main is not available" >&2
  exit 1
fi
if ! git -C "$REPO" merge-base --is-ancestor "$SHA" origin/main; then
  echo "refusing: ${SHA:0:12} is not on origin/main; merge it first" >&2
  exit 1
fi
printf 'ok      %s is on origin/main\n' "${SHA:0:12}"
