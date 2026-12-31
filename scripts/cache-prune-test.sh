#!/usr/bin/env bash
# runs scripts/cache-prune.sh plan on a fixed cache list and checks what it would delete, and why
# the times are relative to now, so the stale rule sees the same ages on every run
set -euo pipefail

cd "$(dirname "$0")/.."

sum=$(printf 'a%.0s' {1..64})
hex() { printf "$1%.0s" $(seq "$2"); }
gb=1000000000
main=refs/heads/main

# id, ref, key, size, created and last used as hours ago
fixture() {
	cat <<EOF
1 $main go-test-$sum-$(hex 1 40) $gb 300 240
2 $main go-test-$sum-$(hex 2 40) $gb 250 240
3 $main go-release-$(hex b 64) $((gb / 2)) 20 1
4 $main go-release-$sum $((gb / 2)) 30 1
5 $main tools-$(hex e 64) 30000000 10 10
6 $main tools-$(hex f 64) 30000000 9 9
7 $main tools-$(hex 0 64) 30000000 100 80
8 refs/pull/7/merge go-test-$sum $gb 90 80
9 refs/pull/8/merge go-test-$sum $gb 5 4
10 refs/pull/9/merge go-test-$sum $gb 5 3
11 refs/pull/9/merge e2e-inputs-$sum 600 5 2
EOF
}

caches=$(fixture | jq -R -s 'split("\n") | map(select(. != "") | split(" ")
	| {id: (.[0] | tonumber), ref: .[1], key: .[2], size_in_bytes: (.[3] | tonumber),
		created_at: (now - (.[4] | tonumber) * 3600 | todate), last_accessed_at: (now - (.[5] | tonumber) * 3600 | todate)})')

failed=0
check() {
	local max_gb=$1 want=$2 got
	got=$(MAX_GB=$max_gb MAX_IDLE_DAYS=3 scripts/cache-prune.sh plan <<<"$caches" | cut -f1,2 | tr '\t' '=' | sort | paste -sd ' ' -)
	if [ "$got" != "$want" ]; then
		echo "MAX_GB=$max_gb: deletes $got"
		echo "  want $want"
		failed=1
	fi
}

# main's older go-test and go-release are superseded, small tools wait to go stale, a pull request's unused one is stale
base=("1=superseded" "4=superseded" "7=stale" "8=stale")
check 6 "${base[*]}"
# left after those: 1 + 0.5 + 0.06 + 1 + 1 GB. the least recently used go first (5, 9, then 10), until under
check 3 "$(printf '%s\n' "${base[@]}" 5="over 3 GB" 9="over 3 GB" | sort | paste -sd ' ' -)"
check 2 "$(printf '%s\n' "${base[@]}" 5="over 2 GB" 9="over 2 GB" 10="over 2 GB" | sort | paste -sd ' ' -)"
# main's newest of each family stays even over the cap
check 1 "$(printf '%s\n' "${base[@]}" 5="over 1 GB" 9="over 1 GB" 10="over 1 GB" 11="over 1 GB" | sort | paste -sd ' ' -)"

[ "$failed" = 0 ] || exit 1
echo "cache prune test: passed"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
