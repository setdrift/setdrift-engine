#!/usr/bin/env bash
# scans for secrets, so credentials, personal information and cloud identifiers never reach this public repository
# it runs three checks, gitleaks, a denylist of personal names, and the commit addresses
# the first two read the lines being added, the file paths, branch and tag names, and the commit and tag messages and names
# what is staged has no message yet, so only its lines, paths and branch name are read
# the denylist reads binary files as text too
#
#   1. gitleaks, with the rules in .gitleaks.toml, looks for credentials with gitleaks' own rules
#      the same rules look for email addresses, AWS account IDs, Azure subscription and tenant IDs, GCP billing accounts and projects, and public IP addresses
#   2. a denylist of personal names and addresses, kept outside the repository since listing them here would publish them
#      the denylist comes from the PII_DENYLIST variable, one entry a line, which CI sets from the PII_DENYLIST secret
#      without the variable it comes from the file setdrift/pii-denylist under XDG_CONFIG_HOME, else under ~/.config
#      a match names the entry by its number, never by its text, as CI logs on a public repository are public
#      in ref names and file paths an entry of two or more words matches with -, _, . or / between the words too
#      one exception, a public display name may be the whole of a commit's author or committer name, as GitHub writes it on every squash merge
#      that is an entry of two or more words with no digit or @, so a phone number, email or street address never passes
#   3. every commit's author and committer address, and every annotated tag's tagger address, must be a GitHub no-reply address
#
# usage
#
#   secret-scan.sh staged    what is staged, for the pre-commit hook
#   secret-scan.sh range R   the commits in a git range like origin/main..HEAD, for the pre-push hook
#   secret-scan.sh all       every commit HEAD can reach in the history, for CI and make scan
#
# gitleaks comes from GITLEAKS, else the PATH
# brew install gitleaks installs it on macOS
set -euo pipefail

# running from the repo root no matter where the script was called from
cd "$(dirname "$0")/.."
mode=${1:-all}
gitleaks=${GITLEAKS:-gitleaks}
# checking if gitleaks is installed, if not the scan stops
command -v "$gitleaks" >/dev/null || { echo "secret scan: gitleaks is not installed (brew install gitleaks)" >&2; exit 1; }
failed=0
# fail prints the message and marks the scan failed, the remaining checks still run
fail() { printf 'secret scan: %s\n' "$*" >&2; failed=1; }

# git log -p shows no diff for a merge commit, so what is added while resolving one would be missed
# --diff-merges=first-parent shows each merge against its first parent, for gitleaks and for check 2

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# checking if the range is one git can read, gitleaks and grep would call a bad one clean
[[ $mode != range ]] || git rev-list ${2:?give a range like origin/main..HEAD} -- >/dev/null

# check 1, gitleaks, --redact keeps any secret it finds out of the log
# any other mode prints the usage at the top of this file and exits with 2
case $mode in
staged) "$gitleaks" git --pre-commit --staged --config .gitleaks.toml --redact --no-banner . || fail "gitleaks found the leaks above in what is staged" ;;
range) "$gitleaks" git --log-opts="--diff-merges=first-parent $2" --config .gitleaks.toml --redact --no-banner . || fail "gitleaks found the leaks above in $2" ;;
# all scans what HEAD can reach, not every branch, so one open branch cant fail the others
all) "$gitleaks" git --log-opts="--diff-merges=first-parent --full-history HEAD" --config .gitleaks.toml --redact --no-banner . || fail "gitleaks found the leaks above in the history" ;;
*) sed -n '2,25p' "$0" >&2; exit 2 ;;
esac

# what checks 2 and 3 read, the lines being added and the commits
case $mode in
staged) diffs() { git diff --cached "$@"; }; commits="" ;;
range) diffs() { git log -p --diff-merges=first-parent --format= "$@" $commits; }; commits=$2 ;;
all) diffs() { git log -p --diff-merges=first-parent --format= "$@" HEAD; }; commits=HEAD ;;
esac

