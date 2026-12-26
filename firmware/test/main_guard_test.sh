#!/usr/bin/env bash
# Hermetic test for firmware/scripts/main-guard.sh: main commit passes,
# unmerged commit is refused, and origin/main is fetched before the check.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
GUARD="$ROOT/firmware/scripts/main-guard.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

export GIT_CONFIG_GLOBAL="$TMP/gitconfig"
cat > "$GIT_CONFIG_GLOBAL" <<'EOF'
[user]
	name = Test
	email = t@example.invalid
[init]
	defaultBranch = main
EOF

git init --quiet --bare "$TMP/origin.git"
git clone --quiet "$TMP/origin.git" "$TMP/work" 2>/dev/null
commit() {
  printf '%s\n' "$1" > "$TMP/work/$1"
  git -C "$TMP/work" add "$1"
  git -C "$TMP/work" commit -q -m "$1"
  git -C "$TMP/work" rev-parse HEAD
}

MAIN1="$(commit main-1)"
git -C "$TMP/work" push -q origin main
git -C "$TMP/work" checkout -q -b feature
UNMERGED="$(commit feature-only)"
git -C "$TMP/work" checkout -q main
MAIN2="$(commit main-2)"
git -C "$TMP/work" push -q origin main

"$GUARD" "$TMP/work" "$MAIN2" >/dev/null
echo "PASS  main commit passes"

if "$GUARD" "$TMP/work" "$UNMERGED" >"$TMP/out" 2>&1; then
  echo "FAIL  non-main commit was accepted" >&2
  exit 1
fi
if ! grep -q "not on origin/main" "$TMP/out"; then
  echo "FAIL  refusal message missing: $(cat "$TMP/out")" >&2
  exit 1
fi
echo "PASS  non-main commit refused"

# A new commit pushed to origin/main after the clone must be visible because
# the guard fetches origin before checking.
git clone --quiet "$TMP/origin.git" "$TMP/other" 2>/dev/null
printf 'main-3\n' > "$TMP/other/main-3"
git -C "$TMP/other" add main-3
git -C "$TMP/other" commit -q -m main-3
MAIN3="$(git -C "$TMP/other" rev-parse HEAD)"
git -C "$TMP/other" push -q origin main
"$GUARD" "$TMP/work" "$MAIN3" >/dev/null
echo "PASS  fetch origin updates origin/main first"
