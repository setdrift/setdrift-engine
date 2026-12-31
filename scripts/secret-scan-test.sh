#!/usr/bin/env bash
# tests scripts/secret-scan.sh on repositories made while it runs, with a made up token and denylist entries
# each surface gets each of them, and range and all must both refuse it, except a display name as a commit's author or committer
# the cases run side by side, each in its own folder, to keep the test quick
set -euo pipefail
# the test runs again under timeout, so a hang fails it after 120 seconds rather than holding the job, TEST_DEADLINE marks the run under it
if [ -z "${TEST_DEADLINE:-}" ] && command -v timeout >/dev/null; then
  TEST_DEADLINE=120 exec timeout -k 10 120 bash "$0" "$@"
fi

root=$(cd "$(dirname "$0")/.." && pwd)
top=$(mktemp -d)
trap 'rm -rf "$top"' EXIT
work=$top
# nothing from the machine running the test, so no git config, hooks, denylist or CI ref names of its own
export HOME=$top XDG_CONFIG_HOME=$top/config GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 CI=false
unset GITHUB_HEAD_REF GITHUB_REF_NAME SCAN_REFS
export GIT_AUTHOR_NAME=acme GIT_COMMITTER_NAME=acme
export GIT_AUTHOR_EMAIL=1+acme@users.noreply.github.com GIT_COMMITTER_EMAIL=1+acme@users.noreply.github.com
# entry 1 is a display name, then a phone number, a personal address and a street address, all made up
name="Zyxa Fixture" phone=555-010-0199 email=zyxa@acme.example.com street="12 Fixture Lane"
export PII_DENYLIST="$name
$phone
$email
$street"
# the token is in two pieces so scanners dont flag this file
token=ghp_"aB3dE5fG7hJ9kL1mN2pQ4rS6tU8vW0xY2zA4"
failed=0

# repo makes a new repository with one clean commit, tagged base, and moves into it
repo() {
  cd "$work"
  rm -rf repo
  git init -q -b main repo
  cd repo
  mkdir scripts
  cp "$root/scripts/secret-scan.sh" scripts/
  cp "$root/.gitleaks.toml" .
  git add -A
  git commit -qm base
  git tag base
}

# commit adds a file at path $1 with the message $2
commit() {
  mkdir -p "$(dirname "$1")"
  echo "shop" >>"$1"
  git add -A
  git commit -qm "${2:-change}"
}

# expect runs the scan and checks its exit code, and for a refusal that the message holds $2
expect() {
  local want=$1 message=$2 name=$3 got=0
  shift 3
  scripts/secret-scan.sh "$@" >"$work/out" 2>&1 || got=$?
  if [[ $got != "$want" ]] || ! grep -qF -- "$message" "$work/out"; then
    echo "FAIL $name ($*): exit $got, want $want with '$message'"
    failed=1
  else
    echo "ok   $name ($1)"
  fi
}

# both expects range and all to refuse, $3 is the right end of the range
both() {
  expect 1 "$1" "$2" range "base..${3:-HEAD}"
  expect 1 "$1" "$2" all
}

# passes expects range and all to find nothing
passes() {
  expect 0 "clean" "$1" range "base..${2:-HEAD}"
  expect 0 "clean" "$1" all
}

# surface puts the value $1 in the surface $2
surface() {
  case $2 in
  content) echo "$1" >a.txt && git add -A && git commit -qm change ;;
  # a line starting with ++ shows as +++ in a diff, like a header
  plusplus) echo "++ $1" >a.txt && git add -A && git commit -qm change ;;
  binary) printf 'shop\0\377 %s\n' "$1" >a.bin && git add -A && git commit -qm change ;;
  utf16) printf '%s\n' "$1" | sed 's/./&~/g' | tr '~' '\0' >a.bin && git add -A && git commit -qm change ;;
  message) commit a.txt "rotate $1" ;;
  tag) commit a.txt && git tag -a v1 -m "release $1" ;;
  author) GIT_AUTHOR_NAME=$1 commit a.txt ;;
  committer) GIT_COMMITTER_NAME=$1 commit a.txt ;;
  authoremail) GIT_AUTHOR_EMAIL=$1 commit a.txt ;;
  committeremail) GIT_COMMITTER_EMAIL=$1 commit a.txt ;;
  tagger) commit a.txt && GIT_COMMITTER_NAME=$1 git tag -a v1 -m release ;;
  path) commit "shop/$1/a.txt" ;;
  branch) git checkout -qb "shop/$1" && commit a.txt ;;
  tagname) commit a.txt && git tag "v1-$1" ;;
  esac
}

# found is what the scan says when the denylist matches in the surface $1
found() {
  case $1 in
  content | plusplus | binary | utf16) echo "what would be committed or pushed" ;;
  message | tag) echo "a commit or tag message" ;;
  author | committer) echo "an author or committer name" ;;
  authoremail | committeremail | tagger) echo "an author or committer address, or a tagger" ;;
  path) echo "a file path" ;;
  branch | tagname) echo "a branch or tag name" ;;
  esac
}

# denied puts denylist entry $1, the value $2, in the surface $3 and expects a refusal
denied() {
  repo && surface "$2" "$3"
  both "denylist entry $1 is in $(found "$3")" "entry $1 in $3"
}

tokened() {
  repo && surface "$token" "$1"
  both "leaks above in a commit or tag message" "token in $1"
}

# the display name passes as a commit's author or committer name, and only as the whole of it
displayname() {
  repo && surface "$name" "$1"
  passes "display name as $1"
  repo && surface "$name <$phone>" "$1"
  both "is in an author or committer name" "more than the display name as $1"
}