# added writes every added line, binary files read as text too
# NULs are dropped so UTF-16 text reads, and only lines inside a hunk count, so one starting with ++ isnt taken for a header
added() {
  diffs --no-color --unified=0 --text --no-ext-diff --no-textconv |
    LC_ALL=C tr -d '\0' |
    LC_ALL=C awk '/^diff /{hunk=0} /^@@/{hunk=1; next} hunk && /^\+/'
}

# annotated_tags writes each annotated tag object that would be public with what is scanned
# all takes the tags on what HEAD can reach, range takes the tags it was given and the tags on its commits
annotated_tags() {
  local tip
  if [[ $mode == all ]]; then
    git for-each-ref --merged HEAD --format='%(objectname)' refs/tags >"$tmp/tips"
    git for-each-ref --merged HEAD --format='%(refname:strip=2)' refs/tags >>"$tmp/refnames"
  else
    git rev-parse --revs-only $commits >"$tmp/revs"
    grep -v '^^' "$tmp/revs" >"$tmp/tips" || true
    git rev-list $commits >"$tmp/commits"
    git for-each-ref --format='%(objectname) %(refname:strip=2)' refs/tags >"$tmp/refs"
    while read -r tip name; do
      # a tag of a file or a folder has no commit, so its not one of the ranges
      if git rev-parse -q --verify "$tip^{commit}" >"$tmp/commit" && grep -qxFf "$tmp/commit" "$tmp/commits"; then
        echo "$tip" >>"$tmp/tips"
        echo "$name" >>"$tmp/refnames"
      fi
    done <"$tmp/refs"
  fi
  sort -u "$tmp/tips" >"$tmp/unique"
  while read -r tip; do
    # a tag can point at another tag, each one is read
    while [[ $(git cat-file -t "$tip") == tag ]]; do
      git cat-file tag "$tip" >"$tmp/tag"
      cat "$tmp/tag"
      echo
      tip=$(sed -n '1s/^object //p' "$tmp/tag")
    done
  done <"$tmp/unique"
}

# history_text writes what is public but isnt a line of a diff, a file each for names, addresses, messages and paths
# -z keeps a path as it is, --no-renames lists a renamed file by its new name, a deleted path is left out
history_text() {
  if [[ $mode == staged ]]; then
    git diff --cached --no-renames --diff-filter=d --name-only -z | tr '\0' '\n' >"$tmp/paths"
    return
  fi
  # authors holds only the commit name fields, the one place a display name may be
  git log --no-show-signature --format='%an%n%cn' $commits >"$tmp/authors"
  git log --no-show-signature --format='%ae%n%ce' $commits >"$tmp/names"
  sed -n 's/^tagger //p' "$tmp/tags" >>"$tmp/names"
  git log --no-show-signature --format='%B' $commits >"$tmp/messages"
  # a merge of a signed tag keeps the tags message in a mergetag header, which no log format shows
  git rev-list --merges $commits | git cat-file --batch | awk '/^mergetag /{on=1; print; next} on && /^ /{print; next} {on=0}' >>"$tmp/messages"
  grep -v '^tagger ' "$tmp/tags" >>"$tmp/messages" || true
  git log --no-show-signature --root --diff-merges=first-parent --no-renames --diff-filter=d --name-only -z --format= $commits | tr '\0' '\n' >"$tmp/paths"
}

: >"$tmp/tags"
: >"$tmp/authors"
: >"$tmp/names"
: >"$tmp/messages"
# branch and tag names are public too, the branch checked out, what CI was started for and what the pre-push hook is pushing
{ git symbolic-ref -q --short HEAD || true; printf '%s\n' "${GITHUB_HEAD_REF:-}" "${GITHUB_REF_NAME:-}" "${SCAN_REFS:-}"; } >"$tmp/refnames"
[[ $mode == staged ]] || annotated_tags >"$tmp/tags"
history_text
cat "$tmp/authors" "$tmp/names" "$tmp/messages" "$tmp/paths" "$tmp/refnames" >"$tmp/text"
# gitleaks reads it as plain text, so no path allowlist applies, and a gitleaks:allow in a message doesnt either
"$gitleaks" stdin --config .gitleaks.toml --redact --no-banner --ignore-gitleaks-allow <"$tmp/text" ||
  fail "gitleaks found the leaks above in a commit or tag message, a name, a ref name or a file path"

