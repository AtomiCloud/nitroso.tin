#!/usr/bin/env bash
# private-data.sh <commit>   check everything the commit adds to the clean base
# private-data.sh --all      check all branches and tags (daily job)
# Fails on private data. Prints kinds only, and object ids outside CI: never a value, a file name or a pattern.
# PRIVATE_PATTERNS (CI secret, one exact value per line) is optional: the shape rules run without it.
set -euo pipefail

# The one root commit of the current history, and the last commit checked by hand.
root=375a2aeb80a74063a622375e873c7d90529913e8
clean=cedfadcae0497be02ad52190bb73f8031450603c

if [ "${1:?usage: private-data.sh <commit>|--all}" = --all ]; then tips=(--remotes --tags); else tips=("$1"); fi

shapes=(
  'gmail address|[A-Za-z0-9._%+-]+@[gG][mM][aA][iI][lL]\.[cC][oO][mM]'
  'phone number|\(?\+(65|60)\)?[ -]?[0-9]{1,4}([ -]?[0-9]{3,4}){2}'
  'passport number|\b[A-Z]([0-9]{7}[A-Z]|[0-9]{8})\b'
  'booking or ticket number|\b[KT]ST[0-9A-Z]{10,}\b'
)
# Clearly made-up values, for tests. A match must be made up from start to end.
made_up='[A-Z](0{6}[0-9]|1{7}|9{7}|1234567|2345678)[A-Z]|[A-Z](0{8}|12345678)|[KT]ST0{8,}[0-9A-Z]{0,4}|\(?\+(65|60)\)?[ -]?0{4}[ -]?[0-9]{4,6}'
# sha256 of the lower-case addresses that may stay (the account in settings.pichu.yaml).
allowed_mail='141b5a135abee2d0ba28d70312473eb711c5263b5849f9d7189fe04dbada8c2b'

dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
bad=0
report() {
  # An object id is enough to read the file on GitHub, even after a clean-up: never in a public log.
  if [ "${GITHUB_ACTIONS:-}" = true ]; then echo "::error::$1 in ${2/#object */a file version (id not shown)}"; else echo "::error::$1 in $2"; fi
  bad=1
}
# grep, but a grep error stops the script instead of counting as "no match"
search() {
  local rc=0
  grep "$@" || rc=$?
  if [ "$rc" -gt 1 ]; then
    echo "::error::grep failed"
    exit 2
  fi
  return "$rc"
}

# check <file> <label>: exact values, then shapes
check() {
  local shape kind found
  if [ -s "$dir/exact" ] && search -aqiFf "$dir/exact" "$1"; then report "private value" "$2"; fi
  # word borders: "\nK123..." in a string literal, "ticket_K123..." in a name
  sed 's/\\[nrt]/ /g; s/_\([A-Z(+]\)/ \1/g; s/\([A-Z0-9]\)_/\1 /g' "$1" >"$dir/text"
  for shape in "${shapes[@]}"; do
    kind="${shape%%|*}"
    search -aoE -e "${shape#*|}" "$dir/text" >"$dir/found" || continue
    while read -r found; do
      if [[ $found =~ ^($made_up)$ ]]; then continue; fi
      if [ "$kind" = 'gmail address' ] && [ "$(printf '%s' "${found,,}" | sha256sum | cut -d' ' -f1)" = "$allowed_mail" ]; then continue; fi
      report "$kind" "$2"
      break
    done <"$dir/found"
  done
}

# 0. The exact values.
printf '%s\n' "${PRIVATE_PATTERNS:-}" | tr -d '\r' | sed 's/^[[:space:]]*//; s/[[:space:]]*$//; /^$/d' >"$dir/exact"
patterns="$(wc -l <"$dir/exact")"
if [ -z "${PRIVATE_PATTERNS:-}" ]; then
  echo "::warning::exact-value check OFF: secret PRIVATE_PATTERNS not set. Only the shape rules ran."
elif [ "$patterns" = 0 ]; then
  echo "::error::PRIVATE_PATTERNS is set but holds no value"
  exit 1
fi

# 1. Exactly one root. A clone from before 2026-12-24, or a merge with one, has another.
# Stop here then: listing what it holds would show everybody where to look.
if [ "$(git rev-list --max-parents=0 "${tips[@]}")" != "$root" ]; then
  report "outdated history (clone the repo again)" "the commit graph"
  echo "Find the branches or tags: git for-each-ref --no-contains $root (a merge with an outdated clone is not in that list)"
  exit 1
fi

# 2. Every file version that is not in the clean base, even if a later commit deletes it.
git rev-list --objects "${tips[@]}" --not "$clean" >"$dir/objects"
git cat-file --batch-check='%(objecttype) %(objectname) %(rest)' <"$dir/objects" | sed -n 's/^blob //p' >"$dir/blobs"
: >"$dir/names"
while read -r id path; do
  git cat-file blob "$id" >"$dir/data"
  case "${path,,}" in
  *.tgz | *.tar.gz)
    if tar -tzf "$dir/data" >"$dir/entries" 2>/dev/null && tar -xzOf "$dir/data" >"$dir/open" 2>/dev/null; then
      mv "$dir/open" "$dir/data"
      cat "$dir/entries" >>"$dir/names"
      if search -qiE '\.(pdf|zip|jar|gz|tgz|bz2|xz|zst|7z|rar)$' "$dir/entries"; then report "archive or PDF inside an archive (this check cannot read it)" "object $id"; fi
    else report "archive that does not open" "object $id"; fi
    ;;
  *.pdf | *.zip | *.xlsx | *.docx | *.jar | *.gz | *.bz2 | *.xz | *.zst | *.7z | *.rar)
    report "archive or PDF (this check cannot read it)" "object $id"
    ;;
  esac
  check "$dir/data" "object $id"
done <"$dir/blobs"

# 3. File names, also of files that were only renamed.
git -c core.quotePath=false log -m --no-renames --name-only --format= "${tips[@]}" --not "$clean" >>"$dir/names"
if [ "${1}" = --all ]; then git for-each-ref --format='%(refname)' refs/remotes refs/tags >>"$dir/names"; fi
sort -u "$dir/names" >"$dir/names.sorted"
check "$dir/names.sorted" "a file, branch or tag name (not shown)"

# 4. Commit messages.
git log --format=%B "${tips[@]}" --not "$clean" >"$dir/messages"
check "$dir/messages" "a commit message (not shown)"

echo "checked $(wc -l <"$dir/blobs") file versions, $(sed '/^$/d' "$dir/names.sorted" | wc -l) names and $(git rev-list --count "${tips[@]}" --not "$clean") commits against ${#shapes[@]} shapes and $patterns exact values"
if [ "$bad" = 0 ]; then echo "✅ No private data found"; else echo "To see the object ids, run this script with the same argument in a fresh clone. Then: git log --all --find-object=<object id>"; fi
exit "$bad"
