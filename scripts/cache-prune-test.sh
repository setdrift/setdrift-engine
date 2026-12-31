#!/usr/bin/env bash
# tests scripts/cache-prune.sh on a fixed cache list: what plan picks and
# why, and that prune and ref delete exactly that through a stub gh, a dry
# run deletes nothing, a 404 is fine and any other failed delete fails the run
# times are relative to now, so the stale rule sees the same ages each run.
# needs bash and jq, which github-hosted runners have; cache-pitcrew.yaml runs
# it on each pull request that changes the script
set -euo pipefail
# the test runs again under timeout, so a hang fails it after 60 seconds rather than holding the job, TEST_DEADLINE marks the run under it
if [ -z "${TEST_DEADLINE:-}" ] && command -v timeout >/dev/null; then
  TEST_DEADLINE=60 exec timeout -k 10 60 bash "$0" "$@"
fi

cd "$(dirname "$0")/.."
command -v jq >/dev/null || { echo "cache-prune-test.sh needs jq" >&2; exit 1; }

hex() { printf "$1%.0s" $(seq "$2"); }
sum=$(hex a 64)
gb=1000000000
main=refs/heads/main

# id, ref, key, size, created and last used as hours ago
fixture() {
	cat <<EOF
1 $main go-test-$sum-$(hex 1 40) $gb 300 240
2 $main go-test-$sum-$(hex 2 40) $gb 250 240
3 $main go-release-$(hex b 64)-$(hex 3 40) $((gb / 2)) 20 1
4 $main go-release-$sum-$(hex 4 40) $((gb / 2)) 30 1
5 $main index-app-1-f921bd05#7 200000000 10 10
6 $main index-app-1-f921bd05#8 10000 5 5
7 $main buildkit-blob-1-sha256:$(hex c 64) $((gb / 10)) 200 100
8 $main buildkit-blob-1-sha256:$(hex d 64) $((gb / 10)) 200 2
9 refs/pull/7/merge go-test-$sum-$(hex 9 40) $gb 90 80
10 refs/pull/8/merge go-test-$sum-$(hex a 40) $gb 5 4
11 refs/pull/9/merge go-test-$sum-$(hex b 40) $gb 5 3
12 $main tools-Linux-X64-$(hex e 64) 30000000 10 10
13 $main tools-Linux-X64-$(hex f 64) 30000000 9 9
14 $main tools-Linux-X64-$(hex 0 64) 30000000 100 80
15 $main go-contracts-$sum-$(hex 5 40) 200000000 7 6
16 $main go-contracts-$sum-$(hex 6 40) 200000000 7 6
17 $main go-vulncheck-$sum 200000000 400 400
EOF
}

caches=$(fixture | jq -R -s 'split("\n") | map(select(. != "") | split(" ")
	| {id: (.[0] | tonumber), ref: .[1], key: .[2], size_in_bytes: (.[3] | tonumber),
		created_at: (now - (.[4] | tonumber) * 3600 | todate), last_accessed_at: (now - (.[5] | tonumber) * 3600 | todate)})')

failed=0
fail() {
	echo "FAIL: $*"
	failed=1
}

# ids and reasons, sorted, on one line
plan() {
	MAX_GB=$1 MAX_IDLE_DAYS=3 scripts/cache-prune.sh plan <<<"$caches" | cut -f1,2 | tr '\t' '=' | sort | paste -sd ' ' -
}
want() { printf '%s\n' "$@" | sort | paste -sd ' ' -; }