# check 2, the denylist, matched without regard to case
list=${PII_DENYLIST:-}
file=${XDG_CONFIG_HOME:-$HOME/.config}/setdrift/pii-denylist
# checking if the variable is empty and the file exists, if so the file is the list
if [[ -z $list && -f $file ]]; then
  list=$(cat "$file")
fi
# checking if theres a list, if so each entry is looked for in the lines being added and in the history text
# otherwise CI fails without one, and outside CI the scan says names arent checked
if [[ -n $list ]]; then
  added >"$tmp/added"
  # found_in looks for the entry in a file, a second time byte by byte, since a binary's bytes can stop the first
  found_in() { grep -qaiF -- "$entry" "$1" || LC_ALL=C grep -qaiF -- "$entry" "$1"; }
  # spaced writes its input with each run of separators as one space, so a name reads the same however its words are joined
  spaced() { LC_ALL=C tr '_./-' '    ' | LC_ALL=C tr -s ' '; }
  spaced <"$tmp/paths" >"$tmp/spacedpaths"
  spaced <"$tmp/refnames" >"$tmp/spacedrefnames"
  n=0
  # going through the entries, numbering each, skipping blank lines and # comments
  while IFS= read -r entry; do
    # dropping a Windows line ending
    entry=${entry%$'\r'}
    [[ -z $entry || $entry == \#* ]] && continue
    n=$((n + 1))
    # the entry spaced the same way, without a space at either end
    words=$(printf '%s' "$entry" | spaced)
    words=${words# }
    words=${words% }
    # checking if the entry is in the lines being added
    if found_in "$tmp/added"; then
      fail "denylist entry $n is in what would be committed or pushed"
    fi
    # the refusal says where the entry is, so it can be found without its text
    for found in "names:an author or committer address, or a tagger" "messages:a commit or tag message" "paths:a file path" "refnames:a branch or tag name"; do
      surface=${found%%:*}
      # checking if the entry is there as written, or for a path or ref name of two or more words, however they are joined
      if found_in "$tmp/$surface" ||
        { [[ $words == *" "* && ($surface == paths || $surface == refnames) ]] && entry=$words found_in "$tmp/spaced$surface"; }; then
        fail "denylist entry $n is in ${found#*:}"
      fi
    done
    # checking if a commit's author or committer name holds the entry
    if found_in "$tmp/authors"; then
      # a display name passes only as the whole field, any other entry never does
      # read into a file first, grep -q closing a pipe early would fail it under pipefail and pass the name
      grep -aiF -- "$entry" "$tmp/authors" >"$tmp/holding" || true
      if [[ $entry != *" "* || $entry == *[0-9@]* ]] || grep -qvixF -- "$entry" "$tmp/holding"; then
        fail "denylist entry $n is in an author or committer name"
      fi
    fi
  done <<<"$list"
elif [[ ${CI:-} == true ]]; then
  fail "the PII_DENYLIST secret is not set, so names can't be checked"
else
  echo "secret scan: no denylist ($file), names are not checked" >&2
fi

# check 3, commit addresses, GitHub no-reply only, so no personal address is in the history
# checking if there are commits to read, what is staged has none yet
if [[ -n $commits ]]; then
  git log --format='%ae%n%ce' $commits >"$tmp/addresses"
  sed -n 's/^tagger .*<\(.*\)> [0-9]* [-+][0-9]*$/\1/p' "$tmp/tags" >>"$tmp/addresses"
  # an empty address is refused too, so the lines are counted rather than read into a variable
  bad=$(sort -u "$tmp/addresses" | grep -cvE '@users\.noreply\.github\.com$|^noreply@github\.com$' || true)
  # checking if any address isnt a no-reply one
  if [[ $bad != 0 ]]; then
    fail "$bad commit address(es) are not GitHub no-reply addresses; set git config user.email to yours, ID+username@users.noreply.github.com"
  fi
fi

# checking if any check failed, if so the scan refuses
if [[ $failed == 1 ]]; then
  echo "secret scan: refused. Remove what it found (from the commits too, with git commit --amend or a rebase) and try again." >&2
  exit 1
fi
echo "secret scan: clean" >&2

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
