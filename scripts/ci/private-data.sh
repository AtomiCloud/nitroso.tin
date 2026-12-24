#!/usr/bin/env bash
# private-data.sh <base commit or ''> <head commit>
# Fails when the new commits hold private data. Prints file names and kinds, never the values.
# PRIVATE_PATTERNS (CI secret, one exact value per line) is optional: the shape rules run without it.
set -euo pipefail

base="${1:-}"
head="$2"
bad=0
report() {
  echo "::error::$1 in $2"
  bad=1
}

# 1. Every branch must build on the current history. A clone from before 2026-12-24 does not: clone again.
root=375a2aeb80a74063a622375e873c7d90529913e8
if ! git merge-base --is-ancestor "$root" "$head" 2>/dev/null; then report "outdated history (clone the repo again)" "this branch"; fi

# 2. Every new file version, with .tgz and .tar.gz opened.
if [[ $base =~ ^0*$ ]]; then
  range=("$head" --not origin/main) # new branch: all that main does not have
elif git cat-file -e "$base^{commit}" 2>/dev/null; then
  range=("$head" --not "$base")
else
  range=("$head") # force push, the old tip is gone: everything
fi
shapes=(
  'gmail address|[A-Za-z0-9._%+-]+@gmail\.com'
  'phone number|\+(65|60)[ -]?[0-9]{4}[ -]?[0-9]{4,6}'
  'passport number|\b[A-Z][0-9]{7}[A-Z]\b'
  'booking or ticket number|\b[KT]ST[0-9A-Z]{10,}\b'
)
# clearly made-up values for tests
made_up='X000000[0-9]Z|[A-Z](1234567|2345678)[A-Z]|[A-Z](0{7}|1{7}|9{7})[A-Z]|[KT]ST0{8,}|[+](65|60)[ -]?0{4}'

dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
exact="$dir/exact"
data="$dir/data"
printf '%s\n' "${PRIVATE_PATTERNS:-}" | sed '/^[[:space:]]*$/d' >"$exact"

git rev-list --objects "${range[@]}" |
  git cat-file --batch-check='%(objecttype) %(objectname) %(rest)' |
  sed -n 's/^blob //p' >"$dir/blobs"
while read -r id path; do
  git cat-file blob "$id" >"$data"
  case "$path" in
  *.tgz | *.tar.gz)
    if tar -xzOf "$data" >"$dir/open" 2>/dev/null; then mv "$dir/open" "$data"; else report "archive that does not open" "$path"; fi
    ;;
  esac
  if [ -s "$exact" ] && grep -qiFf "$exact" "$data"; then report "private value" "$path"; fi
  # settings files hold a service account email
  case "$path" in
  *settings.*.yaml | *golang-chart-*.tgz) sed -i -E '/^[[:space:]]*email:/d' "$data" ;;
  esac
  for shape in "${shapes[@]}"; do
    grep -aoE "${shape#*|}" "$data" >"$dir/found" || true
    if grep -qvE "$made_up" "$dir/found"; then report "${shape%%|*}" "$path"; fi
  done
done <"$dir/blobs"

# 3. Commit messages.
git log --format=%B "${range[@]}" >"$dir/messages"
if [ -s "$exact" ] && grep -qiFf "$exact" "$dir/messages"; then report "private value" "a commit message"; fi

if [ "$bad" = 0 ]; then echo "✅ No private data in the new commits"; fi
exit "$bad"