# superseded: main's older go-test, go-release (a go.sum change is the same
# family) and the 200 MB index; one of the two go-contracts saved at the same
# moment. stale: an unused blob and an unused pull request cache. a small
# superseded tools cache waits for the stale rule. main's only go-vulncheck
# stays, unused for 16 days
contracts=$(plan 6 | grep -o '1[56]=superseded' || true)
[ "$(wc -w <<<"$contracts" | tr -d " ")" = 1 ] || fail "a tie on main keeps exactly one go-contracts, deleted: $contracts"
base=("1=superseded" "4=superseded" "5=superseded" "7=stale" "9=stale" "14=stale" "$contracts")
got=$(plan 6) w=$(want "${base[@]}")
[ "$got" = "$w" ] || fail "MAX_GB=6 deletes $got, want $w"
# left after those: 1 + 0.5 + 0.1 + 1 + 1 + 0.06 + 0.2 + 0.2 GB. the least
# recently used go first, until under: 12 (13 is the newest tools, so kept), 10, 11, then 8
got=$(plan 4) w=$(want "${base[@]}" "12=over 4 GB" "10=over 4 GB")
[ "$got" = "$w" ] || fail "MAX_GB=4 deletes $got, want $w"
got=$(plan 3) w=$(want "${base[@]}" "12=over 3 GB" "10=over 3 GB" "11=over 3 GB")
[ "$got" = "$w" ] || fail "MAX_GB=3 deletes $got, want $w"
# main's newest of each family stays even over the cap
got=$(plan 0) w=$(want "${base[@]}" "12=over 0 GB" "10=over 0 GB" "11=over 0 GB" "8=over 0 GB")
[ "$got" = "$w" ] || fail "MAX_GB=0 deletes $got, want $w"

# a stub gh: lists the fixture, logs each delete, answers 404 or 403 for the ids named
stub=$(mktemp -d)
trap 'rm -rf "$stub"' EXIT
printf '%s' "$caches" >"$stub/caches.json"
cat >"$stub/gh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
"api --paginate --slurp "*) jq '[{actions_caches: .}]' "$STUB/caches.json" ;;
"api -X DELETE "*)
	id=${4##*/}
	echo "$id" >>"$STUB/deleted"
	if [[ " ${GONE:-} " == *" $id "* ]]; then echo "gh: Not Found (HTTP 404)" >&2; exit 1; fi
	if [[ " ${DENY:-} " == *" $id "* ]]; then echo "gh: Forbidden (HTTP 403)" >&2; exit 1; fi
	;;
*) echo "stub gh: unexpected $*" >&2; exit 9 ;;
esac
EOF
chmod +x "$stub/gh"
export STUB=$stub GH_REPO=acme/shop PATH="$stub:$PATH" MAX_GB=6 MAX_IDLE_DAYS=3
deleted() { [ -f "$stub/deleted" ] && sort "$stub/deleted" | paste -sd ' ' - || true; }
plan_ids=$(MAX_GB=6 scripts/cache-prune.sh plan <<<"$caches" | cut -f1 | sort | paste -sd ' ' -)

for d in 1 true; do
	rm -f "$stub/deleted"
	DRY_RUN=$d scripts/cache-prune.sh prune >/dev/null || fail "DRY_RUN=$d prune failed"
	[ -z "$(deleted)" ] || fail "DRY_RUN=$d deleted $(deleted)"
done
DRY_RUN=yes scripts/cache-prune.sh prune >/dev/null 2>&1 && fail "DRY_RUN=yes ran"

rm -f "$stub/deleted"
GONE=7 scripts/cache-prune.sh prune >/dev/null || fail "prune with a 404 failed"
[ "$(deleted)" = "$plan_ids" ] || fail "prune deleted $(deleted), want $plan_ids"

rm -f "$stub/deleted"
DENY=4 scripts/cache-prune.sh prune >/dev/null 2>&1 && fail "prune with a 403 passed"
[ "$(deleted)" = "$plan_ids" ] || fail "prune after a 403 deleted $(deleted), want $plan_ids"

rm -f "$stub/deleted"
scripts/cache-prune.sh ref refs/pull/9/merge refs/pull/9/head >/dev/null || fail "ref failed"
[ "$(deleted)" = 11 ] || fail "ref refs/pull/9 deleted $(deleted), want 11"

# a denied delete on the first ref fails the run, and the second ref is still tried
rm -f "$stub/deleted"
DENY=10 scripts/cache-prune.sh ref refs/pull/8/merge refs/pull/9/merge >/dev/null 2>&1 && fail "ref with a 403 passed"
[ "$(deleted)" = "10 11" ] || fail "ref after a 403 deleted $(deleted), want 10 11"

[ "$failed" = 0 ] || exit 1
echo "cache prune test: passed"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
