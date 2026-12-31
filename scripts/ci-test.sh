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
#          a change to Go source runs each package whose test binary builds that source, plus the packages whose tests read the module's source themselves
#
# TEST_REUSE=true, on a pull request, also takes a hermetic package's result from Go's test cache when its inputs are unchanged since an earlier push
# only packages in .github/ci/hermetic are taken from the cache, internal/testguard's hermetic_test.go fails if a listed package's tests stop looking hermetic
# the cache entries earlier pushes added are kept in GO_DELTA, by default ~/.cache/go-delta, which the workflow restores before and saves after
# the delta keeps a folder per runner image and Go version, and drops one from another day, so a test that depends on the date or a tool on the runner reruns at least daily
#
# TEST_BASE is the commit the change is measured from, by default HEAD^1, the base branch's side of a pull request's merge commit
# the step summary gets one line, how many packages were picked, ran, came from the cache and failed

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
reuse=${TEST_REUSE:-false}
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
  local ran hit failed line
  ran=$(grep -cE '^ok[[:space:]]' "$out" || true)
  hit=$(grep -cE '^ok[[:space:]].*\(cached\)' "$out" || true)
  failed=$(grep -cE '^FAIL[[:space:]]+[^[:space:]]+[[:space:]]' "$out" || true)
  line="$name ($mode, reuse $reuse): $picked of ${#all[@]} packages picked, $((ran - hit)) ran, $hit from the cache, $failed failed"
  echo "$line"
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    echo "- $line" >>"$GITHUB_STEP_SUMMARY"
  fi
}

case $mode in
full)
  go test -shuffle=on -count=1 ${flags[@]+"${flags[@]}"} "${all[@]}" 2>&1 | tee "$out" || status=$?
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
  # a test file that runs go or git, or parses or walks folders and names a parent folder, marks its package
  readlist=$(mktemp)
  golist "$readlist" -f '{{.ImportPath}} {{.Dir}}{{range .TestGoFiles}} {{.}}{{end}}{{range .XTestGoFiles}} {{.}}{{end}}' "${all[@]}" || everything=true
  walks='"go/parser"|"go/build"|"golang\.org/x/tools/go/packages"|filepath\.Walk(Dir)?\('
  while read -r p dir files; do
    for f in $files; do
      if { grep -qE "$walks" "$dir/$f" && grep -qE '"\.\.(/|")' "$dir/$f"; } || grep -qE 'exec\.Command(Context)?\((ctx, )?"(go|git)"' "$dir/$f"; then
        run+=("$p")
        break
      fi
    done
  done <"$readlist"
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

# the hermetic packages take their result from the cache, every other runs -count=1
cached=()
fresh=()
if [ "$reuse" = true ]; then
  hermetic=$(sed -n 's#^\([^#][^ ]*\).*#'"$module"'/\1#p' .github/ci/hermetic)
  for p in "${run[@]}"; do
    if grep -qxF "$p" <<<"$hermetic"; then cached+=("$p"); else fresh+=("$p"); fi
  done
else
  fresh=("${run[@]}")
fi

if [ ${#cached[@]} -gt 0 ]; then
  # git checks files out with the time of the checkout, and Go's test cache keys a file it opened by its size and modification time
  # each tracked file gets a time made from its blob hash instead, so the same content gets the same time on every run, and changed content a new one
  # directories get one fixed time, the cache keys a directory by its entries and theirs
  # the time comes from the committed blob, so a tracked file changed and not committed would keep its old time, a tree like that is refused
  if [ -n "$(git status --porcelain --untracked-files=no)" ]; then
    echo "ci-test.sh: reuse needs every tracked file as committed, these changed" >&2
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
  # the delta keeps one folder per runner image, since runners of two images can serve one pull request while GitHub rolls a new one out
  # a folder from an earlier day is dropped when the delta is saved
  slot=$GO_DELTA/$(printf '%s' "$stamp" | cksum | cut -d' ' -f1)
  # the listing of main's cache, taken once per job
  listing=$GO_DELTA.base
  if [ ! -f "$listing" ]; then
    mkdir -p "$(dirname "$listing")"
    (cd "$cache" && find . -type f | sort) >"$listing"
    # checking if the delta has a folder for today, this runner image and Go, if so its entries go into the cache
    if [ -f "$slot/stamp" ] && [ "$(cat "$slot/stamp")" = "$stamp" ]; then
      echo "restoring $(find "$slot/cache" -type f | wc -l) cache entries from earlier pushes"
      cp -Rp "$slot/cache/." "$cache/"
    else
      echo "no delta for $stamp"
    fi
  fi
  before=$(mktemp)
  (cd "$cache" && find . -type f | sort) >"$before"
  echo "from the cache when unchanged: ${cached[*]}"
  go test ${flags[@]+"${flags[@]}"} "${cached[@]}" 2>&1 | tee -a "$out" || status=$?
fi
if [ ${#fresh[@]} -gt 0 ]; then
  go test -count=1 ${flags[@]+"${flags[@]}"} "${fresh[@]}" 2>&1 | tee -a "$out" || status=$?
fi

# the entries this run and earlier pushes added over main's cache, for the workflow to save
# GO_DELTA_NEW=1 tells the workflow this run added entries, so theres something new to save
if [ ${#cached[@]} -gt 0 ]; then
  added=$(cd "$cache" && find . -type f | sort | comm -13 "$before" - | wc -l | tr -d ' ')
  if [ "$added" -gt 0 ]; then
    if [ -n "${GITHUB_ENV:-}" ]; then
      echo "GO_DELTA_NEW=1" >>"$GITHUB_ENV"
    fi
    # the other images' folders from today stay, this image's is written again
    for d in "$GO_DELTA"/*/; do
      if [ -f "$d/stamp" ] && [ "$(cut -d' ' -f1 "$d/stamp")" != "$(date -u +%F)" ]; then rm -rf "$d"; fi
    done
    rm -rf "$slot"
    mkdir -p "$slot/cache"
    (cd "$cache" && find . -type f | sort | comm -13 "$listing" - | while read -r f; do
      mkdir -p "$slot/cache/$(dirname "$f")"
      cp -p "$f" "$slot/cache/$f"
    done)
    echo "$stamp" >"$slot/stamp"
    echo "delta: $added new entries, $(find "$slot/cache" -type f | wc -l) for this image, $(du -sh "$GO_DELTA" | cut -f1) in all"
  fi
fi

summary
# a build failure or a panic shows as FAIL with a nonzero exit, go test's own status decides
exit "$status"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
