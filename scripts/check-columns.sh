#!/usr/bin/env bash
# Fails a line over 120 characters that this branch adds or changes, in files gofmt does not own.
# Markdown table rows are exempt.
set -euo pipefail
base=$(git merge-base HEAD "${BASE:-origin/main}" 2>/dev/null || git rev-list --max-parents=0 HEAD | tail -1)
fail=0
while IFS= read -r file; do
  [[ -f $file && $file != *.go && $file != go.sum ]] || continue
  while IFS= read -r line; do
    n=${line%%:*}
    text=${line#*:}
    [[ $file == *.md && $text == '|'* ]] && continue
    if (( ${#text} > 120 )); then
      echo "$file:$n: ${#text} columns"
      fail=1
    fi
  done < <(git diff -U0 "$base" -- "$file" | awk '/^@@/ { split($3, a, ","); n = substr(a[1], 2); next }
    /^\+\+\+/ { next } /^\+/ { print n ":" substr($0, 2); n++ }')
done < <(git diff --name-only "$base"; git ls-files --others --exclude-standard)
exit $fail
