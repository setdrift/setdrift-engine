#!/usr/bin/env bash
# runs the test functions a change adds or edits twice, and fails unless both runs give the same result and pass
# each run has -race, -count=1 and -shuffle on a seed of its own, so a test that passes only by luck of the order, the timing or what an earlier run left behind shows here, on the pull request that wrote it
# both seeds are printed, so anyone can replay either run with the command it prints
# it finds the tests from the diff, a cheap glance and no compile
#   a changed line inside a Test or Fuzz function picks that function
#   a changed line elsewhere in a _test.go file, a helper, a var or an import, picks every Test and Fuzz function of that file
#   a changed TestMain picks every test of its package
# tests that testguard.Heavy skips under -race skip in both runs here, ci.yaml's heavy step runs them
#
# usage
#
#   twice.sh list BASE [HEAD]   prints each package directory with the -run pattern of its picked tests, nothing when no test changed
#   twice.sh run BASE [HEAD]    runs the picked tests twice and compares
#
# SEED_A and SEED_B replay given seeds, TWICE_TIMEOUT sets go test's -timeout of each run, 6m by default, over three times the 102s the largest run took on a runner
set -euo pipefail

# running from the repo root no matter where the script was called from
cd "$(dirname "$0")/.."
mode=${1:?usage: twice.sh list|run BASE [HEAD]}
base=${2:?usage: twice.sh list|run BASE [HEAD]}
head=${3:-HEAD}

# pick prints "dir<TAB>name" for every test the diff picks, name is * for every test of the package
pick() {
  local path ranges
  # going through each added, changed or renamed test file, with the new-side line ranges of its hunks
  while IFS=$'\t' read -r path ranges; do
    [ -n "$path" ] || continue
    git show "$head:$path" | awk -v ranges="$ranges" -v dir="$(dirname "$path")" '
      # reading where each top-level function starts and ends, and whether its a test
      # a function starts at the comment right above it, so a new test with its comment picks only that test
      !infunc && /^func / {
        name = $0; sub(/^func (\([^)]*\) )?/, "", name); sub(/[^A-Za-z0-9_].*/, "", name)
        start = last + 1; infunc = 1
        test = (name ~ /^(Test|Fuzz)([^a-z]|$)/ && $0 ~ /\*testing\.[TF]\)/) || name == "TestMain"
        if (test && name != "TestMain") tests[name] = 1
      }
      infunc && (/^}/ || /^func .*}$/) { n++; fs[n] = start; fe[n] = NR; fname[n] = name; ftest[n] = test; infunc = 0; last = NR; next }
      !infunc && !/^[ \t]*$/ && !/^\/\// { last = NR }
      # reading the import lines, a change there alone changes no test, the test that uses the import is changed too
      /^import / { imp[NR] = 1; inimp = ($0 ~ /\($/) ; next }
      inimp { imp[NR] = 1; if (/^\)/) inimp = 0 }
      END {
        cnt = split(ranges, r, " ")
        for (i = 1; i <= cnt; i++) {
          split(r[i], se, "-"); s = se[1] + 0; e = se[2] + 0
          hit = 1
          for (k = s; k <= e; k++) if (!(k in imp)) { hit = 0; break }
          for (j = 1; j <= n; j++) {
            if (fs[j] > e || fe[j] < s) continue
            # checking if the range is wholly inside a test, if so only that test is picked
            if (ftest[j] && fs[j] <= s && fe[j] >= e) { hit = 1; print dir "\t" (fname[j] == "TestMain" ? "*" : fname[j]) }
          }
          # anything else, a helper or a var, picks every test in the file
          if (!hit) { whole = 1 }
        }
        if (whole) for (t in tests) print dir "\t" t
      }'
  done < <(git diff -U0 --diff-filter=AMR --find-renames "$base" "$head" -- '*_test.go' | awk '
    # turning the diff into "path<TAB>start-end start-end", line ranges in the new file
    /^\+\+\+ / { if (p != "") print p "\t" r; p = substr($0, 7); r = ""; next }
    /^@@ / {
      split($3, a, ","); s = substr(a[1], 2) + 0; c = (2 in a) ? a[2] + 0 : 1
      # a pure deletion has no new lines, the lines on both sides of it count
      if (c == 0) { e = s + 1 } else { e = s + c - 1 }
      r = r " " s "-" e
    }
    END { if (p != "") print p "\t" r }')
}

