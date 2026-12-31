#!/usr/bin/env bash
# the nightly run's steps, the Go fuzz targets each for a fixed time, and the whole suite once in a fresh random order
# nightly.yaml runs it, a failure there opens an issue with the text it writes, so a person adds the regression case
#
# usage
#
#   nightly.sh targets                    prints every fuzz target as a JSON list of {"pkg", "target"}, found from the code so a new one joins on its own
#   nightly.sh fuzz PKG TARGET FUZZTIME   fuzzes TARGET in PKG for FUZZTIME, on a failure writes the failing input to REPORT
#   nightly.sh suite                      runs every test once with -shuffle on a fresh seed, on a failure writes the seed and the failed tests to REPORT
#   nightly.sh issue                      opens an issue titled TITLE, labeled bug, with REPORT and a link to the run, unless one with that title is open
#
# its logs and the issue text go to NIGHTLY_DIR, the runner's temp directory in CI, else a new temp directory
# REPORT is the file the issue text goes to, report.md there by default
set -euo pipefail

# running from the repo root no matter where the script was called from
cd "$(dirname "$0")/.."
mode=${1:?usage: nightly.sh targets|fuzz|suite}
work=${NIGHTLY_DIR:-${RUNNER_TEMP:-$(mktemp -d)}}
report=${REPORT:-$work/report.md}
# an issue body holds 65536 characters, a failing input past this is cut, the workflow keeps the whole file as an artifact
max=50000

case "$mode" in
targets)
  # going through every test file for a func FuzzX(f *testing.F), testdata is skipped, it holds inputs and not code
  git ls-files '*_test.go' | grep -v '/testdata/' | xargs grep -H -E '^func Fuzz[A-Za-z0-9_]*\(f \*testing\.F\)' |
    sed -E 's#^(.*)/[^/]*_test\.go:func (Fuzz[A-Za-z0-9_]*)\(.*#./\1 \2#' | sort -u |
    jq -Rnc '[inputs | split(" ") | {pkg: .[0], target: .[1]}]'
  ;;

fuzz)
  pkg=${2:?usage: nightly.sh fuzz PKG TARGET FUZZTIME}
  target=${3:?usage: nightly.sh fuzz PKG TARGET FUZZTIME}
  fuzztime=${4:?usage: nightly.sh fuzz PKG TARGET FUZZTIME}
  dir="${pkg#./}/testdata/fuzz/$target"
  start=$(date +%s)
  # -run '^$' runs no plain test, only the fuzzer, a minimize step of 30s keeps a failure inside the job's time
  rc=0
  go test -run '^$' -fuzz "^$target\$" -fuzztime "$fuzztime" -fuzzminimizetime 30s "$pkg" 2>&1 | tee "$work/fuzz.log" || rc=$?
  echo "nightly: $target in $pkg, $(($(date +%s) - start))s, exit $rc"
  # checking if the fuzzer passed, if so theres nothing to report
  [ "$rc" -ne 0 ] || exit 0
  # the failing input go test wrote, a new file in the target's corpus directory that git doesnt know
  input=$(git ls-files --others --exclude-standard -- "$dir" | head -1)
  {
    echo "The nightly fuzz run found a failure in \`$target\` in \`$pkg\`."
    echo
    if [ -n "$input" ]; then
      echo "Add the failing input below as \`$input\`, so the plain test run replays it every time, then fix the cause."
      echo
      echo '~~~~~'
      head -c "$max" "$input"
      [ "$(wc -c <"$input")" -le "$max" ] || printf '\n(cut at %d bytes, the whole file is in the run artifact)\n' "$max"
      echo '~~~~~'
      echo
      echo "Replay it with \`go test -run '^$target/$(basename "$input")\$' $pkg\` once the file is in place."
    else
      echo "go test wrote no failing input, so the failure is in the fuzz test itself or its seed corpus. The log below shows it."
    fi
    echo
    echo "The end of the log"
    echo
    echo '~~~~~'
    tail -n 40 "$work/fuzz.log" | cut -c1-300
    echo '~~~~~'
  } >"$report"
  echo "nightly: failing input ${input:-none}, issue text in $report"
  exit 1
  ;;

suite)
  # a fresh seed every night, from the OS, printed so the order can be replayed
  seed=$(od -An -N4 -tu4 /dev/urandom | tr -d ' ')
  echo "nightly: -shuffle=$seed"
  rc=0
  go test -json -count=1 -shuffle="$seed" -timeout 20m ./... >"$work/suite.json" || rc=$?
  # the failed tests, and a package line for a package that failed to build, panicked or timed out
  failed=$(jq -r 'select(.Action == "fail") | "\(.Package) \(.Test // "(package)")"' "$work/suite.json" | sort -u)
  echo "nightly: suite exit $rc, $(jq -r 'select(.Action == "pass" and .Test != null) | .Test' "$work/suite.json" | wc -l | tr -d ' ') passed"
  # checking if anything failed, if not theres nothing to report
  [ "$rc" -ne 0 ] || exit 0
  echo "$failed"
  {
    echo "The nightly run of the whole suite failed with \`-shuffle=$seed\`."
    echo
    echo "A test that passes in CI and fails here depends on the order it runs in, or on what an earlier test left behind. Replay the order with the seed."
    echo
    echo '~~~~~'
    echo "$failed" | awk '{print $1}' | sort -u | while read -r p; do
      echo "go test -count=1 -shuffle=$seed $p"
    done
    echo '~~~~~'
    echo
    echo "The failed tests"
    echo
    echo '~~~~~'
    echo "$failed" | head -50
    echo '~~~~~'
    echo
    echo "Their output"
    echo
    echo '~~~~~'
    jq -r 'select(.Action == "output") | .Output' "$work/suite.json" | grep -E -- '--- FAIL|_test\.go:[0-9]+:|panic|timed out' | head -60 | cut -c1-300
    echo '~~~~~'
  } >"$report"
  exit 1
  ;;

issue)
  title=${TITLE:?nightly.sh issue needs TITLE}
  run="$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID"
  # checking if an open issue has this title, if so the failure is already reported and the run is added nowhere, a person reads the newest run
  open=$(gh issue list --state open --label bug --search "in:title \"$title\"" --json title --jq "[.[] | select(.title == \"$title\")] | length")
  if [ "$open" -gt 0 ]; then
    echo "nightly: an open issue is titled $title already, none opened"
    exit 0
  fi
  {
    # checking if the step wrote its text, if not it failed before it, the run shows why
    if [ -f "$report" ]; then cat "$report"; else echo "The nightly run failed before it could say why. The run's log shows it."; fi
    echo
    echo "The run $run"
  } >"$work/issue.md"
  gh issue create --title "$title" --label bug --body-file "$work/issue.md"
  ;;

*)
  echo "nightly: unknown mode $mode, want targets, fuzz, suite or issue" >&2
  exit 2
  ;;
esac

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
