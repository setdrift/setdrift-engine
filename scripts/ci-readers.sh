#!/usr/bin/env bash
# checks the traces ci-trace.sh wrote, a test that opens another package's Go source or folder has to be on the readers list
#
# usage
#
#   ci-readers.sh tracedir readers [build flag ...]
#
# a package's test result can depend on Go source its test binary doesnt build, when it reads that source as files
# a change to that source picks only the packages that import it, so a reader would be left out, unless the readers list names it, and the readers run on every change
# what counts is a file the test or any process it started opened, as the kernel resolved it, so a path built at run time, a glob or a go list subprocess is seen too
# a Go file counts when its folder is a package of this module other than the test's own, a folder counts when it is such a package
# other files dont count, a change to any file that isnt Go source in a package folder runs every package
# run from the module root, exits 1 naming each package that read and isnt listed

set -euo pipefail

trace=$1
readers=$2
shift 2
root=$(pwd -P)
module=$(go list -m)
dirs=$(mktemp)
go list "$@" -f '{{.Dir}} {{.ImportPath}}' ./... >"$dirs"
listed=$(mktemp)
sed -n 's#^\([^#][^ ]*\).*#'"$module"'/\1#p' "$readers" | sort -u >"$listed"

found=$(mktemp)
for f in "$trace"/*.dir; do
  [ -e "$f" ] || continue
  t=${f%.dir}
  [ -e "$t" ] || continue
  own=$(cat "$f")
  # each opened path, from strace -y's "= fd<path>", and whether it was opened as a folder
  awk -v root="$root" -v own="$own" -v dirs="$dirs" '
    BEGIN { while ((getline l < dirs) > 0) { split(l, a, " "); pkg[a[1]] = a[2] } }
    match($0, /= [0-9]+<.*>$/) {
      p = substr($0, RSTART, RLENGTH); sub(/^= [0-9]+</, "", p); sub(/>$/, "", p)
      if (index(p, root "/") != 1) next
      if ($0 ~ /O_DIRECTORY/) d = p
      else if (p ~ /\.go$/) { d = p; sub(/\/[^\/]*$/, "", d) }
      else next
      if (d == own || !(d in pkg) || !(own in pkg)) next
      print pkg[own], p
    }' "$t" >>"$found"
done

status=0
if [ -s "$found" ]; then
  while read -r p; do
    if ! grep -qxF "$p" "$listed"; then
      echo "ci-readers.sh: $p reads another package's source, add ${p#"$module"/} to $readers so it runs on every change:" >&2
      grep "^$p " "$found" | sort -u | sed 's/^[^ ]* /  /' | awk 'NR <= 5' >&2
      status=1
    fi
  done < <(cut -d' ' -f1 "$found" | sort -u)
  echo "readers seen: $(cut -d' ' -f1 "$found" | sort -u | sed "s#^$module/##" | tr '\n' ' ')"
fi
exit "$status"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