# list prints "dir<TAB>pattern", one line a package
list() {
  pick | sort -u | awk -F'\t' '
    { if ($2 == "*") all[$1] = 1; else names[$1] = names[$1] (names[$1] == "" ? "" : "|") $2; dirs[$1] = 1 }
    END { for (d in dirs) print d "\t" (d in all ? "." : "^(" names[d] ")$") }' | sort
}

# checking which mode it is, list stops here
if [ "$mode" = list ]; then
  list
  exit 0
fi
[ "$mode" = run ] || { echo "twice: unknown mode $mode, want list or run" >&2; exit 2; }

picked=$(list)
# checking if any test changed, if not theres nothing to run twice
if [ -z "$picked" ]; then
  echo "twice: no test function changed between $base and $head"
  exit 0
fi
echo "twice: picked tests"
echo "$picked" | sed 's/^/  /'

# a random seed that fits go test's -shuffle, from the OS so two runs started in the same second still differ
seed() { od -An -N4 -tu4 /dev/urandom | tr -d ' '; }
seed_a=${SEED_A:-$(seed)}
seed_b=${SEED_B:-$(seed)}
while [ "$seed_b" = "$seed_a" ]; do seed_b=$(seed); done
timeout=${TWICE_TIMEOUT:-6m}
# the picked packages, and one pattern of every picked name, a package picked whole makes it every test
dirs=()
while IFS=$'\t' read -r dir _; do dirs+=("./$dir"); done <<<"$picked"
if grep -qx '\.' < <(cut -f2 <<<"$picked"); then
  pattern=.
else
  pattern="^($(echo "$picked" | cut -f2 | sed -E 's/^\^\((.*)\)\$$/\1/' | paste -sd '|' -))\$"
fi
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT

# runone runs every picked package with one seed, writing each test's result as "package test action", sorted
runone() {
  local seed=$1 name=$2 rc=0 start
  start=$(date +%s)
  : >"$out/$name.json"
  # one go test of every picked package, so they build and run side by side, a name picked in one package runs its namesakes in the others too, the same in both runs
  go test -json -race -count=1 -shuffle="$seed" -timeout "$timeout" -run "$pattern" "${dirs[@]}" >"$out/$name.json" || rc=1
  # the result of each test and subtest, and a package line for a package that failed to build, panicked or timed out
  jq -r 'select((.Action == "pass" or .Action == "fail" or .Action == "skip") and (.Test != null or .Action == "fail")) | "\(.Package) \(.Test // "-") \(.Action)"' "$out/$name.json" | sort -u >"$out/$name.txt"
  echo "twice: run $name, -shuffle=$seed, $(grep -c ' pass$' "$out/$name.txt" || true) passed, $(grep -c ' fail$' "$out/$name.txt" || true) failed, $(grep -c ' skip$' "$out/$name.txt" || true) skipped, exit $rc, $(($(date +%s) - start))s"
}

runone "$seed_a" a
runone "$seed_b" b

# replay prints the command that reruns one run exactly
replay() { echo "  go test -race -count=1 -shuffle=$1 -run '$pattern' ${dirs[*]}"; }

# checking if the two runs disagree, if so its a test that isnt deterministic
if ! diff -u --label "run a (-shuffle=$seed_a)" --label "run b (-shuffle=$seed_b)" "$out/a.txt" "$out/b.txt" >"$out/diff"; then
  echo "twice: the two runs disagree, the test result depends on the order, the timing or what an earlier run left behind" >&2
  cat "$out/diff" >&2
  echo "replay run a" >&2; replay "$seed_a" >&2
  echo "replay run b" >&2; replay "$seed_b" >&2
  # the failing tests' output, so the cause shows without a rerun
  jq -r 'select(.Action == "output" and .Test != null) | .Output' "$out/a.json" "$out/b.json" | grep -E -- '--- FAIL|_test\.go:[0-9]+:|panic' | head -40 >&2 || true
  exit 1
fi
# checking if both runs failed the same tests, if so its a real failure, the same twice
if grep -q ' fail$' "$out/a.txt"; then
  echo "twice: both runs failed the same tests, the same result twice, so its a real failure" >&2
  grep ' fail$' "$out/a.txt" | sed 's/^/  /' >&2
  echo "replay" >&2; replay "$seed_a" >&2
  exit 1
fi
echo "twice: same result twice, -shuffle=$seed_a and -shuffle=$seed_b"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