address() {
  repo && surface acme@acme.example.com "$1"
  both "not GitHub no-reply" "personal $1"
}

botaddresses() {
  repo && GIT_AUTHOR_EMAIL='2+dependabot[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL=noreply@github.com commit a.txt
  passes "bot addresses"
}

emptyaddress() {
  repo && commit a.txt
  git cat-file commit HEAD | sed '/^committer /s/<.*>/<>/' >"$work/commit"
  git reset -q --hard "$(git hash-object -t commit -w "$work/commit")"
  both "not GitHub no-reply" "empty address"
}

clean() {
  repo && commit a.txt && git tag -a v1 -m release
  passes "clean" v1
}

# a tag pushed on its own, on a commit already scanned
oldtag() {
  repo && git tag -a v1 -m "release $token" base
  expect 1 "leaks above in a commit or tag message" "tag on an old commit" range base..v1
}

nestedtag() {
  repo && git tag -a inner -m "release $token" && git tag -a outer -m outer inner && git tag -d inner >/dev/null
  both "leaks above in a commit or tag message" "tag inside a tag" outer
}

# denylist entry $1 with its words joined by $2, in any case, as a branch, a tag or a path $3
joined() {
  local value=$street
  [[ $1 == 1 ]] && value=$name
  value=${value// /$2}
  repo && surface "$(tr '[:upper:]' '[:lower:]' <<<"$value")" "$3"
  both "denylist entry $1 is in $(found "$3")" "entry $1 joined by $2 in $3"
}

# names sharing only some words with an entry pass
unrelated() {
  repo && git checkout -qb shop/12-fixture-park && commit shop/12_Fixture/a.txt && git tag v1-fixture.lane
  passes "unrelated branch, tag and path"
}

# a personal tagger address
taggeraddress() {
  repo && commit a.txt && GIT_COMMITTER_EMAIL=acme@acme.example.com git tag -a v1 -m release
  both "not GitHub no-reply" "tagger address"
}

# the names CI and the pre-push hook pass in, for a ref that isnt checked out
pushedref() {
  repo && commit a.txt
  SCAN_REFS=refs/heads/$phone expect 1 "entry 2 is in a branch or tag name" "pushed ref" range base..HEAD
  GITHUB_HEAD_REF=shop/$phone expect 1 "entry 2 is in a branch or tag name" "CI ref" all
}

# gitleaks:allow in a message allows nothing
allowcomment() {
  repo && commit a.txt "rotate $token gitleaks:allow"
  both "leaks above in a commit or tag message" "allow comment in a message"
}

# a renamed path, and a path only a merge brings in
renamed() {
  repo && commit a.txt && git mv a.txt "$token" && git commit -qm move
  both "leaks above in a commit or tag message" "renamed path"
}

mergedpath() {
  repo && git checkout -qb side && commit b.txt && git checkout -q main && commit a.txt
  git merge -q --no-commit side >/dev/null && commit "$name" merge
  both "denylist entry 1 is in a file path" "path added by a merge"
}

# the staged path and lines, and a range git cant read
staged() {
  repo && echo shop >"$token" && git add -A
  expect 1 "a ref name or a file path" "staged path" staged
  repo && printf '++ %s\0\n' "$phone" >a.bin && git add -A
  expect 1 "entry 2 is in what would be committed" "staged binary" staged
  repo
  expect 128 "fatal" "bad range" range nothing..HEAD
}

# a token added while resolving a merge, #582
mergedtoken() {
  repo && git checkout -qb side && commit b.txt && git checkout -q main && commit a.txt
  git merge -q --no-commit side >/dev/null && echo "$token" >resolved.txt && git add -A && git commit -qm merge
  expect 1 "leaks above in base..HEAD" "token added in a merge" range base..HEAD
  expect 1 "leaks above in the history" "token added in a merge" all
}

# run starts a case in the background in its own folder, eight at a time
cases=0
pids=()
run() {
  cases=$((cases + 1))
  work=$top/$cases
  mkdir "$work"
  (
    "$@"
    exit "$failed"
  ) >"$work/log" 2>&1 &
  pids+=($!)
  [[ ${#pids[@]} -lt 8 ]] || finish
}

# finish waits for the cases started and prints what they said
finish() {
  local pid i=$((cases - ${#pids[@]}))
  for pid in ${pids[@]+"${pids[@]}"}; do
    i=$((i + 1))
    wait "$pid" || failed_cases=1
    grep -E '^(ok|FAIL) ' "$top/$i/log" || cat "$top/$i/log"
  done
  pids=()
}

failed_cases=0
for where in message tag author committer path; do
  run tokened "$where"
done
for where in content plusplus binary utf16 message tag authoremail committeremail tagger path; do
  run denied 1 "$name" "$where"
done
for where in content message author committer authoremail path branch tagname; do
  run denied 2 "$phone" "$where"
done
for where in content message author committer authoremail committeremail path; do
  run denied 3 "$email" "$where"
done
for where in content message author committer tagger path; do
  run denied 4 "$street" "$where"
done
for where in branch tagname path; do
  for separator in - _ . /; do
    run joined 4 "$separator" "$where"
  done
  run joined 1 - "$where"
done
run unrelated
for where in author committer; do
  run displayname "$where"
done
for where in authoremail committeremail; do
  run address "$where"
done
for case in botaddresses emptyaddress clean oldtag nestedtag taggeraddress pushedref allowcomment renamed mergedpath staged mergedtoken; do
  run "$case"
done
finish

[[ $failed_cases == 0 ]] || exit 1
echo "secret scan test: passed"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
