#!/usr/bin/env bash
# checks the split of e2e-lib.sh into e2e-lib/ lost nothing, every function and global e2e-lib/defined.txt lists, which is what e2e-lib.sh
# defined before the split, is defined exactly once across e2e-lib.sh and its parts and is there once e2e-lib.sh is sourced,
# and no function is defined in two places, so a part that redefines another's function fails here instead of winning by load order
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
fails=0
fail() { echo "FAIL: $*"; fails=$((fails + 1)); }

files=("$here/e2e-lib.sh" "$here"/e2e-lib/*.sh)
# the functions and globals defined at column 0, which is the top level, since every body in the library is indented
fn_defs=$(sed -nE 's/^(declare -F say >\/dev\/null \|\| )?([A-Za-z_][A-Za-z0-9_]*)\(\).*/\2/p' "${files[@]}" | sort)
var_defs=$(sed -nE 's/^(export )?([A-Za-z_][A-Za-z0-9_]*)=.*/\2/p' "${files[@]}" | sort)

dups=$(uniq -d <<<"$fn_defs" | tr '\n' ' ')
[[ -z $dups ]] || fail "functions defined more than once: $dups"

# what a script has once it sources e2e-lib.sh, the way every script does, under set -euo pipefail and from another folder
loaded_fns=$(cd / && env -i PATH="$PATH" HOME="$HOME" "$BASH" -c 'set -euo pipefail; source "$1"; declare -F | cut -d" " -f3' _ "$here/e2e-lib.sh")
loaded_vars=$(cd / && env -i PATH="$PATH" HOME="$HOME" "$BASH" -c 'set -euo pipefail; source "$1"; compgen -v' _ "$here/e2e-lib.sh")

listed=0
while read -r kind n; do
  [[ -z $kind || $kind == '#'* ]] && continue
  listed=$((listed + 1))
  case $kind in
    function)
      count=$(grep -cx "$n" <<<"$fn_defs" || true)
      ((count == 1)) || fail "function $n is defined $count times, not once"
      grep -qx "$n" <<<"$loaded_fns" || fail "function $n isn't defined once e2e-lib.sh is sourced"
      ;;
    global)
      count=$(grep -cx "$n" <<<"$var_defs" || true)
      ((count == 1)) || fail "global $n is set $count times at the top level, not once"
      grep -qx "$n" <<<"$loaded_vars" || fail "global $n isn't set once e2e-lib.sh is sourced"
      ;;
    *) fail "e2e-lib/defined.txt has a line of unknown kind: $kind $n" ;;
  esac
done <"$here/e2e-lib/defined.txt"

# a manifest that stopped being read would pass everything, the split listed over 80
((listed >= 80)) || fail "e2e-lib/defined.txt lists only $listed names"

if ((fails > 0)); then
  echo "$fails failed"
  exit 1
fi
echo "ok: $listed functions and globals, each defined once"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
