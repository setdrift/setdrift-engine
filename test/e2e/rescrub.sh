#!/usr/bin/env bash
# redacts again, in place, every file of a run folder an e2e run already wrote, with test/e2e/redactor, so a folder written before a redactor fix
# holds no secret value either, and says what it changed
#
#   rescrub.sh [-n] <run folder>
#
# -n only says what it would change, writing nothing
# each file it changed is printed as changed, each it couldnt parse or judge as unjudged, replaced by a placeholder saying why,
# and each it left as skipped, only a program the run built, any other file that isnt text, a .pb snapshot too, is replaced as unjudged
# it builds capture-redact from this checkout in a folder of its own, never touching the run folder's copy, and makes no cloud or cluster call
# it exits 1 when a file couldnt be read or written, and removes a file it couldnt write, so no file stays as it was
# it refuses a folder that, its links resolved, isnt inside ~/.cache/setdrift-e2e ($XDG_CACHE_HOME/setdrift-e2e when set) or doesnt hold
# .setdrift-e2e-run, the marker a run writes in its folder, so no other folder is ever rewritten, it never goes into .git or any other
# version-control folder, and it exits 1 when it finds no file, since a run folder with none was never read
#
# the marker is an empty file, .setdrift-e2e-run, that run.sh writes in each run folder it makes, a folder another tool wrote, or one copied from
# an older run, is rescrubbed by adding it by hand, touch <run folder>/.setdrift-e2e-run, once you've checked the folder holds only that run
# it judges each file alone, with no value the run knew, so it is the rules' pass only, the run's own redactor already hid what the run planted
set -euo pipefail

dry=()
if [[ ${1:-} == -n ]]; then dry=(-n); shift; fi
[[ $# == 1 && -d $1 ]] || { echo "usage: rescrub.sh [-n] <run folder>" >&2; exit 2; }
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
root=$(cd "$here/../.." && pwd)
# the folder and the cache with every link resolved, so a link never points it at a folder outside the cache
dir=$(cd -P "$1" && pwd -P)
cache=${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e
base=$(cd -P "$cache" 2>/dev/null && pwd -P) || { echo "REFUSED: $cache isnt there, so $1 cant be a run folder" >&2; exit 2; }
[[ $dir == "$base"/* ]] || { echo "REFUSED: $1 is $dir, which isnt inside $base, only a run folder is rescrubbed" >&2; exit 2; }
[[ -f $dir/.setdrift-e2e-run && ! -L $dir/.setdrift-e2e-run ]] || { echo "REFUSED: $dir holds no .setdrift-e2e-run, the marker a run writes in its folder" >&2; exit 2; }
# it makes no cloud call, but every run script bounds its CLIs
e2e_bound_clis 120
tmp=""
# cleanup removes the redactor it built however the script ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  [[ -z $tmp ]] || rm -rf "$tmp"
  exit "$rc"
}
e2e_traps cleanup
tmp=$(mktemp -d "${TMPDIR:-/tmp}/rescrub.XXXXXX")
(cd "$root" && go build -o "$tmp/capture-redact" ./test/e2e/capture-redact)

# every file but those of a version-control folder, which no run writes, no link, and not the marker, so a link in the folder never leads outside it
files=$tmp/files
find "$dir" \( -name .git -o -name .hg -o -name .svn -o -name .jj -o -name .bzr -o -name _darcs -o -name CVS \) -prune -o -type f ! -path "$dir/.setdrift-e2e-run" -print0 >"$files"
total=$(tr -cd '\0' <"$files" | wc -c | tr -d ' ')
if ((total == 0)); then
  echo "FAILED: $dir holds no file, so there was nothing to rescrub, a run folder that was read always holds some" >&2
  e2e_done=1
  exit 1
fi
rc=0
xargs -0 "$tmp/capture-redact" -w ${dry[@]+"${dry[@]}"} <"$files" >"$tmp/out" || rc=1
cat "$tmp/out"
echo "$(grep -c '^changed' "$tmp/out" || true) changed, $(grep -c '^unjudged' "$tmp/out" || true) replaced as unjudged," \
  "$(grep -c '^skipped' "$tmp/out" || true) skipped, $(grep -c '^failed' "$tmp/out" || true) failed, of $total files in $dir${dry[*]:+, a dry run, nothing written}"
e2e_done=1
exit "$rc"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
