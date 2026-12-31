#!/usr/bin/env bash
# runs go test for CI, every package uncached and shuffled, or on a pull request only the packages whose inputs changed
#
# usage
#
#   ci-test.sh [-flag=value ...] package ...
#
# flags are go test flags in -name=value form, every other argument is a package
#
# TEST_MODE picks how it runs
#
#   full   every test runs, -shuffle=on -count=1, for main, the release tag and runs by hand, the default
#   pr     a package's result comes from Go's test cache when its test binary, the files it opened and the env it read are unchanged
#          from an earlier push of the same pull request, so a push reruns only what its change touches and what failed last time
#          packages whose tests run other programs read inputs Go can't see, so they always run, -count=1, unless .github/ci/cacheable-exec lists them
#
# in pr mode, GO_DELTA, by default ~/.cache/go-delta, names a directory the workflow restores before and saves after
# it holds the Go cache entries earlier pushes added over main's cache, copied in first, and the run's own written back
# a delta from another day or runner image is dropped, so a test that depends on the date or a tool on the runner is rerun at least daily
# the step summary gets one row, how many packages ran, came from the cache, always ran and failed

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
name=${SHARD:-${GITHUB_JOB:-local}}
out=$(mktemp)
status=0
always=()

case $mode in
full)
  go test -shuffle=on -count=1 ${flags[@]+"${flags[@]}"} "${pkgs[@]}" 2>&1 | tee "$out" || status=$?
  ;;
pr)
  # git checks files out with the time of the checkout, and Go's test cache keys a file it opened by its size and modification time
  # each tracked file gets a time made from its blob hash instead, so the same content gets the same time on every run, and changed content a new one
  # directories get one fixed time, the cache keys a directory by its entries and theirs
  # the time comes from the committed blob, so a tracked file changed and not committed would keep its old time, a tree like that is refused
  if [ -n "$(git status --porcelain --untracked-files=no)" ]; then
    echo "ci-test.sh: pr mode needs every tracked file as committed, these changed" >&2
    git status --porcelain --untracked-files=no >&2
    exit 2
  fi
  python3 - <<'EOF'
import os, subprocess
out = subprocess.run(["git", "ls-files", "-s", "-z"], capture_output=True, check=True).stdout
fixed = 946684800 * 10**9
dirs = {"."}
for rec in out.split(b"\0"):
    if not rec:
        continue
    meta, path = rec.split(b"\t", 1)
    mode, sha, _ = meta.split()
    if mode == b"160000" or not os.path.lexists(path):
        continue
    n = int(sha[:15], 16)
    t = (946684800 + ((n >> 30) % (1 << 28))) * 10**9 + (n & ((1 << 30) - 1)) % 10**9
    os.utime(path, ns=(t, t), follow_symlinks=False)
    d = os.path.dirname(path)
    while d and d not in dirs:
        dirs.add(d)
        d = os.path.dirname(d)
for d in dirs:
    os.utime(d, ns=(fixed, fixed))
EOF

  GO_DELTA=${GO_DELTA:-$HOME/.cache/go-delta}
  cache=$(go env GOCACHE)
  stamp="$(date -u +%F) ${ImageOS:-} ${ImageVersion:-} $(go env GOVERSION)"
  # the listing of main's cache, taken once per job, so make running this more than once keeps every entry the job added
  base=$GO_DELTA.base
  if [ ! -f "$base" ]; then
    mkdir -p "$(dirname "$base")"
    (cd "$cache" && find . -type f | sort) >"$base"
    # checking if the delta is from today and this runner image and Go, if so its entries go into the cache, else its dropped
    if [ -f "$GO_DELTA/stamp" ]; then
      if [ "$(cat "$GO_DELTA/stamp")" = "$stamp" ]; then
        echo "restoring $(find "$GO_DELTA/cache" -type f | wc -l) cache entries from earlier pushes"
        cp -Rp "$GO_DELTA/cache/." "$cache/"
      else
        echo "dropping the delta from $(cat "$GO_DELTA/stamp"), this run is $stamp"
      fi
    fi
  fi
  before=$(mktemp)
  (cd "$cache" && find . -type f | sort) >"$before"

  # packages whose tests import os/exec run, -count=1, unless listed in .github/ci/cacheable-exec
  # internal/testguard's cacheexec_test.go fails if a listed package runs a program the list doesn't name
  allowed=$(sed -n 's/^\([^#][^ ]*\) .*/\1/p' .github/ci/cacheable-exec | sort -u)
  module=$(go list -m)
  cached=()
  while read -r p imports; do
    rel=${p#"$module"/}
    if grep -qw 'os/exec' <<<"$imports" && ! grep -qxF "$rel" <<<"$allowed"; then
      always+=("$p")
    else
      cached+=("$p")
    fi
  done < <(go list -f '{{.ImportPath}}{{range .TestImports}} {{.}}{{end}}{{range .XTestImports}} {{.}}{{end}}' "${pkgs[@]}")

  if [ ${#cached[@]} -gt 0 ]; then
    go test ${flags[@]+"${flags[@]}"} "${cached[@]}" 2>&1 | tee "$out" || status=$?
  fi
  if [ ${#always[@]} -gt 0 ]; then
    echo "always run, uncached: ${always[*]}"
    go test -count=1 ${flags[@]+"${flags[@]}"} "${always[@]}" 2>&1 | tee -a "$out" || status=$?
  fi

  # the entries this run and earlier pushes added over main's cache, for the workflow to save
  # GO_DELTA_NEW=1 tells the workflow this run added entries, so theres something new to save
  added=$(cd "$cache" && find . -type f | sort | comm -13 "$before" - | wc -l | tr -d ' ')
  if [ "$added" -gt 0 ]; then
    if [ -n "${GITHUB_ENV:-}" ]; then
      echo "GO_DELTA_NEW=1" >>"$GITHUB_ENV"
    fi
    rm -rf "$GO_DELTA"
    mkdir -p "$GO_DELTA/cache"
    (cd "$cache" && find . -type f | sort | comm -13 "$base" - | while read -r f; do
      mkdir -p "$GO_DELTA/cache/$(dirname "$f")"
      cp -p "$f" "$GO_DELTA/cache/$f"
    done)
    echo "$stamp" >"$GO_DELTA/stamp"
    echo "delta: $added new entries, $(find "$GO_DELTA/cache" -type f | wc -l) in all, $(du -sh "$GO_DELTA" | cut -f1)"
  fi
  ;;
*)
  echo "ci-test.sh: TEST_MODE is $mode, want full or pr" >&2
  exit 2
  ;;
esac

ran=$(grep -cE '^ok[[:space:]]' "$out" || true)
hit=$(grep -cE '^ok[[:space:]].*\(cached\)' "$out" || true)
failed=$(grep -cE '^FAIL[[:space:]]+[^[:space:]]+[[:space:]]' "$out" || true)
line="$name ($mode): $((ran - hit)) packages ran, $hit from the cache, ${#always[@]} always run, $failed failed"
echo "$line"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  echo "- $line" >>"$GITHUB_STEP_SUMMARY"
fi
# a build failure or a panic shows as FAIL with a nonzero exit, go test's own status decides
exit "$status"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
