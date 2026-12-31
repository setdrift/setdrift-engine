#!/usr/bin/env bash
# runs go test for CI, every package uncached and shuffled, or on a pull request only the packages its change can affect
#
# usage
#
#   ci-test.sh [-flag=value ...] package ...
#
# flags are go test flags in -name=value form, every other argument is a package
#
# TEST_MODE picks how it runs
#
#   full   every test runs, -shuffle=on -count=1, for main, the release tag, runs by hand and a pull request labeled ci-full, the default
#   pr     only the packages the pull request's change can affect run, -count=1, no -shuffle
#          a change to any file that isnt Go source in a package directory, go.mod and go.sum included, runs every package, since a test can read any file
#          a change to Go source runs each package whose test binary builds that source, plus the packages in .github/ci/readers and .github/ci/security
#          .github/ci/security is the secret-safety tests, redaction, the secret corpus and gatekeeper parity, which run on every change whatever it touched
#
# TEST_TRACE=on runs every test binary under strace, through scripts/ci-trace.sh, and scripts/ci-readers.sh then fails the run
# if a test opened another package's Go source or folder and its package isnt in .github/ci/readers, its on by default in CI
# a change picks the package whose test it changes, so a new reader fails the pull request that adds it
# go test doesnt cache a result run through -exec, so with the trace on every picked package runs
#
# TEST_BASE is the commit the change is measured from, by default HEAD^1, the base branch's side of a pull request's merge commit
# the step summary gets one line, how many packages were picked, ran and failed

set -euo pipefail

flags=()
pkgs=()
for a; do
  case $a in
  -*) flags+=("$a") ;;
  *) pkgs+=("$a") ;;
  esac
done
if [ ${#pkgs[@]} -eq 0 ]; then
  echo "ci-test.sh: no packages" >&2
  exit 2
fi

mode=${TEST_MODE:-full}
readers=.github/ci/readers
security=.github/ci/security
if [ "${CI:-}" = true ]; then trace=${TEST_TRACE:-on}; else trace=${TEST_TRACE:-off}; fi
name=${SHARD:-${GITHUB_JOB:-local}}
module=$(go list -m)
out=$(mktemp)
touch "$out"
status=0
all=()
# golist runs go list into the file it names, a failure, like a test file that doesnt parse or imports a package that isnt there,
# prints go list's error and returns 1, and the caller runs every package, so go test reports the failure
golist() {
  local f=$1
  shift
  if ! go list "$@" >"$f" 2>"$f.err"; then
    echo "go list failed, every package runs:" >&2
    cat "$f.err" >&2
    return 1
  fi
}
listfail=false
listed=$(mktemp)
if golist "$listed" "${pkgs[@]}"; then
  while read -r p; do all+=("$p"); done <"$listed"
else
  listfail=true
  all=("${pkgs[@]}")
fi
picked=${#all[@]}

summary() {
  local ran failed line
  ran=$(grep -cE '^ok[[:space:]]' "$out" || true)
  failed=$(grep -cE '^FAIL[[:space:]]+[^[:space:]]+[[:space:]]' "$out" || true)
  line="$name ($mode, trace $trace): $picked of ${#all[@]} packages picked, $ran passed, $failed failed"
  echo "$line"
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    echo "- $line" >>"$GITHUB_STEP_SUMMARY"
  fi
}

# the trace, strace comes from apt on a runner that doesnt have it
tracedir=
if [ "$trace" = on ]; then
  if ! command -v strace >/dev/null; then
    sudo=
    if [ "$(id -u)" != 0 ]; then sudo="sudo -n"; fi
    $sudo apt-get install -y -qq strace >/dev/null 2>&1 || { $sudo apt-get update -qq && $sudo apt-get install -y -qq strace; } >/dev/null
  fi
  tracedir=$(mktemp -d)
  export CI_TRACE=$tracedir
  flags+=("-exec=$(pwd -P)/scripts/ci-trace.sh")
fi
# readers checks the trace after the tests, a reader that isnt listed fails the run
check() {
  if [ -n "$tracedir" ] && ! scripts/ci-readers.sh "$tracedir" "$readers"; then
    status=1
  fi
}

case $mode in
full)
  go test -shuffle=on -count=1 ${flags[@]+"${flags[@]}"} "${all[@]}" 2>&1 | tee "$out" || status=$?
  check
  summary
  exit "$status"
  ;;
pr) ;;
*)
  echo "ci-test.sh: TEST_MODE is $mode, want full or pr" >&2
  exit 2
  ;;
esac

# the change, as the files it touched, any that cant be listed means every package runs
base=${TEST_BASE:-HEAD^1}
everything=$listfail
changed=()
dirlist=$(mktemp)
# --no-renames lists a renamed file under its old path and its new one, so the package it left is picked too
if [ "$everything" = true ]; then
  :
elif ! golist "$dirlist" -f '{{.Dir}}' ./...; then
  everything=true
elif files=$(git diff --no-renames --name-only "$base" HEAD 2>/dev/null); then
  dirs=$(sed "s#^$(pwd)/##" "$dirlist")
  while IFS= read -r f; do
    [ -z "$f" ] && continue
    d=$(dirname "$f")
    # checking if its Go source in a package directory, else a test could read it, so every package runs
    if [[ $f != *.go ]] || ! grep -qxF "$d" <<<"$dirs"; then
      echo "changed: $f, every package runs"
      everything=true
      break
    fi
    changed+=("$module/$d")
  done <<<"$files"
else
  echo "no diff against $base, every package runs"
  everything=true
fi

run=()
if [ "$everything" = true ]; then
  run=("${all[@]}")
else
  echo "changed packages: ${changed[*]-none}"
  # the packages whose tests read Go source their test binary doesnt build, so any change can change their result, run on every change
  # and the security tests, which run on every change
  listed=$(sed -n 's#^\([^#][^ ]*\).*#'"$module"'/\1#p' "$readers" "$security")
  for p in "${all[@]}"; do
    if grep -qxF "$p" <<<"$listed"; then run+=("$p"); fi
  done
  # every package whose test binary builds a changed package, the test variants of a package go list names "p [q.test]"
  deplist=$(mktemp)
  if [ ${#changed[@]} -gt 0 ] && ! golist "$deplist" -test -f '{{.ImportPath}}|{{join .Deps " "}}' "${all[@]}"; then
    everything=true
  elif [ ${#changed[@]} -gt 0 ]; then
    while IFS='|' read -r p deps; do
      p=${p%.test}
      for c in "${changed[@]}"; do
        if [ "$p" = "$c" ] || grep -qE "(^| )$c( |$| \[)" <<<"$deps"; then
          run+=("$p")
          break
        fi
      done
    done < <(grep '\.test|' "$deplist")
  fi
  # each package once, and none when nothing was picked
  uniq=()
  while read -r p; do
    if [ -n "$p" ]; then uniq+=("$p"); fi
  done < <(printf '%s\n' ${run[@]+"${run[@]}"} | sort -u)
  run=(${uniq[@]+"${uniq[@]}"})
fi
if [ "$everything" = true ]; then
  run=("${all[@]}")
fi
picked=${#run[@]}
if [ "$picked" -eq 0 ]; then
  echo "the change affects none of these packages"
  summary
  exit 0
fi

go test -count=1 ${flags[@]+"${flags[@]}"} "${run[@]}" 2>&1 | tee -a "$out" || status=$?
check

summary
# a build failure or a panic shows as FAIL with a nonzero exit, go test's own status decides
exit "$status"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
