#!/usr/bin/env bash
# tests scripts/secret-scan.sh on repositories made while it runs, with a made up token and denylist entry
# each surface gets each of them, and range and all must both refuse it
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# nothing from the machine running the test, so no git config, hooks or denylist of its own
export HOME=$work XDG_CONFIG_HOME=$work/config GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 CI=false
export GIT_AUTHOR_NAME=acme GIT_COMMITTER_NAME=acme
export GIT_AUTHOR_EMAIL=1+acme@users.noreply.github.com GIT_COMMITTER_EMAIL=1+acme@users.noreply.github.com
export PII_DENYLIST="Zyxa Fixture"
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
    echo "FAIL $name ($*): exit $got, want $want with '$message'" >&2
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

# surface puts the value $1 in the surface $2
surface() {
  case $2 in
  message) commit a.txt "rotate $1" ;;
  tag) commit a.txt && git tag -a v1 -m "release $1" ;;
  author) GIT_AUTHOR_NAME=$1 commit a.txt ;;
  committer) GIT_COMMITTER_NAME=$1 commit a.txt ;;
  path) commit "shop/$1/a.txt" ;;
  esac
}

for where in message tag author committer path; do
  repo && surface "$token" "$where"
  both "leaks above in a commit or tag message" "token in $where"
  repo && surface "Zyxa Fixture" "$where"
  case $where in
  message | tag) found="a commit or tag message" ;;
  author | committer) found="an author, committer or tagger name" ;;
  path) found="a file path" ;;
  esac
  both "denylist entry 1 is in $found" "name in $where"
done

# a clean repository with an annotated tag passes
repo && commit a.txt && git tag -a v1 -m release
expect 0 "clean" "clean" range base..v1
expect 0 "clean" "clean" all

# a tag pushed on its own, on a commit already scanned, and a tag of a tag
repo && git tag -a v1 -m "release $token" base
expect 1 "leaks above in a commit or tag message" "tag on an old commit" range base..v1
repo && git tag -a inner -m "release $token" && git tag -a outer -m outer inner && git tag -d inner >/dev/null
both "leaks above in a commit or tag message" "tag inside a tag" outer

# a personal tagger address
repo && commit a.txt && GIT_COMMITTER_EMAIL=acme@acme.example.com git tag -a v1 -m release
both "not GitHub no-reply" "tagger address"

# gitleaks:allow in a message allows nothing
repo && commit a.txt "rotate $token gitleaks:allow"
both "leaks above in a commit or tag message" "allow comment in a message"

# a renamed path, and a path only a merge brings in
repo && commit a.txt && git mv a.txt "$token" && git commit -qm move
both "leaks above in a commit or tag message" "renamed path"
repo && git checkout -qb side && commit b.txt && git checkout -q main && commit a.txt
git merge -q --no-commit side >/dev/null && commit "Zyxa Fixture" merge
both "denylist entry 1 is in a file path" "path added by a merge"

# the staged path, and a range git cant read
repo && echo shop >"$token" && git add -A
expect 1 "a name or a file path" "staged path" staged
repo
expect 128 "fatal" "bad range" range nothing..HEAD

# a token added while resolving a merge, #582
repo && git checkout -qb side && commit b.txt && git checkout -q main && commit a.txt
git merge -q --no-commit side >/dev/null && echo "$token" >resolved.txt && git add -A && git commit -qm merge
expect 1 "leaks above in base..HEAD" "token added in a merge" range base..HEAD
expect 1 "leaks above in the history" "token added in a merge" all

[[ $failed == 0 ]] || exit 1
echo "secret scan test: passed"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
