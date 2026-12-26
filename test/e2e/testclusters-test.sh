#!/usr/bin/env bash
# checks testclusters.sh against a fake az on PATH, so nothing reaches Azure
# it checks the script refuses any other group, names the subscription and the group on every az aks call, and reads power state right
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
tmp=$(mktemp -d)
# cleanup deletes the scratch folder however the test ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  rm -rf "$tmp"
  exit "$rc"
}
trap cleanup EXIT
mkdir -p "$tmp/bin"
export XDG_CACHE_HOME=$tmp/cache HOME=$tmp/home AZURE_CONFIG_DIR=$tmp/azure
# the fake az logs every call, answers the subscription check, and gives std the power state in FAKE_STD and auto none
cat >"$tmp/bin/az" <<'SH'
#!/usr/bin/env bash
echo "az $*" >>"$FAKE_LOG"
case "$1 $2" in
  "account show") echo setdrift-mfs-sub ;;
  "aks show")
    case "$*" in
      *setdrift-test-std*) printf '%s\tSucceeded\n' "$FAKE_STD" ;;
      *) echo "(ResourceNotFound) The Resource was not found" >&2; exit 3 ;;
    esac ;;
  "aks stop") ;;
  "monitor activity-log") echo "" ;;
  *) echo "unexpected az $*" >&2; exit 9 ;;
esac
SH
chmod +x "$tmp/bin/az"
export PATH=$tmp/bin:$PATH FAKE_LOG=$tmp/az.log
fails=0

# check takes a description and a command, and counts a failure when the command fails
check() {
  local what=$1
  shift
  if "$@"; then echo "ok: $what"; else echo "FAIL: $what"; fails=$((fails + 1)); fi
}

: >"$FAKE_LOG"
check "another group is refused before any az call" \
  bash -c '! TESTCLUSTERS_RESOURCE_GROUP=setdrift-platform-rg "$0" status 2>/dev/null && [[ ! -s $FAKE_LOG ]]' "$here/testclusters.sh"

check "another cloud is refused" bash -c '! "$0" up gcp std 2>/dev/null' "$here/testclusters.sh"
check "another mode is refused" bash -c '! "$0" down azure big 2>/dev/null' "$here/testclusters.sh"

export FAKE_STD=Stopped
check "a stopped std reads as down, a missing auto is left out" \
  bash -c '[[ $("$0" status --tsv 2>/dev/null) == "$(printf "azure\tstd\tdown\t\tno")" ]]' "$here/testclusters.sh"

export FAKE_STD=Running
: >"$FAKE_LOG"
check "down stops a running std" bash -c '"$0" down azure std 2>/dev/null && grep -q "^az aks stop .*-n setdrift-test-std" "$FAKE_LOG"' "$here/testclusters.sh"
check "every az aks call names the subscription and the group" \
  bash -c '! grep "^az aks" "$FAKE_LOG" | grep -v -- "--subscription setdrift-mfs-sub --resource-group setdrift-testclusters-rg"'

((fails == 0)) || { echo "$fails failed"; exit 1; }
echo "testclusters-test: ok"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
