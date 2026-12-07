#!/usr/bin/env bash
# Fails, listing them, if any statement block in a coverage profile was never
# run. With -coverpkg each test binary lists every block, so a block counts as
# run if any of its copies was. A rounded total such as "100.0%" would hide a
# single missed statement in a large enough module.
set -euo pipefail

profile="${1:?usage: scripts/check-cover.sh cover.out}"
awk '
  NR == 1 { next }   # mode: line
  { blocks++; stmts[$1] = $2; runs[$1] += $3 }
  END {
    if (!blocks) { print "empty coverage profile"; exit 1 }
    for (b in stmts) if (stmts[b] > 0 && !runs[b]) { print "never run: " b; missed++ }
    if (missed) { print missed " block(s) never run"; exit 1 }
  }' "$profile"
